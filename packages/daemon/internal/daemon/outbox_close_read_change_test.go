package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A close read queued before a production next change counts for that change when its read begins
// after the change started. After a bound production assessment passes, the executor's current
// generation lets passing after_merge checks end the change without a pull request.
func TestACloseReadQueuedBeforeAProductionChangeCountsForIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	since := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	readAt := since.Add(time.Hour)
	now := since.Add(2 * time.Minute)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		ProductionCheckRole: claim.RoleTester, Clock: func() time.Time { return now }}, quietLogger(), workflowtest.Core)
	issue := waitingIssue(t, since, record.StoredWait{Entered: since, EnteredGeneration: 4})
	issue.Phase, issue.Status = phase.Implementing, "in_progress"
	issue.Generation, issue.NextChange, issue.NextChanges = 4, 4, 1
	merge := record.Merge{Number: 70, Head: "1111111111111111111111111111111111111111",
		SHA: "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0", Base: "main", Repo: "acme/widgets", MergedAt: since}
	issue.NextChangeFollows, issue.NextChangeFollowsRepo = merge.Number, merge.Repo
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Implementing); err != nil {
			return err
		}
		if _, err := records.PutMergeSnapshot(ctx, tx, issue.Key, merge); err != nil {
			return err
		}
		_, err := records.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: 3,
			Kind: record.DefectKindProduction, Text: "The service failed after its merge.", Head: merge.SHA, ReportedAt: since, CarriedBy: 4})
		return err
	}); err != nil {
		t.Fatalf("store the merge and the production defect: %v", err)
	}
	const artifactID = "verification-208"
	blocks := []dispatch.DocumentBlock{{ID: "c-after", Type: "check", Attributes: map[string]string{"when": "after_merge"},
		Text: "The service answers after the merge."}}
	board := &closeReadBoard{
		outboxDispatch: &outboxDispatch{
			issue:    dispatch.Issue{Key: issue.Key, Status: issue.Status},
			approval: dispatch.Approval{IssueKey: issue.Key, State: "approved", LatestVersion: 1},
		},
		results: dispatch.IssueResults{Issue: issue.Key, VerificationArtifactID: artifactID, Checks: []dispatch.CheckBlock{{
			BlockID: "c-after", ArtifactID: artifactID, When: dispatch.CheckAfterMerge,
			ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: merge.SHA}},
			PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsYes},
		}}},
		approved: 1,
		blocks:   map[int][]dispatch.DocumentBlock{1: blocks},
	}
	runner := &outbox{log: quietLogger(), pool: pool, records: records, dispatch: board,
		handlers: []intake.Handler{engine}, now: func() time.Time { return readAt }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return readAt }}
	apply := func(id string, fact intake.Fact) {
		t.Helper()
		result, err := intake.ApplyFact(ctx, pool, "test", id, fact, engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply %s = %+v, %v", id, result, err)
		}
	}
	// A result requests the bound assessment only for a production-look check of the newest read.
	// That read is the preceding generation's, so it cannot end the change.
	apply("preceding-generation-read", intake.CloseChecksRead{Issue: issue.Key, Generation: 3, ReadAt: since.Add(time.Minute),
		Answer: &record.CheckReadAnswer{Results: board.results}})
	now = now.Add(time.Minute)
	apply("production-recovery-result", intake.DispatchResultChanged{Key: issue.Key, Seq: 1, ResultID: "result-pass",
		Check: "c-after", Verdict: "pass", Commit: merge.SHA})
	assessment := readProductionCheck(t, pool, records, issue.Key)
	current := storedIssueOf(t, ctx, pool, records, issue.Key)
	if !assessment.Open() || !assessment.Reassesses(*current) || assessment.Generation != 4 || !assessment.OpenedAt.After(since) {
		t.Fatalf("the recovery result opened %+v, want change 4's bound retained-merge assessment", assessment)
	}
	now = now.Add(time.Minute)
	apply("production-recovery-assessed", intake.CheckReport{Issue: issue.Key, Look: assessment.Looks, OpenedAt: assessment.OpenedAt,
		Verdict: "pass", Summary: "The service answers again at the retained merge."})
	now = readAt.Add(time.Minute)
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, issue.Key, record.CloseRead{Generation: 3}, since))
	err := runner.execute(ctx, row)
	runner.settle(ctx, row, err)
	if err != nil {
		t.Fatalf("run the close read queued before the change: %v", err)
	}

	got := storedIssueOf(t, ctx, pool, records, issue.Key)
	if got.NextChange != 0 || got.Phase != phase.Verifying {
		t.Fatalf("%s after the read has next change %d and phase %s, want no open next change and phase %s",
			issue.Key, got.NextChange, got.Phase, phase.Verifying)
	}
	var wait record.StoredWait
	if err := json.Unmarshal(got.CloseWait, &wait); err != nil {
		t.Fatalf("decode the stored wait of %s: %v", issue.Key, err)
	}
	if wait.Ended == nil || wait.Ended.Generation != 4 || wait.Ended.PullRequest != 0 {
		t.Fatalf("%s's stored change end = %+v, want generation 4 ended with pull request 0", issue.Key, wait.Ended)
	}

	var read *record.CheckRead
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		read, err = records.NewestCheckRead(ctx, tx, issue.Key)
		return err
	}); err != nil {
		t.Fatalf("read the stored checks of %s: %v", issue.Key, err)
	}
	if read == nil || read.Generation != 4 {
		t.Fatalf("%s's stored check read = %+v, want a read of generation 4 rather than queued generation 3", issue.Key, read)
	}
}

