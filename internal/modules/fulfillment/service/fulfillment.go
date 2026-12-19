package service

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/bdrtr/gobit/core/errors"
	coreprovider "github.com/bdrtr/gobit/core/provider"
	"github.com/bdrtr/gobit/internal/modules/fulfillment/models"
)

// This file is THE FULFILLMENT's life cycle: creation, cancellation (saga
// compensation), dispatch and delivery notification.

// FulfillmentItemInput is the input of a single item entering the fulfillment.
type FulfillmentItemInput struct {
	// LineItemID is the identifier of the order line; it is required and IS NOT
	// VALIDATED in this module (Principle 2.2).
	LineItemID string
	// Quantity is the count entering the fulfillment; it has to be positive.
	Quantity int64
}

// CreateFulfillmentInput is the input of a new fulfillment.
type CreateFulfillmentInput struct {
	// Reference is the order's identifier; it is required and IS NOT VALIDATED
	// in this module.
	Reference string
	// ShippingOptionID is the shipping option to be used; it is required.
	ShippingOptionID string
	// IdempotencyKey prevents the same fulfillment from being created twice; it
	// is required.
	IdempotencyKey string
	// Items are the items entering the fulfillment. Empty, the parcel holds no
	// order line, as an after-sale replacement's does, unless ItemsOwed asks for
	// what the order still owes (ADR 0409).
	Items []FulfillmentItemInput
	// ItemsOwed asks the module to fill an empty Items with every line's units
	// the order still owes to a parcel: its ceiling less what the order's
	// outgoing parcels hold, counted under the order's lock (ADR 0409), one that
	// came back undelivered as far as a return or a replacement speaks for its
	// units (ADR 0423).
	// A retry is answered from its key and fills nothing, and a parcel bringing a
	// return back names its units instead (ADR 0384).
	ItemsOwed bool
	// Destination is where the parcel goes, handed to the provider as it is;
	// nil when the caller has none (ADR 0194). This module does not store it:
	// the order is the one holder of the address.
	Destination *coreprovider.Address
	// Data is the free-form data to be handed to the provider (a branch, a
	// service level and so on); the address is Destination.
	Data map[string]any
	// Metadata is the caller's free-form extra data.
	Metadata map[string]any
	// ReturnID is the order return this parcel brings back; required on a return
	// option and refused on any other (ADR 0384). Not validated here (Principle 2.2).
	ReturnID string
	// ItemsRequired refuses an outgoing parcel that names no items and does not
	// ask for what is owed, with [CodeItemsRequired] (ADR 0409, gap D264). The
	// module's own route sets it: such a parcel holds units nobody counts. It is
	// read after the key, so a replay is answered with its parcel, and after the
	// option's direction, so a return option keeps its own refusal.
	ItemsRequired bool
}

