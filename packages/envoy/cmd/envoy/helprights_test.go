package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

var rightsLine = regexp.MustCompile(`(?i)\d+ more commands? needs? |person.s rights:`)

func helpText(t *testing.T, bin string, args ...string) string {
	t.Helper()
	c := runEnvoy(t, bin, map[string]string{"HOME": t.TempDir()}, "", args...)
	if c.exit != 0 || c.stderr != "" || c.stdout == "" {
		t.Fatalf("envoy %s: exit %d, %d bytes on stdout, stderr %q; want help on stdout and exit 0", strings.Join(args, " "), c.exit, len(c.stdout), c.stderr)
	}
	return c.stdout
}

// TestRootHelpListsEveryCommand is c-help-rights part (7): the root text help, as envoy, envoy
// --help and envoy help print it, lists each command of the expected set, read from the inventory
// of testdata/tree apart from the command tree, on a line of its own.
func TestRootHelpListsEveryCommand(t *testing.T) {
	t.Parallel()
	bin := cmdtest.Build(t, "envoy")
	paths := expectedPaths(t)
	if len(paths) == 0 {
		t.Fatal("the inventory names no command: UNKNOWN")
	}
	for _, args := range [][]string{nil, {"--help"}, {"help"}} {
		t.Run("envoy "+strings.Join(args, " "), func(t *testing.T) {
			lines := strings.Split(helpText(t, bin, args...), "\n")
			var missing []string
			for _, path := range paths {
				if !slices.ContainsFunc(lines, func(line string) bool {
					line = strings.TrimSpace(line)
					return line == "envoy "+path || strings.HasPrefix(line, "envoy "+path+"  ")
				}) {
					missing = append(missing, path)
				}
			}
			if len(missing) != 0 {
				t.Errorf("the root help lists no line for %d of %d commands: %q", len(missing), len(paths), missing)
			}
			t.Logf("the root help lists each of %d commands", len(paths))
		})
	}
}

// TestNoHelpEndsWithTheRightsLine is c-help-rights part (7): no envoy help, at the root or for any
// command of the expected set, as --help, -h or help PATH, ends with the line that counts the
// commands left out for their rights, or holds it anywhere.
func TestNoHelpEndsWithTheRightsLine(t *testing.T) {
	t.Parallel()
	bin := cmdtest.Build(t, "envoy")
	calls := [][]string{nil, {"--help"}, {"-h"}, {"help"}}
	for _, path := range expectedPaths(t) {
		words := strings.Fields(path)
		calls = append(calls, append(slices.Clone(words), "--help"), append(slices.Clone(words), "-h"), append([]string{"help"}, words...))
	}
	for _, args := range calls {
		text := helpText(t, bin, args...)
		lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
		if last := lines[len(lines)-1]; rightsLine.MatchString(last) {
			t.Errorf("envoy %s ends with the rights line %q", strings.Join(args, " "), last)
		} else if line := rightsLine.FindString(text); line != "" {
			t.Errorf("envoy %s holds the rights line %q", strings.Join(args, " "), line)
		}
	}
	t.Logf("%d help calls end with no rights line", len(calls))
}

// TestEachEnvoyCommandDeclaresNoRight is c-help-rights part (7): help --json names the right of
// each envoy command, and each one is none, the reason envoy's help leaves nothing out.
func TestEachEnvoyCommandDeclaresNoRight(t *testing.T) {
	t.Parallel()
	var doc struct {
		Commands []struct {
			Path  []string `json:"path"`
			Right *string  `json:"right"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(helpText(t, cmdtest.Build(t, "envoy"), "help", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Commands) == 0 {
		t.Fatal("the catalogue lists no command: UNKNOWN")
	}
	for _, command := range doc.Commands {
		if command.Right == nil || *command.Right != "none" {
			t.Errorf("envoy %s declares the right %v, want none", strings.Join(command.Path, " "), command.Right)
		}
	}
	t.Logf("%d commands each declare the right none", len(doc.Commands))
}

// TestCompletionOffersWhatTheTextHelpLists is c-help-rights part (8) for envoy: at the root and
// under each group, __complete with an empty word offers exactly the next words of the commands
// that the root text help lists.
func TestCompletionOffersWhatTheTextHelpLists(t *testing.T) {
	t.Parallel()
	bin := cmdtest.Build(t, "envoy")
	listed := regexp.MustCompile(`(?m)^  envoy (\S+(?: \S+)*?)  `)
	var paths [][]string
	for _, match := range listed.FindAllStringSubmatch(helpText(t, bin, "help"), -1) {
		paths = append(paths, strings.Fields(match[1]))
	}
	if len(paths) == 0 {
		t.Fatal("the root help lists no command: UNKNOWN")
	}
	prefixes := [][]string{{}}
	for _, path := range paths {
		if slices.ContainsFunc(paths, func(other []string) bool { return len(other) > len(path) && slices.Equal(other[:len(path)], path) }) {
			prefixes = append(prefixes, path)
		}
	}
	for _, prefix := range prefixes {
		var want []string
		for _, path := range paths {
			if len(path) == len(prefix)+1 && slices.Equal(path[:len(prefix)], prefix) {
				want = append(want, path[len(prefix)])
			}
		}
		c := runEnvoy(t, bin, map[string]string{"HOME": t.TempDir()}, "", append(append([]string{"__complete"}, prefix...), "")...)
		var got []string
		for line := range strings.Lines(c.stdout) {
			if name, _, _ := strings.Cut(strings.TrimRight(line, "\n"), "\t"); name != "" && !strings.HasPrefix(name, ":") {
				got = append(got, name)
			}
		}
		slices.Sort(want)
		slices.Sort(got)
		if c.exit != 0 || !slices.Equal(got, want) {
			t.Errorf("envoy __complete %s '': exit %d, offers %q; the text help lists %q", strings.Join(prefix, " "), c.exit, got, want)
		}
	}
	t.Logf("%d completion calls offer what the text help lists", len(prefixes))
}

// TestRightsProgramScripts runs c-help-rights parts (2) to (6) and (8) on rightsprog, the test
// program of testdata/rightsprog, from testdata/rights/help_rights_*.txtar.
func TestRightsProgramScripts(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "rights", "help_rights_*.txtar"))
	if err != nil || len(files) == 0 {
		t.Fatalf("testdata/rights holds %d scenarios (%v): UNKNOWN", len(files), err)
	}
	clitest.Scripts(t, rightsProgram(t), testscript.Params{
		Files: files,
		Cmds:  map[string]func(*testscript.TestScript, bool, []string){"exits": exitsCommand, "held": heldCommand},
	})
}

func heldCommand(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: held FILE|-")
	}
	dir, err := os.MkdirTemp(ts.Getenv("WORK"), "state")
	ts.Check(err)
	if args[0] != "-" {
		ts.Check(os.Mkdir(filepath.Join(dir, "rightsprog"), 0o700))
		ts.Check(os.WriteFile(filepath.Join(dir, "rightsprog", "rights.json"), []byte(ts.ReadFile(args[0])), 0o600))
	}
	ts.Setenv("XDG_STATE_HOME", dir)
}

func rightsProgram(t *testing.T) string {
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "rightsprog", Target: "./testdata/rightsprog", Flags: []string{"-tags", "testhooks,netgo,osusergo"}})
}
