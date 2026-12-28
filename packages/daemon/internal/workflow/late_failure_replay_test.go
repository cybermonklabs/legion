package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestALateFailureOfDeliveredWorkRecordsOneDefectOnReplay checks that a late failed review and its replays retain one defect and record no pass.
func TestALateFailureOfDeliveredWorkRecordsOneDefectOnReplay(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	f.useMergedFailureHead()
	a := f.pulls["a"]
	a.State = record.PullRequestMerged
	seedPR(t, f.pool, a)
	pr := f.pulls["c"]
	mustTake(t, "the rejection", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
		State: "changes_requested", CommitID: mergedFailureHead, HeadSHA: mergedFailureHead, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
	report := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-c", "c", "")
	report.Commit, report.HandoffRecord, report.Summary = mergedFailureHead, "review-report", "done"
	report.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer).Entry.Entry
	mustTake(t, "C's report", completeRaw(t, f.pool, f.engine, report.HandoffRecord, report))

	settles := 0
	settle := func() {
		t.Helper()
		settles++
		applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, fmt.Sprintf("settle:replay:%d", settles))
		})
	}
	for _, replay := range []string{"after the report", "after one replay", "after a second replay", "after a redelivery under a new key",
		"after a settle", "after a second settle"} {
		switch replay {
		case "after the report":
		case "after a redelivery under a new key":
			completeRaw(t, f.pool, f.engine, report.HandoffRecord+"-redelivered", report)
		case "after a settle", "after a second settle":
			settle()
		default:
			completeRaw(t, f.pool, f.engine, report.HandoffRecord, report)
		}
		var defects []record.Defect
		seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
			defects, err = record.NewStore().Defects(t.Context(), tx, f.issue.Key)
			return err
		})
		if len(defects) != 1 || defects[0].Kind != record.DefectKindDefect || defects[0].Role != claim.RoleReviewer ||
			defects[0].Head != mergedFailureHead || defects[0].Generation != 1 || !defects[0].Open() ||
			!strings.Contains(defects[0].Text, report.HandoffRecord) || !strings.Contains(defects[0].Text, report.Summary) {
			t.Errorf("%s: defects = %+v, want one open reviewer defect of generation 1 for %s from %s",
				replay, defects, mergedFailureHead, report.HandoffRecord)
		}
		notices := noticesOf(t, f.pool, f.issue.Key, "defect-reported")
		if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || !strings.Contains(notices[0].Reason, report.HandoffRecord) {
			t.Errorf("%s: defect-reported notices = %+v, want one to the architect identifying %s", replay, notices, report.HandoffRecord)
		}
		tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
		var passes int
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			evidence, err := record.NewStore().Attestations(t.Context(), tx, f.issue.Key, 1)
			for _, e := range evidence {
				if e.Task == "a" && e.Verdict == "pass" {
					passes++
				}
			}
			return err
		})
		t.Logf("%s: a is %s, c is %s at %+v; passes of a %d; issue in %s", replay, tasks["a"].State, tasks["c"].State,
			tasks["c"].Place, passes, issueAt(t, f.pool, f.issue.Key))
		if passes != 0 {
			t.Errorf("%s: the store holds %d passes of a: a failure is never counted as a pass", replay, passes)
		}
		if tasks["a"].State == record.TaskDone {
			t.Errorf("%s: a reads done on a failed check: no completion from a failure", replay)
		}
		if at := issueAt(t, f.pool, f.issue.Key); at == "done" {
			t.Errorf("%s: the issue reads done: a late failure verifies no close", replay)
		}
	}
}