// CreateFulfillment opens a fulfillment at the provider and produces its record.
//
// # Order: the RECORD first, the provider second
//
// The fulfillment row is written BEFORE GOING to the provider, and the Reference
// handed to the provider is that row's identifier. The reason is written in the
// core contract (core/provider): Reference is the field that matches
// the two systems during reconciliation. Had the provider been called first and
// the response been lost, a shipping label would be left behind whose
// counterpart record could not be known.
//
// # Residual risk: an AMBIGUOUS provider error
//
// The order above is complete in the case where the failure is CERTAIN. If the
// provider returns an error the whole transaction is rolled back and no
// fulfillment is left behind (TestProviderErrorLeavesNoFulfillment pins this).
// With a real NETWORK provider, however, the failure can be ambiguous: the label
// was printed and the response timed out. In that case the row is rolled back
// but Reference=ful_X remains on the provider's side while ful_X never exists;
// on a retry a NEW ful_Y row is opened with the same key and the provider
// returns the old fulfillment.
//
// The consequence has been accepted explicitly: after an AMBIGUOUS failure the
// reconciliation CANNOT BE BUILT on Reference; the matching has to be done over
// [models.Fulfillment.ExternalID] — the provider's own identifier is the only
// field that stays the same on both sides. The same class of risk is documented
// at the payment module's capture pivot as well
// (internal/workflows/checkout/doc.go). Because the manual provider that ships
// in the box PARTICIPATES in this transaction, no such ambiguity can arise
// there; the risk is visible only with out-of-process providers and the tests
// cannot demonstrate it.
//
// # Idempotency
//
// A second call with the same IdempotencyKey does not open a NEW fulfillment, it
// returns the existing one. The race is resolved in a single statement: the row
// is written with ON CONFLICT DO NOTHING, the losing side WAITS until the
// winner's transaction finishes and then reads the completed row. If the key is
// the same but the reference, the option OR THE ITEM LIST differs,
// errors.Conflict is returned — idempotency means "repeating the same request",
// not "sending a different request with an old key".
//
// Comparing the item list too is a requirement: had only the two fields been
// looked at, a second request arriving with a corrected item breakdown would be
// swallowed silently, the caller would believe it was written and the
// fulfillment would keep its old items. The comparison is a SET: a difference in
// order is not counted as a difference, because the same set of items is the
// same fulfillment no matter which order it is given in.
//
// # The provider call is INSIDE the transaction
//
// The rationale is in the package documentation: had the lock been released
// before the provider, the second caller would read a HALF fulfillment whose
// provider identifier had not been written yet.
//
// # A parcel bringing a return back is bound to no order
//
// Its units never left with the order's goods, so every reader that counts the
// order's parcels through the link must not see it (ADR 0384).
//
// # A parcel of what the order owes
//
// ItemsOwed with no items fills the parcel with every line's units still owed,
// and refuses with [CodeNothingOwed] when none are (ADR 0409). The module fills
// it rather than its caller so that a retry, which is answered from its key
// before anything is asked, carries no list that a write-off in between could
// have changed.
//
// # Two parcels opened at once
//
// What the order may ship per line, its ceiling, is read before the
// transaction. Inside it the order's dispatch lock is taken and the units its
// live outgoing parcels hold are counted by reference; a line may take its
// ceiling less that count and no more (gaps D264, D265). Two opens for one order
// under different keys therefore never hold more than the ceiling they read
// between them: the second one waits on the lock and counts the first one's
// units, whether or not the first one's link to the order is written yet. An
// addition joining its parent's parcel takes its own order's lock and writes
// its units under it the same way ([Service.JoinParcel], ADR 0428).
//
// A parcel bringing a return back takes the same lock, its reference being the
// order: it may hold what its return names less what that return's live parcels
// hold, counted under the lock (ADR 0420), so two of them opened at once never
// bring back more than the return names between them.
func (s *Service) CreateFulfillment(
	ctx context.Context,
	in CreateFulfillmentInput,
) (models.Fulfillment, error) {
	reference := strings.TrimSpace(in.Reference)
	if err := requireText("the reference", reference); err != nil {
		return models.Fulfillment{}, err
	}
	if err := requireID(in.ShippingOptionID, models.ShippingOptionIDPrefix,
		"the shipping option identifier"); err != nil {
		return models.Fulfillment{}, err
	}
	key := strings.TrimSpace(in.IdempotencyKey)
	if err := requireText("the idempotency key", key); err != nil {
		return models.Fulfillment{}, err
	}
	items, err := normalizeItems(in.Items)
	if err != nil {
		return models.Fulfillment{}, err
	}
	optionID := strings.TrimSpace(in.ShippingOptionID)
	returnID := strings.TrimSpace(in.ReturnID)

	// The option is read ONCE, before the bound: which bound applies depends on
	// its direction (ADR 0384). The read held no lock inside the transaction
	// either, so moving it out changes nothing the transaction relied on.
	option, err := s.store.GetShippingOption(ctx, optionID)
	if err != nil {
		return models.Fulfillment{}, err
	}
	retry := s.isRetry(ctx, key)
	// ceilings is, per line, what the order may ship for an outgoing parcel or
	// what the return names for one bringing it back, read when the request is
	// not a retry; the transaction holds the parcel to it under the order's
	// lock. It stays nil on a retry. spoken is, per line, how many units a
	// return or a replacement speaks for, read with it for an outgoing parcel
	// (ADR 0423).
	var ceilings, spoken map[string]int64
	owedDefault := false
	if !retry {
		// A parcel bringing a return back with no items is refused here, so the
		// default to what the order owes only ever fills an outgoing one.
		if err := refuseWrongDirection(option, returnID, items); err != nil {
			return models.Fulfillment{}, err
		}
		owedDefault = in.ItemsOwed && len(items) == 0
		if in.ItemsRequired && returnID == "" && len(items) == 0 && !owedDefault {
			return models.Fulfillment{}, errors.Invalid(CodeItemsRequired,
				"an outgoing parcel names the items it holds; a parcel of every unit an order "+
					"still owes is opened through POST /admin/v1/orders/{id}/fulfillments")
		}

		// The bound is read BEFORE the transaction opens: asking another module
		// while holding this one's locks takes a second connection from the same
		// pool (ADR 0130's measurement, ADR 0135's reason).
		if ceilings, spoken, err = s.refuseOverDispatch(ctx, reference, returnID, items); err != nil {
			return models.Fulfillment{}, err
		}
	}

	var out models.Fulfillment
	err = s.store.WithTx(ctx, func(ctx context.Context) error {
		provider, err := s.providers.Get(option.ProviderID)
		if err != nil {
			return err
		}

		// Every parcel of the order waits for the others, the ones bringing a
		// return back included (ADR 0409, ADR 0420).
		if err := s.store.LockReferenceDispatch(ctx, reference); err != nil {
			return err
		}

		created, inserted, err := s.store.InsertFulfillmentIfAbsent(ctx, models.Fulfillment{
			ID:               models.NewFulfillmentID(),
			Reference:        reference,
			ShippingOptionID: option.ID,
			ProviderID:       option.ProviderID,
			Status:           models.StatusPending,
			IdempotencyKey:   key,
			Metadata:         in.Metadata,
			ReturnID:         returnID,
		})
		if err != nil {
			return err
		}
		if !inserted {
			existing, err := s.store.FulfillmentByIdempotencyKey(ctx, key)
			if err != nil {
				return err
			}
			if existing.Reference != reference || existing.ShippingOptionID != option.ID ||
				existing.ReturnID != returnID {
				return errors.Conflict(CodeIdempotencyMismatch,
					"the same idempotency key was used for a different fulfillment: existing %s/%s "+
						"bringing back %q, requested %s/%s bringing back %q",
					existing.Reference, existing.ShippingOptionID, existing.ReturnID,
					reference, option.ID, returnID)
			}
			out, err = s.withItems(ctx, existing)
			if err != nil {
				return err
			}
			// A retry that asked for what the order owes named no list: the parcel's
			// list is the one its first open filled (ADR 0409).
			askedOwed := in.ItemsOwed && len(in.Items) == 0
			if saved, wanted := savedItemsKey(out.Items), requestedItemsKey(items); !askedOwed && saved != wanted {
				return errors.Conflict(CodeIdempotencyMismatch,
					"the same idempotency key was used with a different item list: existing [%s], requested [%s] (%s)",
					saved, wanted, existing.ID)
			}
			s.log.DebugContext(ctx, "the existing fulfillment was returned", "fulfillment", existing.ID, "key", key)
			return nil
		}

		switch {
		case ceilings == nil:
		case returnID != "":
			if err := s.holdToReturn(ctx, reference, returnID, items, ceilings); err != nil {
				return err
			}
		default:
			if items, err = s.holdToCeiling(ctx, reference, items, ceilings, spoken, owedDefault); err != nil {
				return err
			}
		}

		result, err := provider.Create(ctx, coreprovider.CreateFulfillmentInput{
			Reference:      created.ID,
			OptionID:       option.ID,
			IdempotencyKey: key,
			Destination:    in.Destination,
			Data:           mergeProviderData(option.Data, in.Data),
		})
		if err != nil {
			return err
		}
		if strings.TrimSpace(result.ID) == "" {
			return errors.Internal(CodeProviderContract,
				"the provider %q returned an empty fulfillment identifier (%s)", option.ProviderID, created.ID)
		}
		status, err := providerStatus(result.Status, option.ProviderID)
		if err != nil {
			return err
		}

		now := s.now()
		updated, err := s.store.UpdateFulfillmentProviderResult(ctx,
			created.ID, result.ID, status,
			result.TrackingNumber, result.TrackingURL, result.Data,
			stampFor(status, models.StatusShipped, now),
			stampFor(status, models.StatusDelivered, now),
			stampFor(status, models.StatusCanceled, now),
		)
		if err != nil {
			return err
		}

		updated.Items = make([]models.FulfillmentItem, 0, len(items))
		for _, item := range items {
			saved, err := s.store.CreateFulfillmentItem(ctx, models.FulfillmentItem{
				ID:            models.NewFulfillmentItemID(),
				FulfillmentID: updated.ID,
				LineItemID:    item.LineItemID,
				Quantity:      item.Quantity,
				Reference:     reference,
			})
			if err != nil {
				return err
			}
			updated.Items = append(updated.Items, saved)
		}

		out = updated
		return nil
	})
	if err != nil {
		return models.Fulfillment{}, err
	}

	if returnID == "" {
		if err := s.bindToReference(ctx, out.ID, reference); err != nil {
			return models.Fulfillment{}, err
		}
	}

	return out, nil
}

