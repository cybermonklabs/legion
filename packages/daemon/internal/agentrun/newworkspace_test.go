package agentrun_test

import (
	"errors"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func (r *rig) losesTheDisk() (made time.Time) {
	r.t.Helper()
	if err := r.end(); err != nil {
		r.t.Fatal(err)
	}
	pass(time.Hour)
	if err := errors.Join(os.RemoveAll(r.settings.Journal), os.RemoveAll(r.settings.Saved)); err != nil {
		r.t.Fatal(err)
	}
	r.settings.NewWorkspace = time.Now().UTC()
	return r.settings.NewWorkspace
}

func wantNewWorkspace(t *testing.T, r *rig, made time.Time, says ...bool) {
	t.Helper()
	prompts := r.prompts()
	if len(prompts) != len(says) {
		t.Fatalf("the program got %d prompts, want %d: %q", len(prompts), len(says), prompts)
	}
	for i, want := range says {
		if got := strings.Contains(prompts[i], "made anew at "+made.Format(time.RFC3339)) && strings.Contains(prompts[i], "are gone"); got != want {
			t.Errorf("prompt %d says that the workspace is new: %t, want %t: %q", i+1, got, want, prompts[i])
		}
	}
}

func TestTheNextPromptSaysThatTheWorkspaceIsNew(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.turn("m0", "Earlier work.").next()
		pass(time.Second)
		made := r.losesTheDisk()
		r.launch()
		pass(time.Hour)
		wantNewWorkspace(t, r, made, false)
		r.turn("m1", "Do it.").next()
		pass(time.Second)
		r.turn("m2", "Go on.").next()
		pass(time.Second)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.launch()
		r.turn("m3", "And this.").next()
		pass(time.Second)
		wantPrompts(t, r, "Earlier work.", "Do it.", "Go on.", "And this.")
		wantNewWorkspace(t, r, made, false, true, false, false)
	})
}

func TestTheAgentHearsOfItsNewWorkspaceUntilATurnHasCompleted(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ends func(r *rig)
		says []bool
	}{
		"its launcher dies in the first turn": {func(r *rig) {
			r.settings.NewWorkspace = time.Time{}
			r.dies()
		}, []bool{false, true, true, false}},
		"a person stops the first turn": {func(r *rig) { r.stopTurn(r.running()).next() }, []bool{false, true, true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.turn("m0", "Earlier work.").next()
				pass(time.Second)
				made := r.losesTheDisk()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if strings.HasPrefix(turn.Text(), "Do it.") {
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(time.Second)
				tc.ends(r)
				pass(time.Minute)
				r.turn("m2", "Go on.").next()
				pass(time.Second)
				wantNewWorkspace(t, r, made, tc.says...)
			})
		})
	}
}

func TestAPromptThatNeverReachedTheModelSaysAgainThatTheWorkspaceIsNew(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.turn("m0", "Earlier work.").next()
		pass(time.Second)
		made := r.losesTheDisk()
		refused := false
		r.agent.Refuse = func(prompt string) *acp.RequestError {
			if refused || !strings.HasPrefix(prompt, "Do it.") {
				return nil
			}
			refused = true
			return agentruntest.Overloaded().Error
		}
		r.launch()
		r.turn("m1", "Do it.")
		pass(time.Hour)
		wantPrompts(t, r, "Earlier work.", "Do it.", "Do it.")
		wantNewWorkspace(t, r, made, false, true, true)
	})
}

func TestAMessageThatTheConversationShowsBesideTheNewWorkspaceIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.turn("m0", "Earlier work.").next()
		pass(time.Second)
		made := r.losesTheDisk()
		var show func()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if strings.HasPrefix(turn.Text(), "Do it.") {
				show = turn.Show
				return turn.Hold()
			}
			turn.Show()
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").silent()
		r.crash()
		show()
		pass(time.Second)
		r.launch()
		if answer, started := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted); !started {
			t.Fatalf("m1 got the answer %+v, want that it started: the conversation shows it", answer)
		}
		pass(time.Minute)
		wantPrompts(t, r, "Earlier work.", "Do it.", "was interrupted")
		wantNewWorkspace(t, r, made, false, true, true)
	})
}
