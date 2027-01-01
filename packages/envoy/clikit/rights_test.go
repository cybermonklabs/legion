package clikit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

type rightsLeaf struct {
	verb  string
	right clikit.Right
}

var itemLeaves = []rightsLeaf{{"list", clikit.NoRight}, {"delete", "person"}}

var anyRightsLine = regexp.MustCompile(`(?m)^\d+ more commands? needs? `)

func holding(rights ...clikit.Right) func() ([]clikit.Right, bool) {
	return func() ([]clikit.Right, bool) { return rights, true }
}

func unknownRights() ([]clikit.Right, bool) { return nil, false }

// runRightsTool runs a fresh tool whose item group holds leaves, with held as its HeldRights. The
// reader looks a setting up first, so a testhooks build panics when help reads the rights before
// parsing ends.
func runRightsTool(t *testing.T, leaves []rightsLeaf, held func() ([]clikit.Right, bool), args ...string) string {
	t.Helper()
	root := &cobra.Command{Use: "tool", Short: "A test tool"}
	settings := clikit.NewSettings(func(string) (string, bool) { return "", false })
	program := &clikit.Program{Root: root, Version: "1.2.3", Environment: "Environment", OutputHelp: "Output", Settings: settings}
	if held != nil {
		program.HeldRights = func() ([]clikit.Right, bool) {
			settings.Lookup("TOOL_STATE")
			return held()
		}
	}
	item := &cobra.Command{Use: "item", Short: "Work with items"}
	root.AddCommand(item)
	for _, leaf := range leaves {
		cmd := &cobra.Command{Use: leaf.verb, Short: "The " + leaf.verb + " of items.", RunE: done}
		clikit.AddOutputFlags(cmd)
		item.AddCommand(cmd)
		decl := declaration()
		decl.Arguments = nil
		decl.Examples = []clikit.Example{{Command: "tool item " + leaf.verb, Class: "fake"}}
		decl.Right = leaf.right
		program.Declare(cmd, decl)
	}
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	if exit := program.Run(context.Background(), args); exit != 0 || stderr.Len() != 0 && !slices.Contains(args, cobra.ShellCompRequestCmd) {
		t.Fatalf("tool %s: exit %d, stderr %q", strings.Join(args, " "), exit, stderr.String())
	}
	return stdout.String()
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return lines[len(lines)-1]
}

func listsLeaf(text, verb string) bool {
	return regexp.MustCompile(`(?m)^\s+(tool item )?` + verb + `\s`).MatchString(text)
}

// TestCheckRefusesALeafThatDeclaresNoRight is c-help-rights part (1): the catalogue check fails a
// command that declares neither the right it needs nor that it needs none, and names the command.
func TestCheckRefusesALeafThatDeclaresNoRight(t *testing.T) {
	for _, right := range []clikit.Right{clikit.NoRight, "person"} {
		decl := declaration()
		decl.Right = right
		if err := newTool([]string{"item", "send"}, done, decl).program.Check(); err != nil {
			t.Errorf("a leaf that declares the right %q fails the check: %v", right, err)
		}
	}
	decl := declaration()
	decl.Right = ""
	err := newTool([]string{"item", "send"}, done, decl).program.Check()
	if err == nil || !strings.Contains(err.Error(), "tool item send: declares no right") {
		t.Fatalf("check of a leaf with no declared right = %v, want an error that names tool item send", err)
	}
}

// TestHelpListsWhatTheHeldRightsAllow is c-help-rights parts (2), (4), (5) and (6) in clikit: the
// root and group help leave out a command whose right the caller does not hold and end with a line
// that counts it and names its right; help --all, a person's rights and rights that the program
// cannot know list every command with no such line. A program with no reader holds no right.
func TestHelpListsWhatTheHeldRightsAllow(t *testing.T) {
	const line = "1 more command needs the right person: tool help --all"
	for _, tc := range []struct {
		name   string
		held   func() ([]clikit.Right, bool)
		args   []string
		listed bool
		last   string
	}{
		{"an agent's rights, help", holding("agent"), []string{"help"}, false, line},
		{"an agent's rights, --help", holding("agent"), []string{"--help"}, false, line},
		{"an agent's rights, no word", holding("agent"), nil, false, line},
		{"an agent's rights, group help", holding("agent"), []string{"item", "--help"}, false, line},
		{"an agent's rights, help PATH", holding("agent"), []string{"help", "item"}, false, line},
		{"an agent's rights, help --all", holding("agent"), []string{"help", "--all"}, true, ""},
		{"an agent's rights, help PATH --all", holding("agent"), []string{"help", "item", "--all"}, true, ""},
		{"a person's rights", holding("agent", "person"), []string{"help"}, true, ""},
		{"rights it cannot know", unknownRights, []string{"help"}, true, ""},
		{"no reader", nil, []string{"help"}, false, line},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := runRightsTool(t, itemLeaves, tc.held, tc.args...)
			if !listsLeaf(text, "list") {
				t.Errorf("the help lists no line for item list:\n%s", text)
			}
			if listsLeaf(text, "delete") != tc.listed {
				t.Errorf("item delete listed %t, want %t:\n%s", !tc.listed, tc.listed, text)
			}
			switch last := lastLine(text); {
			case tc.last != "" && last != tc.last:
				t.Errorf("last line %q, want %q", last, tc.last)
			case tc.last == "" && anyRightsLine.MatchString(text):
				t.Errorf("the help holds a rights line: %q", anyRightsLine.FindString(text))
			}
		})
	}
}

