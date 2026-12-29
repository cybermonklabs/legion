package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestMergeBotRuntimeControlsFindTheirText plants each runtime control's mutations in order, as
// overlayFlags does, and names each control whose text is not in the tree exactly once. Such a
// control fails at setup ("occurs 0 times"), which reads like a caught control and catches nothing:
// hold-ignored was blind that way from #12335 (2026-12-23) until this test. The check reads text
// only: a control whose planted code does not build passes it, and still fails at setup.
func TestMergeBotRuntimeControlsFindTheirText(t *testing.T) {
	t.Parallel()
	if blind := runtimeControlsMissingText(runtimeSource(t), runtimeControls, runtimeInactivePrintMutation); len(blind) > 0 {
		t.Errorf("%d of %d runtime controls cannot plant their fault, so each fails at setup and catches nothing; "+
			"move each one's text to today's code:\n%s", len(blind), len(runtimeControls), strings.Join(blind, "\n"))
	}
}

// TestMergeBotRuntimeControlTextCheckNamesMissingAndRepeatedText is the control of the check above:
// a missing text and a repeated one are each named, and a present text, alone or planted on the
// text an earlier mutation of the same control wrote, is not. An inactive server control is
// checked after the print scenario's own mutation, as overlayFlags plants it.
func TestMergeBotRuntimeControlTextCheckNamesMissingAndRepeatedText(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("one\ntwo\ntwo\nfour\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	blind := runtimeControlsMissingText(root, map[string]runtimeControl{
		"missing":             {Mutations: []runtimeMutation{{"a.go", "three", "3"}}},
		"repeated":            {Mutations: []runtimeMutation{{"a.go", "two", "2"}}},
		"present":             {Mutations: []runtimeMutation{{"a.go", "four", "4"}}},
		"chained":             {Mutations: []runtimeMutation{{"a.go", "one", "uno"}, {"a.go", "uno", "1"}}},
		"no-file":             {Mutations: []runtimeMutation{{"b.go", "one", "1"}}},
		"inactive-after":      {Subtest: "inactive", Component: "server", Mutations: []runtimeMutation{{"a.go", "four", "4"}}},
		"inactive-overwrites": {Subtest: "inactive", Component: "server", Mutations: []runtimeMutation{{"a.go", "one", "1"}}},
		"inactive-client":     {Subtest: "inactive", Component: "client", Mutations: []runtimeMutation{{"a.go", "one", "1"}}},
	}, runtimeMutation{"a.go", "one", "uno"})
	want := []string{
		`inactive-overwrites: "one" occurs 0 times in a.go`,
		`missing: "three" occurs 0 times in a.go`,
		`no-file: read b.go: open ` + filepath.Join(root, "b.go") + `: no such file or directory`,
		`repeated: "two" occurs 2 times in a.go`,
	}
	if !slices.Equal(blind, want) {
		t.Errorf("the check named\n%s\nwant\n%s", strings.Join(blind, "\n"), strings.Join(want, "\n"))
	}
}

func runtimeControlsMissingText(root string, controls map[string]runtimeControl, inactivePrint runtimeMutation) []string {
	placeholders := strings.NewReplacer("${BASE}", "BASE", "${HEAD}", "HEAD")
	var blind []string
	for _, name := range slices.Sorted(maps.Keys(controls)) {
		mutations := controls[name].Mutations
		if controls[name].Subtest == "inactive" && controls[name].Component == "server" {
			mutations = append([]runtimeMutation{inactivePrint}, mutations...)
		}
		texts := map[string]string{}
		for _, m := range mutations {
			text, ok := texts[m.File]
			if !ok {
				b, err := os.ReadFile(filepath.Join(root, m.File))
				if err != nil {
					blind = append(blind, fmt.Sprintf("%s: read %s: %v", name, m.File, err))
					break
				}
				text = string(b)
			}
			if n := strings.Count(text, m.Old); n != 1 {
				blind = append(blind, fmt.Sprintf("%s: %q occurs %d times in %s", name, m.Old, n, m.File))
				break
			}
			texts[m.File] = strings.Replace(text, m.Old, placeholders.Replace(m.New), 1)
		}
	}
	return blind
}
