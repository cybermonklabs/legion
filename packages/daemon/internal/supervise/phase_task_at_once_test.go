package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// issueArchitectToken and issueArchitectClaim are the architect of the implementer's own issue
// (queuedClaim), beside its tester (testerClaim).
const issueArchitectToken claim.Token = "legion-LEGION-209-architect"

func issueArchitectClaim() Claim {
	return Claim{Token: issueArchitectToken, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209",
		Role: claim.RoleArchitect, State: StateQueued}
}

// issueRoles is the implementer, the tester and the architect of one issue, each a machine of its
// own, as the daemon runs every claim of an issue. The implementer's role has an App identity, so
// its phase task adopts its working copy before the prompt (adoptingHarness).
type issueRoles struct {
	implementer, tester, architect *harness
}

func newIssueRoles(t *testing.T) *issueRoles {
	t.Helper()
	r := &issueRoles{implementer: adoptingHarness(t), tester: newHarnessOf(t, testerClaim()), architect: newHarnessOf(t, issueArchitectClaim())}
	r.tester.reach(StateReady)
	r.architect.reach(StateReady)
	return r
}

// advance moves the clock of every machine of the issue by d.
func (r *issueRoles) advance(d time.Duration) {
	for _, h := range []*harness{r.implementer, r.tester, r.architect} {
		h.advance(d)
	}
}

// A ready phase task goes to its worker the moment the worker can take it, whatever else the
// issue's agents are doing: another role in a turn, another role's subagent or job, the worker's
// own job, a report another role's turn end still owes. The worker is ready with nothing done yet,
// or idle a minute after a turn of its own.
func TestAPhaseTaskGoesToItsWorkerAtOnceWhateverTheIssuesOtherAgentsDo(t *testing.T) {
	const task = "implement task b"
	for _, receiver := range []struct {
		name string
		// before is what the implementer has done, and prompts the prompts it was sent for it.
		before  func(r *issueRoles)
		prompts int
	}{
		{name: "ready", before: func(*issueRoles) {}},
		{name: "idle", prompts: 1, before: func(r *issueRoles) {
			r.implementer.reach(StateIdle)
			r.advance(time.Minute)
		}},
	} {
		for _, tc := range []struct {
			name string
			busy func(r *issueRoles)
		}{
			{name: "while the tester is in a turn", busy: func(r *issueRoles) {
				r.tester.must(StreamTurnStart{Claim: testerToken})
				r.tester.wantState(StateWorking)
			}},
			{name: "while the tester reports background work", busy: func(r *issueRoles) {
				r.tester.reportActivity("async-job")
			}},
			{name: "while the architect reports a subagent", busy: func(r *issueRoles) {
				r.architect.reportActivity("subagent")
			}},
			{name: "while the implementer reports an async job of its own", busy: func(r *issueRoles) {
				r.implementer.reportActivity("async-job")
			}},
			{name: "seconds after the tester's turn ended, its report still owed", busy: func(r *issueRoles) {
				r.advance(time.Minute)
				r.tester.must(StreamTurnStart{Claim: testerToken})
				r.tester.mustQuiet(StreamTurnEnd{Claim: testerToken})
				r.advance(2 * time.Second)
				r.tester.wantState(StateIdle)
			}},
		} {
			t.Run(receiver.name+" "+tc.name, func(t *testing.T) {
				r := newIssueRoles(t)
				receiver.before(r)
				tc.busy(r)

				r.implementer.must(RequestDeliver{Claim: testToken, Task: task, Phase: phase.Implementing, Generation: 5})

				prompts := r.implementer.prompts()
				if len(prompts) != receiver.prompts+1 || prompts[len(prompts)-1].Message != task {
					t.Fatalf("the implementer was prompted %+v, want its phase task at once; its machine logged:\n%s",
						prompts, r.implementer.logs.String())
				}
				r.implementer.wantCalls("AdoptWorkingCopy", 1)
				if p := r.implementer.pending(); !p.Prompted {
					t.Fatalf("the implementer's task %+v is not marked prompted", p)
				}
			})
		}
	}
}
