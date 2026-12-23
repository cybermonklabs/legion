package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const capturedStderrs = "testdata/jj-stderr"

var capturedStderrReleases = []string{"0.38.0", "0.45.1-sami", "0.46.0"}

func capturedRun(t *testing.T, path string) (command, printed string, code int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	command, rest, _ := strings.Cut(string(data), "\n")
	at := strings.LastIndex(rest, "--- exit ")
	if at < 0 || (at > 0 && rest[at-1] != '\n') {
		t.Fatalf("%s holds no line `--- exit <status>` after what its command printed", path)
	}
	code, err = strconv.Atoi(strings.TrimSpace(rest[at+len("--- exit "):]))
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return command, rest[:at], code
}

type capturedKeeps int

const (
	capturedKept capturedKeeps = iota
	capturedDropped
	capturedRebased
	capturedFailure
)

func (k capturedKeeps) want(stderr string, withError bool) string {
	switch {
	case k == capturedKept, k == capturedFailure && withError:
		return stderr
	case k == capturedRebased:
		if at := strings.Index(stderr, "\nRebased "); at >= 0 {
			return stderr[at+1:]
		}
	}
	return ""
}

type capturedStderrShape struct {
	kept     capturedKeeps
	releases []string
}

var capturedStderrShapes = map[string]capturedStderrShape{
	"copied":                    {kept: capturedKept},
	"per-repo-config-not-found": {kept: capturedKept},
	"migrated-config":           {kept: capturedKept},
	"refused-snapshot":          {kept: capturedKept},
	"git-import":                {kept: capturedKept},
	"builtin-alias":             {kept: capturedDropped},
	"builtin-alias-color":       {kept: capturedDropped},
	"failed-alias":              {kept: capturedDropped, releases: []string{"0.46.0"}},
	"failed-revset-alias":       {kept: capturedDropped},
	"failed-template-alias":     {kept: capturedDropped},
	"deprecated":                {kept: capturedDropped, releases: []string{"0.38.0", "0.46.0"}},
	"deprecated-multiline":      {kept: capturedDropped, releases: []string{"0.38.0"}},
	"aliases-from-args":         {kept: capturedDropped},
	"trunk":                     {kept: capturedDropped},
	"unset-key":                 {kept: capturedDropped},
	"rebased-after-warning":     {kept: capturedRebased},
	"error":                     {kept: capturedFailure},
	"config-error":              {kept: capturedFailure},
}

func capturedStderrCases(t *testing.T) []jjOnceOnlyCase {
	t.Helper()
	releases, err := os.ReadDir(capturedStderrs)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, release := range releases {
		names = append(names, release.Name())
	}
	if !slices.Equal(names, capturedStderrReleases) {
		t.Errorf("%s holds the releases %q, want %q", capturedStderrs, names, capturedStderrReleases)
	}
	var cases []jjOnceOnlyCase
	for _, release := range capturedStderrReleases {
		files, err := filepath.Glob(filepath.Join(capturedStderrs, release, "*.txt"))
		if err != nil {
			t.Fatal(err)
		}
		held := map[string]bool{}
		for _, path := range files {
			name := strings.TrimSuffix(filepath.Base(path), ".txt")
			held[name] = true
			shape, known := capturedStderrShapes[name]
			if !known {
				t.Errorf("%s is of no shape that capturedStderrShapes names", path)
				continue
			}
			if shape.releases != nil && !slices.Contains(shape.releases, release) {
				t.Errorf("%s is a capture of jj %s, which capturedStderrShapes says does not print %s", path, release, name)
			}
			command, stderr, code := capturedRun(t, path)
			switch failure := shape.kept == capturedFailure; {
			case !strings.HasPrefix(command, "jj "):
				t.Errorf("%s's first line is %q, want the jj command that made it", path, command)
			case stderr == "":
				t.Errorf("%s holds no standard error", path)
			case failure && code == 0:
				t.Errorf("%s exited 0, want non-zero, after jj's error", path)
			case !failure && code != 0:
				t.Errorf("%s exited %d, want 0", path, code)
			case shape.kept == capturedRebased && !strings.Contains(stderr, "\nRebased "):
				t.Errorf("%s holds no line that starts `Rebased ` after its first", path)
			}
			cases = append(cases, jjOnceOnlyCase{path, stderr, shape.kept.want(stderr, false), shape.kept.want(stderr, true)})
		}
		for _, name := range slices.Sorted(maps.Keys(capturedStderrShapes)) {
			if shape := capturedStderrShapes[name]; !held[name] && (shape.releases == nil || slices.Contains(shape.releases, release)) {
				t.Errorf("%s holds no capture of %s, which jj %s prints", filepath.Join(capturedStderrs, release), name, release)
			}
		}
	}
	return cases
}

