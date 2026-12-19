package scaffold

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The generator's own decisions (ADR 0154).
//
// What a real project compiling against a real gobit proves is in
// internal/arch; these are the decisions that can be wrong while the generated
// project still builds — the version it requires, the names it writes, and the
// refusals.

// TestWriteProducesEveryListedFile is the shortest form of the claim.
func TestWriteProducesEveryListedFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")

	require.NoError(t, Write(Input{
		Dir: dir, Module: "example.com/shop",
		GobitVersion: "v0.9.0", GoVersion: "1.26.6",
	}))

	for _, name := range Written() {
		_, err := os.Stat(filepath.Join(dir, name))
		assert.NoError(t, err, "%s was listed but not written", name)
	}

	gomod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(gomod), "module example.com/shop")
	assert.Contains(t, string(gomod), "require "+GobitModule+" v0.9.0",
		"the generated project must REQUIRE the version it was told")
	assert.NotContains(t, string(gomod), "replace",
		"a project generated against a version must not carry a replace line: it would "+
			"point at a path that exists on one machine")
	assert.NotContains(t, string(gomod), "<no value>",
		"a template field that lost its value must not reach a generated file")
}

// TestTheGeneratedComposePublishesOnLoopbackOnly holds every port the
// generated docker-compose.yml publishes to the loopback address (D324).
//
// The file sets the development passwords, and a port published without an
// address is published on every interface: the database of a laptop on a
// shared network was the network's. The population is the file's own ports
// entries, so a service added with a bare port fails here.
func TestTheGeneratedComposePublishesOnLoopbackOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")

	require.NoError(t, Write(Input{
		Dir: dir, Module: "example.com/shop",
		GobitVersion: "v0.9.0", GoVersion: "1.26.6",
	}))

	compose, err := os.ReadFile(filepath.Join(dir, "docker-compose.yml"))
	require.NoError(t, err)

	var published []string
	inPorts := false
	for _, line := range strings.Split(string(compose), "\n") {
		entry := strings.TrimSpace(line)
		switch {
		case entry == "ports:":
			inPorts = true
		case inPorts && strings.HasPrefix(entry, "- "):
			published = append(published, strings.Trim(strings.TrimPrefix(entry, "- "), `"'`))
		default:
			inPorts = false
		}
	}

	require.NotEmpty(t, published, "the generated compose file publishes no port; the census has gone blind")
	for _, port := range published {
		assert.Truef(t, strings.HasPrefix(port, "127.0.0.1:"),
			"%q is published on every interface, with the development password", port)
	}
}

// TestTheTemplatesCarryNoGoModFile is the trap that cannot be caught later.
//
// `//go:embed` silently EXCLUDES a directory containing a file named "go.mod" —
// the whole directory — and an `all:` prefix does not lift it. A template tree
// with one in it produces a binary that compiles, embeds part of the tree and
// generates an incomplete project with nothing saying so. Measured, not reasoned
// about.
func TestTheTemplatesCarryNoGoModFile(t *testing.T) {
	for name := range files {
		assert.NotEqual(t, "go.mod", name,
			"a template named go.mod would remove its whole directory from the embedded "+
				"set, silently")
		assert.NotEqual(t, ".go", filepath.Ext(name),
			"a template ending in .go is parsed by two repository gates that walk every "+
				"non-test Go file, and by `go build ./...`")
	}
}

// TestAReplaceProjectSaysSoInBothPlaces keeps the warning attached to the fault.
//
// A project carrying a replace line is not portable, and the person who will
// find that out is not the one who generated it. Both the go.mod and the README
// say it.
func TestAReplaceProjectSaysSoInBothPlaces(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")

	require.NoError(t, Write(Input{
		Dir: dir, Module: "example.com/shop",
		Replace: "/somewhere/gobit", GoVersion: "1.26.6",
	}))

	gomod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(gomod), "replace "+GobitModule+" => /somewhere/gobit")

	readme, err := os.ReadFile(filepath.Join(dir, "README.md"))
	require.NoError(t, err)
	assert.Contains(t, readme2string(readme), "replace",
		"the README must warn about the replace line: the go.mod comment is read by "+
			"whoever opens the go.mod, which is not who hits the problem")
}

// readme2string is a named helper so the assertion above reads as prose.
func readme2string(raw []byte) string { return string(raw) }

// TestWriteRefusesAnExistingDirectory keeps somebody's go.mod safe.
func TestWriteRefusesAnExistingDirectory(t *testing.T) {
	dir := t.TempDir()

	err := Write(Input{
		Dir: dir, Module: "example.com/shop",
		GobitVersion: "v0.9.0", GoVersion: "1.26.6",
	})

	require.Error(t, err,
		"writing into an existing directory would overwrite files that are a project's "+
			"own identity")
}

