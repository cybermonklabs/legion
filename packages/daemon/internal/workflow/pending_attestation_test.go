package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	pendingTask  = "a"
	pendingHead  = "1111111111111111111111111111111111111111"
	pendingMoved = "2222222222222222222222222222222222222222"
	pendingUnit  = "k-unit"
	pendingOther = "k-other"
	pendingCI    = "k-ci"
)

// A tester's completion whose test record carries a serial, on an attesting step, while a check
// of the tested head's set has no state yet, is taken through the real runner and store: its
// evidence is kept pending (verdict ""), and the state event that decides the check writes the
// pass or fail onto that same row and moves the task as the states decide.
func TestASerialTesterReportOnAnAttestingStepIsTakenAndTheStatesDecideItsEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		decides intake.DispatchCheckState
		verdict string
		next    claim.Role
	}{
		{name: "pass", decides: passOf(pendingOther, "tester"), verdict: "pass", next: claim.RoleReviewer},
		{name: "fail", decides: stateOf(pendingOther, "no", "fail", "tester"), verdict: "fail", next: claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t, planTask{id: pendingTask, steps: []string{"implementer", "tester", "reviewer"},
				agents: []claim.Agent{"implementer", "tester", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)})
			pr := f.pulls[pendingTask]
			pr.HeadSHA = pendingHead
			seedPR(t, f.pool, pr)
			key := f.issue.Key
			f.completeAt(deliverStart(t, f.pool, key, pendingTask, claim.RoleImplementer), pendingHead, "initial-code", nil)
			applyStates(t, f.pool, f.engine, key, pr.Repo, pendingHead, 1, ofSet(passOf(pendingUnit, "tester"), pendingUnit, pendingOther))
			serial := int64(1)
			f.completeAt(deliverStart(t, f.pool, key, pendingTask, claim.RoleTester), pendingHead, "initial-test", &serial)

			want := []string{"a a 2 " + pendingHead + " "}
			if got := f.pendingRows(); !reflect.DeepEqual(got, want) {
				t.Fatalf("the evidence after the tester's report = %q, want the one pending row %q", got, want)
			}
			if row := taskRoleRow(t, f.pool, f.engine, key, pendingTask, claim.RoleTester); !row.Completed() || row.Verdict != "" {
				t.Fatalf("the tester's row = %+v, want it completed with no verdict, its report waiting on the states", row)
			}

			applyStates(t, f.pool, f.engine, key, pr.Repo, pendingHead, 2, ofSet(tc.decides, pendingUnit, pendingOther))
			want = []string{"a a 2 " + pendingHead + " " + tc.verdict}
			if got := f.pendingRows(); !reflect.DeepEqual(got, want) {
				t.Fatalf("the evidence after the states decided = %q, want its one row decided %q", got, want)
			}
			if starts := taskStarts(t, f.pool, key, pendingTask); len(starts) != 1 || starts[0].Role != tc.next {
				t.Fatalf("the starts after the states decided = %+v, want the %s's alone", starts, tc.next)
			}
		})
	}
}

// A states fail of a testing task that attests another task's work sends that input back to its
// implementer naming each check that does not pass, as the move back of a task's own work names
// them: c, a tester that needs a and implements nothing, reports on a serial record, and the states
// its report waits on fail at the tested head. The start of a's implementer names the failing check
// and not the one that passes. At a former tested head, which c's pull request left by a read sent
// after the report, a CI check with no result fails, and the start also names the head the pull
// request moved to.
func TestAStatesFailOfAnInputNamesTheFailingChecksToTheInputsImplementer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		moved   string
		decides intake.DispatchCheckState
		failing string
	}{
		{name: "at the tested head", decides: stateOf(pendingUnit, "no", "fail", "tester"), failing: pendingUnit},
		{name: "at a former tested head", moved: pendingMoved, decides: inCI(stateOf(pendingCI, "no", "no_result", "tester"), "not_completed"),
			failing: pendingCI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning,
					place: stepPlace(1)})
			f.engine.cfg.TestingLeavesCI = false
			pr := f.pulls["c"]
			pr.HeadSHA = pendingHead
			if tc.moved != "" {
				pr.HeadSHA = tc.moved
			}
			seedPR(t, f.pool, pr)
			f.joinAt("c", pendingHead)
			key := f.issue.Key
			start := deliverStart(t, f.pool, key, "c", claim.RoleTester)
			applyStates(t, f.pool, f.engine, key, pr.Repo, pendingHead, 1, ofSet(passOf(pendingOther, "tester"), pendingOther, tc.failing), tc.decides)
			serial := int64(2)
			f.completeAt(start, pendingHead, "c-test", &serial)
			if tc.moved != "" {
				if starts := taskStarts(t, f.pool, key, "a"); len(starts) != 0 {
					t.Fatalf("a's starts before any read of c's pull request = %+v, want none: the move waits for the head", starts)
				}
				completed := taskRoleRow(t, f.pool, f.engine, key, "c", claim.RoleTester).CompletedAt
				applyFactOf(t, f.pool, f.engine, "github", "read-"+tc.moved, intake.PullRequestMergeability{Repo: pr.Repo, Number: pr.Number,
					HeadSHA: tc.moved, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: completed.Add(time.Second),
					SentAt: completed.Add(time.Second)})
			}

			if a := tasksOf(t, f.pool, f.engine, key)["a"]; a.State != record.TaskRunning || a.Counts.Pass != 1 {
				t.Fatalf("a after the states failed it is %s with counts %+v, want it running again with one pass", a.State, a.Counts)
			}
			starts := taskStarts(t, f.pool, key, "a")
			if len(starts) != 1 || starts[0].Role != claim.RoleImplementer {
				t.Fatalf("a's starts = %+v, want its implementer's one", starts)
			}
			task := starts[0].Task
			if !strings.Contains(task, tc.failing) || strings.Contains(task, pendingOther) {
				t.Fatalf("a's implementer's task %q, want it to name %s, which fails at %s, and not %s, which passes", task, tc.failing, pendingHead, pendingOther)
			}
			if tc.moved != "" && !strings.Contains(task, tc.moved) {
				t.Fatalf("a's implementer's task %q, want it to name %s, the head c's pull request moved to from %s", task, tc.moved, pendingHead)
			}
		})
	}
}

