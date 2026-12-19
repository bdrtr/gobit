package adminui

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// browserFormOrigin is the Origin header a browser sends with a form post from
// a page at pageOrigin to the same origin, given the Referrer-Policy the page
// was served with.
//
// The Fetch standard serializes a request's origin for a request that is not
// a CORS one, a form navigation among them, by its referrer policy:
// no-referrer sends "null" whatever the target, same-origin sends the origin
// to its own origin and "null" elsewhere, and the policies that only guard a
// downgrade send the origin when the scheme does not drop. The target here is
// always the page's own origin, so only no-referrer answers "null".
func browserFormOrigin(policy, pageOrigin string) string {
	if policy == "no-referrer" {
		return "null"
	}

	return pageOrigin
}

// TestAPanelFormPostedByABrowserPassesTheOriginCheck holds the two rings a
// panel form passes to each other: the policy the panel serves its pages with
// decides the Origin header a browser sends back, and the origin check reads
// that header (ADR 0465, D328).
//
// Every other test of the check writes the Origin header by hand, as the
// panel's own address, which is what a browser sends only under a policy that
// lets it. Under no-referrer a browser sends "null", and every form the panel
// served, the sign-in first, was refused as coming from another site.
func TestAPanelFormPostedByABrowserPassesTheOriginCheck(t *testing.T) {
	t.Parallel()

	const host = "panel.example"
	panel := newTestPanel(t, &fakeSession{}, fakeAuthenticator{}, true)

	page := httptest.NewRecorder()
	SecurityHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(page, httptest.NewRequest(http.MethodGet, LoginPath, http.NoBody))
	policy := page.Header().Get(headerReferrerPolicy)
	require.NotEmpty(t, policy, "the panel serves its pages with a referrer policy")

	// The fixture's own rule, so the test cannot pass on a helper that always
	// answers the origin.
	require.Equal(t, "null", browserFormOrigin("no-referrer", "https://"+host))

	passed := false
	req := httptest.NewRequest(http.MethodPost, LoginPath, http.NoBody)
	req.Host = host
	req.Header.Set("Origin", browserFormOrigin(policy, "https://"+host))
	rec := httptest.NewRecorder()
	panel.CheckOrigin(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		passed = true
	})).ServeHTTP(rec, req)

	assert.Truef(t, passed,
		"a browser posting the panel's own form under Referrer-Policy %q sends Origin %q, "+
			"and the origin check answered %d", policy, req.Header.Get("Origin"), rec.Code)

	// The policy still keeps the panel's addresses from another site.
	assert.Contains(t, []string{"same-origin", "strict-origin", "no-referrer"}, policy,
		"a panel path carries identifiers; the policy may not send it to another site")
}
