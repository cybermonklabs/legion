package agentrun_test

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func TestSocketSaysNotOpenUntilTheConversationIsOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.host.gate = make(chan struct{})
		r.launch()
		conversation := r.follow("")
		if _, notOpen := conversation.next().(launcherwire.ConversationNotOpen); !notOpen {
			t.Fatal("the conversation is not open, and the socket does not say so")
		}
		wantRefused(t, r.turn("m1", "Do it.").next(), launcherwire.RefusalNotOpen)
		close(r.host.gate)
		open, ok := conversation.next().(launcherwire.ConversationOpen)
		if !ok || open.Conversation == "" || open.Conversation != r.daemon.last().Conversation || open.Cwd != r.settings.Directory {
			t.Fatalf("got the line %+v, want the open conversation %+v", open, r.daemon.last())
		}
		if identity := r.identity(); identity.Session != open.Conversation || identity.Issue != "LEG-7" || identity.Role != "leg-7-implementer" || identity.Saved != r.settings.Saved {
			t.Fatalf("got the identity %+v", identity)
		}
	})
}

func TestSkillsComeBeforeTheProgram(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		want := []string{"/opt/legion/bin/activate-role", "--role", "implementer", "--host", "claude", "--target", r.agent.ConfigDir + "/skills"}
		if got := r.host.commands[0].Argv; !slices.Equal(got, want) {
			t.Fatalf("the first command is %q, want %q", got, want)
		}
	})
}

func TestProgramDoesNotStartWithoutItsSkills(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.host.fail = errors.New("exit status 1: no such role")
		r.launch()
		if err := r.over(); !errors.Is(err, r.host.fail) {
			t.Fatalf("the runner returned %v, want the reason of the installer", err)
		}
		if r.host.process != nil {
			t.Fatal("the program started without the skills of its role")
		}
		if len(r.daemon.states) != 0 {
			t.Fatalf("the daemon heard of the states %+v of an agent that did not start", r.daemon.states)
		}
	})
}

func TestConversationThatTheProgramDoesNotKnowIsAnErrorOfItsOwn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.opened = "00000000-0000-4000-8000-000000000000"
		r.launch()
		if err := r.over(); !errors.Is(err, agentrun.ErrConversationGone) {
			t.Fatalf("the runner returned %v, want ErrConversationGone", err)
		}
		for _, request := range r.agent.Requests() {
			if request.Method == acp.AgentMethodSessionNew {
				t.Fatal("the runner opened a new conversation in the place of the lost one")
			}
		}
	})
}

func TestOrderWithoutAConversationOpensANewOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		old := r.opened
		r.crash()
		r.opened = ""
		r.launch()
		if r.opened == old || r.opened == "" {
			t.Fatalf("the runner is in the conversation %q after the order for a new one, and was in %q", r.opened, old)
		}
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
	})
}

func TestOrderToEndTheAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.host.last = make(chan struct{})
		release := sync.OnceFunc(func() { close(r.host.last) })
		defer release()
		r.host.refuse("all", true)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			r.save(report())
			return turn.Hold()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		r.stop()
		synctest.Wait()
		wantRefused(t, r.turn("m2", "And this.").next(), launcherwire.RefusalClosing)
		select {
		case err := <-r.ended:
			t.Fatalf("the runner returned %v while a process of the program was left", err)
		default:
		}
		r.host.refuse("all", false)
		release()
		if err := r.over(); err != nil {
			t.Fatalf("the runner returned %v after the order to end", err)
		}
		wantReasons(t, r, launcherwire.EndReasonInterrupted)
		if len(r.host.ran("resend")) == 0 {
			t.Fatal("the saved report was not sent at the end of the agent")
		}
	})
}

func TestEndOfTheProgramEndsTheRunner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		r.crash()
		wantReasons(t, r, launcherwire.EndReasonInterrupted)
		wantPrompts(t, r, "Do it.")
	})
}