// bindToReference writes the "order_fulfillment" binding for a parcel.
//
// # Why AFTER the transaction and not inside it
//
// The link service owns its own pool and keeps its transaction under a key this
// module cannot see, which is the same reason the outbox needed a hand reaching
// into this module's transaction rather than the other way round. So the parcel
// commits first and the binding follows, exactly as the fulfilling flow did it
// before this became the module's job (ADR 0140).
//
// # A failure FAILS the request, and the message carries the parcel's id
//
// The parcel exists. Reporting only "it failed" would invite the operator to press
// the button again, and a fresh idempotency key opens a SECOND one — so the
// identifier is in the sentence and the binding can be repaired instead. The
// wording is the fulfilling flow's, moved here with the write it belongs to.
func (s *Service) bindToReference(ctx context.Context, fulfillmentID, reference string) error {
	if s.links == nil {
		// Only reachable for a service assembled by hand: the module resolves the
		// link service as a hard dependency.
		return nil
	}

	// The binding is written on every create, including one that returned an
	// EXISTING parcel. It is idempotent, and writing it again is what repairs a
	// parcel whose first attempt committed and whose binding did not.
	if err := s.links.Create(ctx, LinkOrderFulfillment, reference, fulfillmentID); err != nil {
		s.log.ErrorContext(ctx,
			"a parcel was opened and the binding to its order was NOT written",
			"reference", reference, "fulfillment_id", fulfillmentID, "error", err)

		return errors.Wrap(err, errors.KindOf(err), CodeLinkFailed,
			"parcel %s was opened for %s and the binding between them could not be "+
				"written; the parcel exists and nothing can say which order it belongs to",
			fulfillmentID, reference)
	}

	return nil
}

// CancelFulfillment cancels the fulfillment.
//
// THIS IS THE SAGA COMPENSATION and IT IS IDEMPOTENT: no error is returned for
// an already canceled fulfillment, the provider is NOT called A SECOND TIME and
// no change is made to the record. The compensation being re-runnable is not a
// preference but a working requirement of the saga (plan Section 5.5).
//
// A DELIVERED fulfillment CANNOT be canceled (errors.Conflict). The rationale is
// in the [models.FulfillmentStatus.CancelAction] table: delivery is a physical
// fact that cannot be undone, and its remedy is not cancellation but a RETURN.
// The rule is exactly the same as a captured session in the payment module not
// being cancelable but refundable.
//
// errors.NotFound is returned for an unknown identifier: idempotency does not
// mean "swallow everything silently". A REAL fulfillment canceled twice and an
// identifier that never existed are different situations, and the second is an
// error on the caller's side. Because the record is not deleted (only its status
// changes), the first situation can always be told apart.
func (s *Service) CancelFulfillment(ctx context.Context, id string) error {
	if err := requireID(id, models.FulfillmentIDPrefix, "the fulfillment identifier"); err != nil {
		return err
	}

	// What the event will carry, filled inside the transaction and used after it.
	// A parcel that was ALREADY canceled leaves these empty, which is how the
	// publish below knows there was no new act to report.
	var (
		reference  string
		returnID   string
		canceledAt time.Time
	)

	err := s.store.WithTx(ctx, func(ctx context.Context) error {
		ful, err := s.store.LockFulfillment(ctx, id)
		if err != nil {
			return err
		}

		switch ful.Status.CancelAction() {
		case models.ActionNoop:
			s.log.DebugContext(ctx, "the fulfillment is already canceled", "fulfillment", id)
			return nil
		case models.ActionConflict, models.ActionRecord:
			// ActionRecord cannot occur here and is bundled with the conflict
			// deliberately rather than left to fall through the switch: a
			// cancellation is a COMMAND to the carrier, not a report about a
			// past moment, so "this arrived late" has no meaning for it (see
			// [models.FulfillmentStatus.CancelAction]). Should the table ever
			// grow such a branch, the safe reading of an unhandled outcome is
			// refusal, not silent success.
			return errors.Conflict(CodeInvalidTransition,
				"a fulfillment in the %q state cannot be canceled; the return flow has to be used: %s", ful.Status, id)
		case models.ActionProceed:
			// Handled below.
		}

		provider, err := s.providers.Get(ful.ProviderID)
		if err != nil {
			return err
		}
		// If the provider identifier is empty the fulfillment never reached the
		// provider and there is no external record to cancel; only our own row
		// is closed. This situation cannot arise from the rollback of a
		// transaction that failed before the provider responded (the row is
		// rolled back too), but a manual intervention can leave such a row
		// behind.
		if strings.TrimSpace(ful.ExternalID) != "" {
			if err := provider.Cancel(ctx, ful.ExternalID); err != nil {
				return err
			}
		}

		now := s.now()
		updated, err := s.store.UpdateFulfillmentStatus(ctx, ful.ID, models.StatusCanceled,
			ful.TrackingNumber, ful.TrackingURL,
			ful.ShippedAt, ful.DeliveredAt, &now, ful.ReturnedAt)
		if err != nil {
			return err
		}
		at := storedMoment(updated.CanceledAt, now)

		// The outbox row commits with the status. A parcel canceled without its
		// event is units that left a live parcel and went nowhere: the
		// cancellation that counted them as gone is never recomputed, and the
		// stock stays deducted with nothing saying it should not be (ADR 0139).
		if err := s.recordFulfillmentCanceled(ctx, ful.ID, ful.Reference, ful.ReturnID, at); err != nil {
			return err
		}

		reference, returnID, canceledAt = ful.Reference, ful.ReturnID, at

		return nil
	})
	if err != nil {
		return err
	}

	// Empty means the switch above found the parcel already canceled and there is
	// no second act to announce. Publishing anyway would tell a subscriber that
	// units were released when none were.
	if !canceledAt.IsZero() {
		s.publishFulfillmentCanceled(ctx, id, reference, returnID, canceledAt)
	}

	return nil
}

