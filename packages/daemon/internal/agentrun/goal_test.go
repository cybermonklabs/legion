package agentrun_test

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

const goalContext = "Legion runtime: goal context\nGoal: fast reviews"

// withGoal is an agent whose goal command does what runs says. It keeps the lines that the runner gave to the shell.
func withGoal(t *testing.T, runs func(context.Context, string, io.Writer) error) (r *rig, lines func() []string) {
	t.Helper()
	r = newRig(t)
	r.settings.Goal = true
	r.agent.Commands = []string{"compact", "usage"}
	r.host.shell = runs
	return r, func() (all []string) {
		r.host.mu.Lock()
		defer r.host.mu.Unlock()
		for _, command := range r.host.commands {
			if command.Output != nil {
				all = append(all, command.Argv[len(command.Argv)-1])
			}
		}
		return all
	}
}

func wantGoalIn(t *testing.T, r *rig, want ...bool) {
	t.Helper()
	prompts := r.prompts()
	if len(prompts) != len(want) {
		t.Fatalf("the program got %d prompts, want %d: %q", len(prompts), len(want), prompts)
	}
	for i, prompt := range prompts {
		if got := strings.HasPrefix(prompt, goalContext); got != want[i] {
			t.Errorf("prompt %d begins with the goal context: %t, want %t: %q", i+1, got, want[i], prompt)
		}
	}
}

func TestTheFirstPromptOfEachRunHoldsTheGoalContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, lines := withGoal(t, prints(goalContext+"\n", nil))
		r.launch()
		pass(time.Hour)
		if asked := lines(); len(asked) != 0 {
			t.Fatalf("the runner asked for the goal context before there was a prompt: %q", asked)
		}
		r.turn("m1", "Plan it.").next()
		pass(time.Second)
		r.turn("m2", "A task ended.").next()
		pass(time.Second)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.launch()
		r.turn("m3", "Go on.").next()
		pass(time.Second)
		r.turn("m4", "Another task ended.").next()
		pass(time.Second)
		wantPrompts(t, r, "Plan it.", "A task ended.", "Go on.", "Another task ended.")
		wantGoalIn(t, r, true, false, true, false)
		if asked := lines(); len(asked) != 2 || asked[0] != agentrun.GoalCommand || asked[1] != agentrun.GoalCommand {
			t.Errorf("the runner ran %q, want the goal command once in each run", asked)
		}
	})
}

func TestACommandOfTheProgramLeavesTheGoalContextToTheNextPrompt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := withGoal(t, prints(goalContext, nil))
		r.launch()
		pass(time.Second)
		r.turn("m1", "/usage").next()
		pass(time.Second)
		r.turn("m2", "Plan it.").next()
		pass(time.Second)
		wantPrompts(t, r, "/usage", "Plan it.")
		wantGoalIn(t, r, false, true)
	})
}

func TestAnIssueWithoutAGoalAddsNothingToAPrompt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, lines := withGoal(t, prints("", nil))
		r.launch()
		for _, text := range []string{"Plan it.", "Go on."} {
			r.turn(text, text).next()
			pass(time.Second)
		}
		if prompts := r.prompts(); len(prompts) != 2 || prompts[0] != "Plan it." || prompts[1] != "Go on." {
			t.Errorf("the program got %q, want the two messages alone", prompts)
		}
		if asked := lines(); len(asked) != 1 {
			t.Errorf("the runner asked %d times for the goal context, want once", len(asked))
		}
	})
}

func TestAGoalContextThatDoesNotComeIsNamedInThePrompt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := withGoal(t, func(ctx context.Context, _ string, to io.Writer) error {
			_, _ = io.WriteString(to, "the daemon does not answer\n")
			<-ctx.Done()
			return ctx.Err()
		})
		r.launch()
		pass(time.Second)
		r.turn("m1", "Plan it.").next()
		pass(time.Minute)
		wantPrompts(t, r, "the daemon does not answer\nLegion runtime: the goal context is missing. Run `dispatch goal` before you go on.")
		wantPrompts(t, r, "Plan it.")
	})
}

func TestTheGoalCommandSaysWhatIsMissing(t *testing.T) {
	t.Parallel()
	const missing = "Legion runtime: the goal context is missing. Run `dispatch goal` before you go on.\n"
	for name, tc := range map[string]struct{ script, want string }{
		"the context":                {"[ \"$1\" = goal ] && ! read -r line && echo the context", "the context\n"},
		"no goal":                    {"exit 0", ""},
		"a daemon that says nothing": {"echo no answer >&2; exit 1", "no answer\n" + missing},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			command := exec.CommandContext(t.Context(), "/bin/sh", "-c", agentrun.GoalCommand)
			command.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
			command.Stdin = strings.NewReader("the input of a hook\n")
			if said, err := command.Output(); err != nil || string(said) != tc.want {
				t.Errorf("the command says %q (%v), want %q", said, err, tc.want)
			}
		})
	}
}