// TestWriteRefusesWhenNothingSaysWhichLibrary is the refusal that keeps a
// broken project from being written.
func TestWriteRefusesWhenNothingSaysWhichLibrary(t *testing.T) {
	err := Write(Input{
		Dir: filepath.Join(t.TempDir(), "shop"), Module: "example.com/shop",
		GoVersion: "1.26.6",
	})

	require.Error(t, err,
		"with neither a version nor a checkout the generated go.mod would require "+
			"nothing and the project could not build")
}

// TestThePseudoVersionMatchesWhatTheProxyServes is the version decision.
//
// The two forms are not interchangeable. With a tag reachable, the proxy serves
// v<major>.<minor>.<patch+1>-0.<time>-<hash>; with none, v0.0.0-<time>-<hash>. A
// binary writing the wrong one names a version the proxy does not serve, and
// `go mod tidy` in the generated project rewrites it — silently, to something
// the generator never chose.
//
// The expected string is the one measured against the real proxy on 2026-09-12
// for this repository's own HEAD.
func TestThePseudoVersionMatchesWhatTheProxyServes(t *testing.T) {
	when := time.Date(2026, time.September, 12, 9, 45, 0, 0, time.UTC)

	assert.Equal(t, "v0.8.1-0.20260912094500-9cddc77b3bc7",
		Build{BaseTag: "v0.8.0", Commit: "9cddc77b3bc7aaaaaaaa", CommitTime: when}.Version(),
		"with a tag reachable the patch is bumped and the suffix is -0.")
	assert.Equal(t, "v0.0.0-20260912094500-9cddc77b3bc7",
		Build{Commit: "9cddc77b3bc7aaaaaaaa", CommitTime: when}.Version(),
		"with no tag reachable the base is v0.0.0 and there is no -0.")
	assert.Equal(t, "v1.2.3",
		Build{Release: "v1.2.3", BaseTag: "v1.2.2", Commit: "abc", CommitTime: when}.Version(),
		"a binary built FROM a tag requires that tag, not a pseudo-version of it")
	assert.Empty(t, Build{}.Version(),
		"a build that knows nothing must say so rather than invent a version")
	assert.Empty(t, Build{Commit: "abc"}.Version(),
		"a commit with no time cannot be turned into a pseudo-version")
}

// TestAPrereleaseBaseTagIsNotBumped keeps the generator from guessing.
//
// The pseudo-version of a commit after "v1.0.0-rc1" is not derived by bumping a
// patch, so a tag this function cannot read is treated as absent rather than
// approximated.
func TestAPrereleaseBaseTagIsNotBumped(t *testing.T) {
	when := time.Date(2026, time.September, 12, 9, 45, 0, 0, time.UTC)

	for _, tag := range []string{"v1.0.0-rc1", "1.0.0", "v1.0", "vx.y.z", ""} {
		version := Build{BaseTag: tag, Commit: "abcdefabcdef", CommitTime: when}.Version()
		assert.Equal(t, "v0.0.0-20260912094500-abcdefabcdef", version,
			"%q is not a plain vX.Y.Z and must not be bumped", tag)
	}
}

// TestTheToolchainStampIsUsedOnlyWhenTheProxyServesIt is the fallback's whole
// decision (ADR 0182).
//
// The stamps are the ones measured on 2026-09-25 with Go 1.26: `go build` at a
// tag, at an untagged commit and in a tree with changes, and `go run`/`go test`.
// An embedding project's binary records gobit as a dependency, so the library is
// found by its path, and a replaced one is refused because its version names
// what was required rather than what was compiled.
func TestTheToolchainStampIsUsedOnlyWhenTheProxyServesIt(t *testing.T) {
	const pseudo = "v0.9.1-0.20260925143814-885adefab01b"
	gobit := func(version string) debug.Module {
		return debug.Module{Path: GobitModule, Version: version}
	}
	embedding := func(deps ...*debug.Module) *debug.BuildInfo {
		return &debug.BuildInfo{
			Main: debug.Module{Path: "example.com/shop", Version: "(devel)"},
			Deps: deps,
		}
	}
	replaced := gobit("v0.9.0")
	replaced.Replace = &debug.Module{Path: "../gobit"}
	other := debug.Module{Path: "example.com/other", Version: "v1.0.0"}
	release := gobit("v0.9.0")

	cases := []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{"built at a tag", &debug.BuildInfo{Main: gobit("v0.9.0")}, "v0.9.0"},
		{"built at an untagged commit", &debug.BuildInfo{Main: gobit(pseudo)}, pseudo},
		{"built from a tree with changes", &debug.BuildInfo{Main: gobit("v0.9.0+dirty")}, ""},
		{"built by go run or go test", &debug.BuildInfo{Main: gobit("(devel)")}, ""},
		{"a shorthand no toolchain writes", &debug.BuildInfo{Main: gobit("v0.9")}, ""},
		{"embedded at a release", embedding(&other, &release), "v0.9.0"},
		{"embedded through a replace", embedding(&replaced), ""},
		{"a binary without gobit in it", embedding(&other), ""},
		{"no build information", nil, ""},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, Stamped(c.info), c.name)
	}
}
