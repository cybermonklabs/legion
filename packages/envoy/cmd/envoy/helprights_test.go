package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

var rightsLine = regexp.MustCompile(`(?i)\d+ more commands? needs? a person.s rights|person.s rights:`)

func helpText(t *testing.T, bin string, args ...string) string {
	t.Helper()
	c := runEnvoy(t, bin, map[string]string{"HOME": t.TempDir()}, "", args...)
	if c.exit != 0 || c.stderr != "" || c.stdout == "" {
		t.Fatalf("envoy %s: exit %d, %d bytes on stdout, stderr %q; want help on stdout and exit 0", strings.Join(args, " "), c.exit, len(c.stdout), c.stderr)
	}
	return c.stdout
}

// TestRootHelpListsEveryCommand is c-help-rights part (a): the root text help, as envoy, envoy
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

// TestNoHelpEndsWithTheRightsLine is c-help-rights part (b): no envoy help, at the root or for any
// command of the expected set, as --help, -h or help PATH, ends with the line of parent R22 that
// counts the commands needing a person's rights, or holds it anywhere.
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
