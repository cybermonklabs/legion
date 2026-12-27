package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestTheEngineGateReadsWhoAttested drives a real completion through intake.ApplyFact to the
// engine's own release decision (workflow/attestation.go's mergeAttested), on a plan whose only
// checker of a is the agent that implemented a. The evidence here is produced by the route that
// produces it in service, not seeded, so it also records what shape a real pass arrives in.
func TestTheEngineGateReadsWhoAttested(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		checker claim.Agent
	}{
		{name: "the checker is the agent that implemented the input", checker: "implementer"},
		{name: "the checker is an agent of its own", checker: "tester"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"},
					state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{tc.checker},
					needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
			run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleTester)
			passed := completedBy(t, f.issue.Key, claim.RoleTester, tc.checker, "c", "pass")
			passed.Commit, passed.Entry, passed.Claim = "head-c", run.Entry.Entry, run.Claim
			t.Logf("%s: c's tester runs as %q, planned agent %q", tc.name, run.Claim, tc.checker)
			mustTake(t, "c's pass of a", completeRaw(t, f.pool, f.engine, "passed-c-"+string(tc.checker), passed))
			proveTaskHead(t, f.pool, f.engine, f.issue.Key, "c")
			if read, queued := f.queuedRead("c"); queued {
				f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"head:c": "head-c"})
			}

			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			var evidence []record.Attestation
			seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
				evidence, err = record.NewStore().Attestations(t.Context(), tx, f.issue.Key, 1)
				return err
			})
			c := tasks["c"]
			t.Logf("MEASUREMENT %s: c stands %s at %+v waiting %q; a is %s at %+v", tc.name, c.State, c.Place, c.StepWait,
				tasks["a"].State, tasks["a"].Place)
			for _, a := range evidence {
				t.Logf("EVIDENCE SHAPE: task %q attester %q position %d entry %d attempt %d source %q read %q verdict %q report %q step %q blocks %q/%q",
					a.Task, a.Attester, a.Position, a.Entry, a.Attempt, a.SourceHead, a.ReadHead, a.Verdict, a.Report,
					a.Step, a.TaskBlockID, a.AttesterBlockID)
			}
			if len(evidence) == 0 {
				t.Fatalf("%s: the completion recorded no attestation, so this case reads nothing about the gate", tc.name)
			}
			// The numbers themselves prove nothing, and both zero and nonzero attempts are valid:
			// what must hold is that the stored entry and attempt are the check run's and its
			// task's, which is what the pinned review reader matches.
			for _, a := range evidence {
				if a.Entry != run.Entry.Entry || a.Attempt != int(c.JoinAttempt) {
					t.Errorf("%s: the stored pass reads entry %d attempt %d; want the check run's entry %d and c's join attempt %d",
						tc.name, a.Entry, a.Attempt, run.Entry.Entry, c.JoinAttempt)
				}
				if a.Step == "" {
					t.Errorf("%s: the stored pass names no step, so nothing can authenticate the run that made it", tc.name)
				}
			}
		})
	}
}
