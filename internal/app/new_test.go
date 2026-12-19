package app

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coreerrors "github.com/bdrtr/gobit/core/errors"
	"github.com/bdrtr/gobit/internal/scaffold"
)

// `gobit new`'s own decisions (ADR 0154).
//
// What a generated project DOES is proven in internal/arch, by building and
// running one. These are the decisions that can be wrong while the generated
// project still builds: the argument shape, the refusals, and the one thing this
// verb must not do.

// TestNewReadsNoConfiguration is the property that makes the verb usable at all.
//
// Every subcommand that acts on an installation calls config.Load, which is
// right: run inside the container they are already pointed at the right
// database. This one runs on a laptop where nothing exists yet, so touching the
// configuration would make the front door of the framework depend on the thing
// the front door sets up.
//
// The environment is emptied for the call. A DATABASE_URL is not set, so any
// config.Load on this path would fail and the write would never happen.
func TestNewReadsNoConfiguration(t *testing.T) {
	for _, name := range []string{"DATABASE_URL", "REDIS_URL", "JWT_SECRET", "APP_ENV"} {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}

	dir := filepath.Join(t.TempDir(), "shop")
	var out bytes.Buffer

	err := runNew([]string{dir, "-" + flagReplace, "."}, &out, Options{})

	require.NoError(t, err,
		"a verb that must work before anything is configured read the configuration")
	assert.Contains(t, out.String(), "wrote "+dir)
	for _, name := range scaffold.Written() {
		assert.Contains(t, out.String(), name,
			"the report must name what was written; a generator that said nothing leaves "+
				"the user to find out with ls")
	}
}

// TestNewRefusesWhenTheBuildCannotNameAVersion is the refusal that keeps a
// broken project from being written.
//
// `go test` injects none of the build facts and the toolchain stamps it
// "(devel)", so the binary cannot say which library version a generated project
// should require. The measured alternatives are all worse: `@latest` and the
// newest tag name a release older than the template — until v0.9.0 none
// contained the published surface — so the project fails at `go mod tidy`, with
// nothing telling the user why.
func TestNewRefusesWhenTheBuildCannotNameAVersion(t *testing.T) {
	require.Empty(t, buildRelease,
		"this test runs under `go test`, which injects no build facts; if that changed "+
			"the refusal below is no longer the case being exercised")
	info, _ := readBuildInfo()
	require.Empty(t, scaffold.Stamped(info),
		"`go test` stamps no servable version; if that changed the refusal below is no "+
			"longer the case being exercised")

	dir := filepath.Join(t.TempDir(), "shop")
	var out bytes.Buffer

	err := runNew([]string{dir}, &out, Options{})

	require.Error(t, err)
	assert.Equal(t, codeNewInvalidInput, coreerrors.CodeOf(err))
	assert.Contains(t, err.Error(), flagReplace,
		"the refusal must name the way out; an error that only says no leaves the user "+
			"with a command that never works")

	_, statErr := os.Stat(dir)
	assert.Error(t, statErr, "nothing may be written when the version cannot be named")
}

// TestNewRequiresTheVersionTheToolchainStamped is the route no Makefile runs.
//
// `go install github.com/bdrtr/gobit/cmd/server@v0.9.0` builds a binary with no
// build facts, and the toolchain records v0.9.0 in it. Before ADR 0182 that
// binary refused to generate anything, although it knew its own version; the
// generated go.mod must require exactly the stamped one.
func TestNewRequiresTheVersionTheToolchainStamped(t *testing.T) {
	require.Empty(t, buildRelease,
		"the stamp is the fallback; a build fact would answer first and this test would "+
			"not reach it")
	stamped := readBuildInfo
	t.Cleanup(func() { readBuildInfo = stamped })
	readBuildInfo = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{Main: debug.Module{Path: scaffold.GobitModule, Version: "v0.9.0"}}, true
	}

	dir := filepath.Join(t.TempDir(), "shop")
	var out bytes.Buffer

	require.NoError(t, runNew([]string{dir}, &out, Options{}))

	goMod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(goMod), "require "+scaffold.GobitModule+" v0.9.0\n",
		"the generated project must require the version the binary was installed at")
}

// TestNewNeedsTheDirectoryFirst pins the argument shape to the repository's.
//
// The flag package stops at the first non-flag argument, so a directory written
// after the flags is swallowed as a leftover — the same trap `recover` and
// `migrate down` already carry a refusal for.
func TestNewNeedsTheDirectoryFirst(t *testing.T) {
	for name, args := range map[string][]string{
		"no arguments":        {},
		"flag first":          {"-" + flagReplace, ".", "shop"},
		"argument after flag": {"shop", "-" + flagReplace, ".", "extra"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseNewFlags(binaryName, args)

			require.Error(t, err)
			assert.Equal(t, codeNewInvalidInput, coreerrors.CodeOf(err))
		})
	}
}

