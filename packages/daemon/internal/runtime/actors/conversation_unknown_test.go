package actors

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A role whose last run ended because its program did not know the run's conversation (the
// launcher's exit code shimwire.LauncherExitConversationUnknown) is not resumed into that
// conversation again: Resume answers runtime.ErrSessionFileMissing and sends no start, so the claim
// opens no new conversation unless an operator asks for one (supervise's session loss). The control
// is the same resume after a run that ended on a signal: its start is sent.
func TestAResumeAfterARunThatDidNotKnowItsConversationSendsNoStart(t *testing.T) {
	t.Parallel()
	const conversation = "01a2c97f-6971-7421-a771-a933065b12fb"
	for _, tc := range []struct {
		name    string
		code    int
		refused bool
	}{
		{"the program did not know the conversation", shimwire.LauncherExitConversationUnknown, true},
		{"control: the run ended on a signal", 143, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			first := g.spec(testIssue, claim.RoleImplementer, 1)
			g.mu.Lock()
			g.answer = func(token claim.Token, command shimwire.Frame) ([]shimwire.Frame, bool) {
				start, ok := command.(shimwire.LauncherStart)
				if !ok || token != first.Claim || start.Generation != first.Generation {
					return nil, false
				}
				return []shimwire.Frame{
					shimwire.LauncherStartResult{ID: start.ID, OK: true, RunningGeneration: start.Generation},
					shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: start.Generation, PID: 42}},
					shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: start.Generation, Code: tc.code, ScopeEnded: true}},
				}, true
			}
			g.mu.Unlock()
			prev, err := g.r.Spawn(g.ctx, first)
			if err != nil {
				t.Fatalf("the first start = %v, want it started", err)
			}
			if prev.Actor == nil {
				t.Fatalf("the first start answered the locator %+v, want an actor's", prev)
			}
			testwait.Eventually(t, "the launcher's report of the first run's end", func() bool {
				state, connected := g.r.launchers.State(first.Claim, prev.Actor.UID)
				return connected && state.LastExit != nil && state.LastExit.Generation == first.Generation
			})

			next := g.spec(testIssue, claim.RoleImplementer, 2)
			next.AgentProgram, next.ResumeSession = shimwire.AgentProgramOhMyPi, conversation
			_, err = g.r.Resume(g.ctx, &prev, next)
			if refused := errors.Is(err, runtime.ErrSessionFileMissing); refused != tc.refused {
				t.Fatalf("the resume into %s = %v, want runtime.ErrSessionFileMissing: %t", conversation, err, tc.refused)
			}
			if !tc.refused {
				if err != nil {
					t.Fatalf("the resume after a run that ended on a signal = %v, want it started", err)
				}
				testwait.Until(t, "the resume's start frame", func() (shimwire.LauncherStart, bool) {
					return g.launcherStart(next.Claim, next.Generation)
				})
				return
			}
			if _, started := g.launcherStart(next.Claim, next.Generation); started {
				t.Errorf("the refused resume sent the start frame of generation %d", next.Generation)
			}
		})
	}
}