// A held next change whose last reported defect was withdrawn after its read was lost ends at the
// read that recovery, the controller's tick or the boot, queues for it, with the close_read executor
// running that row and applying its read as the row's own fact. A read that counts for no merge
// leaves the change held and queues its read again on the backoff; the fresh read at that row's
// time ends the change in verifying, its stopped task done, with no worker started. The workflow's
// rows of this case (TestANextChangeEndsWhenItsLastReasonIsWithdrawn) build the read in the test,
// so only this row fails where the executor finishes a row without applying its read.
func TestAWithdrawnHeldChangeEndsAtTheReadItsRecoveryQueued(t *testing.T) {
	t.Parallel()
	for _, entry := range []struct {
		name string
		fact intake.Fact
	}{
		{name: "tick", fact: intake.ControllerTick{}},
		{name: "boot", fact: intake.DaemonBooted{Boot: 1}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			since := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
			now := since.Add(2 * time.Minute)
			clock := func() time.Time { return now }
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Clock: clock}, quietLogger(), workflowtest.Core)
			issue := waitingIssue(t, since, record.StoredWait{Entered: since, EnteredGeneration: 4})
			issue.Phase, issue.Status, issue.DispatchStatus = phase.Held, "in_progress", "in_progress"
			issue.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped, Since: &since}
			issue.Generation, issue.NextChange, issue.NextChanges = 4, 4, 1
			merge := record.Merge{Number: 70, Head: "1111111111111111111111111111111111111111",
				SHA: "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0", Base: "main", Repo: "acme/widgets", MergedAt: since}
			issue.NextChangeFollows, issue.NextChangeFollowsRepo = merge.Number, merge.Repo
			architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
			defect := record.Defect{Issue: issue.Key, Generation: 3, Kind: record.DefectKindDefect, Text: "The page is blank after a save.",
				Role: claim.RoleMerger, Head: merge.SHA, ReportedAt: since, CarriedBy: 4}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
					return err
				}
				if _, err := records.PutMergeSnapshot(ctx, tx, issue.Key, merge); err != nil {
					return err
				}
				version := record.PlanVersion{Issue: issue.Key, Generation: 4, Version: 1, ArtifactID: "plan-208",
					Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: since}
				tasks := []record.PlanTask{{Issue: issue.Key, Generation: 4, Task: "a", PlanVersion: 1, BlockText: "Fix the widget.",
					State: record.TaskWaiting}}
				var steps []record.PlanStep
				for position, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
					steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: 4, Task: "a", Position: position + 1,
						Role: string(role), Type: record.BuiltinDeployment.Roles[string(role)].Type, Agent: claim.Agent(role)})
				}
				if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
					return err
				}
				if _, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Held); err != nil {
					return err
				}
				var err error
				defect.ID, err = records.PutDefect(ctx, tx, defect)
				return err
			}); err != nil {
				t.Fatalf("store the held change, its merge, its plan and its defect: %v", err)
			}
			const artifactID = "verification-208"
			const anotherMerge = "6666666666666666666666666666666666666666"
			resultsAt := func(mergeCommit string) dispatch.IssueResults {
				return dispatch.IssueResults{Issue: issue.Key, VerificationArtifactID: artifactID, Checks: []dispatch.CheckBlock{{
					BlockID: "c-after", ArtifactID: artifactID, When: dispatch.CheckAfterMerge,
					ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: mergeCommit}},
					PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsYes},
				}}}
			}
			board := &closeReadBoard{
				outboxDispatch: &outboxDispatch{
					issue:    dispatch.Issue{Key: issue.Key, Status: issue.Status},
					approval: dispatch.Approval{IssueKey: issue.Key, State: "approved", LatestVersion: 1},
				},
				approved: 1,
				blocks: map[int][]dispatch.DocumentBlock{1: {{ID: "c-after", Type: "check", Attributes: map[string]string{"when": "after_merge"},
					Text: "The service answers after the merge."}}},
			}
			// A check that names another merge than the recorded one makes the executor ask GitHub
			// whether that merge holds the recorded one (readMergeAncestry); diverged says it does
			// not, so the read counts for no merge.
			comparison := "/repos/" + merge.Repo + "/compare/" + merge.SHA + "..." + anotherMerge
			github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != comparison {
					githubtest.Unexpected(t, w, r)
					return
				}
				_, _ = w.Write([]byte(`{"status":"diverged"}`))
			}})
			runner := &outbox{log: quietLogger(), pool: pool, records: records, dispatch: board,
				handlers: []intake.Handler{engine}, now: clock, tokens: roleTokens{}, githubAPI: github, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock}
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				result, err := intake.ApplyFact(ctx, pool, "test", id, fact, engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("apply %s = %+v, %v", id, result, err)
				}
			}
			closeReads := func() []record.OutboxRow {
				t.Helper()
				rows, err := pool.Query(ctx, "select id, payload, attempts, next_at from outbox where issue = $1 and kind = 'close_read' order by id", issue.Key)
				if err != nil {
					t.Fatalf("read the close_read rows of %s: %v", issue.Key, err)
				}
				defer rows.Close()
				var reads []record.OutboxRow
				for rows.Next() {
					read := record.OutboxRow{Kind: record.OutboxKindCloseRead, Issue: issue.Key}
					if err := rows.Scan(&read.ID, &read.Payload, &read.Attempts, &read.NextAt); err != nil {
						t.Fatalf("scan a close_read row of %s: %v", issue.Key, err)
					}
					reads = append(reads, read)
				}
				if err := rows.Err(); err != nil {
					t.Fatalf("read the close_read rows of %s: %v", issue.Key, err)
				}
				return reads
			}
			run := func(read record.OutboxRow) {
				t.Helper()
				read.LeaseToken = leaseOutboxRow(t, pool, read.ID)
				err := runner.execute(ctx, read)
				runner.settle(ctx, read, err)
				if err != nil {
					t.Fatalf("run close_read row %d: %v", read.ID, err)
				}
			}
			heldAsSeeded := func(when string) {
				t.Helper()
				got := storedIssueOf(t, ctx, pool, records, issue.Key)
				if got.Phase != phase.Held || got.Generation != 4 || got.NextChange != 4 || got.NextChanges != 1 ||
					got.Hold == nil || got.Hold.From != phase.Implementing || got.Hold.Reason != record.HoldTaskStopped {
					t.Fatalf("%s %s stands in %s at generation %d with change %d of %d and hold %+v, want change 4 of 1 held from %s for its stopped task",
						issue.Key, when, got.Phase, got.Generation, got.NextChange, got.NextChanges, got.Hold, phase.Implementing)
				}
			}

			apply("withdrawal", intake.DefectWithdrawal{Issue: issue.Key, Defect: defect.ID, Reason: "same as the merged fix", By: architect})
			if _, err := pool.Exec(ctx, "delete from outbox where issue = $1 and kind = 'close_read'", issue.Key); err != nil {
				t.Fatalf("lose the read the withdrawal asked for: %v", err)
			}
			if reads := closeReads(); len(reads) != 0 {
				t.Fatalf("the close_read rows before recovery = %+v, want none", reads)
			}
			var currentReads int
			if err := pool.QueryRow(ctx, "select count(*) from close_reads where issue = $1 and generation = 4", issue.Key).Scan(&currentReads); err != nil {
				t.Fatalf("count the stored reads of %s at generation 4: %v", issue.Key, err)
			}
			if currentReads != 0 {
				t.Fatalf("%s holds %d stored reads of generation 4 before recovery, want none", issue.Key, currentReads)
			}
			heldAsSeeded("before recovery")

			var mark int64
			if err := pool.QueryRow(ctx, "select coalesce(max(id), 0) from outbox").Scan(&mark); err != nil {
				t.Fatalf("read the outbox mark: %v", err)
			}
			now = now.Add(time.Minute)
			apply("recovery", entry.fact)
			reads := closeReads()
			if len(reads) != 1 || reads[0].ID <= mark || reads[0].NextAt.After(now) {
				t.Fatalf("recovery left close_read rows %+v, want one new row above %d due by %s", reads, mark, now)
			}
			if payload, err := record.DecodeOutboxPayload(reads[0]); err != nil || payload != (record.CloseRead{Generation: 4}) {
				t.Fatalf("recovery's close_read row %d carries %+v, %v; want a read queued for generation 4", reads[0].ID, payload, err)
			}
			stale := reads[0]

			board.results = resultsAt(anotherMerge)
			run(stale)
			retries := closeReads()
			if len(retries) != 1 || retries[0].ID <= stale.ID || !retries[0].NextAt.After(now) {
				t.Fatalf("the close_read rows after the stale read = %+v, want one new row above %d due later than %s", retries, stale.ID, now)
			}
			heldAsSeeded("after the stale read")
			fresh := retries[0]

			now = fresh.NextAt
			board.results = resultsAt(merge.SHA)
			run(fresh)
			got := storedIssueOf(t, ctx, pool, records, issue.Key)
			if got.Phase != phase.Verifying || got.Status != "in_progress" || got.Generation != 4 || got.NextChange != 0 || got.Hold != nil {
				t.Fatalf("%s after the fresh read stands in %s with status %s at generation %d with change %d and hold %+v, want verifying with its shown in_progress status at generation 4 with no change or hold",
					issue.Key, got.Phase, got.Status, got.Generation, got.NextChange, got.Hold)
			}
			var stored *record.StoredPlan
			var read *record.CheckRead
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				if stored, err = records.Plan(ctx, tx, issue.Key, 4); err != nil {
					return err
				}
				read, err = records.NewestCheckRead(ctx, tx, issue.Key)
				return err
			}); err != nil {
				t.Fatalf("read the plan and the stored checks of %s: %v", issue.Key, err)
			}
			if stored == nil || len(stored.Tasks) != 1 || stored.Tasks[0].State != record.TaskDone {
				t.Fatalf("the plan of %s at generation 4 after the fresh read = %+v, want task a done", issue.Key, stored)
			}
			if read == nil || read.Generation != 4 {
				t.Fatalf("%s's newest stored read = %+v, want a read of generation 4", issue.Key, read)
			}
			events := []string{fmt.Sprintf("close-read:%s:%d:1", issue.Key, stale.ID), fmt.Sprintf("close-read:%s:%d:1", issue.Key, fresh.ID)}
			var applied int
			if err := pool.QueryRow(ctx, "select count(*) from processed_events where source = 'outbox' and event_id = any($1)", events).Scan(&applied); err != nil {
				t.Fatalf("count the applied reads of %s: %v", issue.Key, err)
			}
			if applied != len(events) {
				t.Fatalf("processed_events holds %d of %q, want both: each read applies as its own row's fact", applied, events)
			}
			var starts int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and id > $2`,
				issue.Key, mark).Scan(&starts); err != nil {
				t.Fatalf("count the worker starts of %s after recovery: %v", issue.Key, err)
			}
			if starts != 0 {
				t.Fatalf("%s's recovery and reads queued %d worker starts, want none", issue.Key, starts)
			}
		})
	}
}
