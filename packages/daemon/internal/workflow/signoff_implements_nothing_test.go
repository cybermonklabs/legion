package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A implements; B, the task that merges, needs A, and its line is the owner's acceptance alone,
// which plan validation takes for a task with no implementer (plan/validate_steps.go reads no order
// of its steps but a step of the type implementation). B reaches its acceptance, and the owner signs
// it off. No step stands before the acceptance, so the sign-off accepts no report (acceptedReport),
// and the sign-off is taken on the head order of a task that implements nothing (LEGION,
// 2026-12-19 06:55:33Z). The planner-then-acceptance line with no pull request is
// TestTheOwnersSignOffOfATaskThatImplementsNothingFallsBackOnItsJoinedHead's.
//
// The control is a task that implements: its sign-off keeps its own implementation's passed head,
// which the acceptance does not rewrite. Before its sign-off B's joined head is moved off that
// head, as a later join would move it, so a sign-off that wrote the joined head as the passed head
// of a task that implements shows here.
func TestTheOwnersSignOffOfATaskThatImplementsNothingMovesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		steps      []string
		agents     []claim.Agent
		implements bool
	}{
		{name: "the acceptance its only step", steps: []string{"acceptance:owner"}, agents: []claim.Agent{"owner"}},
		{name: "control: a task that implements", steps: []string{"implementer", "acceptance:owner"},
			agents: []claim.Agent{"impl-b", "owner"}, implements: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: tc.steps, agents: tc.agents, needs: []string{"a"}, state: record.TaskWaiting})
			mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
			// The acceptance-only case resumes work with an already prepared pull request.
			// Finishing A pins its revision; it does not prove what B's head contains.
			const implemented = "head-b"
			if tc.implements {
				deliverStart(t, f.pool, f.issue.Key, "b", claim.RoleImplementer)
				done := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-b", "b", "")
				done.Commit, done.HandoffRecord = implemented, "b-impl"
				done.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "b", claim.RoleImplementer).Entry.Entry
				started := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
				if started.JoinedHead != "" || started.JoinedInputs["a"] != "head-a" {
					t.Fatalf("B's implementation started with joined head %q and inputs %v; want no joined head and A at head-a",
						started.JoinedHead, started.JoinedInputs)
				}
				// B's worker prepared and pushed head-b. The snapshot alone does not prove ancestry.
				if result := completeRaw(t, f.pool, f.engine, "b-impl-without-read", done); !result.Unspent || result.Refusal == nil || result.Refusal.Code != "ATTESTATION_OLD_HEAD" {
					t.Fatalf("B's implementation without an ancestry read = %+v (refusal %+v), want unspent ATTESTATION_OLD_HEAD", result, result.Refusal)
				}
				// completeRaw starts after the API's ancestry check, so supply the proof it would send.
				done.AttestationRead = &intake.AttestationRead{
					Task: "b", Position: 1, Entry: done.Entry, Attempt: started.JoinAttempt,
					Head: implemented, Inputs: map[string]string{"a": "head-a"},
				}
				mustTake(t, "B's implementation", completeRaw(t, f.pool, f.engine, "b-impl", done))
				passed := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					return record.NewStore().SetJoinedHeads(t.Context(), tx, f.issue.Key, f.issue.Generation, "b", "head-b-rejoined", passed.JoinedInputs)
				})
			} else {
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					return record.NewStore().SetJoinedHeads(t.Context(), tx, f.issue.Key, f.issue.Generation, "b", implemented,
						map[string]string{"a": "head-a"})
				})
			}
			at := stepPlace(len(tc.steps))
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			_, held := pullRequestsOf(t, f.pool, f.issue.Key)[f.pulls["b"].Number]
			t.Logf("before the sign-off: issue in %s; B = state %s, place %+v, wait %q, passed head %q, joined head %q; B's pull request held %t",
				issueAt(t, f.pool, f.issue.Key), before.State, before.Place, before.StepWait, before.PassedHead, before.JoinedHead, held)
			if before.State != record.TaskRunning || before.Place != at || before.StepWait != record.StepWaitNone {
				t.Fatalf("B before the sign-off = state %s, place %+v, wait %q; want it running at its acceptance %+v",
					before.State, before.Place, before.StepWait, at)
			}
			if before.JoinedHead == "" {
				t.Fatalf("B before the sign-off joined no head; want the head its join recorded")
			}
			by, generation, entry := treeArchitectsRead(t, f.pool, f.engine, f.issue.Key)
			result, err := factAnswered(t, f.pool, f.engine, "sign-off-b", intake.SignOff{Issue: f.issue.Key, By: by, Generation: generation, Entry: entry, Task: "b"})
			after := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			t.Logf("after the sign-off: error %v; refusal %+v; issue in %s; B = state %s, place %+v, wait %q, passed head %q, joined head %q",
				err, result.Refusal, issueAt(t, f.pool, f.issue.Key), after.State, after.Place, after.StepWait, after.PassedHead, after.JoinedHead)
			if err != nil || result.Refusal != nil {
				t.Fatalf("the owner's sign-off of B was not taken: error %v, refusal %+v", err, result.Refusal)
			}
			if after.State == record.TaskRunning && after.Place == at && after.StepWait == record.StepWaitNone {
				t.Fatalf("the owner's sign-off of B left it running at its acceptance %+v with no wait", at)
			}
			want := before.JoinedHead
			if tc.implements {
				want = implemented
				if before.PassedHead != implemented || before.JoinedHead == implemented {
					t.Fatalf("B before the sign-off = passed head %q, joined head %q; want %q passed and another head joined",
						before.PassedHead, before.JoinedHead, implemented)
				}
			}
			if after.PassedHead != want {
				t.Fatalf("B's passed head after the sign-off = %q, want %q (implements %t)", after.PassedHead, want, tc.implements)
			}
		})
	}
}