var jjOnceOnlyBlocks = []struct {
	name, text string
	kept       bool
}{
	{name: "the copied repository", kept: true,
		text: "Warning: Your repo appears to have been copied from /a/repo/.jj/repo to /b/repo/.jj/repo. The corresponding repo config file has also been copied.\n"},
	{name: "an alias named for a built-in command, with jj 0.45's full stop",
		text: "Warning: Cannot define an alias that overrides the built-in command 'log'.\n"},
	{name: "the snapshot's line of the descendants it rebased", kept: true,
		text: "Rebased 1 descendant commits onto updated working copy.\n"},
	{name: "an alias named for a built-in command, with no full stop as in jj 0.38",
		text: "Warning: Cannot define an alias that overrides the built-in command 'log'\n"},
	{name: "a line like that warning whose name is not in quotes", kept: true,
		text: "Warning: Cannot define an alias that overrides the built-in command log\n"},
	{name: "the repository configuration not found", kept: true,
		text: "Warning: Per-repo config not found. Generating an empty one.\nPer-repo config is stored in the same directory as your user config for security reasons.\nIf you work across multiple computers, you may want to keep your user config directory in sync.\n"},
	{name: "a revset alias that does not parse",
		text: "Warning: Failed to load `revset-aliases.foo(`:  --> 1:5\n  |\n1 | foo(\n  |     ^---\n  |\n  = expected <strict_identifier>\n"},
	{name: "a line of `Failed to load` that names an alias table only after the backtick's name", kept: true,
		text: "Warning: Failed to load `x.y`: bad revset-aliases.z\n"},
	{name: "an alias table of a one-letter name that does not load",
		text: "Warning: Failed to load `a-aliases.x`: Expected a string, but is integer\n"},
	{name: "a line of `Failed to load` with no table's name in front of `-aliases`", kept: true,
		text: "Warning: Failed to load `-aliases.x`: Expected a string, but is integer\n"},
	{name: "the migrated configuration", kept: true,
		text: "Warning: Your config file has been migrated from /b/repo/.jj/repo/config.toml to /home/.config/jj/repos/0123/config.toml. You can edit the new file with `jj config edit`\n"},
	{name: "an alias that does not load, with jj 0.46's causes",
		text: "Warning: Failed to load `aliases.x`: Expected a string list or a table with a `definition`\nCaused by:\n1: Invalid type or value for aliases.x\n2: invalid type: string \"git push\", expected a sequence\n\n"},
	{name: "a file the snapshot refused, with its hint", kept: true,
		text: "Warning: Refused to snapshot some files:\n  large.bin: 2.0MiB (2097152 bytes); the maximum size allowed is 1.0MiB (1048576 bytes)\nHint: This is to prevent large files from being added by accident. To fix this:\n  * Add the file(s) to `.gitignore`\n"},
	{name: "a deprecated setting",
		text: "Warning: Deprecated user-level config: ui.old-name is renamed to ui.new-name\n"},
	{name: "a line of `Deprecated` whose source is two words", kept: true,
		text: "Warning: Deprecated two words config: x\n"},
	{name: "a deprecated setting whose source's name holds capitals and a hyphen",
		text: "Warning: Deprecated CLI-provided config: ui.old-name is renamed to ui.new-name\n"},
	{name: "a line of `Deprecated` with no source", kept: true,
		text: "Warning: Deprecated  config: x\n"},
	{name: "a template alias that does not load",
		text: "Warning: Failed to load `template-aliases.x`: Expected a string or a table with a `definition` string key, but is integer\n"},
	{name: "a line of `Failed to load` whose table's name holds a digit", kept: true,
		text: "Warning: Failed to load `revset2-aliases.x`: Expected a string, but is integer\n"},
	{name: "aliases that -R, --config or --config-file would define",
		text: "Warning: Command aliases cannot be loaded from -R/--repository path or --config/--config-file arguments.\n"},
	{name: "a key a read names and no configuration sets, as jj 0.45 and 0.46 note it",
		text: "Warning: No matching config key for: aliases.nosuch\n"},
	{name: "a key a read names and no configuration sets, with no colon as in jj 0.38",
		text: "Warning: No matching config key for ui.default-command\n"},
	{name: "a concurrent operation", kept: true,
		text: "Concurrent modification detected, resolving automatically.\n"},
	{name: "a trunk() that does not resolve, with its second line and its hint",
		text: "Warning: Failed to resolve `revset-aliases.trunk()`: Revision `nosuch` doesn't exist\nThe `trunk()` alias is temporarily set to `root()`.\nHint: Use `jj config edit --repo` to adjust the `trunk()` alias.\n"},
	{name: "the snapshot's line of the descendants it rebased, after trunk()'s hint", kept: true,
		text: "Rebased 2 descendant commits onto updated working copy.\n"},
	{name: "coloured, an alias named for a built-in command",
		text: "\x1b[1m\x1b[38;5;3mWarning: \x1b[39mCannot define an alias that overrides the built-in command 'log'.\x1b[0m\n"},
	{name: "coloured, the copied repository", kept: true,
		text: "\x1b[1m\x1b[38;5;3mWarning: \x1b[39mYour repo appears to have been copied from /a/repo/.jj/repo to /c/repo/.jj/repo. The corresponding repo config file has also been copied.\x1b[0m\n"},
	{name: "coloured, a trunk() that does not resolve, with its second line and its hint",
		text: "\x1b[1m\x1b[38;5;3mWarning: \x1b[39mFailed to resolve `revset-aliases.trunk()`: Revision `nosuch` doesn't exist\x1b[0m\n\x1b[1m\x1b[39mThe `trunk()` alias is temporarily set to `root()`.\x1b[0m\n\x1b[1m\x1b[38;5;6mHint: \x1b[0m\x1b[39mUse `jj config edit --repo` to adjust the `trunk()` alias.\x1b[39m\n"},
	{name: "the trunk() hint alone, as jj 0.38 prints it after a transaction",
		text: "Hint: Use `jj config edit --repo` to adjust the `trunk()` alias.\n"},
	{name: "a hint of no warning jj prints on every command", kept: true,
		text: "Hint: Prefix the expression with `all:` to allow any number of revisions.\n"},
}