// MarkShipped records that the carrier COLLECTED the fulfillment.
//
// THE PROVIDER IS NOT CALLED: this method records the fact the carrier REPORTED
// (a webhook or an administrator action). Telling the provider "ship this" is
// creating the fulfillment, and that is [Service.CreateFulfillment]; calling the
// provider from here would mean triggering the same fact twice.
//
// On an already shipped fulfillment, a second call made with the SAME tracking
// number (or with an empty one) DOES NOT return an error; if a DIFFERENT
// tracking number is requested errors.Conflict is returned, because that is no
// longer a repeat but a new request.
//
// # A collection reported AFTER the delivery is ACCEPTED
//
// This is the ordinary out-of-order case and it is the single most common thing
// a carrier's webhooks do: two events are emitted seconds apart and arrive in
// the wrong order. On a delivered or returned shipment the call therefore takes
// the [models.ActionRecord] branch — no error, the status stays where it is,
// and a tracking number that was not known before IS WRITTEN, because that is
// often the only message carrying it.
//
// shipped_at is deliberately NOT filled in on that branch. The only moment
// available is the clock's "now", which is after the delivery already recorded,
// and a dispatch dated after its own delivery is worse than a missing one: an
// absent stamp says "nobody told us when it set out", which is true, while an
// out-of-order stamp asserts something that cannot have happened. The full
// argument is at [models.ActionRecord].
func (s *Service) MarkShipped(
	ctx context.Context,
	id, trackingNumber, trackingURL string,
) (models.Fulfillment, error) {
	if err := requireID(id, models.FulfillmentIDPrefix, "the fulfillment identifier"); err != nil {
		return models.Fulfillment{}, err
	}
	number := strings.TrimSpace(trackingNumber)
	if err := checkTextLen("the tracking number", number); err != nil {
		return models.Fulfillment{}, err
	}
	url := strings.TrimSpace(trackingURL)
	if err := checkTextLen("the tracking URL", url); err != nil {
		return models.Fulfillment{}, err
	}

	var out models.Fulfillment
	err := s.store.WithTx(ctx, func(ctx context.Context) error {
		ful, err := s.store.LockFulfillment(ctx, id)
		if err != nil {
			return err
		}

		switch ful.Status.ShipAction() {
		case models.ActionNoop:
			if number != "" && number != ful.TrackingNumber {
				return errors.Conflict(CodeInvalidTransition,
					"the fulfillment was shipped with the tracking number %q; it cannot be shipped again with %q (%s)",
					ful.TrackingNumber, number, id)
			}
			out = ful
			s.log.DebugContext(ctx, "the fulfillment has already been shipped", "fulfillment", id)
			return nil
		case models.ActionRecord:
			updated, err := s.recordLateShipment(ctx, ful, number, url)
			if err != nil {
				return err
			}
			out = updated
			return nil
		case models.ActionConflict:
			return errors.Conflict(CodeInvalidTransition,
				"a fulfillment in the %q state cannot be shipped: %s", ful.Status, id)
		case models.ActionProceed:
			// Handled below.
		}

		// Tracking information given empty DOES NOT ERASE what is there: the
		// provider may have given a number while opening the fulfillment, and "I
		// did not give the information" and "remove the information" are
		// different requests.
		if number == "" {
			number = ful.TrackingNumber
		}
		if url == "" {
			url = ful.TrackingURL
		}

		now := s.now()
		updated, err := s.store.UpdateFulfillmentStatus(ctx, ful.ID, models.StatusShipped,
			number, url, &now, ful.DeliveredAt, ful.CanceledAt, ful.ReturnedAt)
		if err != nil {
			return err
		}
		out = updated
		return nil
	})
	if err != nil {
		return models.Fulfillment{}, err
	}
	// The answer is the parcel as reading it is, with its items (D322).
	return s.withItems(ctx, out)
}

