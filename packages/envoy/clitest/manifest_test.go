package clitest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

const testInventory = `{"program":"p","leaves":[{"path":"a b","sources":["s1"]},{"path":"a c","sources":["s2"]}],"frame":[{"path":"version","sources":["frame"]}]}`

func TestReadManifest(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"inventory.json": testInventory,
		"branch.json":    `{"branch":"br","leaves_out":["a c"]}`,
		"empty.json":     `{"program":"p","leaves":[],"frame":[{"path":"version","sources":["frame"]}]}`,
		"stranger.json":  `{"branch":"br","leaves_out":["a z"]}`,
		"all-out.json":   `{"branch":"br","leaves_out":["a b","a c"]}`,
		"twice.json":     `{"program":"p","leaves":[{"path":"a b","sources":["s"]},{"path":"a b","sources":["s"]}],"frame":[{"path":"version","sources":["frame"]}]}`,
		"no-source.json": `{"program":"p","leaves":[{"path":"a b","sources":[]}],"frame":[{"path":"version","sources":["frame"]}]}`,
	})
	at := func(name string) string { return filepath.Join(dir, name) }
	m, err := ReadManifest(at("inventory.json"), at("branch.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Leaves, []string{"a b"}) || !slices.Equal(m.Frame, []string{"version"}) || m.Program != "p" || m.Branch != "br" {
		t.Fatalf("manifest %+v, want leaf \"a b\" and frame \"version\" of program p, branch br", m)
	}
	if got := m.Commands(); !slices.EqualFunc(got, [][]string{{"a"}, {"a", "b"}, {"version"}}, slices.Equal) {
		t.Errorf("commands %q, want a, a b and version", got)
	}
	for _, tc := range []struct{ inventory, branch, want string }{
		{"empty.json", "branch.json", "UNKNOWN"},
		{"inventory.json", "all-out.json", "UNKNOWN"},
		{"inventory.json", "stranger.json", `"a z"`},
		{"twice.json", "branch.json", "listed twice"},
		{"no-source.json", "branch.json", "no source"},
	} {
		if _, err := ReadManifest(at(tc.inventory), at(tc.branch)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("ReadManifest(%s, %s): %v, want an error that says %s", tc.inventory, tc.branch, err, tc.want)
		}
	}
}

func TestInventoryProblems(t *testing.T) {
	m := Manifest{Program: "p", Branch: "br", Leaves: []string{"a b", "a c"}, Frame: []string{"version"}}
	if _, problems := inspectInventory([]byte(`{"commands":[{"path":["a","b"]},{"path":["a","c"]},{"path":["version"]}]}`), m); len(problems) != 0 {
		t.Errorf("a whole head: %q", problems)
	}
	_, problems := inspectInventory([]byte(`{"commands":[{"path":["a","b"]},{"path":["version"]}]}`), m)
	if len(problems) != 1 || !strings.Contains(problems[0], `"a c"`) {
		t.Errorf("a head without a c: %q, want one problem that names it", problems)
	}
	if _, problems := inspectInventory([]byte(`{"commands":[]}`), m); len(problems) != 1 || !strings.Contains(problems[0], "UNKNOWN") {
		t.Errorf("no command rows: %q, want UNKNOWN", problems)
	}
}

const testBlocks = `fake-start listener ENVOY_URL

# leaf: a b output
fake-mark listener
exec $CLI_BINARY a b
fake-fed listener stdout

# leaf: a b json
envoy-exit 0 a b --json
fake-idle listener

# leaf: a b fields
exits 0 $CLI_BINARY a b --fields x

# leaf: a b refused-field
envoy-exit 2 a b --fields nope
fake-idle listener

# leaf: a b whole
envoy-exit 0 a b --message-file body.txt
fake-field listener POST /send /message 1 '^hello$'

# leaf: a b stderr
envoy-exit 1 a b
! stdout '(?s).'
stderr 'refused'

# leaf: a b old-forms
envoy-exit 2 a-b
! stdout '(?s).'
stderr '^- envoy a b --message TEXT$'

-- body.txt --
hello
`

