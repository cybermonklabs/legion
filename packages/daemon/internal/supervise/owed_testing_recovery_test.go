package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAnOwedTestingTaskGoesAfterDaemonRestartOrControllerResume(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"working reconnect", "ready reconnect with working sibling", "controller resume with working sibling"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			implementer, tester := owedTestingHarnesses(t)
			implementer.must(StreamTurnStart{Claim: testToken})
			implementer.wantState(StateWorking)

			// Leave the task unsent on the old launch. Recovery reconnects the worker, so
			// all three source revisions start from the same undelivered task.
			tester.conns.Remove(testerToken)
			if name == "working reconnect" {
				tester.must(StreamTurnStart{Claim: testerToken})
				tester.conn.SetStreaming(true)
				tester.wantState(StateWorking)
			}
			const text = "Run the owed test for this phase."
			tester.must(RequestDeliver{Claim: testerToken, Task: text, Phase: phase.Testing, Generation: 5, Entry: 1})
			owed := tester.pending()
			if owed.ID == "" || owed.Phase != phase.Testing || !owed.ConfirmedAt.IsZero() || len(tester.prompts()) != 0 {
				t.Fatalf("setup: the tester must hold only the unsent phase task, got %+v; sends=%+v", owed, tester.prompts())
			}
			if name == "controller resume with working sibling" {
				tester.must(RequestSuspend{Claim: testerToken, By: SuspendedByController})
				tester.wantState(StateSuspended)
				tester.must(RequestResume{Claim: testerToken, By: SuspendedByController})
				tester.wantState(StateLaunching)
				tester.connect()
				tester.register()
				tester.ready()
			} else {
				tester.restart()
				if p := tester.pending(); p.ID != owed.ID || p.QueuedAt != owed.QueuedAt || !p.ConfirmedAt.IsZero() {
					t.Fatalf("setup: new daemon did not restore the same owed task: before=%+v after=%+v", owed, p)
				}
				tester.connect()
				tester.observe(runtime.Alive)
			}
			implementer.wantState(StateWorking)
			sent := tester.prompts()
			if len(sent) != 1 || sent[0].DeliveryID != owed.ID || !strings.Contains(sent[0].Message, text) {
				t.Fatalf("owed testing task %s did not reach the tester during recovery while the sibling was working: state=%s sends=%+v pending=%+v", owed.ID, tester.claim().State, sent, tester.claim().Pending)
			}
			if got := tester.claim(); got.Session != session || got.Pending == nil || got.Pending.SendFailures != 0 {
				t.Fatalf("tester did not keep its session with an unrefused send: %+v", got)
			}
		})
	}
}

func owedTestingHarnesses(t *testing.T) (*harness, *harness) {
	t.Helper()
	implementer := newHarness(t)
	implementer.reach(StateReady)
	tester := newHarnessOf(t, testerClaim())
	tester.reach(StateReady)
	return implementer, tester
}