// recordLateShipment absorbs a collection report that arrived AFTER the
// shipment had already moved past 'shipped'.
//
// It is the [models.ActionRecord] branch of [Service.MarkShipped] and it is a
// separate function because it makes three decisions, each of which the inline
// switch would have hidden.
//
// 1. THE STATUS DOES NOT MOVE. The shipment is delivered or returned; a
// collection event is behind it, not ahead of it, and writing 'shipped' here
// would undo a terminal fact with a stale message.
//
// 2. NO MOMENT IS STAMPED. The clock says "now", which is after the delivery
// that is already on the row. The argument for leaving the hole rather than
// filling it with a false number is at [models.ActionRecord].
//
// 3. TRACKING INFORMATION IS TAKEN, and this is the reason the branch writes at
// all. On several carriers the collection message is the one that carries the
// waybill number; if it lost the race with the delivery message, refusing it
// would leave the shipment permanently without the number a shopper is given.
// A number that CONTRADICTS a stored one is still a conflict — that is not a
// late message, it is a message about a different parcel.
//
// It must be called inside the transaction that holds the fulfillment's lock.
func (s *Service) recordLateShipment(
	ctx context.Context,
	ful models.Fulfillment,
	number, url string,
) (models.Fulfillment, error) {
	if number != "" && ful.TrackingNumber != "" && number != ful.TrackingNumber {
		return models.Fulfillment{}, errors.Conflict(CodeInvalidTransition,
			"the fulfillment carries the tracking number %q; a late shipment report cannot change it to %q (%s)",
			ful.TrackingNumber, number, ful.ID)
	}

	if number == "" {
		number = ful.TrackingNumber
	}
	if url == "" {
		url = ful.TrackingURL
	}
	// Nothing new arrived, so nothing is written. Skipping the UPDATE is not an
	// optimisation: this path is a webhook's retry loop, and touching
	// updated_at on every repeat would make a shipment nobody changed look
	// freshly modified in every listing ordered by it.
	if number == ful.TrackingNumber && url == ful.TrackingURL {
		s.log.DebugContext(ctx, "a shipment report arrived after the shipment moved on; nothing new to record",
			"fulfillment", ful.ID, "status", ful.Status.String())
		return ful, nil
	}

	s.log.InfoContext(ctx, "a shipment report arrived out of order; the tracking information was recorded and the status left alone",
		"fulfillment", ful.ID, "status", ful.Status.String())

	return s.store.UpdateFulfillmentStatus(ctx, ful.ID, ful.Status,
		number, url, ful.ShippedAt, ful.DeliveredAt, ful.CanceledAt, ful.ReturnedAt)
}

// MarkDelivered marks the fulfillment as delivered.
//
// THE PROVIDER IS NOT CALLED; the rationale is the same as for
// [Service.MarkShipped]. On an already delivered fulfillment a second call
// returns no error (idempotency) and announces nothing.
//
// The delivery writes [EventFulfillmentDelivered] into the outbox in its
// transaction and publishes it after the commit (ADR 0437); a refused delivery
// writes nothing.
//
// # A PENDING fulfillment can be delivered, and shipped_at stays empty
//
// Until 2026-09-06 this refused a delivery on a fulfillment that had not been
// marked shipped, on the argument that "skipping the step would leave
// shipped_at empty and reconciliation would have no answer for when the
// fulfillment set out".
//
// The argument named a real hole and prescribed the wrong remedy. Refusing the
// delivery does not produce the dispatch moment; it throws away the delivery as
// well, and leaves a shipment that is provably in the customer's hands reading
// 'pending' for good. It also cost the operator a fabricated number: the only
// way through was to click "ship" first, which stamps shipped_at with the
// clock — a moment nobody measured, written into the column the argument was
// trying to protect.
//
// So the hole is kept and left honest. shipped_at NULL on a delivered shipment
// means "we were never told when it set out". A collection report that arrives
// later fills the tracking information in through [Service.MarkShipped]'s
// [models.ActionRecord] branch, and the moment stays null because it is still
// not known.
func (s *Service) MarkDelivered(ctx context.Context, id string) (models.Fulfillment, error) {
	if err := requireID(id, models.FulfillmentIDPrefix, "the fulfillment identifier"); err != nil {
		return models.Fulfillment{}, err
	}

	var (
		out models.Fulfillment
		// delivered is the moment of a delivery this call recorded; it stays
		// zero for a parcel that was already delivered, which announces nothing.
		delivered time.Time
	)
	err := s.store.WithTx(ctx, func(ctx context.Context) error {
		ful, err := s.store.LockFulfillment(ctx, id)
		if err != nil {
			return err
		}

		switch ful.Status.DeliverAction() {
		case models.ActionNoop:
			out = ful
			s.log.DebugContext(ctx, "the fulfillment has already been delivered", "fulfillment", id)
			return nil
		case models.ActionConflict, models.ActionRecord:
			// ActionRecord cannot occur here: delivery is the far end of the
			// line, so no status this table defines sits ahead of it. It is
			// bundled with the conflict rather than left to fall through
			// because an unhandled outcome must read as refusal.
			return errors.Conflict(CodeInvalidTransition,
				"a fulfillment in the %q state cannot be delivered: %s", ful.Status, id)
		case models.ActionProceed:
			// Handled below.
		}

		if ful.ShippedAt == nil {
			// Worth a line at INFO rather than passing silently: this is the
			// out-of-order case, and the shipment it produces carries a null
			// dispatch moment that a reader would otherwise take for a bug.
			s.log.InfoContext(ctx, "a delivery was reported before any collection; the dispatch moment stays unknown",
				"fulfillment", id, "status", ful.Status.String())
		}

		now := s.now()
		updated, err := s.store.UpdateFulfillmentStatus(ctx, ful.ID, models.StatusDelivered,
			ful.TrackingNumber, ful.TrackingURL, ful.ShippedAt, &now, ful.CanceledAt, ful.ReturnedAt)
		if err != nil {
			return err
		}

		// The outbox row commits with the status (ADR 0437).
		at := storedMoment(updated.DeliveredAt, now)
		if err := s.recordFulfillmentDelivered(ctx, ful.ID, ful.Reference, ful.ReturnID, at); err != nil {
			return err
		}
		out, delivered = updated, at

		return nil
	})
	if err != nil {
		return models.Fulfillment{}, err
	}
	if !delivered.IsZero() {
		s.publishFulfillmentDelivered(ctx, out.ID, out.Reference, out.ReturnID, delivered)
	}

	// The answer is the parcel as reading it is, with its items (D322).
	return s.withItems(ctx, out)
}

