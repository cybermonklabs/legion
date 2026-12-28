package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnObservedMergeDeliversWhileAnIndependentPassIsStillOwed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		lingers bool
	}{
		{name: "active tree"},
		{name: "lingering tree", lingers: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWaitRigOn(t, attestationPool(t), "")
			key, number, head, merge := waitRoot, waitRootNumber, headOne, waitRootMerge
			if tc.lingers {
				until := rig.now.Add(time.Hour)
				seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo,
					Tree: waitRoot, Project: "LEGION", Title: "root", Phase: phase.Done, Generation: waitGeneration,
					Status: "done", DispatchStatus: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
				rig.seedChild(waitChild, phase.Merging, "retro")
				key, number, head, merge = waitChild, waitChildNumber, headTwo, waitChildMerge
			} else {
				rig.seedRoot(phase.Merging, "retro")
			}
			issue := rig.issue(key)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), record.NewStore()
				began := waitMergedAt.Add(-time.Hour)
				if err := records.MarkRunStarted(ctx, tx, key, issue.Generation, issue.Tree, began, true); err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, key, issue.Generation, defaultTask, headEarlier); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into flow_runs (project, issue, began_at, began_by)
					values ($1, $2, $3, 'admission')`, issue.Project, key, began)
				return err
			})
			assertAttestationRun(t, rig.pool, key, issue.Generation)
			assertTask(t, tasksOf(t, rig.pool, rig.engine, key), defaultTask, record.TaskRunning, record.TaskPlace{Kind: record.PlaceMerge})

			fact := intake.PullRequestMerged{Repo: waitRepo, Number: number, Base: "main", HeadSHA: head, MergeSHA: merge, MergedAt: waitMergedAt}
			mustTake(t, "the observed merge", rig.fact(fact))
			deliveredAt := rig.now
			rig.entryStands(key, number, merge, head)
			requireVerifying := func(after string) {
				t.Helper()
				issue := rig.issue(key)
				task := tasksOf(t, rig.pool, rig.engine, key)[defaultTask]
				standing, _ := record.StandingOfTask(issue, task, []phase.Phase{phase.Merging})
				if task.State != record.TaskDone || task.Place != (record.TaskPlace{Kind: record.PlaceMerge}) ||
					!task.VerifyingOver || standing != phase.Verifying || task.PassedHead != headEarlier {
					t.Errorf("task %s after %s is %+v at %s, want the release-compatible merge row still verifying at implementation head %s",
						defaultTask, after, task, standing, headEarlier)
				}
			}
			requireVerifying("the observed merge")
			mustTake(t, "the same merge with a new delivery ID", rig.fact(fact))
			var delivered, firstDelivery int
			if err := rig.pool.QueryRow(t.Context(), `select count(*) filter (where delivered_at is not null),
				count(*) filter (where delivered_at = $3 and delivery_pr_repo = $4 and delivery_pr_number = $5)
				from flow_runs where project = $1 and issue = $2`, issue.Project, key, deliveredAt, fact.Repo, number).
				Scan(&delivered, &firstDelivery); err != nil {
				t.Fatalf("read the delivery of %s: %v", key, err)
			}
			if delivered != 1 || firstDelivery != 1 {
				t.Errorf("%s has %d deliveries, %d of %s#%d at the first observation; want one of that pull at that observation",
					key, delivered, firstDelivery, fact.Repo, number)
			}
			var passes int
			if err := rig.pool.QueryRow(t.Context(), `select count(*) from task_attestations where issue = $1 and generation = $2 and verdict = 'pass'`,
				key, int64(issue.Generation)).Scan(&passes); err != nil {
				t.Fatalf("read the task passes of %s: %v", key, err)
			}
			if passes != 0 {
				t.Errorf("the merge recorded %d task passes; want none", passes)
			}
			t.Logf("%s#%d recorded deliveries %d (%d at the first observation), task passes %d", fact.Repo, number, delivered, firstDelivery, passes)

			answer := answerOf(key, nil, passing("c-after", merge))
			mustTake(t, "the fresh read with the post-merge goal check passed", rig.runQueuedRead(key, answer))
			after := rig.issue(key)
			if doneWrites := rig.statusWrites(key, "done"); after.Phase != phase.Verifying || after.ClosedOnChecksAt != nil || doneWrites != 0 {
				t.Errorf("the checked-close read verified %s while an independent pass was still owed (phase %s, done writes %d)", key, after.Phase, doneWrites)
			}
			requireVerifying("the checked-close read")
			wait := rig.stored(key)
			if wait.Unread != nil {
				t.Errorf("the fresh post-merge goal check was left unread: %+v", wait.Unread)
			}
			if !slices.Equal(wait.IndependentPassesOwed, []string{defaultTask}) {
				t.Errorf("independent passes owed = %v, want only %s", wait.IndependentPassesOwed, defaultTask)
			}
			if after.Phase != phase.Verifying {
				return
			}
			document, err := record.CloseWaitDocument(after)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(document, defaultTask) {
				t.Errorf("the close wait does not name the missing independent pass of the delivered task:\n%s", document)
			}

			passAt := func(head string, attempt int) {
				t.Helper()
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return record.NewStore().PutAttestation(t.Context(), tx, record.Attestation{
						Issue: key, Generation: issue.Generation, Task: defaultTask, Attester: defaultTask,
						Position: 3, Entry: 1, Attempt: attempt, SourceHead: head, ReadHead: head, Verdict: "pass", Report: "independent-tester-report",
					})
				})
			}
			passAt(headEarlier, 1)
			rig.read(key, answer)
			if checked := rig.issue(key); checked.Phase != phase.Verifying || checked.ClosedOnChecksAt != nil {
				t.Fatalf("the read with a pass for recorded implementation head %s verified %s at %s after delivery of head %s", headEarlier, key, checked.Phase, head)
			}

			passAt(head, 2)
			rig.read(key, answer)
			closedOnChecks(t, rig, key)
			assertTask(t, tasksOf(t, rig.pool, rig.engine, key), defaultTask, record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
		})
	}
}