// An input whose return is already under way is told the failing checks of a second attester's
// states fail with the report it shares: c and d, testers that each need a, report on serial records
// before any state arrives; the states fail k-unit at c's tested head, which returns a, and then
// k-other at d's, whose fail shares a's return. a's implementer is told that d failed a, naming
// k-other, and its return is not started again.
func TestAStatesFailOfAnInputUnderReworkNamesTheFailingChecksInTheSharedReturn(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"tester"}, agents: []claim.Agent{"test-d"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	key := f.issue.Key
	heads := map[string]string{"c": pendingHead, "d": pendingMoved}
	for id, head := range heads {
		pr := f.pulls[id]
		pr.HeadSHA = head
		seedPR(t, f.pool, pr)
		f.joinAt(id, head)
	}
	startC, startD := deliverStart(t, f.pool, key, "c", claim.RoleTester), deliverStart(t, f.pool, key, "d", claim.RoleTester)
	first, second := int64(1), int64(2)
	f.completeAt(startC, pendingHead, "c-test", &first)
	f.completeAt(startD, pendingMoved, "d-test", &second)
	applyStates(t, f.pool, f.engine, key, f.pulls["c"].Repo, pendingHead, 1, ofSet(stateOf(pendingUnit, "no", "fail", "tester"), pendingUnit))
	deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
	applyStates(t, f.pool, f.engine, key, f.pulls["d"].Repo, pendingMoved, 2, ofSet(stateOf(pendingOther, "no", "fail", "tester"), pendingOther))

	if a := tasksOf(t, f.pool, f.engine, key)["a"]; a.State != record.TaskRunning || a.Counts.Pass != 1 || len(taskStarts(t, f.pool, key, "a")) != 0 {
		t.Fatalf("a after d's states failed it is %s with counts %+v, want its one return still under way and not started again", a.State, a.Counts)
	}
	const shares = "Task d failed task a at head head-a and shares the return already under way."
	var told []string
	for _, message := range attestationMessages(t, f.pool, key) {
		if strings.HasPrefix(message.Body, shares) {
			told = append(told, message.Body)
		}
	}
	if len(told) != 1 || !strings.Contains(told[0], pendingOther) || strings.Contains(told[0], pendingUnit) {
		t.Fatalf("the messages sharing a's return = %q, want one naming %s, which fails at d's head %s, and not %s", told, pendingOther, pendingMoved, pendingUnit)
	}
}

// joinAt records task joined at head on the inputs the plan joins it on, as the join of its needs
// records the head it made, so a tester's report at head is a report of that join.
func (f *attestationFixture) joinAt(task, head string) {
	f.t.Helper()
	seedRecord(f.t, f.pool, func(tx pgx.Tx) error {
		ctx, records := f.t.Context(), record.NewStore()
		stored, err := records.Plan(ctx, tx, f.issue.Key, f.issue.Generation)
		if err != nil {
			return err
		}
		inputs, _ := stored.JoinInputs(task)
		return records.SetJoinedHeads(ctx, tx, f.issue.Key, f.issue.Generation, task, head, inputs)
	})
}

// completeAt applies the completion of start at head with the pass every tester sends, its test
// record carrying serial, under report, through the completion route's runner.
func (f *attestationFixture) completeAt(start record.SuperviseRequest, head, report string, serial *int64) {
	f.t.Helper()
	token := start.Claim
	if token == "" {
		token = agentClaim(f.t, f.issue.Key, claim.Agent(start.Role))
	}
	fact := intake.HandoffComplete{Issue: f.issue.Key, Generation: f.issue.Generation, Task: start.PlanTask, Role: start.Role,
		Claim: token, Entry: start.Entry, Commit: head, Verdict: "pass", Summary: report, HandoffRecord: report,
		HandoffVersion: 1, StatesSerial: serial}
	mustTake(f.t, report, completeRaw(f.t, f.pool, f.engine, report, fact))
}

// pendingRows is each row task_attestations holds of the fixture's issue, as "task attester
// position read_head verdict".
func (f *attestationFixture) pendingRows() []string {
	f.t.Helper()
	rows, err := f.pool.Query(f.t.Context(), `select task || ' ' || attester || ' ' || position || ' ' || read_head || ' ' || verdict
		from task_attestations where issue = $1 order by task, attester, position`, f.issue.Key)
	if err != nil {
		f.t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}