// MarkReturned records that the parcel CAME BACK to the sender undelivered —
// the Turkish carriers' "iade".
//
// THE PROVIDER IS NOT CALLED; the rationale is the same as for
// [Service.MarkShipped]. The status is terminal and a second call returns no
// error (idempotency) and announces nothing.
//
// The parcel then holds its units only as far as a return or a replacement
// speaks for them, and the order owes the rest again (ADR 0423). The report
// writes [EventFulfillmentReturned] into the outbox in its transaction and
// publishes it after the commit, so the order cancellation flow recounts a line
// written off while the parcel was on the way.
//
// # What this is NOT
//
// It is not the customer sending goods back after receiving them. That is a
// SECOND fulfillment, opened on a shipping option marked is_return and naming the
// order return it brings back in ReturnID; it holds at most what that return
// still awaits and is bound to no order (ADR 0384). The difference
// is physical rather than terminological — the case here has one waybill and
// the other has two — and the whole argument is at [models.StatusReturned].
//
// Only a SHIPPED fulfillment can come back: a parcel that was never collected
// has nowhere to come back from, and a delivered one is in the recipient's
// hands. Neither refusal is an ordering artifact that a later message could
// resolve, which is why they are conflicts rather than the tolerant
// [models.ActionRecord] branch — a return implies a collection, so the two
// cannot arrive in the wrong order without being about different parcels.
func (s *Service) MarkReturned(ctx context.Context, id string) (models.Fulfillment, error) {
	if err := requireID(id, models.FulfillmentIDPrefix, "the fulfillment identifier"); err != nil {
		return models.Fulfillment{}, err
	}

	var (
		out models.Fulfillment
		// cameBack is the moment of a report this call recorded; it stays zero
		// for a parcel that had already come back, which announces nothing.
		cameBack time.Time
	)
	err := s.store.WithTx(ctx, func(ctx context.Context) error {
		ful, err := s.store.LockFulfillment(ctx, id)
		if err != nil {
			return err
		}

		switch ful.Status.ReturnAction() {
		case models.ActionNoop:
			out = ful
			s.log.DebugContext(ctx, "the fulfillment has already come back", "fulfillment", id)
			return nil
		case models.ActionConflict, models.ActionRecord:
			return errors.Conflict(CodeInvalidTransition,
				"a fulfillment in the %q state cannot be returned to the sender; "+
					"a parcel the customer sends back is a new fulfillment on an is_return option naming its return_id: %s",
				ful.Status, id)
		case models.ActionProceed:
			// Handled below.
		}

		now := s.now()
		updated, err := s.store.UpdateFulfillmentStatus(ctx, ful.ID, models.StatusReturned,
			ful.TrackingNumber, ful.TrackingURL, ful.ShippedAt, ful.DeliveredAt, ful.CanceledAt, &now)
		if err != nil {
			return err
		}
		at := storedMoment(updated.ReturnedAt, now)

		// The outbox row commits with the status: the parcel now holds its
		// units only as far as a return or a replacement speaks for them, and a
		// line written off while it was on the way is recounted when this event
		// is heard (ADR 0423).
		if err := s.recordFulfillmentReturned(ctx, ful.ID, ful.Reference, ful.ReturnID, at); err != nil {
			return err
		}
		out, cameBack = updated, at

		return nil
	})
	if err != nil {
		return models.Fulfillment{}, err
	}
	if !cameBack.IsZero() {
		s.publishFulfillmentReturned(ctx, out.ID, out.Reference, out.ReturnID, cameBack)
	}

	// The answer is the parcel as reading it is, with its items (D322).
	return s.withItems(ctx, out)
}

// storedMoment is the moment a move's UPDATE returned, which is the one its
// event carries (ADR 0437, D278): the column keeps microseconds and the clock
// nanoseconds, so a moment taken from the clock names an instant no reader of
// the parcel sees. The clock's value stands in only for a store that returned
// no stamp, which the stamp constraints do not allow for the status written.
func storedMoment(stored *time.Time, clock time.Time) time.Time {
	if stored == nil {
		return clock
	}

	return *stored
}

// GetFulfillment returns the fulfillment together with its ITEMS;
// errors.NotFound if absent.
func (s *Service) GetFulfillment(ctx context.Context, id string) (models.Fulfillment, error) {
	if err := requireID(id, models.FulfillmentIDPrefix, "the fulfillment identifier"); err != nil {
		return models.Fulfillment{}, err
	}
	ful, err := s.store.GetFulfillment(ctx, id)
	if err != nil {
		return models.Fulfillment{}, err
	}
	return s.withItems(ctx, ful)
}

// ListFulfillmentsInput is the input of the fulfillment listing.
type ListFulfillmentsInput struct {
	// Reference, if given, restricts the result to that order's fulfillments.
	Reference *string
	// Status, if given, restricts the result to the fulfillments in that state.
	Status *string
	// ReturnID, if given, restricts the result to the parcels bringing that
	// order return back (ADR 0413).
	ReturnID *string
	// Page holds the pagination parameters.
	Page Page
}