// TestTheDefaultModulePathIsReserved keeps a generated project from colliding.
//
// example.com is reserved for documentation, so a project whose module path was
// never chosen cannot resolve to somebody's real module.
func TestTheDefaultModulePathIsReserved(t *testing.T) {
	parsed, err := parseNewFlags(binaryName, []string{filepath.Join("some", "where", "my-shop")})
	require.NoError(t, err)

	assert.Equal(t, "example.com/my-shop", parsed.module,
		"the default module path is derived from the directory's LAST element and sits "+
			"under the reserved domain")

	chosen, err := parseNewFlags(binaryName, []string{"shop", "-" + flagModule, "github.com/acme/shop"})
	require.NoError(t, err)
	assert.Equal(t, "github.com/acme/shop", chosen.module)
}

// TestTheReplacePathIsMadeAbsolute keeps the generated go.mod usable from
// anywhere.
//
// A relative replace is resolved against the go.mod's own directory, which is
// the GENERATED project rather than the shell the command ran in — so "." would
// point the project at itself.
func TestTheReplacePathIsMadeAbsolute(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")
	var out bytes.Buffer

	require.NoError(t, runNew([]string{dir, "-" + flagReplace, "."}, &out, Options{}))

	gomod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)

	line := ""
	for _, candidate := range strings.Split(string(gomod), "\n") {
		if strings.HasPrefix(candidate, "replace ") {
			line = candidate
		}
	}
	require.NotEmpty(t, line, "the generated go.mod carries no replace line")
	assert.True(t, strings.Contains(line, "=> "+string(filepath.Separator)),
		"the replace target must be ABSOLUTE; a relative one resolves against the "+
			"generated project's own directory and points it at itself: %s", line)
}

// trailingComment is a shell comment after a command, with the space before it.
var trailingComment = regexp.MustCompile(`\s+#.*$`)

// shellCommands returns the commands among a block's lines: a comment line, an
// empty one and the `cd` into the project are not steps the README repeats.
func shellCommands(lines []string) []string {
	var commands []string
	for _, line := range lines {
		line = strings.TrimSpace(trailingComment.ReplaceAllString(line, ""))
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "cd ") {
			continue
		}
		commands = append(commands, line)
	}
	return commands
}

// TestThePrintedStepsAreTheReadmesAndStartTheProject holds the two copies of
// the steps that start a generated project to each other and to what starting
// it takes (D325).
//
// The printed `next:` left out `go mod tidy`, so `go run .` stopped on a
// missing go.sum entry, and both copies said to fill in .env and run, while
// nothing reads .env: the bootstrap admin was never created and signing in
// answered 401. Two copies drift, so they are compared; and both were wrong
// together, so the order the start depends on is asserted as well.
func TestThePrintedStepsAreTheReadmesAndStartTheProject(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")
	var out bytes.Buffer

	require.NoError(t, runNew([]string{dir, "-" + flagReplace, "."}, &out, Options{}))

	_, next, found := strings.Cut(out.String(), "\nnext:\n")
	require.True(t, found, "the report carries no next: block:\n%s", out.String())
	printed := shellCommands(strings.Split(next, "\n"))

	readme, err := os.ReadFile(filepath.Join(dir, "README.md"))
	require.NoError(t, err)
	_, block, found := strings.Cut(string(readme), "## Run it\n\n```\n")
	require.True(t, found, "the generated README has no Run it block")
	block, _, found = strings.Cut(block, "```")
	require.True(t, found, "the generated README's Run it block is not closed")
	written := shellCommands(strings.Split(block, "\n"))

	require.NotEmpty(t, printed)
	assert.Equal(t, written, printed,
		"the steps the command prints and the steps the README gives are two copies of "+
			"one thing; a reader follows whichever they see first")

	const run, tidy, env = "go run .", "go mod tidy", "set -a; . ./.env; set +a"
	at := func(command string) int {
		for i, step := range printed {
			if step == command {
				return i
			}
		}
		return -1
	}
	require.NotEqual(t, -1, at(run), "the steps never start the server: %v", printed)
	for _, before := range []string{tidy, env} {
		require.NotEqualf(t, -1, at(before), "the steps leave out %q: %v", before, printed)
		assert.Lessf(t, at(before), at(run), "%q has to come before %q: %v", before, run, printed)
	}
}
