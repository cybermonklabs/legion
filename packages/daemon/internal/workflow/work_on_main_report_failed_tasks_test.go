package workflow

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A alone and implements nothing, joined at headOne; A passed at head-a, and the base holds
// head-a: every input C attests is on main, so the report alone decides C's step. Before C's
// reviewer reports, its row keeps no record of failed tasks (nil), the control, which no release
// writes. The reviewer then reports through the workflow core, and its row keeps the tasks the
// report named failed with the report (record.PhaseRow.FailedTasks): a fail naming A keeps [a] and
// records the defect of A's work on main; a pass naming none keeps the empty list, which a later
// fact reads as a report that named none, not as a row with no record.
//
// The fault it catches is a report's named failed tasks lost when its row is saved, so a later
// fact reads GitHub's failure evidence in their place.
func TestAReportKeepsTheFailedTasksItNamed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		verdict string
		failed  []string
		want    []string
	}{
		{name: "a fail naming a", verdict: "fail", failed: []string{"a"}, want: []string{"a"}},
		{name: "a pass naming none", verdict: "pass", want: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			pullC := f.pulls["c"]
			pullC.HeadSHA = headOne
			seedPR(t, f.pool, pullC)
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				stored, err := records.Plan(t.Context(), tx, f.issue.Key, 1)
				if err != nil {
					return err
				}
				inputs, _ := stored.JoinInputs("c")
				return records.SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "c", headOne, inputs)
			})
			seedPassedHeadOnBase(t, f, "a", "head-a")
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			if got := reviewerRowOf(t, f.pool, f.issue.Key, "c").FailedTasks; got != nil {
				t.Fatalf("control: before its report C's reviewer's row keeps the failed tasks %#v, want no record", got)
			}
			done := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-c", "c", tc.verdict)
			done.Commit, done.HandoffRecord, done.FailedTasks = headOne, "c-review", tc.failed
			done.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer).Entry.Entry
			mustTake(t, "C's reviewer's report", applyFactsRaw(t, f.pool, f.engine)("c-review", done))
			if got := reviewerRowOf(t, f.pool, f.issue.Key, "c").FailedTasks; got == nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("after its report C's reviewer's row keeps the failed tasks %#v, want %#v, the report's own", got, tc.want)
			}
			var texts []string
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				defects, err := record.NewStore().Defects(t.Context(), tx, f.issue.Key)
				for _, d := range defects {
					texts = append(texts, d.Text)
				}
				return err
			})
			if tc.verdict == "fail" {
				if len(texts) != 1 || !strings.Contains(texts[0], "failed task a, whose work is already on main") {
					t.Fatalf("the defects after the fail naming A are %q, want one of A's work on main", texts)
				}
			} else if len(texts) != 0 {
				t.Fatalf("the defects after the pass are %q, want none", texts)
			}
		})
	}
}