// ListFulfillments returns the fulfillments together with their ITEMS, with
// pagination. The second return value is the count of ALL records matching the
// filter.
//
// The items are fetched with a SINGLE batch query; there is no query per
// fulfillment (N+1).
func (s *Service) ListFulfillments(
	ctx context.Context,
	in ListFulfillmentsInput,
) ([]models.Fulfillment, int64, error) {
	page, err := in.Page.normalize()
	if err != nil {
		return nil, 0, err
	}
	if in.Status != nil {
		if _, statusErr := normalizeStatus(*in.Status); statusErr != nil {
			return nil, 0, statusErr
		}
	}

	list, total, err := s.store.ListFulfillments(ctx, models.FulfillmentFilter{
		Reference: in.Reference,
		Status:    in.Status,
		ReturnID:  in.ReturnID,
		Limit:     page.Limit,
		Offset:    page.Offset,
	})
	if err != nil {
		return nil, 0, err
	}
	if err := s.attachItems(ctx, list); err != nil {
		return nil, 0, err
	}
	return list, total, nil
}

// attachItems gives each fulfillment its items with ONE query for all of
// them; there is no query per fulfillment (N+1).
func (s *Service) attachItems(ctx context.Context, list []models.Fulfillment) error {
	if len(list) == 0 {
		return nil
	}

	ids := make([]string, 0, len(list))
	for i := range list {
		ids = append(ids, list[i].ID)
	}
	items, err := s.store.FulfillmentItemsByFulfillments(ctx, ids)
	if err != nil {
		return err
	}

	byFulfillment := make(map[string][]models.FulfillmentItem, len(list))
	for i := range items {
		byFulfillment[items[i].FulfillmentID] = append(byFulfillment[items[i].FulfillmentID], items[i])
	}
	for i := range list {
		list[i].Items = byFulfillment[list[i].ID]
	}
	return nil
}

// withItems attaches its items to the fulfillment.
func (s *Service) withItems(ctx context.Context, ful models.Fulfillment) (models.Fulfillment, error) {
	items, err := s.store.ListFulfillmentItems(ctx, ful.ID)
	if err != nil {
		return models.Fulfillment{}, err
	}
	ful.Items = items
	return ful, nil
}

// normalizeItems validates the item inputs and rejects duplicates.
//
// Giving the same order line twice would trip the unique index; catching it here
// is so that the error can say which line it came from.
func normalizeItems(in []FulfillmentItemInput) ([]FulfillmentItemInput, error) {
	if len(in) > maxItemsPerFulfillment {
		return nil, errors.Invalid(CodeInvalidInput,
			"a fulfillment can contain at most %d items: %d", maxItemsPerFulfillment, len(in))
	}

	seen := make(map[string]struct{}, len(in))
	out := make([]FulfillmentItemInput, 0, len(in))
	for i, item := range in {
		lineID := strings.TrimSpace(item.LineItemID)
		if err := requireText("the order line identifier", lineID); err != nil {
			return nil, err
		}
		if item.Quantity < models.MinQuantity || item.Quantity > models.MaxQuantity {
			return nil, errors.Invalid(CodeInvalidInput,
				"the quantity of item %d has to be between %d and %d: %d",
				i+1, models.MinQuantity, models.MaxQuantity, item.Quantity)
		}
		if _, dup := seen[lineID]; dup {
			return nil, errors.Invalid(CodeInvalidInput,
				"the same order line cannot appear twice in a fulfillment: %s", lineID)
		}
		seen[lineID] = struct{}{}
		out = append(out, FulfillmentItemInput{LineItemID: lineID, Quantity: item.Quantity})
	}
	return out, nil
}

// savedItemsKey turns the saved items into a single comparable text.
//
// The text is SORTED: if the item set is the same, the order in which the items
// were given or the order in which they were read from the database must not
// count as a difference. Because an order line identifier is unique within a
// fulfillment (unique index), the sorted text is the canonical form of the set.
func savedItemsKey(items []models.FulfillmentItem) string {
	parts := make([]string, 0, len(items))
	for i := range items {
		parts = append(parts, fmt.Sprintf("%s:%d", items[i].LineItemID, items[i].Quantity))
	}
	slices.Sort(parts)
	return strings.Join(parts, " ")
}

// requestedItemsKey turns the requested items into text in the SAME form as
// [savedItemsKey]; two texts are comparable only if they are produced the same
// way.
func requestedItemsKey(items []FulfillmentItemInput) string {
	parts := make([]string, 0, len(items))
	for i := range items {
		parts = append(parts, fmt.Sprintf("%s:%d", items[i].LineItemID, items[i].Quantity))
	}
	slices.Sort(parts)
	return strings.Join(parts, " ")
}

// providerStatus translates the core contract's status into the module's status.
//
// The translation is done EXPLICITLY and an unrecognized value returns an error:
// the two types carry the same strings today, but one is the core's contract and
// the other this module's schema. Converting directly would mean attempting to
// write an undefined value into the database the day the core adds a new status.
func providerStatus(status coreprovider.FulfillmentStatus, providerID string) (models.FulfillmentStatus, error) {
	switch status {
	case coreprovider.FulfillmentPending:
		return models.StatusPending, nil
	case coreprovider.FulfillmentShipped:
		return models.StatusShipped, nil
	case coreprovider.FulfillmentDelivered:
		return models.StatusDelivered, nil
	case coreprovider.FulfillmentCanceled:
		return models.StatusCanceled, nil
	case "":
		// For a provider that reports no status the safest assumption is
		// "created, has not set out yet": counting the fulfillment as pending
		// rather than mistakenly as completed leaves the flow advanceable.
		return models.StatusPending, nil
	default:
		return "", errors.Internal(CodeProviderContract,
			"the provider %q returned an unrecognized fulfillment status: %q", providerID, status)
	}
}

