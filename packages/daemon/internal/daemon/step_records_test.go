package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testrollback"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	stepRecordsHead   = "5e7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f90"
	stepRecordsBase   = "4e6f10c5a1b2c3d4e5f60718293a4b5c6d7e8f90"
	stepRecordsPerson = "a-person"
	stepRecordsModel  = "stand-in/model"
	stepRecordsWait   = 2 * time.Minute
)

var stepRecordsTen = []stepWant{
	{kind: "step", step: 1, attempt: 1, role: "planner", typ: "planning", result: "passed"},
	{kind: "step", step: 2, attempt: 1, role: "implementer", typ: "implementation", result: "passed"},
	{kind: "step", step: 2, attempt: 2, role: "implementer", typ: "implementation", result: "passed"},
	{kind: "step", step: 3, attempt: 1, role: "tester", typ: "testing", result: "passed"},
	{kind: "step", step: 3, attempt: 2, role: "tester", typ: "testing", result: "passed"},
	{kind: "step", step: 4, attempt: 1, role: "reviewer", typ: "review", result: "failed", returnedTo: new(2)},
	{kind: "step", step: 4, attempt: 2, role: "reviewer", typ: "review", result: "passed"},
	{kind: "step", step: 5, attempt: 1, role: "acceptance", typ: "review", result: "passed"},
	{kind: "merge", step: 0, attempt: 1, role: "merger", result: "passed"},
	{kind: "retro", step: 0, attempt: 1, role: "implementer", result: "passed"},
}

func TestTheReadOfAnIssueListsEachStepThatRan(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
	r.test()
	r.review("CHANGES_REQUESTED", phase.Implementing)
	r.implement()
	r.test()
	r.review("APPROVED", phase.Accepting)
	into, rating := r.signOff(r.key), stepRecordsRating
	r.work(claim.RoleImplementer, "", retroCompletionIn(into, &rating), phase.Merging)
	r.merge()
	var read stepRecordsRead
	r.waitSteps("the ten records of the walk, the merge and the retro started together", func(got stepRecordsRead) error {
		read = got
		if err := stepsHold(got, stepRecordsTen); err != nil {
			return err
		}
		return besideTheMerge(got, stepRecordsRating)
	})
	failed := read.find("step", 4, 1)

	t.Run("control", func(t *testing.T) {
		r.deleteNode(failed.ID)
		read, err := r.readSteps()
		if err != nil {
			t.Fatalf("read the issue's steps after the delete: %v", err)
		}
		err = stepsHold(read, stepRecordsTen)
		if err == nil || !strings.Contains(err.Error(), "step 4 attempt 1") {
			t.Fatalf("the assertion over a read without the failed review's record = %v, want an error naming step 4 attempt 1", err)
		}
	})
}

var stepRecordsRating = record.PlanRating{Rating: 4, Reason: "The plan fit the work."}

func besideTheMerge(read stepRecordsRead, rating record.PlanRating) error {
	acceptance, merge, retro := read.find("step", 5, 1), read.find("merge", 0, 1), read.find("retro", 0, 1)
	for _, got := range []stepRecordRead{acceptance, merge, retro} {
		if got.StartedAt == nil || got.EndedAt == nil {
			return fmt.Errorf("the %s record of step %d started %v and ended %v, want both", got.Kind, got.Step, got.StartedAt, got.EndedAt)
		}
	}
	signedOff := acceptance.EndedAt.Truncate(time.Microsecond)
	switch {
	case !retro.EndedAt.After(*merge.StartedAt):
		return fmt.Errorf("the retro ended at %s, before the merge started at %s: the merge waited for the retro", retro.EndedAt, merge.StartedAt)
	case merge.StartedAt.Before(signedOff) || retro.StartedAt.Before(signedOff):
		return fmt.Errorf("the merge started at %s and the retro at %s, before the acceptance ended at %s", merge.StartedAt, retro.StartedAt, acceptance.EndedAt)
	case !retro.StartedAt.Before(*merge.EndedAt):
		return fmt.Errorf("the retro started at %s, once the merge had ended at %s, want it started beside the merge", retro.StartedAt, merge.EndedAt)
	case retro.Rating == nil || retro.RatingReason == nil || *retro.Rating != rating.Rating || *retro.RatingReason != rating.Reason:
		return fmt.Errorf("the retro's record names the rating %v with the reason %v, want %d %q", retro.Rating, retro.RatingReason, rating.Rating, rating.Reason)
	}
	return nil
}

