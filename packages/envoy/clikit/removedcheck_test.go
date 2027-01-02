package clikit_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

// TestCheckRefusesTheVerdictsAndRouteOfTheRemovedCapabilityCheck is c-contract-output part (2)'s
// sentence on the capability check that INFRA-2946's route table (version 23) deletes: the catalogue
// check fails a catalogue that holds a step verdict allowed, denied or at-call, as the whole value of
// any string member or as a member name, and a catalogue or declared request template (an operation,
// a step or a client check, hidden commands included) that refers to POST /me/capability-checks with
// or without /api/v2, and names the entry or template. The word allowed in prose is no verdict. A
// pass counts only if the program's catalogue lists a command and a request template, so the check
// had something to refuse; otherwise the test fails UNKNOWN.
func TestCheckRefusesTheVerdictsAndRouteOfTheRemovedCapabilityCheck(t *testing.T) {
	tl := newTool([]string{"item", "send"}, done, declaration())
	if err := tl.program.Check(); err != nil {
		t.Fatalf("a declaration with no verdict and no capability route fails the check: %v", err)
	}
	if entries, templates := catalogueReads(t, tl); entries == 0 || templates == 0 {
		t.Fatalf("the check passed a catalogue of %d commands and %d request templates: UNKNOWN", entries, templates)
	}
	for _, tc := range []struct {
		name string
		edit func(*clikit.Declaration)
		want []string
	}{
		{"verdict in the marks", func(d *clikit.Declaration) { d.Marks.Going = json.RawMessage(`{"verdict":"allowed"}`) },
			[]string{"tool item send: catalogue entry member /going/verdict holds the verdict \"allowed\""}},
		{"verdict as a step condition", func(d *clikit.Declaration) {
			d.Steps = []clikit.WriteStep{{Name: "POST /items/{item}/sends", Role: "main", Condition: "denied"}}
		}, []string{
			"tool item send: catalogue entry member /steps/0/condition holds the verdict \"denied\"",
			"tool item send: declared request template /steps/0/condition holds the verdict \"denied\"",
		}},
		{"verdict in another case", func(d *clikit.Declaration) { d.Checks = []clikit.ClientCheck{{Description: "At-Call", Step: "send"}} },
			[]string{"/checks/0/description holds the verdict \"At-Call\""}},
		{"verdict as a member name", func(d *clikit.Declaration) { d.Marks.Going = json.RawMessage(`{"at-call":["item view"]}`) },
			[]string{"tool item send: catalogue entry member /going/at-call holds as a member name the verdict \"at-call\""}},
		{"route with its prefix in the operation", func(d *clikit.Declaration) { d.Operation = "POST /api/v2/me/capability-checks" }, []string{
			"tool item send: catalogue entry member /operation holds a reference to POST /me/capability-checks",
			"tool item send: declared request template /operation holds a reference to POST /me/capability-checks",
		}},
		{"route with no prefix in a step", func(d *clikit.Declaration) {
			d.Steps = []clikit.WriteStep{{Name: "POST /me/capability-checks", Role: "support"}}
		}, []string{"tool item send: declared request template /steps/0/name holds a reference to POST /me/capability-checks"}},
		{"route in an output field", func(d *clikit.Declaration) { d.Fields = append(d.Fields, "/links/me/capability-checks") },
			[]string{"tool item send: catalogue entry member /output_fields/3 holds a reference to POST /me/capability-checks"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decl := declaration()
			tc.edit(&decl)
			err := newTool([]string{"item", "send"}, done, decl).program.Check()
			if err == nil {
				t.Fatalf("check passed, want an error naming %q", tc.want)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("check = %v, want an error naming %q", err, want)
				}
			}
		})
	}
	t.Run("route in the template of a hidden command", func(t *testing.T) {
		tl := newTool([]string{"item", "send"}, done, declaration())
		hidden := &cobra.Command{Use: "view", Short: "View one item.", Hidden: true, RunE: done}
		tl.group.AddCommand(hidden)
		decl := declaration()
		decl.Checks = []clikit.ClientCheck{{Description: "The server answers the capability check.", Step: "POST /api/v2/me/capability-checks"}}
		tl.program.Declare(hidden, decl)
		err := tl.program.Check()
		if want := "tool item view: declared request template /checks/0/step holds a reference to POST /me/capability-checks"; err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("check = %v, want an error naming %q", err, want)
		}
		if strings.Contains(err.Error(), "tool item view: catalogue entry") {
			t.Errorf("check = %v, but the catalogue leaves out the hidden command", err)
		}
	})
	t.Run("the word allowed in prose", func(t *testing.T) {
		decl := declaration()
		decl.Description = "Send one item. Only the allowed items are sent; denied ones stop the call."
		decl.Authority = "Allowed for the item's owner."
		tl := newTool([]string{"item", "send"}, done, decl)
		if err := tl.program.Check(); err != nil {
			t.Fatalf("prose that uses the words allowed and denied fails the check: %v", err)
		}
		if entries, _ := catalogueReads(t, tl); entries == 0 {
			t.Fatal("the check passed a catalogue that lists no command: UNKNOWN")
		}
	})
}

// TestCheckPassesAProgramWhoseCommandsMakeNoRequest: the removed capability check has nothing to
// refuse in a program whose leaves are all local, so they declare no request template, or in a
// program with no command, so its catalogue lists none. Check passes both.
func TestCheckPassesAProgramWhoseCommandsMakeNoRequest(t *testing.T) {
	local := declaration()
	local.Operation, local.Marks = "", clikit.Marks{}
	t.Run("only local leaves", func(t *testing.T) {
		tl := newTool([]string{"item", "view"}, done, local)
		note := &cobra.Command{Use: "note", Short: "Group note"}
		view := &cobra.Command{Use: "view ITEM", Short: "View one note.", RunE: done}
		clikit.AddOutputFlags(view)
		note.AddCommand(view)
		tl.root.AddCommand(note)
		tl.program.Declare(view, local)
		if err := tl.program.Check(); err != nil {
			t.Errorf("check of a program whose leaves make no request = %v, want nil", err)
		}
		if entries, templates := catalogueReads(t, tl); entries != 2 || templates != 0 {
			t.Errorf("the catalogue lists %d commands and %d request templates, want 2 and 0", entries, templates)
		}
	})
	t.Run("no command", func(t *testing.T) {
		empty := &clikit.Program{Root: &cobra.Command{Use: "tool", Short: "A test tool"}, Version: "1.2.3", Settings: &clikit.Settings{}}
		if err := empty.Check(); err != nil {
			t.Errorf("check of a program with no command = %v, want nil", err)
		}
	})
}

func catalogueReads(t *testing.T, tl *tool) (entries, templates int) {
	t.Helper()
	doc, _ := catalogue(t, tl)
	var commands []struct {
		Path      []string          `json:"path"`
		Kind      clikit.Kind       `json:"kind"`
		Operation string            `json:"operation"`
		Steps     []json.RawMessage `json:"steps"`
		Checks    []json.RawMessage `json:"checks"`
	}
	if err := json.Unmarshal(doc["commands"], &commands); err != nil {
		t.Fatal(err)
	}
	for _, command := range commands {
		if command.Kind == clikit.Group || len(command.Path) == 0 || command.Path[0] == "help" || command.Path[0] == "completion" {
			continue
		}
		entries++
		templates += len(command.Steps) + len(command.Checks)
		if command.Operation != "" {
			templates++
		}
	}
	return entries, templates
}
