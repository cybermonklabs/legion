package clikit_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

// TestCompletionReadsHeldRightsOnlyAfterCobraParses is triage row T24 (spec 678, parent 60): the
// held rights of a program with one right-gated leaf are read after Cobra has parsed the completion
// words, and only for a call that completes command names. The settings accessor of the testhooks
// build panics on a read before the parse marker, so a read that sets the marker itself is the only
// way the old order passes that check; the call count catches it.
func TestCompletionReadsHeldRightsOnlyAfterCobraParses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		args  []string
		calls int
		want  []string
		not   []string
	}{
		{"a flag that Cobra refuses", []string{cobra.ShellCompRequestCmd, "--bogus", ""}, 0, nil, []string{"item"}},
		{"a word that is no command", []string{cobra.ShellCompRequestCmd, "bogus", ""}, 0, nil, []string{"list", "delete"}},
		{"the commands of item", []string{cobra.ShellCompRequestCmd, "item", ""}, 1, []string{"list"}, []string{"delete"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := &cobra.Command{Use: "tool", Short: "A test tool"}
			settings := clikit.NewSettings(func(string) (string, bool) { return "", false })
			calls := 0
			program := &clikit.Program{Root: root, Version: "1.2.3", Environment: "Environment", OutputHelp: "Output", Settings: settings,
				HeldRights: func() ([]clikit.Right, bool) {
					calls++
					settings.Lookup("TOOL_STATE")
					return nil, true
				}}
			item := &cobra.Command{Use: "item", Short: "Work with items"}
			root.AddCommand(item)
			for _, leaf := range itemLeaves {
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
			program.Run(context.Background(), tc.args)
			if calls != tc.calls {
				t.Errorf("held rights read %d times, want %d", calls, tc.calls)
			}
			var got []string
			for _, line := range strings.Split(stdout.String(), "\n") {
				if strings.HasPrefix(line, ":") {
					break
				}
				if name, _, _ := strings.Cut(line, "\t"); name != "" {
					got = append(got, name)
				}
			}
			for _, name := range tc.want {
				if !strings.Contains(strings.Join(got, " "), name) {
					t.Errorf("candidates %q lack %q", got, name)
				}
			}
			for _, name := range tc.not {
				for _, candidate := range got {
					if candidate == name {
						t.Errorf("candidates %q hold %q", got, name)
					}
				}
			}
		})
	}
}

// TestACobraArgsValidatorRefusesWithExitTwo is triage row T29 (parent 196, 54): a leaf whose Args
// is a Cobra validator refuses a wrong operand count as a usage error, exit 2, with the validator's
// problem beside the problems clikit found.
func TestACobraArgsValidatorRefusesWithExitTwo(t *testing.T) {
	t.Parallel()
	for _, words := range [][]string{{"item", "show"}, {"item", "show", "a", "b"}} {
		root := &cobra.Command{Use: "tool", Short: "A test tool"}
		program := &clikit.Program{Root: root, Version: "1.2.3", Environment: "Environment", OutputHelp: "Output",
			Settings: clikit.NewSettings(func(string) (string, bool) { return "", false })}
		item := &cobra.Command{Use: "item", Short: "Work with items"}
		root.AddCommand(item)
		ran := false
		show := &cobra.Command{Use: "show ITEM", Short: "Show an item.", Args: cobra.ExactArgs(1), RunE: func(*cobra.Command, []string) error {
			ran = true
			return nil
		}}
		clikit.AddOutputFlags(show)
		item.AddCommand(show)
		decl := declaration()
		decl.Arguments = []clikit.Argument{{Name: "ITEM", Binding: "item", Required: true}}
		decl.Examples = []clikit.Example{{Command: "tool item show a", Class: "fake"}}
		program.Declare(show, decl)
		var stdout, stderr bytes.Buffer
		root.SetOut(&stdout)
		root.SetErr(&stderr)
		exit := program.Run(context.Background(), words)
		if exit != clikit.BadUsage || ran || stdout.Len() != 0 || !strings.Contains(stderr.String(), "tool item show was not called") || !strings.Contains(stderr.String(), "arg(s)") {
			t.Errorf("tool %s: exit %d, ran %t, stdout %q, stderr:\n%s", strings.Join(words, " "), exit, ran, stdout.String(), stderr.String())
		}
	}
}