func TestScenarioProblems(t *testing.T) {
	m := Manifest{Program: "envoy", Branch: "br", Leaves: []string{"a b"}, Frame: []string{"version"}}
	check := func(t *testing.T, script string, oldForms []string) []string {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"one.txtar": script})
		return scenarioProblems(m, LeafScenarios{Dirs: []string{dir}, OldForms: oldForms}, nil)
	}
	if problems := check(t, testBlocks, []string{"a b"}); len(problems) != 0 {
		t.Fatalf("a whole set: %q", problems)
	}
	for _, tc := range []struct{ name, from, to, want string }{
		{"no fields scenario", "# leaf: a b fields\n", "# fields\n", `leaf "a b" has no fields scenario`},
		{"json without --json", "a b --json\n", "a b\n", "runs no --json"},
		{"fields without --fields", "a b --fields x\n", "a b\n", "runs no --fields"},
		{"refused field exits 0", "envoy-exit 2 a b --fields nope", "envoy-exit 0 a b --fields nope", "want exit 2"},
		{"refused field with requests", "--fields nope\nfake-idle listener\n", "--fields nope\n", "want exit 2"},
		{"stderr with stdout", "envoy-exit 1 a b\n! stdout '(?s).'\n", "envoy-exit 1 a b\n", "nothing on stdout"},
		{"stderr that lets a newline through", "envoy-exit 1 a b\n! stdout '(?s).'\n", "envoy-exit 1 a b\n! stdout .\n", "nothing on stdout"},
		{"old form that lets a newline through", "envoy-exit 2 a-b\n! stdout '(?s).'\n", "envoy-exit 2 a-b\n! stdout .\n", "or writes stdout"},
		{"output not held to requests", "fake-fed listener stdout\n", "stdout .\n", "neither fake-fed nor fake-idle"},
		{"whole compares nothing", "fake-field listener POST /send /message 1 '^hello$'\n", "stdout hello\n", "compares no bytes"},
		{"another leaf", "exec $CLI_BINARY a b\n", "exec $CLI_BINARY a c\n", "not the leaf"},
		{"stranger leaf", "# leaf: a b output", "# leaf: a z output", `"a z" is no leaf`},
		{"unknown kind", "# leaf: a b whole", "# leaf: a b entire", `"entire" is no kind`},
		{"no old form", "# leaf: a b old-forms", "# old-forms", "no old-forms scenario"},
		{"old form names no new form", "stderr '^- envoy a b --message TEXT$'", "stderr 'unknown command'", "names no \"envoy a b\""},
		{"old form exits 0", "envoy-exit 2 a-b", "envoy-exit 0 a-b", "want exit 2"},
		{"two kinds, one broken", "# leaf: a b whole\n", "# leaf: a b whole,json\n", "runs no --json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(testBlocks, tc.from) {
				t.Fatalf("the blocks hold no %q", tc.from)
			}
			problems := check(t, strings.Replace(testBlocks, tc.from, tc.to, 1), []string{"a b"})
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }) {
				t.Fatalf("problems %q, want one that says %q", problems, tc.want)
			}
			t.Logf("problems: %q", problems)
		})
	}
	t.Run("two kinds in one tag", func(t *testing.T) {
		script := strings.Replace(testBlocks, "# leaf: a b json\nenvoy-exit 0 a b --json\nfake-idle listener\n\n", "", 1)
		script = strings.Replace(script, "# leaf: a b output\n", "# leaf: a b output,json\n", 1)
		script = strings.Replace(script, "exec $CLI_BINARY a b\n", "exec $CLI_BINARY a b --json\n", 1)
		if problems := check(t, script, []string{"a b"}); len(problems) != 0 {
			t.Fatalf("problems %q, want none", problems)
		}
	})
	t.Run("no tag", func(t *testing.T) {
		problems := check(t, "exec $CLI_BINARY a b\n", nil)
		if len(problems) != 1 || !strings.Contains(problems[0], "UNKNOWN") {
			t.Fatalf("problems %q, want UNKNOWN", problems)
		}
	})
	t.Run("no directory", func(t *testing.T) {
		problems := scenarioProblems(m, LeafScenarios{Dirs: []string{filepath.Join(t.TempDir(), "none")}}, nil)
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, "UNKNOWN") }) {
			t.Fatalf("problems %q, want UNKNOWN", problems)
		}
	})
}

func TestOldFormsUseManifestProgram(t *testing.T) {
	dir := t.TempDir()
	manifest := Manifest{Program: "dispatch", Branch: "br", Leaves: []string{"a b"}}
	scenarios := LeafScenarios{Dirs: []string{dir}, OldForms: []string{"a b"}}
	dispatchScript := strings.Replace(testBlocks, "envoy a b --message", "dispatch a b --message", 1)
	writeFiles(t, dir, map[string]string{"one.txtar": dispatchScript})
	if problems := scenarioProblems(manifest, scenarios, nil); len(problems) != 0 {
		t.Fatalf("Dispatch migration names its new form: %q", problems)
	}
	writeFiles(t, dir, map[string]string{"one.txtar": testBlocks})
	if problems := scenarioProblems(manifest, scenarios, nil); !slices.ContainsFunc(problems, func(p string) bool {
		return strings.Contains(p, `names no "dispatch a b"`)
	}) {
		t.Fatalf("the Envoy form should be refused in a Dispatch manifest: %q", problems)
	}
}

