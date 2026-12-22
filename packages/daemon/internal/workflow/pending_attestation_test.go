package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	pendingTask  = "a"
	pendingHead  = "1111111111111111111111111111111111111111"
	pendingUnit  = "k-unit"
	pendingOther = "k-other"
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
			f.pendingComplete(deliverStart(t, f.pool, key, pendingTask, claim.RoleImplementer), "initial-code", nil)
			applyStates(t, f.pool, f.engine, key, pr.Repo, pendingHead, 1, ofSet(passOf(pendingUnit, "tester"), pendingUnit, pendingOther))
			serial := int64(1)
			f.pendingComplete(deliverStart(t, f.pool, key, pendingTask, claim.RoleTester), "initial-test", &serial)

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

// pendingComplete applies the completion of start at pendingHead with the pass every tester sends,
// its test record carrying serial, under report, through the completion route's runner.
func (f *attestationFixture) pendingComplete(start record.SuperviseRequest, report string, serial *int64) {
	f.t.Helper()
	token := start.Claim
	if token == "" {
		token = agentClaim(f.t, f.issue.Key, claim.Agent(start.Role))
	}
	fact := intake.HandoffComplete{Issue: f.issue.Key, Generation: f.issue.Generation, Task: start.PlanTask, Role: start.Role,
		Claim: token, Entry: start.Entry, Commit: pendingHead, Verdict: "pass", Summary: report, HandoffRecord: report,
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