// TestTheLastLineCountsEachLeftOutCommandAndNamesEachRight: two commands left out for two rights
// give one line with the plural forms and both rights in order.
func TestTheLastLineCountsEachLeftOutCommandAndNamesEachRight(t *testing.T) {
	leaves := []rightsLeaf{{"list", clikit.NoRight}, {"delete", "person"}, {"update", "p0"}}
	text := runRightsTool(t, leaves, holding("agent"), "help")
	if last, want := lastLine(text), "2 more commands need the rights p0, person: tool help --all"; last != want {
		t.Fatalf("last line %q, want %q", last, want)
	}
}

// TestCatalogueIsTheSameForEveryCaller is c-help-rights part (8) in clikit: help --json prints the
// same bytes whatever rights the caller holds, and names the right of each command.
func TestCatalogueIsTheSameForEveryCaller(t *testing.T) {
	want := runRightsTool(t, itemLeaves, holding("agent"), "help", "--json")
	for name, held := range map[string]func() ([]clikit.Right, bool){"a person's rights": holding("person"), "unknown rights": unknownRights, "no reader": nil} {
		if got := runRightsTool(t, itemLeaves, held, "help", "--json"); got != want {
			t.Errorf("with %s help --json prints other bytes:\n%s\nwant:\n%s", name, got, want)
		}
	}
	var doc struct {
		Commands []struct {
			Path  []string `json:"path"`
			Right *string  `json:"right"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(want), &doc); err != nil {
		t.Fatal(err)
	}
	rights := map[string]string{}
	for _, command := range doc.Commands {
		if command.Right == nil {
			t.Errorf("tool %s names no right", strings.Join(command.Path, " "))
			continue
		}
		rights[strings.Join(command.Path, " ")] = *command.Right
	}
	if rights["item delete"] != "person" || rights["item list"] != "none" || rights["item"] != "none" || rights["help"] != "none" {
		t.Errorf("rights %v, want person for item delete and none for the others", rights)
	}
}

// TestCompletionOffersWhatTheHelpLists is c-help-rights part (8) in clikit: __complete offers the
// commands that the text help lists for the same held rights, and no command that it leaves out.
func TestCompletionOffersWhatTheHelpLists(t *testing.T) {
	for _, tc := range []struct {
		name   string
		held   func() ([]clikit.Right, bool)
		offers bool
	}{
		{"an agent's rights", holding("agent"), false},
		{"a person's rights", holding("person"), true},
		{"unknown rights", unknownRights, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := runRightsTool(t, itemLeaves, tc.held, "__complete", "item", "")
			if !regexp.MustCompile(`(?m)^list\t`).MatchString(text) {
				t.Errorf("__complete item offers no list:\n%s", text)
			}
			if offered := regexp.MustCompile(`(?m)^delete\t`).MatchString(text); offered != tc.offers {
				t.Errorf("__complete item offers delete %t, want %t:\n%s", offered, tc.offers, text)
			}
			help := runRightsTool(t, itemLeaves, tc.held, "help")
			if listsLeaf(help, "delete") != tc.offers {
				t.Errorf("the text help lists delete %t, completion %t", !tc.offers, tc.offers)
			}
		})
	}
}

// TestHelpReadsNoRightsWhenEveryCommandNeedsNone: a program whose commands all need no right never
// calls its reader, and its help has no last line.
func TestHelpReadsNoRightsWhenEveryCommandNeedsNone(t *testing.T) {
	reads := 0
	reader := func() ([]clikit.Right, bool) {
		reads++
		return nil, true
	}
	leaves := []rightsLeaf{{"list", clikit.NoRight}, {"delete", clikit.NoRight}}
	for _, args := range [][]string{{"help"}, {"--help"}, {"item", "--help"}, {"__complete", "item", ""}} {
		text := runRightsTool(t, leaves, reader, args...)
		if anyRightsLine.MatchString(text) || !listsLeaf(text, "delete") && args[0] != "__complete" {
			t.Errorf("tool %s with every command needing no right:\n%s", strings.Join(args, " "), text)
		}
	}
	if reads != 0 {
		t.Errorf("the help read the held rights %d times, want none", reads)
	}
}
