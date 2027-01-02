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
// or without /api/v2, and names the entry or template. The word allowed in prose is no verdict.
func TestCheckRefusesTheVerdictsAndRouteOfTheRemovedCapabilityCheck(t *testing.T) {
	if err := newTool([]string{"item", "send"}, done, declaration()).program.Check(); err != nil {
		t.Fatalf("a declaration with no verdict and no capability route fails the check: %v", err)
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
		if err := newTool([]string{"item", "send"}, done, decl).program.Check(); err != nil {
			t.Fatalf("prose that uses the words allowed and denied fails the check: %v", err)
		}
	})
}

// TestCheckOfTheRemovedCapabilityCheckThatReadsNothingIsUnknown: a program with no declared command
// in its catalogue, or whose declarations hold no request template, fails the check with UNKNOWN,
// since the check read no entry or no template.
func TestCheckOfTheRemovedCapabilityCheckThatReadsNothingIsUnknown(t *testing.T) {
	empty := &clikit.Program{Root: &cobra.Command{Use: "tool", Short: "A test tool"}, Version: "1.2.3", Settings: &clikit.Settings{}}
	if err := empty.Check(); err == nil || !strings.Contains(err.Error(), "lists no declared command") || !strings.Contains(err.Error(), "UNKNOWN") {
		t.Errorf("check of a program with no declared command = %v, want UNKNOWN", err)
	}
	decl := declaration()
	decl.Operation = ""
	if err := newTool([]string{"item", "send"}, done, decl).program.Check(); err == nil || !strings.Contains(err.Error(), "no request template") || !strings.Contains(err.Error(), "UNKNOWN") {
		t.Errorf("check of a program whose declarations hold no request template = %v, want UNKNOWN", err)
	}
}