var jjOnceOnlyErrors = []string{
	"Error: There is no jj repo in \".\"\n",
	"Config error: Configuration cannot be parsed as TOML document\nCaused by: TOML parse error at line 1, column 9\n  |\n1 | [aliases\n  |         ^\nunclosed table, expected `]`\n\nHint: Check the config file: /home/.config/jj/repos/0123/config.toml\nFor help, see https://docs.jj-vcs.dev/latest/config/ or use `jj help -k config`.\n",
	"Internal error: Unexpected error from backend\nCaused by:\n1: Newly-created commit 0123456789abcdef already exists\n",
	"\x1b[1m\x1b[38;5;1mError: \x1b[39mThere is no jj repo in \".\"\x1b[0m\n",
}

type jjOnceOnlyCase struct {
	name, text      string
	want, wantError string
}

func jjOnceOnlyCases(t *testing.T) []jjOnceOnlyCase {
	t.Helper()
	cases := capturedStderrCases(t)
	var all, kept strings.Builder
	for _, block := range jjOnceOnlyBlocks {
		want := ""
		if block.kept {
			want = block.text
			kept.WriteString(block.text)
		}
		all.WriteString(block.text)
		cases = append(cases, jjOnceOnlyCase{block.name, block.text, want, want})
	}
	cases = append(cases, jjOnceOnlyCase{"every block in one text", all.String(), kept.String(), kept.String()})
	for _, failure := range jjOnceOnlyErrors {
		heading, _, _ := strings.Cut(failure, "\n")
		cases = append(cases, jjOnceOnlyCase{"every block, then jj's error " + heading, all.String() + failure, kept.String(), kept.String() + failure})
	}
	return cases
}