const dispatchBlocks = `fake-start dispatch DISPATCH_URL

# leaf: a b help,completion,unknown-flag
fake-mark dispatch
dispatch-exit 0 a b --help
stdout 'a b'
dispatch-exit 0 __complete a b --x
stdout --x
dispatch-exit 2 a b --xz
! stdout .
stderr '(?i)unknown flag'
fake-idle dispatch

# leaf: a b output,whole
dispatch-exit 0 a b
fake-fed dispatch stdout
fake-expect dispatch reads.json

# leaf: a b json
dispatch-exit 0 a b --json
fake-fed dispatch stdout

# leaf: a b fields
dispatch-exit 0 a b --fields x

# leaf: a b refused-field
fake-mark dispatch
dispatch-exit 2 a b --fields nope
! stdout .
fake-idle dispatch

# leaf: a b stderr
dispatch-exit 1 a b --json
! stdout .
stderr 'FORBIDDEN'
`

func TestDispatchScenarioBlocks(t *testing.T) {
	m := Manifest{Program: "dispatch", Branch: "br", Leaves: []string{"a b"}, Frame: []string{"help"}}
	check := func(t *testing.T, script string) []string {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"one.txtar": script})
		return scenarioProblems(m, LeafScenarios{Dirs: []string{dir}}, nil)
	}
	if problems := check(t, dispatchBlocks); len(problems) != 0 {
		t.Fatalf("a whole set run with dispatch-exit: %q", problems)
	}
	for _, tc := range []struct{ name, from, to, want string }{
		{"another leaf", "dispatch-exit 0 a b --json\n", "dispatch-exit 0 a c --json\n", "not the leaf"},
		{"refused field exits 0", "dispatch-exit 2 a b --fields nope", "dispatch-exit 0 a b --fields nope", "want exit 2"},
		{"help with a request", "stderr '(?i)unknown flag'\nfake-idle dispatch\n", "stderr '(?i)unknown flag'\n", "fake-idle"},
		{"help that exits 2", "dispatch-exit 0 a b --help", "dispatch-exit 2 a b --help", "help"},
		{"no completion", "dispatch-exit 0 __complete a b --x", "dispatch-exit 0 a b --x", "__complete"},
		{"completion of another leaf", "dispatch-exit 0 __complete a b --x", "dispatch-exit 0 __complete a c --x", "__complete"},
		{"unknown flag that exits 0", "dispatch-exit 2 a b --xz", "dispatch-exit 0 a b --xz", "unknown flag"},
		{"unknown flag with no message", "stderr '(?i)unknown flag'\n", "stderr 'nope'\n", "unknown flag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(dispatchBlocks, tc.from) {
				t.Fatalf("the blocks hold no %q", tc.from)
			}
			problems := check(t, strings.Replace(dispatchBlocks, tc.from, tc.to, 1))
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }) {
				t.Fatalf("problems %q, want one that says %q", problems, tc.want)
			}
			t.Logf("problems: %q", problems)
		})
	}
}

func TestCheckScenariosAssertRequests(t *testing.T) {
	dir := t.TempDir()
	script := strings.Replace(testBlocks, "fake-fed listener stdout", "fake-expect listener reads.json", 1)
	script = strings.Replace(script, "envoy a b --message", "dispatch a b --message", 1)
	writeFiles(t, dir, map[string]string{"one.txtar": script})
	m := Manifest{Program: "dispatch", Branch: "br", Leaves: []string{"a b"}}
	scenarios := LeafScenarios{Dirs: []string{dir}, OldForms: []string{"a b"}}
	kinds, problems := inspectInventory([]byte(`{"commands":[{"path":["a","b"],"kind":"check"}]}`), m)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	if problems := scenarioProblems(m, scenarios, kinds); len(problems) != 0 {
		t.Fatalf("check with exact request assertions: %q", problems)
	}
	kinds["a b"] = "resource"
	if problems := scenarioProblems(m, scenarios, kinds); !slices.ContainsFunc(problems, func(p string) bool {
		return strings.Contains(p, "neither fake-fed nor fake-idle")
	}) {
		t.Fatalf("a resource must show what its request feeds: %q", problems)
	}
}
