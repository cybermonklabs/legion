package daemon

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