func TestOnlyTheSignOffAndTheMergeWaitForDispatch(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
	r.test()
	r.dispatch.stop()
	r.review("APPROVED", phase.Accepting)
	architect := r.worker(claim.RoleArchitect)
	architect.ownTurn()
	status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(), "issue": r.key}, false)
	if status != http.StatusBadGateway || !strings.Contains(string(body), `"DISPATCH_FAILED"`) {
		t.Fatalf("the architect's sign-off of %s while Dispatch is stopped = %d %s, want 502 DISPATCH_FAILED", r.key, status, body)
	}
	if got := recordOf(t, r.st.Pool(), record.NewStore(), r.key).Phase; got != phase.Accepting {
		t.Fatalf("%s after the refused sign-off stands at %s, want accepting: nothing is recorded", r.key, got)
	}
	r.dispatch.start()
	r.accept()
	r.dispatch.stop()
	r.retro()

	t.Run("control", func(t *testing.T) {
		if unfinished := r.unfinishedRows(record.OutboxKindStepRecord); unfinished == 0 {
			t.Fatal("the outbox holds no unfinished step record of the issue while Dispatch is stopped: either Dispatch took each record (no outage) or the daemon wrote none")
		}
		if _, err := r.readSteps(); err == nil {
			t.Fatal("GET steps answered while Dispatch is stopped, so the walk rode through no outage")
		}
	})

	r.dispatch.start()
	r.merge()
	want := stepRecordsSeven
	within := fault.BackoffMost + outboxLease
	started := time.Now()
	if !testwait.Holds(within, time.Second, func() bool { got, err := r.readSteps(); return err == nil && stepsHold(got, want) == nil }) {
		got, err := r.readSteps()
		t.Fatalf("within %s of Dispatch's start the issue's steps read %+v (%v), and the assertion says: %v", within, got, err, stepsHold(got, want))
	}
	t.Logf("the seven records reached Dispatch %s after its start", time.Since(started).Round(time.Second))
}

