package daemon

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A ready implementer's phase task reaches its agent at once through the daemon as it boots and
// wires its supervision, whatever the issue's other agents are doing: the tester in a turn, the
// tester's job, the architect's subagent, the implementer's own job, or a report the tester's turn
// end, seconds ago, still owes. The task is the one the boot hands the implementer at its hello,
// as the owner of its issue's phase.
func TestAReadyWorkersPhaseTaskReachesItsAgentAtOnceWhateverTheIssuesOtherAgentsDo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// tester is the tester's claim as the boot finds it, given what it was seeded with and
		// the rig's clock reading.
		tester func(c supervise.Claim, now time.Time) supervise.Claim
		// background is each role whose session reports background work running, and its kinds.
		background map[claim.Role]string
	}{
		{name: "the tester in a turn", tester: func(c supervise.Claim, now time.Time) supervise.Claim {
			c.State = supervise.StateWorking
			c.Pending = &supervise.Delivery{ID: "outbox:7", Task: "Answer the architect.", QueuedAt: now, DeliveredAt: now, ConfirmedAt: now}
			return c
		}},
		{name: "the tester's job", background: map[claim.Role]string{claim.RoleTester: "async-job"}},
		{name: "the architect's subagent", background: map[claim.Role]string{claim.RoleArchitect: "subagent"}},
		{name: "the implementer's own job", background: map[claim.Role]string{claim.RoleImplementer: "async-job"}},
		{name: "the report the tester's turn end owes", tester: func(c supervise.Claim, now time.Time) supervise.Claim {
			c.LastReady, c.LastTurnStart, c.LastTurnEnd = now.Add(-10*time.Minute), now.Add(-time.Minute), now.Add(-2*time.Second)
			return c
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseDaemonRig(t, nil)
			issue := r.issue(1)
			now := r.clock.Now().UTC()
			tester := r.running(issue, claim.RoleTester, supervise.StateIdle)
			if tc.tester != nil {
				tester = tc.tester(tester, now)
			}
			r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateReady), tester,
				r.running(issue, claim.RoleArchitect, supervise.StateIdle))
			r.boot()
			for role, kind := range tc.background {
				token := r.token(issue, role)
				if known, err := r.st.PutClaimActivity(r.ctx, token, 1, claim.SessionActivity{At: now,
					BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{kind}}}); err != nil || !known {
					t.Fatalf("record %s's report of background work = %v, %v", token, known, err)
				}
			}

			implementer := r.dialShim(pauseRigBootToken(r.token(issue, claim.RoleImplementer)))
			const task = "Resume the existing phase work."
			if prompt := promptWithin(t, implementer, 5*time.Second); !strings.HasSuffix(prompt.Message, task) {
				t.Fatalf("the implementer was prompted %q, want its phase task, ending %q", prompt.Message, task)
			}
		})
	}
}

// A task's delivery changes no working copy, so the daemon's whole wire to the agent, up to the
// task's prompt, is the negotiation and the question of whether the agent is in a turn
// (promptWithin refuses any other frame), whatever runtime and App identity the daemon is wired
// with, while the tester is in a turn: a phase task of the implementer, and the first task of a
// next change, whose start row names the start of the issue's working copy at its branch. The
// turn of that task, which Oh My Pi starts once it acknowledged the prompt and ends with the
// prompt's result, raises the issue's mark that a role read its generation's start at the branch
// (record.Issue.BranchStartedGeneration), which shows the delivery carried the start. The shim's
// frames race the send's own acknowledgement: the prompt's result raises the mark, or the
// acknowledgement where the result came first (supervise's raiseBranchStart).
func TestATaskDeliverySendsTheAgentNothingButItsPrompt(t *testing.T) {
	t.Parallel()
	t.Run("a phase task while the tester is in a turn", func(t *testing.T) {
		t.Parallel()
		r, issue := newTaskDeliveryRig(t, supervise.StateReady)
		r.boot()
		implementer := r.dialShim(pauseRigBootToken(r.token(issue, claim.RoleImplementer)))
		const task = "Resume the existing phase work."
		if prompt := promptWithin(t, implementer, 5*time.Second); !strings.HasSuffix(prompt.Message, task) {
			t.Fatalf("the implementer was prompted %q, want its phase task, ending %q", prompt.Message, task)
		}
	})
	t.Run("a next change's first task", func(t *testing.T) {
		t.Parallel()
		r, issue := newTaskDeliveryRig(t, supervise.StateIdle)
		const task = "Implement the next change."
		r.enqueue(issue, record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Generation: 1,
			Phase: phase.Implementing, Entry: 1, Task: task,
			StartAt: &record.StartAt{Bookmark: claim.IssueBranch(issue), Base: "main", MergedHead: strings.Repeat("4", 40)}})
		r.boot()
		implementer := r.dialShim(pauseRigBootToken(r.token(issue, claim.RoleImplementer)))
		prompt := promptWithin(t, implementer, 5*time.Second)
		if !strings.HasSuffix(prompt.Message, task) {
			t.Fatalf("the implementer was prompted %q, want the next change's task, ending %q", prompt.Message, task)
		}
		implementer.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
		implementer.send(shimwire.AgentStart{})
		implementer.send(shimwire.AgentEnd{})
		implementer.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
		r.eventually("the turn of the next change's task to raise the issue's branch-start mark to generation 1", func() bool {
			recorded := r.recordOf(issue)
			return recorded != nil && recorded.BranchStartedGeneration == 1
		})
	})
}

// newTaskDeliveryRig is a pause rig, not booted yet, over an issue in implementing whose tester is
// in a turn, whose architect is idle and whose implementer runs in implementer's state.
func newTaskDeliveryRig(t *testing.T, implementer supervise.ClaimState) (*pauseDaemonRig, string) {
	t.Helper()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	now := r.clock.Now().UTC()
	tester := r.running(issue, claim.RoleTester, supervise.StateWorking)
	tester.Pending = &supervise.Delivery{ID: "outbox:7", Task: "Answer the architect.", QueuedAt: now, DeliveredAt: now, ConfirmedAt: now}
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, implementer), tester,
		r.running(issue, claim.RoleArchitect, supervise.StateIdle))
	return r, issue
}

// promptWithin is the prompt the daemon sends sh's agent within d, answering each negotiation and
// each question of whether the agent is in a turn before it, as Oh My Pi answers them out of a
// turn. It fails the test where none comes.
func promptWithin(t *testing.T, sh *shim, d time.Duration) shimwire.Prompt {
	t.Helper()
	if err := sh.conn.SetReadDeadline(time.Now().Add(d)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	for {
		line, err := sh.lines.ReadBytes('\n')
		if errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("the daemon sent the agent no prompt within %s", d)
		}
		if err != nil {
			t.Fatalf("read a frame from the daemon: %v", err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			sh.answerState(f.ID, false)
		case shimwire.Prompt:
			return f
		default:
			t.Fatalf("the daemon sent %#v, want the prompt", f)
		}
	}
}
