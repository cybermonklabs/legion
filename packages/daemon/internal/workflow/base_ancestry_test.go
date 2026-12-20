package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestATestersFailureOfWorkTheBaseHoldsRecordsADefectAndGoesOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		held bool
	}{
		{name: "the base holds head-m", held: true},
		{name: "control: the base does not hold head-m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "m", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-m", "test-m"}, state: record.TaskRunning, place: stepPlace(2)})
			const head = "1111111111111111111111111111111111111111"
			pr := f.pulls["m"]
			pr.HeadSHA = head
			seedPR(t, f.pool, pr)
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "m", head); err != nil {
					return err
				}
				return f.engine.store.SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "m", head, nil)
			})
			if tc.held {
				mustTake(t, "the base ancestry read", applyFactsRaw(t, f.pool, f.engine)("base-held", intake.PassedHeadOnBase{
					Issue: f.issue.Key, Generation: 1, Task: "m", Head: head, Repo: f.issue.Repo, Base: f.issue.DefaultBranch}))
			}
			deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleTester)
			fact := completedBy(t, f.issue.Key, claim.RoleTester, "test-m", "m", "fail")
			fact.Commit, fact.HandoffRecord = head, "m-failed"
			fact.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleTester).Entry.Entry
			result := completeRaw(t, f.pool, f.engine, "m-failed", fact)
			if result.Refusal != nil || result.Unspent {
				t.Fatalf("M's tester's failure of M = %+v (refusal %+v), want it taken", result, result.Refusal)
			}
			m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
			defects := openDefectsOf(t, f)
			if !tc.held {
				if m.State != record.TaskRunning || m.Place != stepPlace(1) || m.Counts.Pass != 1 || len(defects) != 0 {
					t.Fatalf("M after its tester's failure, the base not holding head-m, = %+v with defects %+v; want it back at its implementer, one pass counted, no defect",
						m, defects)
				}
				return
			}
			if m.Counts.Pass != 0 || m.Place == stepPlace(1) || m.Place == stepPlace(2) {
				t.Fatalf("M after its tester's failure of work the base holds = %+v, want it gone on past its tester, no pass counted", m)
			}
			if row := phaseRowOf(t, f.pool, claim.RoleTester); row.Verdict != "fail" || row.HandoffRecord != "m-failed" {
				t.Fatalf("the tester's recorded failure = %+v, want its fail verdict and report m-failed", row)
			}
			if len(defects) != 1 || defects[0].Role != claim.RoleTester || !strings.Contains(defects[0].Text, "task m") ||
				!strings.Contains(defects[0].Text, "m-failed") {
				t.Fatalf("the open defects = %+v, want one of the tester naming task m and holding its report m-failed", defects)
			}
		})
	}
}

func openDefectsOf(t *testing.T, f *attestationFixture) []record.Defect {
	t.Helper()
	var open []record.Defect
	seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
		open, err = f.engine.store.OpenDefects(t.Context(), tx, f.issue.Key)
		return err
	})
	return open
}

func TestABasePushQueuesTheReadOfThePassedHeadsItsBaseMayHold(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "m", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-m", "test-m"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "m", "head-m")
	})
	apply := applyFactsRaw(t, f.pool, f.engine)
	reads := func(what string, want int) {
		t.Helper()
		rows := issueOutboxOf(t, f.pool, f.issue.Key, "base_ancestry_read")
		if len(rows) != want {
			t.Fatalf("%s the outbox holds %d reads of the base, want %d", what, len(rows), want)
		}
		for _, row := range rows {
			if payload := strings.Join(strings.Fields(string(row.payload)), ""); payload != `{"generation":1}` {
				t.Fatalf("%s a read of the base carries %s, want generation 1", what, row.payload)
			}
		}
	}
	mustTake(t, "a push to another branch", apply("push-release", intake.BasePush{Repo: "sjawhar/legion", Branch: "release/v7.1", After: "release-1"}))
	mustTake(t, "a push to main of another repository", apply("push-other", intake.BasePush{Repo: "acme/widgets", Branch: "main", After: "other-1"}))
	reads("after the pushes to no base of M,", 0)
	mustTake(t, "a push to main", apply("push-main-1", intake.BasePush{Repo: "sjawhar/legion", Branch: "main", Before: "main-0", After: "main-1"}))
	reads("after the push to main,", 1)
	mustTake(t, "the push to main again", apply("push-main-1-again", intake.BasePush{Repo: "SJawhar/Legion", Branch: "main", Before: "main-0", After: "main-1"}))
	reads("after the push to main delivered again,", 1)

	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update plan_tasks set passed_head_on_base = 'head-m' where issue = $1 and generation = 1 and task = 'm'`, f.issue.Key)
		return err
	})
	if _, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`, f.issue.Key, "base_ancestry_read"); err != nil {
		t.Fatal(err)
	}
	mustTake(t, "a push to main once the base holds head-m", apply("push-main-2", intake.BasePush{Repo: "sjawhar/legion", Branch: "main", Before: "main-1", After: "main-2"}))
	reads("after a push to main once the base was read to hold head-m,", 0)
}