func TestTheDaemonRestartsInTheMiddleOfAStep(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
	tester := r.worker(claim.RoleTester)
	tester.take()
	var started stepRecordsRead
	r.waitSteps("the start of testing", func(got stepRecordsRead) error {
		started = got
		if found := got.find("step", 3, 1); found.ID == "" || found.StartedAt == nil {
			return errors.New("no started record of step 3 attempt 1")
		}
		return nil
	})
	r.restart()
	tester.ownTurn()
	r.finish(tester, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	r.review("APPROVED", phase.Accepting)
	r.accept()
	r.retro()
	r.merge()
	var read stepRecordsRead
	r.waitSteps("the seven records of the walk across the restart", func(got stepRecordsRead) error { read = got; return stepsHold(got, stepRecordsSeven) })
	if before, after := started.find("step", 3, 1), read.find("step", 3, 1); before.ID != after.ID {
		t.Fatalf("the testing record read after the restart is %s, want the one its start wrote before it, %s", after.ID, before.ID)
	}
}

var stepRecordsSeven = []stepWant{
	{kind: "step", step: 1, attempt: 1, role: "planner", typ: "planning", result: "passed"},
	{kind: "step", step: 2, attempt: 1, role: "implementer", typ: "implementation", result: "passed"},
	{kind: "step", step: 3, attempt: 1, role: "tester", typ: "testing", result: "passed"},
	{kind: "step", step: 4, attempt: 1, role: "reviewer", typ: "review", result: "passed"},
	{kind: "step", step: 5, attempt: 1, role: "acceptance", typ: "review", result: "passed"},
	{kind: "merge", step: 0, attempt: 1, role: "merger", result: "passed"},
	{kind: "retro", step: 0, attempt: 1, role: "implementer", result: "passed"},
}

func TestARollbackAndItsRollForwardKeepEveryRecordOfTheWalk(t *testing.T) {
	t.Parallel()
	r := seedPredecessorStepWalk(t)

	starts := r.storeRows(stepRecordsStartRows)
	var stepRows, otherRows int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) filter (where kind = $1), count(*) filter (where kind <> $1) from outbox`,
		string(record.OutboxKindStepRecord)).Scan(&stepRows, &otherRows); err != nil {
		t.Fatalf("count the outbox's rows: %v", err)
	}
	if stepRows == 0 || otherRows == 0 || !slices.ContainsFunc(starts, func(row string) bool {
		return strings.Contains(row, `"place":2`) && strings.Contains(row, `"starts":2`) && strings.Contains(row, `"run":"open"`)
	}) {
		t.Fatalf("at the rollback the outbox holds %d step records and %d other rows and step_starts holds %q; want both kinds of row unsent and implementing's second start open, or the way back runs over nothing it could lose",
			stepRows, otherRows, starts)
	}
	var tasks int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from plan_tasks where issue = $1`, r.key).Scan(&tasks); err != nil || tasks != 1 {
		t.Fatalf("at the rollback %s holds %d plan tasks (%v), want its one task default: a way back that drops nothing proves nothing", r.key, tasks, err)
	}
	starts = r.rollBackAboveTheStepKey(starts)
	expectedStarts := stepStartRows(t, starts)
	queuedRows := r.storeRows(stepRecordsOutboxRows)
	r.rollBackStepKey()
	r.rollBackStepRecords()
	var rolledBackAt time.Time
	if err := r.st.Pool().QueryRow(context.Background(), `select taken_at from step_starts_rollback where issue = $1`, r.key).Scan(&rolledBackAt); err != nil {
		t.Fatalf("read the moment the way back kept for %s: %v", r.key, err)
	}
	if after := r.storeRows(stepRecordsOutboxRows); !slices.Equal(after, queuedRows) {
		t.Fatalf("the way back changed the outbox:\nbefore %q\nafter  %q", queuedRows, after)
	}
	afterStarts := stepStartRows(t, r.storeRows(stepRecordsStartRows))
	for i, row := range afterStarts {
		for _, key := range []string{"start_commit", "end_commit"} {
			if _, present := row[key]; present {
				t.Fatalf("start %d still holds %s after the step-commits way back: %+v", i, key, row)
			}
		}
		start, ok := row["record"].(map[string]any)
		if !ok {
			t.Fatalf("start %d holds no start record after the step-commits way back: %+v", i, row)
		}
		for _, key := range []string{"startCommit", "endCommit"} {
			if _, present := start[key]; present {
				t.Fatalf("start %d still holds record.%s after the step-commits way back: %+v", i, key, row)
			}
		}
	}
	if !reflect.DeepEqual(afterStarts, expectedStarts) {
		t.Fatalf("the way back changed step_starts beyond its four commit fields:\nwant %+v\nafter %+v", expectedStarts, afterStarts)
	}

	earlierTester := func() record.PhaseRow {
		t.Helper()
		var row record.PhaseRow
		if err := r.st.Pool().QueryRow(t.Context(), `select claim, handoff_commit, handoff_record, handoff_version, verdict,
			summary, decision, completed_at, pass, entry, coalesce(entry_raised_at, '0001-01-01 00:00:00+00')
			from phases where issue = $1 and role = 'tester'`, r.key).
			Scan(&row.Claim, &row.HandoffCommit, &row.HandoffRecord, &row.HandoffVersion, &row.Verdict,
				&row.Summary, &row.Decision, &row.CompletedAt, &row.Pass, &row.Entry, &row.EntryRaisedAt); err != nil {
			t.Fatal(err)
		}
		return row
	}
	testerRow := earlierTester()
	if testerRow.CompletedAt.IsZero() || testerRow.HandoffRecord == "" {
		t.Fatalf("at the rollback the tester's row is %+v, want its first round completed: a clear of nothing proves nothing", testerRow)
	}
	earlierStart := time.Now().UTC().Truncate(time.Millisecond)
	r.exec(`update issues set phase = 'testing' where key = $1`, r.key)
	r.exec(`update phases set handoff_commit = '', handoff_record = '', handoff_version = 0, verdict = '', summary = '', decision = null,
		completed_at = $3, entry = entry + 1, entry_raised_at = $2 where issue = $1 and role = 'tester'`, r.key, earlierStart, time.Time{})
	if got := earlierTester(); got.HandoffCommit != "" || got.HandoffRecord != "" || got.HandoffVersion != 0 ||
		got.Verdict != "" || got.Summary != "" || got.Decision != nil || !got.CompletedAt.IsZero() ||
		got.Claim != testerRow.Claim || got.Pass != testerRow.Pass ||
		got.Entry != testerRow.Entry+1 || !got.EntryRaisedAt.Equal(earlierStart) {
		t.Fatalf("the tester's row the earlier release moved into testing is %+v, want its last round's handoff cleared and its entry raised at %s, the rest of %+v kept",
			got, earlierStart, testerRow)
	}
	r.rollBackHandoffReport()
	r.rollBackPlanRoles()
	r.rollBackOwnersPlans()
	var left *string
	if err := r.st.Pool().QueryRow(context.Background(), `select to_regclass('plan_tasks')::text`).Scan(&left); err != nil || left != nil {
		t.Fatalf("after the way back of the owner's plan the store holds the table %v (%v), want none", left, err)
	}
	ctx := t.Context()
	if _, err := r.st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward the predecessor's store: %v", err)
	}
	if err := r.st.Pool().QueryRow(context.Background(), `select to_regclass('outbox_kinds')::text`).Scan(&left); err != nil || left != nil {
		t.Fatalf("after reapplication the retired SQL kind catalog is %v (%v), want no table: kinds come from the decoder's constants", left, err)
	}
	if stage, err := store.ReadTaskWorkflowImport(ctx, r.st.Pool(), r.key); err != nil || stage.ID == "" {
		t.Fatalf("the roll-forward did not stage the old workflow: %+v, %v", stage, err)
	}
	runner := &outbox{dispatch: typedPlanDispatchClient(t, r.cfg)}
	want := []stepWant{
		{kind: "step", step: 1, attempt: 1, role: "planner", typ: "planning", result: "passed"},
		{kind: "step", step: 2, attempt: 1, role: "implementer", typ: "implementation", result: "passed"},
		{kind: "step", step: 2, attempt: 2, role: "implementer", typ: "implementation", result: "stopped",
			owner: &stepOwner{agent: string(r.token(claim.RoleImplementer))}},
		{kind: "step", step: 3, attempt: 1, role: "tester", typ: "testing", result: "passed"},
		{kind: "step", step: 4, attempt: 1, role: "reviewer", typ: "review", result: "failed"},
	}
	rows := r.storeRows(`select payload::text from outbox where kind = 'step_record' order by id`)
	if len(rows) != len(want) {
		t.Fatalf("rollback left %d queued records, want %d: %q", len(rows), len(want), rows)
	}
	for _, payload := range rows {
		var rec record.StepRecord
		if err := json.Unmarshal([]byte(payload), &rec); err != nil {
			t.Fatal(err)
		}
		if err := runner.publishStepRecord(ctx, record.OutboxRow{Issue: r.key}, rec); err != nil {
			t.Fatal(err)
		}
	}
	read, err := r.readSteps()
	if err != nil {
		t.Fatal(err)
	}
	if err := stepsHold(read, want); err != nil {
		t.Fatal(err)
	}
	id := workflow.StepID(r.key, 1, record.StepPlace{Task: "default", Kind: "step", Place: 2}, 2)
	if ended := read.find("step", 2, 2); ended.ID != id || ended.EndedAt == nil || !ended.EndedAt.Equal(rolledBackAt) {
		t.Fatalf("the implementer's run open at rollback reads %+v, want %s stopped at %s", ended, id, rolledBackAt)
	}
	var run string
	if err := r.st.Pool().QueryRow(ctx, `select run from retained_runs where issue = $1 and task = 'default' and kind = 'step' and place = 3
		order by starts desc limit 1`, r.key).Scan(&run); err != nil || run != "uncounted" {
		t.Fatalf("roll-forward marked the earlier tester entry %q, %v, want uncounted", run, err)
	}
	if got := read.find("step", 3, 2); got.ID != "" {
		t.Fatalf("the roll-forward published a counted record for the earlier tester entry: %+v", got)
	}
}

