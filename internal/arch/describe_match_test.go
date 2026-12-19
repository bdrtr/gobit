package arch_test

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rootTagMatch is the filter that keeps a describe to the root module's tags.
const rootTagMatch = "--match 'v[0-9]*'"

// gitDescribe finds every `git describe` the Makefile runs, as a $(shell …)
// call; the word in a comment is not one.
var gitDescribe = regexp.MustCompile(`\$\(shell git describe[^)\n]*`)

// TestEveryDescribeReadsTheRootModulesTags holds every `git describe` in the
// Makefile to the root module's tags (D323).
//
// The release commit carries three tags since ADR 0441, the root's vX.Y.Z and
// each contrib module's contrib/<name>/vX.Y.Z, and a describe without a
// filter may answer any of them: the version /health reports and the release
// `gobit new` writes into a go.mod were contrib/identity-passkey/v0.16.0 on a
// build of v0.16.0, which no go.mod accepts. The population is the Makefile's
// own describes, so one added without the filter fails here.
func TestEveryDescribeReadsTheRootModulesTags(t *testing.T) {
	t.Parallel()

	found := gitDescribe.FindAllString(readRepoFile(t, "Makefile"), -1)
	require.NotEmpty(t, found, "the Makefile runs no git describe; the census has gone blind")
	for _, call := range found {
		assert.Containsf(t, call, rootTagMatch, "%q reads every tag, a contrib module's included", call)
	}
}