// mergeProviderData merges the option's configuration with the request's data.
//
// The option's Data field is THE PROVIDER CONFIGURATION (contract number, fee
// tiers) and is already passed to the price query as it is; passing it while the
// fulfillment is opened is a requirement too, otherwise the provider could not
// know which account to print the label against.
//
// On a clash THE REQUEST's data wins: the configuration is the store's fixed
// setting, while the request is specific to that fulfillment (address, branch,
// item breakdown) and is more particular.
//
// The returned map is NEW; the option's Data IS NOT MODIFIED on this path. An
// in-place merge would mean the next fulfillment opened with the same option
// carrying the previous one's data.
func mergeProviderData(config, request map[string]any) map[string]any {
	if len(config) == 0 && len(request) == 0 {
		return nil
	}
	out := make(map[string]any, len(config)+len(request))
	maps.Copy(out, config)
	maps.Copy(out, request)
	return out
}

// stampFor returns the given moment if the status equals the target, otherwise
// nil.
//
// The fulfillments_*_stamp constraints in the schema require the stamp of the
// written status to be filled in; this helper establishes that pairing in a
// single place.
func stampFor(status, target models.FulfillmentStatus, now time.Time) *time.Time {
	if status != target {
		return nil
	}
	stamp := now
	return &stamp
}

// CommittedQuantitiesForReference sums, per order line, the units the outgoing
// parcels hold for the reference, counted by the reference this module stores
// on each item: the population an open is held to under the order's lock (ADR
// 0409), so a parcel whose link to its order was not written counts, and so do
// an addition's units in its parent's parcel (ADR 0428).
//
// spoken is, per line, how many units a return or a replacement speaks for: a
// parcel that came back undelivered holds its units only so far
// ([models.HeldUnits.Held], ADR 0423). A line it does not name reads zero.
func (s *Service) CommittedQuantitiesForReference(
	ctx context.Context, reference string, spoken map[string]int64,
) (map[string]int64, error) {
	reference = strings.TrimSpace(reference)
	if err := requireText("the reference", reference); err != nil {
		return nil, err
	}

	units, err := s.store.HeldQuantitiesForReference(ctx, reference)
	if err != nil {
		return nil, err
	}

	return heldOf(units, spoken), nil
}

// heldOf applies the held rule to every line's units (ADR 0423).
func heldOf(units map[string]models.HeldUnits, spoken map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(units))
	for line, u := range units {
		out[line] = u.Held(spoken[line])
	}

	return out
}

// CodeDispatchBusy refuses a count asked while a parcel of the same order is
// being opened: the order's dispatch lock is held, and asking again later
// counts that parcel once it commits (ADR 0420).
const CodeDispatchBusy = "fulfillment_dispatch_busy"

// HeldForReferenceLocked is [Service.CommittedQuantitiesForReference] read
// under the reference's dispatch lock, in a transaction of its own (ADR 0420).
//
// It does not wait for the lock. A parcel of the order being opened holds it
// for its whole provider call, and a bus consumer waiting there would hold a
// pooled connection for as long as a carrier takes. So a lock in use answers
// [errors.KindUnavailable] with [CodeDispatchBusy] at once, a fault that
// passes, and the caller asks again: once the open commits, its parcel is
// counted, and a write-off therefore puts back no unit the new parcel holds. A
// parcel whose link to its order was not written is counted, since the
// reference is what this module stores. spoken is read as
// [Service.CommittedQuantitiesForReference] reads it (ADR 0423).
func (s *Service) HeldForReferenceLocked(
	ctx context.Context, reference string, spoken map[string]int64,
) (map[string]int64, error) {
	reference = strings.TrimSpace(reference)
	if err := requireText("the reference", reference); err != nil {
		return nil, err
	}

	var held map[string]int64
	err := s.store.WithTx(ctx, func(ctx context.Context) error {
		taken, err := s.store.TryLockReferenceDispatch(ctx, reference)
		if err != nil {
			return err
		}
		if !taken {
			return errors.Unavailable(CodeDispatchBusy,
				"a parcel of %s is being opened, so what its parcels hold cannot be counted "+
					"yet; ask again once it commits", reference)
		}
		units, err := s.store.HeldQuantitiesForReference(ctx, reference)
		held = heldOf(units, spoken)

		return err
	})
	if err != nil {
		return nil, err
	}

	return held, nil
}

// CommittedQuantities sums, per order line, the units a live outgoing parcel
// holds.
//
// The rule about which parcels count is in the SQL and named on
// [Interop.CommittedQuantities]: everything but a canceled one and one bringing a
// return back.
func (s *Service) CommittedQuantities(
	ctx context.Context, fulfillmentIDs []string,
) (map[string]int64, error) {
	return s.store.CommittedQuantities(ctx, fulfillmentIDs)
}

// QuantitiesOfFulfillment sums, per order line, the units ONE parcel holds.
//
// # Why it does not care what state the parcel is in
//
// [Service.CommittedQuantities] answers about LIVE parcels and skips the canceled
// ones, because its question is "how many units of this line have left". This one
// answers a different question — "what was in this box" — and the caller that asks
// it is looking at a parcel precisely BECAUSE it was just canceled. Filtering by
// status here would make the answer empty exactly when it is needed (ADR 0139).
//
// An unknown parcel answers an empty map rather than NotFound. The caller is a
// subscriber acting on an event, and a parcel that no longer exists is a fact it
// can do nothing with; a typed error would only be logged and dropped.
func (s *Service) QuantitiesOfFulfillment(
	ctx context.Context, fulfillmentID string,
) (map[string]int64, error) {
	items, err := s.store.ListFulfillmentItems(ctx, fulfillmentID)
	if err != nil {
		return nil, err
	}

	out := make(map[string]int64, len(items))
	for i := range items {
		// Summed rather than assigned. The unique index holds one row per
		// (parcel, line) today, and a sum stays right if that ever stops being
		// true, where an assignment would silently keep the last row.
		out[items[i].LineItemID] += items[i].Quantity
	}

	return out, nil
}