func seedPredecessorStepWalk(t *testing.T) *stepRecordsRig {
	t.Helper()
	ctx := t.Context()
	r := newHistoricalStepReader(t)
	st, err := testpg.OpenStore(ctx, testdb.Database(t, "legion_step_walk_predecessor"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	r.st, r.records = st, record.NewStore()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	cutover := r.migrationEnding("_task_workflow_imports.up.sql")
	applyMigrationsByHand(t, st, slices.DeleteFunc(all, func(m migrations.Migration) bool { return m.Version >= cutover.Version }))
	issue := record.Issue{Key: r.key, Tree: r.key, Project: r.cfg.Project, Title: "The predecessor's walk",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: r.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo}
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := putPreEntryIssue(ctx, tx, issue); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: r.key, Generation: 1, Source: record.PlanSourceDefault, GivenAt: at}
		steps := slices.Clone(record.TodaysSteps)
		for i := range steps {
			steps[i].Issue, steps[i].Generation = r.key, 1
		}
		branch := claim.IssueBranch(r.key)
		task := record.PlanTask{Issue: r.key, Generation: 1, Task: "default", State: record.TaskRunning, Branch: branch,
			StepsByDefault: true, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
		if err := putLegacyPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		for _, prior := range []struct {
			place  int
			starts int64
			role   claim.Role
			result string
		}{
			{1, 1, claim.RolePlanner, "passed"},
			{2, 1, claim.RoleImplementer, "passed"},
			{3, 1, claim.RoleTester, "passed"},
			{4, 1, claim.RoleReviewer, "failed"},
			{2, 2, claim.RoleImplementer, ""},
		} {
			started := at.Add(time.Duration(prior.place+int(prior.starts)) * time.Minute)
			run := legacyStepRun{Step: steps[prior.place-1], Claim: r.token(prior.role), Starts: prior.starts,
				StartedAt: started, Mark: record.RunOpen, StartCommit: stepRecordsHead}
			if prior.result != "" {
				run.Mark, run.EndCommit = record.RunEnded, stepRecordsHead
				run.Session, run.Model = "ses-"+string(prior.role), stepRecordsModel
			}
			if err := putLegacyStepRun(ctx, tx, version, branch, run); err != nil {
				return err
			}
			if prior.result == "" {
				continue
			}
			id := workflow.StepID(r.key, 1, record.StepPlace{Task: "default", Kind: "step", Place: prior.place}, prior.starts)
			end := started.Add(time.Minute)
			if _, err := tx.Exec(ctx, `update step_starts set record = record || jsonb_build_object('ended_at', $3::timestamptz, 'result', $4::text)
				where issue = $1 and record->>'id' = $2`, r.key, id, end, prior.result); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				select 'step_record', issue, record, 0, now(), '' from step_starts where issue = $1 and record->>'id' = $2`, r.key, id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', $1, '{"op":"start","role":"implementer","generation":1}', 0, now(), '')`, r.key); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, completed_at, handoff_record)
			values ($1, 'tester', $2, '', '', $3, 'old-test-report')`, r.key, string(r.token(claim.RoleTester)), at.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatalf("seed the released predecessor's walk: %v", err)
	}
	return r
}

const (
	stepRecordsOutboxRows   = `select row_to_json(o)::text from outbox o order by id`
	stepRecordsStartRows    = `select row_to_json(s)::text from step_starts s order by issue, task, kind, place, starts`
	stepRecordsStartColumns = `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'step_starts' order by column_name`
)

func stepStartRows(t *testing.T, rows []string) []map[string]any {
	t.Helper()
	starts := make([]map[string]any, len(rows))
	for i, row := range rows {
		decoder := json.NewDecoder(strings.NewReader(row))
		decoder.UseNumber()
		if err := decoder.Decode(&starts[i]); err != nil {
			t.Fatalf("decode step_starts row %d: %v", i, err)
		}
	}
	return starts
}

func (r *stepRecordsRig) storeRows(query string) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), query)
	if err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	return all
}

func (r *stepRecordsRig) exec(statement string, args ...any) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), statement, args...); err != nil {
		r.t.Fatalf("%s: %v", statement, err)
	}
}

func (r *stepRecordsRig) phaseOf(role claim.Role) record.PhaseRow {
	r.t.Helper()
	ctx := context.Background()
	var rows []record.PhaseRow
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = r.records.Phases(ctx, tx, r.key)
		return err
	}); err != nil {
		r.t.Fatalf("read the phases of %s: %v", r.key, err)
	}
	for _, row := range rows {
		if row.Role == role {
			return row
		}
	}
	r.t.Fatalf("%s has no phases row of %s", r.key, role)
	return record.PhaseRow{}
}

func (r *stepRecordsRig) rollBackStepRecords() {
	r.t.Helper()
	block, err := migrations.WayBack(migrations.StepRecordsRollForward)
	if err != nil {
		r.t.Fatalf("read the way back of the roll forward: %v", err)
	}
	r.exec(block)
}

const handoffReportMigration = "_phase_handoff_report.up.sql"

func (r *stepRecordsRig) rollBackHandoffReport() {
	r.t.Helper()
	r.exec(wayBackOf(r.t, handoffReportMigration))
}

func (r *stepRecordsRig) rollBackPlanRoles() {
	r.t.Helper()
	r.exec(wayBackOf(r.t, planRolesMigration))
}

func (r *stepRecordsRig) rollBackAboveTheStepKey(starts []string) []string {
	r.t.Helper()
	stepKey := r.migrationEnding(phaseStepKeyMigration)
	commits, runs := wayBackOf(r.t, "_step_commits.up.sql"), wayBackOf(r.t, "_step_runs.up.sql")
	columns := r.storeRows(stepRecordsStartColumns)
	apply := func(block string) error {
		before := starts
		var withoutCommits []map[string]any
		if block == commits {
			withoutCommits = stepStartRows(r.t, before)
			for i, row := range withoutCommits {
				for _, key := range []string{"start_commit", "end_commit"} {
					if _, present := row[key]; !present {
						r.t.Fatalf("start %d lacks %s before the step-commits way back: %s", i, key, before[i])
					}
					delete(row, key)
				}
				start, ok := row["record"].(map[string]any)
				if !ok {
					r.t.Fatalf("start %d holds no kept record: %s", i, before[i])
				}
				if _, present := start["startCommit"]; !present {
					r.t.Fatalf("start %d lacks record.startCommit before its way back: %s", i, before[i])
				}
				delete(start, "startCommit")
				delete(start, "endCommit")
			}
		}
		if block == runs {
			if got, want := r.storeRows(`select version::text from schema_version
				where version in (20261210084214, 20261209072212, 20261208231848, 20261207052831, 20261208143936)
				order by version`), []string{"20261207052831"}; !slices.Equal(got, want) {
				r.t.Fatalf("before folding runs the selected versions are %v, want %v: the fresh fixture applied step commits after step runs, so commits are already undone", got, want)
			}
		}
		if _, err := r.st.Pool().Exec(context.Background(), block); err != nil {
			return err
		}
		afterColumns, after := r.storeRows(stepRecordsStartColumns), r.storeRows(stepRecordsStartRows)
		if block == commits && !reflect.DeepEqual(stepStartRows(r.t, after), withoutCommits) {
			r.t.Fatalf("the step-commits way back changed more than its four commit fields:\nwant %+v\nafter %q", withoutCommits, after)
		}
		if block == runs && (len(after) == 0 || len(after) >= len(before)) {
			r.t.Fatalf("the step runs' way back left step_starts %q of %q, want one row per place, fewer than the runs", after, before)
		}
		if !slices.Equal(afterColumns, columns) {
			columns, starts = afterColumns, after
			return nil
		}
		if !slices.Equal(after, starts) {
			return fmt.Errorf("the block changed step_starts and none of its columns:\n%s\nbefore %q\nafter  %q", block, starts, after)
		}
		return nil
	}
	roles, handoffReport := wayBackOf(r.t, planRolesMigration), wayBackOf(r.t, handoffReportMigration)
	cutover := r.migrationEnding("_task_workflow_imports.up.sql")
	testrollback.Run(r.t, stepKey.Version, cutover.Version-1, []string{r.cfg.Project}, func(block string) error {
		if block == roles || block == handoffReport {
			return nil
		}
		return apply(block)
	})
	return starts
}

func (r *stepRecordsRig) rollBackStepKey() {
	r.t.Helper()
	r.exec(wayBackOf(r.t, phaseStepKeyMigration))
}

func (r *stepRecordsRig) rollBackOwnersPlans() {
	r.t.Helper()
	for _, suffix := range []string{"_plan_step_together.up.sql", "_outbox_kinds.up.sql", "_task_copies.up.sql", "_plan_step_agent.up.sql", "_plan_earlier_givers.up.sql", inFlightPlanMigration} {
		r.exec(strings.ReplaceAll(wayBackOf(r.t, suffix), "<PROJECT>", r.cfg.Project))
	}
}

func (r *stepRecordsRig) migrationEnding(suffix string) migrations.Migration {
	r.t.Helper()
	all, err := migrations.All()
	if err != nil {
		r.t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return strings.HasSuffix(migration.Name, suffix) })
	if at < 0 {
		r.t.Fatalf("no embedded migration ends %s", suffix)
	}
	return all[at]
}

const phaseStepKeyMigration = "_phase_step_key.up.sql"

func TestAChildsAcceptanceRecordNamesItsOwnArchitect(t *testing.T) {
	t.Parallel()
	r := newHistoricalStepReader(t)
	runner := &outbox{dispatch: typedPlanDispatchClient(t, r.cfg)}
	for _, tc := range []struct {
		name    string
		session string
		model   string
	}{
		{name: "the child's own architect held its role", session: "session-of-child-architect", model: "stand-in/child-architect-second"},
		{name: "the child's own architect was never started"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var created createdIssue
			r.person(http.MethodPost, "/api/v1/issues", map[string]string{
				"project": r.cfg.Project, "title": tc.name, "parent": r.key,
			}, http.StatusCreated, &created)
			child := created.Key
			agent := r.tokenOf(child, claim.RoleArchitect)
			start := time.Now().UTC().Truncate(time.Microsecond)
			end := start.Add(time.Second)
			place := record.StepPlace{Task: "default", Kind: "step", Place: 5}
			id := workflow.StepID(child, 1, place, 1)
			row := record.OutboxRow{Issue: child, Kind: record.OutboxKindStepRecord}
			retained := record.StepRecord{
				ID: id, Task: place.Task, Step: place.Place, Kind: place.Kind, Role: "acceptance", Type: "review",
				Agent: string(agent), Generation: 1, StartedAt: &start, EndedAt: &end, Result: new("passed"),
			}
			if tc.session != "" {
				retained.Session, retained.Model = &tc.session, &tc.model
			}
			if before, err := r.readStepsOf(child); err != nil || before.find("step", 5, 1).ID != "" {
				t.Fatalf("the child already had an acceptance before its retained record arrived: %+v, %v", before, err)
			}
			if err := runner.publishStepRecord(t.Context(), row, retained); err != nil {
				t.Fatal(err)
			}
			read, err := r.readStepsOf(child)
			if err != nil {
				t.Fatal(err)
			}
			got := read.find("step", 5, 1)
			if got.ID != id || got.Role != "acceptance" || got.EndedAt == nil || got.Result != "passed" ||
				got.Agent != string(agent) || got.Agent == string(r.token(claim.RoleArchitect)) ||
				got.Session != tc.session || got.Model != tc.model {
				t.Fatalf("the child's retained acceptance = %+v, want %s by %s in session %q on model %q", got, id, agent, tc.session, tc.model)
			}
		})
	}
	if parent, err := r.readSteps(); err != nil || parent.find("step", 5, 1).ID != "" {
		t.Fatalf("the parent read includes its child's acceptance: %+v, %v", parent, err)
	}
}

func newHistoricalStepReader(t *testing.T) *stepRecordsRig {
	t.Helper()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	cfg := config.Config{Project: "SR" + randomSuffix(t)[:6], DispatchURL: board.base}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	r := &stepRecordsRig{liveProof: liveProof{t: t, cfg: cfg, project: project}, dispatch: board}
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": cfg.Project, "name": "Historical step records"}, http.StatusCreated, nil)
	var created createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": cfg.Project, "title": "Older step records"}, http.StatusCreated, &created)
	r.walkIssue = walkIssue{key: created.Key, title: "Older step records"}
	return r
}

func TestACompletionNamesTheModelItsStreamReadAheadOfIt(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	planner := r.worker(claim.RolePlanner)
	planner.model = "stand-in/planner-first"
	planner.take()
	req := api.HandoffCompleteRequest{Summary: "planned"}
	req.Report = r.report(planner.session, "plan")
	req.GrantID = planner.grant()
	if status, body := r.heldRequest(planner, "stand-in/planner-second", "/legion/v1/handoff/complete", req); status != http.StatusOK {
		t.Fatalf("the planner's completion = %d %s, want 200", status, body)
	}
	planner.endTurn()
	r.waitPhase(phase.Implementing)
	r.waitSteps("the end of planning", func(got stepRecordsRead) error {
		switch found := got.find("step", 1, 1); {
		case found.ID == "" || found.EndedAt == nil || found.Result != "passed":
			return fmt.Errorf("planning reads %+v, want it ended passed", found)
		case found.Session != planner.session || found.Model != "stand-in/planner-second":
			return fmt.Errorf("planning names session %q and model %q; want %q and the model that answered last, stand-in/planner-second",
				found.Session, found.Model, planner.session)
		}
		return nil
	})
}

func TestAnArchitectsMoveBackOutOfAcceptingNamesTheModelThatAnsweredLast(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	child, number := r.seedChildInReviewing()
	own := r.tokenOf(child, claim.RoleArchitect)
	if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{
		Token: own, Project: r.project, Tree: r.key, Issue: child, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the unfinished launch of %s's own architect: %v", child, err)
	}
	writePrompt(t, r.cfg, own)
	r.restart()
	architect := r.workerOf(child, claim.RoleArchitect)
	r.publishReview(number, "APPROVED")
	r.waitPhaseOf(child, phase.Accepting)
	architect.model = "stand-in/architect-first"
	architect.answer()
	architect.send(shimwire.AgentStart{})
	architect.waitState(supervise.StateWorking)
	grant := architect.grant()
	if status, body := r.heldRequest(architect, "stand-in/architect-second", "/legion/v1/phase/backward", map[string]any{
		"grantId": grant, "issue": child, "to": "implementing", "reason": "the acceptance found a gap",
	}); status != http.StatusOK {
		t.Fatalf("the move back of %s by its own architect = %d %s, want 200", child, status, body)
	}
	r.waitPhaseOf(child, phase.Implementing)
	r.waitStepsOf(child, "the acceptance the architect moved back", func(read stepRecordsRead) error {
		switch got := read.find("step", 5, 1); {
		case got.ID == "" || got.EndedAt == nil || got.Result != "failed" || got.ReturnedTo == nil || *got.ReturnedTo != 2:
			return fmt.Errorf("the acceptance of %s is %+v, want it ended failed, returned to step 2", child, got)
		case got.Agent != string(own) || got.Session != architect.session || got.Model != "stand-in/architect-second":
			return fmt.Errorf("the acceptance of %s names agent %q, session %q and model %q; want %s, %s and the model that answered last, stand-in/architect-second",
				child, got.Agent, got.Session, got.Model, own, architect.session)
		}
		return nil
	})
}

func (r *stepRecordsRig) heldRequest(c *stepClaimant, model, path string, body any) (int, []byte) {
	t := r.t
	t.Helper()
	held := &heldAnswer{token: c.token, model: model, reached: make(chan struct{}), release: make(chan struct{})}
	r.held.Store(held)
	release := sync.OnceFunc(func() {
		r.held.Store(nil)
		close(held.release)
	})
	t.Cleanup(release)
	c.model = model
	c.answer()
	select {
	case <-held.reached:
	case <-time.After(stepRecordsWait):
		t.Fatalf("the feed of %s never came to the answer of %s within %s", c.token, model, stepRecordsWait)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	replies, cancel := replyContext(t)
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(replies, http.MethodPost, r.d.base+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	for len(r.waits) > 0 {
		<-r.waits
	}
	type answer struct {
		status int
		body   []byte
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		defer cancel()
		response, err := r.d.client.Do(request)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer response.Body.Close()
		read, err := io.ReadAll(response.Body)
		answered <- answer{status: response.StatusCode, body: read, err: err}
	}()
	r.waited = false
	deadline := time.After(stepRecordsWait)
	for {
		select {
		case token := <-r.waits:
			if token == c.token {
				r.waited = true
				release()
			}
		case got := <-answered:
			release()
			if got.err != nil {
				t.Fatalf("POST %s: %v", path, got.err)
			}
			return got.status, got.body
		case <-deadline:
			t.Fatalf("POST %s for %s neither began its wait nor answered within %s", path, c.token, stepRecordsWait)
		}
	}
}

func (r *stepRecordsRig) seedChildInReviewing() (string, int) {
	r.t.Helper()
	number := r.number + 1
	return r.seedChildOn(number, "A child in the walk's tree"), number
}

func (r *stepRecordsRig) seedChildOn(number int, title string) string {
	t := r.t
	t.Helper()
	var created createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title}, http.StatusCreated, &created)
	parent := r.key
	ctx := context.Background()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: created.Key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Parent: &parent, Project: r.cfg.Project,
			Title: title, Phase: phase.Reviewing, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review",
			Rank: created.Rank, LastDispatchSeq: created.LastSeq, HandedOver: true,
		}, phase.Reviewing); err != nil {
			return err
		}
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: created.Key, Role: claim.RoleReviewer, Claim: "seeded-reviewer",
			HandoffCommit: stepRecordsHead, HandoffRecord: "review-1", HandoffVersion: 1, Summary: "reviewed"}); err != nil {
			return err
		}
		return r.records.PutPullRequest(ctx, tx, stepRecordsPullRequest(created.Key, number))
	}); err != nil {
		t.Fatalf("seed %s: %v", created.Key, err)
	}
	return created.Key
}

func TestAModelHoldingANulIsNotKept(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	planner := r.worker(claim.RolePlanner)
	planner.model = "stand-in/first"
	planner.answer()
	planner.model = "stand-in/mo\x00del"
	r.plan()
	r.waitSteps("the end of planning", func(got stepRecordsRead) error {
		switch found := got.find("step", 1, 1); {
		case found.ID == "" || found.EndedAt == nil || found.Result != "passed":
			return fmt.Errorf("planning reads %+v, want it ended passed", found)
		case found.Session != planner.session || found.Model != "":
			return fmt.Errorf("planning names session %q and model %q, want %q and no model", found.Session, found.Model, planner.session)
		}
		return nil
	})
}

func TestEachRecordNamesItsOwnAgentsSessionAndModel(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	planner := r.worker(claim.RolePlanner)
	planner.model = "stand-in/planner"
	planner.take()
	r.waitSteps("the start of planning", func(got stepRecordsRead) error {
		switch found := got.find("step", 1, 1); {
		case found.ID == "" || found.StartedAt == nil:
			return errors.New("no started record of planning")
		case found.Session != "" || found.Model != "":
			return fmt.Errorf("planning, still running, names session %q and model %q, want neither", found.Session, found.Model)
		}
		return nil
	})
	r.finish(planner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	answering := func(role claim.Role, model string) { r.worker(role).model = model }
	answering(claim.RoleImplementer, "stand-in/implementer")
	r.implement()
	answering(claim.RoleTester, "stand-in/tester")
	r.test()
	answering(claim.RoleReviewer, "stand-in/reviewer")
	r.review("CHANGES_REQUESTED", phase.Implementing)
	answering(claim.RoleImplementer, "stand-in/implementer-2")
	r.implement()
	answering(claim.RoleTester, "stand-in/tester-2")
	r.test()
	answering(claim.RoleReviewer, "stand-in/reviewer-2")
	r.review("APPROVED", phase.Accepting)
	answering(claim.RoleArchitect, "stand-in/architect")
	r.accept()
	answering(claim.RoleImplementer, "stand-in/implementer-3")
	r.retro()
	r.merge()

	own := func(role claim.Role, model string) *stepOwner {
		c := r.claims[r.token(role)]
		return &stepOwner{agent: string(c.token), session: c.session, model: model}
	}
	want := withOwners(t, stepRecordsTen,
		own(claim.RolePlanner, "stand-in/planner"),
		own(claim.RoleImplementer, "stand-in/implementer"),
		own(claim.RoleImplementer, "stand-in/implementer-2"),
		own(claim.RoleTester, "stand-in/tester"),
		own(claim.RoleTester, "stand-in/tester-2"),
		own(claim.RoleReviewer, "stand-in/reviewer"),
		own(claim.RoleReviewer, "stand-in/reviewer-2"),
		own(claim.RoleArchitect, "stand-in/architect"),
		&stepOwner{agent: string(r.token(claim.RoleMerger))},
		own(claim.RoleImplementer, "stand-in/implementer-3"),
	)
	r.waitSteps("the ten records of the walk, each its own agent's", func(got stepRecordsRead) error { return stepsHold(got, want) })
}
