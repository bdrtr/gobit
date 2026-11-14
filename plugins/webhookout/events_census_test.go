package webhookout

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// eventsPackage is the published package an in-process subscriber spells the
// bus's topics and fields with (ADR 0463).
const eventsPackage = "core/events"

// eventsFieldPrefix starts the name of every field constant in [eventsPackage];
// every other constant there is a topic.
const eventsFieldPrefix = "Field"

// docLink is a doc link to a constant of the same package, as a topic's
// documentation names its fields.
var docLink = regexp.MustCompile(`\[([A-Za-z0-9_]+)\]`)

// eventsConstant is one constant of [eventsPackage]: its value and the doc
// links its documentation holds.
type eventsConstant struct {
	value string
	links []string
}

// eventsConstants reads every constant [eventsPackage] declares, from source.
func eventsConstants(t *testing.T) map[string]eventsConstant {
	t.Helper()

	paths, err := filepath.Glob(filepath.Join(repoRoot, eventsPackage, "*.go"))
	require.NoError(t, err)
	fset := token.NewFileSet()
	out := map[string]eventsConstant{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				require.True(t, ok)
				require.Lenf(t, vs.Values, len(vs.Names), "%s: every constant is spelled with its value", eventsPackage)
				for i, id := range vs.Names {
					lit, ok := vs.Values[i].(*ast.BasicLit)
					require.Truef(t, ok && lit.Kind == token.STRING,
						"%s.%s is not a string literal, so this census cannot read it", eventsPackage, id.Name)
					value, err := strconv.Unquote(lit.Value)
					require.NoError(t, err)
					var links []string
					if vs.Doc != nil {
						for _, m := range docLink.FindAllStringSubmatch(vs.Doc.Text(), -1) {
							links = append(links, m[1])
						}
					}
					out[id.Name] = eventsConstant{value: value, links: links}
				}
			}
		}
	}

	require.NotEmptyf(t, out, "no constant was read from %s; the census has gone blind", eventsPackage)

	return out
}

// TestTheEventsPackageIsThePublishedTopicsAndFields holds core/events to the
// publishers in both directions (ADR 0463).
//
// It reads the same census [TestTheEventTableIsThePublishedPayloads] does —
// the whole bus payload, customer_id and cart_id included, less only what
// [neverCarried] excuses — since an in-process subscriber receives what the
// bus carries, not a webhook body. A topic a publisher adds, renames or drops
// without the package following fails here, and so does a field; and each
// topic's documentation has to link exactly the fields its payload carries,
// since that list is the only place a subscriber reads them.
func TestTheEventsPackageIsThePublishedTopicsAndFields(t *testing.T) {
	t.Parallel()

	constants := eventsConstants(t)
	published := payloadFields(t)
	require.NotEmpty(t, published, "no payload was read; the census has gone blind")

	topics := map[string]string{}
	fields := map[string]string{}
	for name, c := range constants {
		if strings.HasPrefix(name, eventsFieldPrefix) {
			fields[c.value] = name
		} else {
			topics[c.value] = name
		}
	}

	carried := map[string]bool{}
	for _, topic := range ForwardedTopics {
		name, ok := topics[topic]
		if !assert.Truef(t, ok, "%q is published and %s has no constant for it", topic, eventsPackage) {
			continue
		}
		var want []string
		for _, field := range published[topic] {
			if _, never := neverCarried[topic][field]; !never {
				want = append(want, field)
				carried[field] = true
			}
		}
		var linked []string
		for _, link := range constants[name].links {
			c, ok := constants[link]
			if assert.Truef(t, ok, "%s.%s links [%s], which the package does not declare", eventsPackage, name, link) {
				linked = append(linked, c.value)
			}
		}
		assert.ElementsMatchf(t, want, linked,
			"%s carries %v and %s.%s's documentation links %v", topic, want, eventsPackage, name, linked)
	}
	for topic, name := range topics {
		assert.Truef(t, slices.Contains(ForwardedTopics, topic),
			"%s.%s is %q, which no publisher writes", eventsPackage, name, topic)
	}
	for field := range carried {
		assert.Containsf(t, fields, field, "%q is carried and %s has no constant for it", field, eventsPackage)
	}
	for field, name := range fields {
		assert.Truef(t, carried[field], "%s.%s is %q, which no payload carries", eventsPackage, name, field)
	}
}
