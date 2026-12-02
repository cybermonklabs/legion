package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTakeAdoptionAndPushSendOnOneIssue(t *testing.T) {
	t.Parallel()
	for _, pushCheckedFirst := range []bool{false, true} {
		name := "push sees the take adopting"
		if pushCheckedFirst {
			name = "take finishes adoption after the push starts sending"
		}
		t.Run(name, func(t *testing.T) {
			take := newTakeHarness(t)
			push := newTakeHarnessOf(t, testerClaim(), func(d *Deps) { d.PluginContract = testTakeContract - 1 })
			takeGate, pushGate := newGatedAdopt(take.rt), newGatedAdopt(push.rt)
			take.deps.Runtime, push.deps.Runtime = takeGate, pushGate
			take.deps.Identity, push.deps.Identity = adoptingIdentity, adoptingIdentity

			// Match the supervisor's predicate on the other claim's published view.
			inTurn := func(m *Machine, issue string, except claim.Token) (claim.Token, bool) {
				v := m.View()
				if v.Token != except && v.Issue == issue && (v.State == StateWorking || v.SendInFlight || v.InTurn()) {
					return v.Token, true
				}
				return "", false
			}
			pushChecked, letPushSend := make(chan struct{}), make(chan struct{})
			pushChecks := 0
			take.deps.IssueInTurn = func(issue string, except claim.Token) (claim.Token, bool) {
				return inTurn(push.m, issue, except)
			}
			push.deps.IssueInTurn = func(issue string, except claim.Token) (claim.Token, bool) {
				token, held := inTurn(take.m, issue, except)
				pushChecks++
				if pushCheckedFirst && pushChecks == 2 {
					// The push has made its last check but has not yet published its send.
					close(pushChecked)
					select {
					case <-letPushSend:
					case <-push.ctx.Done():
					}
				}
				return token, held
			}
			take.restart()
			push.restart()
			take.manualTakes()
			take.reach(StateReady)
			push.reach(StateReady)
			take.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7})
			value := take.seen()
			startPush := func() error {
				return push.m.Handle(push.ctx, RequestDeliver{Claim: testerToken, Task: "test the branch", Phase: phase.Testing, Generation: 7})
			}
			pushDone := make(chan error, 1)
			if pushCheckedFirst {
				go func() { pushDone <- startPush() }()
				testwait.Receive(t, "the push claim's last IssueInTurn check", pushChecked)
			}

			type result struct {
				answer TakeAnswer
				err    error
			}
			answered := make(chan result, 1)
			request := RequestTake{Claim: testToken, Generation: take.generation(), Session: session,
				Number: value.Number, Revision: value.revision()}
			go func() {
				answer, err := take.m.Take(take.ctx, request)
				answered <- result{answer, err}
			}()
			testwait.Receive(t, "the take entering adoption", takeGate.entered)

			want, hold := TakeOutcomeAccepted, ""
			if pushCheckedFirst {
				close(letPushSend)
				if err := testwait.Receive(t, "the push decision publishing its send", pushDone); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the push entering adoption", pushGate.entered)
				want, hold = TakeOutcomeRefused, HoldIssueInTurn
			} else {
				if err := startPush(); err != nil {
					t.Fatal(err)
				}
				if p := push.m.View().Pending; p == nil || p.Number != 0 || p.Prompted {
					t.Errorf("push pending = %+v; want an unprompted push delivery held by IssueInTurn", p)
				}
				if lines := push.logs.lines("the phase task waits rather than adopt", "inTurn="+string(testToken)); len(lines) != 1 {
					t.Errorf("push IssueInTurn hold lines = %v; want one naming the adopting claim", lines)
				}
			}
			close(takeGate.release)
			got := testwait.Receive(t, "the take answer after adoption", answered)
			if got.err != nil || got.answer.Outcome != want || got.answer.Hold != hold {
				t.Errorf("take = %+v, %v; want %s, hold %q", got.answer, got.err, want, hold)
			}
			if take.m.View().SendInFlight {
				t.Error("the take still publishes an adoption after answering")
			}
			close(pushGate.release)
			push.m.Wait()
		})
	}
}