// The filter of what a jj command of legion jj's own prints on standard error drops each warning jj
// prints on every command, each with the lines jj prints as its parts, and jj's note of a key a
// read names and no configuration sets, and keeps every other line: each of jjOnceOnlyCases gives
// what it wants, every capture of jj 0.38.0, 0.45.1-sami and 0.46.0 among them, a block with jj's
// colours read as it reads with none, and the colours of a block it keeps kept. A line of no
// heading right after a line it drops, such as the snapshot's line of the descendants it rebased,
// is kept. jj's error, each of jjOnceOnlyErrors after those blocks, and every line after it, are
// dropped.
func TestTheFilterOfJJsOutputDropsOnlyTheWarningsJJPrintsOnEveryCommand(t *testing.T) {
	t.Parallel()
	for _, c := range jjOnceOnlyCases(t) {
		if got := jjOnceOnly(c.text); got != c.want {
			t.Errorf("%s: the filter gives\n%q\nwant\n%q", c.name, got, c.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
// The pod's wrapper's filter of what jj prints on standard error for one of its reads
// (packages/daemon/docker/jj's once_only) is legion jj's (jjOnceOnly), one rule in two languages:
// read out of the script, from `once_only() {` to the `}` that closes it, with `set -u`, as the
// wrapper runs it, and run under /bin/sh, it prints for each of jjOnceOnlyCases, every capture of
// jj's releases and the lines on each side of the edges of what it drops among them, what
// jjOnceOnly gives for the same text, and what the case wants; and with the argument `error`, what
// the case wants with jj's error kept.
func TestThePodWrappersFilterOfJJsOutputIsLegionJJs(t *testing.T) {
	t.Parallel()
	read, err := os.ReadFile(filepath.Join("..", "..", "docker", "jj"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(read), "\n")
	start := slices.Index(lines, "once_only() {")
	if start < 0 {
		t.Fatal("packages/daemon/docker/jj holds no `once_only() {`")
	}
	end := slices.Index(lines[start:], "}")
	if end < 0 {
		t.Fatal("packages/daemon/docker/jj holds no `}` that closes once_only")
	}
	program := strings.Join(slices.Concat([]string{"set -u"}, lines[start:start+end+1], []string{`once_only "$1"`}), "\n")
	onceOnly := func(name, mode, text string) string {
		cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", "-c", program, "once_only", mode)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		cmd.Stdin = strings.NewReader(text)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: once_only %q failed: %v\n%s", name, mode, err, stderr.String())
		}
		return string(out)
	}
	for _, c := range jjOnceOnlyCases(t) {
		if got, want := onceOnly(c.name, "", c.text), jjOnceOnly(c.text); got != want || got != c.want {
			t.Errorf("%s: once_only prints\n%q\nwant what jjOnceOnly gives\n%q\nand the case wants\n%q", c.name, got, want, c.want)
		}
		if got := onceOnly(c.name, "error", c.text); got != c.wantError {
			t.Errorf("%s: once_only error prints\n%q\nwant\n%q", c.name, got, c.wantError)
		}
	}
}
