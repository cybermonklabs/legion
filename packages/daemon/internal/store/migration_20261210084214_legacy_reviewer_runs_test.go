package store_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	// legacyReviewerRunsVersion is the version of the migration this file tests, so the test
	// migrates through everything before it whatever lands beside it.
	legacyReviewerRunsVersion = 20261210084214
	// legacyStepRunsVersion is the version of 20261207052831_step_runs, the migration that gives an
	// issue with no plan rows its plan of one task and stamps its phases rows with that task's steps:
	// the store is seeded as the release before that one left it, and that migration converts it.
	legacyStepRunsVersion = 20261207052831
)

// legacyReviewNow is the instant the state is read at and a start is made at.
var legacyReviewNow = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

// legacyReviewBefore is plain SQL, not a write of the daemon: issues with no plan rows as the
// release before 20261207052831_step_runs left them, each but the done root with the open
// pull request of its branch.
// Each reviewer's phases row is of no step, as that release kept it, with its entry and the moment
// it was raised.
//   - The unrecorded issue, in merging, its merger's run open: its reviewer's step ran and ended before the
//     daemon recorded the runs of steps, so no row of step_starts stands for it, and its row keeps
//     the decision of its round, approved, at entry 3.
//   - The standing issue, in reviewing, its implementer's run ended: its reviewer stands in its step, which
//     a release before the daemon recorded the runs of steps started, so no row stands for it, and
//     its row keeps the decision it posted, changes requested. That run is the daemon's boot's to
//     open (record.Store.OpenUncountedStep).
//   - The recorded issue, in merging, its merger's run open: its reviewer's run, recorded and ended, stands
//     at count 1, and its row keeps the decision of that run, approved, at entry 2.
//   - The undecided issue, in merging, its merger's run open: its reviewer's step ran before the daemon
//     recorded runs, and its row keeps entry 1 and no decision.
//   - The uncounted issue, in merging at generation 2, its merger's run of generation 2 open: its reviewer's
//     place holds the run of generation 1 a recording release counted at 2, which the roll forward
//     of a rollback below that release marked uncounted (20261117064152_step_starts_roll_forward),
//     since the release rolled back to re-admitted the issue and ran its reviewer again, counting no
//     start; its row keeps the decision of that later round, approved, at entry 5.
//   - The lingering member, in reviewing, of the done root's tree: its reviewer stands in its step with
//     no row, as the standing issue's does, and its row keeps the decision of its round, approved, at entry
//     2; but the done root lingers (issues.linger_until), so the boot's end rule holds that
//     step over and opens no run of it (workflow's runOverByStanding).
var legacyReviewBefore = []string{
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-301', 'LEGION-301', 'LEGION', 'merging', 'merging', 1, 'in_progress', 'A', 1),
		('LEGION-302', 'LEGION-302', 'LEGION', 'reviewing', 'reviewing', 1, 'in_progress', 'B', 1),
		('LEGION-303', 'LEGION-303', 'LEGION', 'merging', 'merging', 1, 'in_progress', 'C', 1),
		('LEGION-304', 'LEGION-304', 'LEGION', 'merging', 'merging', 1, 'in_progress', 'D', 1),
		('LEGION-305', 'LEGION-305', 'LEGION', 'merging', 'merging', 2, 'in_progress', 'E', 1),
		('LEGION-307', 'LEGION-308', 'LEGION', 'reviewing', 'reviewing', 1, 'in_progress', 'F', 1)`,
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until) values
		('LEGION-308', 'LEGION-308', 'LEGION', 'done', 'done', 1, 'done', 'G', 1, '2026-12-20T00:00:00Z')`,
	`insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record)
		select issue, 'default', kind, place, 1, agent, '2026-12-01T01:00:00Z', run,
			jsonb_build_object('id', md5(issue || kind || place)::uuid, 'task', 'default', 'kind', kind, 'step', place, 'agent', agent, 'generation', 1)
		from (values ('LEGION-301', 'merge', 0, 'legion-legion-legion-301-merger', 'open'),
			('LEGION-302', 'step', 2, 'legion-legion-legion-302-implementer', 'ended'),
			('LEGION-303', 'step', 4, 'legion-legion-legion-303-reviewer', 'ended'),
			('LEGION-303', 'merge', 0, 'legion-legion-legion-303-merger', 'open'),
			('LEGION-304', 'merge', 0, 'legion-legion-legion-304-merger', 'open')) s (issue, kind, place, agent, run)`,
	`insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record) values
		('LEGION-305', 'default', 'step', 4, 2, 'legion-legion-legion-305-reviewer', '2026-11-16T08:00:00Z', 'uncounted',
			'{"task": "default", "kind": "step", "step": 4, "agent": "legion-legion-legion-305-reviewer", "generation": 1}'),
		('LEGION-305', 'default', 'merge', 0, 1, 'legion-legion-legion-305-merger', '2026-11-19T09:00:00Z', 'open',
			'{"task": "default", "kind": "merge", "step": 0, "agent": "legion-legion-legion-305-merger", "generation": 2}')`,
	`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, pass, conflict_rounds, backward_moves, cap_told, entry, entry_task,
		entry_given_task, entry_given_entry, entry_given_generation, entry_from, entry_moved_back, entry_raised_at, decision, step_task, step_place) values
		('LEGION-301', 'reviewer', '', 'h1', 0, '', 0, 0, '{}', 0, 3, 'review it', 'the reviewer''s task', 3, 1, 'testing', false,
			'2026-11-16T09:00:00Z', '{"state": "approved", "head": "h1"}', '', 0),
		('LEGION-302', 'reviewer', '', '', 0, '', 0, 0, '{}', 0, 2, 'review it', '', 0, 0, 'testing', false,
			'2026-12-01T02:00:00Z', '{"state": "changes_requested", "head": "h2"}', '', 0),
		('LEGION-303', 'reviewer', '', 'h3', 0, '', 0, 0, '{}', 0, 2, 'review it', '', 0, 0, 'testing', false,
			'2026-12-01T00:30:00Z', '{"state": "approved", "head": "h3"}', '', 0),
		('LEGION-304', 'reviewer', '', '', 0, '', 0, 0, '{}', 0, 1, 'review it', '', 0, 0, 'testing', false,
			'2026-11-16T09:00:00Z', null, '', 0),
		('LEGION-305', 'reviewer', '', 'h5', 0, '', 0, 0, '{}', 0, 5, 'review it again', '', 0, 0, 'testing', false,
			'2026-11-18T10:00:00Z', '{"state": "approved", "head": "h5"}', '', 0),
		('LEGION-307', 'reviewer', '', 'h7', 0, '', 0, 0, '{}', 0, 2, 'review it', '', 0, 0, 'testing', false,
			'2026-11-16T09:30:00Z', '{"state": "approved", "head": "h7"}', '', 0)`,
	`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled, fix_attempts, blocked_attempts,
		check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head, required_workflows,
		required_workflows_head, mergeability, merge_state, base) values
		('LEGION-301', 'sjawhar/legion', 51, 'legion/LEGION-301', 'h1', now(), '[]', '[]', 0, 0, '[]',
		1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE', 'clean', 'main'),
		('LEGION-302', 'sjawhar/legion', 52, 'legion/LEGION-302', 'h2', now(), '[]', '[]', 0, 0, '[]',
		1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE', 'clean', 'main'),
		('LEGION-303', 'sjawhar/legion', 53, 'legion/LEGION-303', 'h3', now(), '[]', '[]', 0, 0, '[]',
		1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE', 'clean', 'main'),
		('LEGION-304', 'sjawhar/legion', 54, 'legion/LEGION-304', 'h4', now(), '[]', '[]', 0, 0, '[]',
		1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE', 'clean', 'main'),
		('LEGION-305', 'sjawhar/legion', 55, 'legion/LEGION-305', 'h5', now(), '[]', '[]', 0, 0, '[]',
		2, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE', 'clean', 'main'),
		('LEGION-307', 'sjawhar/legion', 57, 'legion/LEGION-307', 'h7', now(), '[]', '[]', 0, 0, '[]',
		1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE', 'clean', 'main')`,
}

// legacyRuns is every run of step_starts: its key, its claim, its role, its mark, its entry facts,
// its plan, its branch, its pull request, its moment, and whether it keeps the record its start
// built.
const legacyRuns = `select concat_ws(' ', issue, generation, task, kind, place, starts, claim, role, run, entry, quote_literal(entry_task),
	quote_literal(given_task), quote_literal(entry_from), entry_moved_back, quote_literal(plan_artifact), plan_version, branch,
	coalesce(pr_repo || '#' || pr_number, 'no-pull-request'),
	coalesce(to_char(started_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), 'no-moment'),
	case when record is null then 'unrecorded' else 'recorded' end)
	from step_starts order by issue, task, kind, place, starts`

// legacyStanding is where each issue and each task stands, and each row the outbox holds: what a
// migration that started a step, moved an issue or queued work would change.
const legacyStanding = `select concat_ws(' ', 'issue', key, generation, phase, coalesce(held_from, '-'), quote_literal(issue_state)) from issues
	union all select concat_ws(' ', 'task', issue, generation, task, state, running_kind, position, quote_literal(hold_reason)) from plan_tasks
	union all select concat_ws(' ', 'queued', kind, issue) from outbox
	order by 1`

// legacyVersionRows is how many rows of schema_version record the migration.
const legacyVersionRows = `select count(*)::text from schema_version where version = 20261210084214`

// errStartRolledBack is what nextReviewerStart's transaction returns, so the start it makes is
// rolled back.
var errStartRolledBack = errors.New("roll the reviewer's start back")

// legacyRows is each row query answers on st, as text, in the query's order.
func legacyRows(t *testing.T, st *store.Store, query string) []string {
	t.Helper()
	rows, err := st.Pool().Query(t.Context(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return all
}

// ended is runs, rows of legacyRuns, with the one that opens on run, the key, claim and role of an
// uncounted run, read as that run marked ended and nothing else of it changed: what the boot's open
// of the run such a row stands for, and this file's migration, leave of it. A run that no line
// opens so as uncounted fails the test.
func ended(t *testing.T, runs []string, run string) []string {
	t.Helper()
	at := slices.IndexFunc(runs, func(line string) bool { return strings.HasPrefix(line, run+" uncounted ") })
	if at < 0 {
		t.Fatalf("the runs %q hold no uncounted run %s", runs, run)
	}
	marked := slices.Clone(runs)
	marked[at] = run + " ended " + strings.TrimPrefix(runs[at], run+" uncounted ")
	return marked
}

// runsAStep says whether token, a claim, works a step of issue as the record reads it
// (record.RunsAStepOn): whether a run of issue that names it is not ended.
func runsAStep(t *testing.T, st *store.Store, token, issue string) bool {
	t.Helper()
	var runs bool
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		runs, err = record.RunsAStepOn(ctx, tx, token, issue)
		return err
	}); err != nil {
		t.Fatalf("read whether %s works a step of %s: %v", token, issue, err)
	}
	return runs
}

// openUncountedRuns runs the daemon's boot pass that opens each run no start of this release
// counted (workflow.Engine.OpenUncountedRuns) over st, in a transaction of its own, and answers how
// many runs it opened.
func openUncountedRuns(t *testing.T, st *store.Store) int {
	t.Helper()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "LEGION"}, nil, workflowtest.Core)
	var opened int
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		opened, err = engine.OpenUncountedRuns(ctx, tx)
		return err
	}); err != nil {
		t.Fatalf("open the uncounted runs: %v", err)
	}
	return opened
}

// nextReviewerStart is the count of starts that the next start of key's reviewing step, step 4 of
// its task default at generation, takes: the start the workflow's entry into reviewing makes
// (record.Store.StartRun), on the task the store holds, under the reviewer's claim, at
// legacyReviewNow, raising entry from testing, with the record such a start builds. It runs in a
// transaction that is rolled back, so the store keeps nothing of it.
func nextReviewerStart(t *testing.T, st *store.Store, key string, generation uint64, entry int64) int64 {
	t.Helper()
	var starts int64
	err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		task, err := recordtest.TaskOf(ctx, tx, records, key, generation, "default")
		if err != nil {
			return err
		}
		reviewer, err := claim.NewToken("legion", key, claim.RoleReviewer)
		if err != nil {
			return err
		}
		at := legacyReviewNow
		run, err := records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 4}, record.RunStart{
			Claim: reviewer, StartedAt: at, Entry: record.RunEntry{Entry: entry, Task: "Review it.", From: phase.Testing},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(claim.RoleReviewer),
					Type: "review", Agent: string(reviewer), Generation: ref.Generation(), StartedAt: &at}
			},
		})
		if err != nil {
			return err
		}
		starts = run.Ref.Starts()
		return errStartRolledBack
	})
	if !errors.Is(err, errStartRolledBack) {
		t.Fatalf("start %s's reviewing step: %v", key, err)
	}
	return starts
}

// reviewDecisions is the review decision the daemon's state serves for each of keys, read through
// projection.Project over st: on the issue's pull request, by key, and on each pull request of the
// issue's set, which the state serves with the task whose branch it is on
// (api.SetPullRequestView.Task), by key and "task" and that task, "task default" here; "-" where the
// state serves the issue no pull request of its own. A task the set names twice fails the read, so
// each key stands for one pull request.
func reviewDecisions(t *testing.T, st *store.Store, keys ...string) map[string]string {
	t.Helper()
	decisions := map[string]string{}
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		state, err := projection.Project(ctx, projection.Inputs{Tx: tx, Store: record.NewStore(), Project: "LEGION", Now: legacyReviewNow})
		if err != nil {
			return err
		}
		for _, key := range keys {
			view := state.Issues[key]
			decisions[key] = "-"
			if view.PullRequest != nil {
				decisions[key] = view.PullRequest.ReviewDecision
			}
			for _, pr := range view.PullRequests {
				of := key + " task " + pr.Task
				if _, twice := decisions[of]; twice {
					return fmt.Errorf("the state serves %s two pull requests of task %q", key, pr.Task)
				}
				decisions[of] = pr.ReviewDecision
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("project the state: %v", err)
	}
	return decisions
}

// reviewerEntryRuns is, for each of keys, the reviewer's run of the reviewing step, step 4 of task
// default, whose start raised the highest entry there, as the readers of a role's entry take it
// (record.Store.EntryRuns: an entry above 0, whatever the run's mark and generation), as its
// generation, its count of starts and its entry; "-" where no reviewer's run of that step raised
// one. A reader of the review decision that takes it from the reviewer's run alone, with no fallback
// to the phases rows, finds the decision only through such a run.
func reviewerEntryRuns(t *testing.T, st *store.Store, keys ...string) map[string]string {
	t.Helper()
	found := make(map[string]string, len(keys))
	for _, key := range keys {
		found[key] = "-"
	}
	reviewing := record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: 4}
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		runs, err := record.NewStore().EntryRuns(ctx, tx, keys)
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Role == claim.RoleReviewer && run.Ref.Place() == reviewing {
				found[run.Ref.Issue()] = fmt.Sprintf("generation %d count %d entry %d", run.Ref.Generation(), run.Ref.Starts(), run.Entry.Entry)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the reviewers' entry runs: %v", err)
	}
	return found
}

// 20261210084214 gives a reviewer's step that no start recorded the ended run the state reads its
// review decision through, so the state serves the decision the store keeps, after the upgrade,
// after the way back and after the roll forward. The store is the release before
// 20261207052831_step_runs's (legacyReviewBefore), which that migration converts: each issue gets
// its plan of one task, default, and each reviewer's row the stamp of that task's reviewing step,
// place 4. The fixture applies later migrations out of order so the current readers and StartRun
// have the columns they need, including the saved-start pull and draft fields, agent_wait_effect,
// branch_allocation and attests. It leaves the legacy reviewer runs for the migration under test
// to write.
// At the version before this one no reviewer's run of that step holds an entry
// (reviewerEntryRuns) for the unrecorded issue and the lingering member, whose reviewer's places hold no run,
// nor for the uncounted issue, whose reviewer's place holds only the uncounted run of generation 1, to which
// the fill gave entry 0; the recorded issue's run holds its entry. This release's state serves the three
// decisions even so, from the phases row of the reviewer's highest entry (record.TaskRowNow), but a
// reader that takes the decision from the reviewer's run alone finds none of them: the store's
// history holds no run for it. That is what this migration writes, and the control that the runs
// come from it.
//
// The migration writes three runs, ended, under the reviewer's own claim, with the row's entry facts
// and the moment its entry was raised, no pull request and no record: the unrecorded issue's at count 0, so
// the next start of its reviewing step, record.Store.StartRun on the stored task, still counts 1;
// the lingering member's at count 0, whose task stands in that step but whose tree's root lingers, so no boot
// opens it; and the uncounted issue's at generation 2 and count 3, one past the uncounted row, as the boot's
// open of that row's run counts it, so the next start there counts 4. It marks that issue's
// uncounted row ended, as that open does, keeping its key and count, so the reviewer's claim, which
// that row named working a step (record.RunsAStepOn), works none after it. Every other run stays as
// it stood, the recorded issue's run among them. It writes no run for the standing issue, whose task
// stands in that step in a tree that does not linger, which the daemon's boot opens, nor for
// the undecided issue, whose row holds no decision, and it moves no issue, changes no task and queues
// nothing. The way back, run twice, deletes the migration's version row and keeps the runs and the
// mark, and the state still serves the decisions; the roll forward applies the migration again and
// writes no second run.
//
// The faults it catches: a store left as 20261207052831_step_runs leaves it (the control); a
// backfill of the standing step (the condition `not (t.state in ('running', 'held') and ...)`
// dropped, under which the standing issue gets a run the boot would then never open); a lingering tree's
// standing step left with no run (the condition's `root.linger_until is not null` arm dropped,
// under which the lingering member gets none); a run for a row with no report (`p.decision is not null`
// dropped, under which the undecided issue gets one); a place whose only run is an earlier generation's
// uncounted one left as it was (the `latest.run = 'uncounted'` arm dropped, under which the uncounted issue
// gets no run of generation 2); a count 0 written below that uncounted row
// (`coalesce(latest.starts + 1, 0)` read as 0); the uncounted row left working a step (the update
// `superseded` dropped); and a way back that takes the runs away, under which the runs after it
// lack the three.
func TestTheLegacyReviewerRunsMigrationServesTheEarlierReviewDecision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := store.EmptyStore(t)
	store.MigrateThrough(t, st, legacyStepRunsVersion-1)
	for _, statement := range legacyReviewBefore {
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("seed the release before the step runs: %v", err)
		}
	}
	store.MigrateThrough(t, st, legacyReviewerRunsVersion-1)
	store.ApplyVersion(t, st, store.SavedStartPullVersion)
	store.ApplyVersion(t, st, store.PullRequestDraftVersion)
	store.ApplyVersion(t, st, store.CoreAgentWaitVersion)
	store.ApplyVersion(t, st, store.EndedUnmergedVersion)
	store.ApplyVersion(t, st, store.VerifyingOverVersion)
	store.ApplyVersion(t, st, store.FixedTaskBranchesVersion)
	store.ApplyVersion(t, st, store.PlanTaskAttestsVersion)
	store.ApplyVersion(t, st, store.CarriedTaskAttestationsVersion)
	store.ApplyVersion(t, st, store.AttestationBlockIdentityVersion)
	store.ApplyVersion(t, st, store.StartFreshVersion)
	store.ApplyVersion(t, st, store.SubWorkflowsVersion)
	store.ApplyVersion(t, st, store.TaskMergerDebtsVersion)
	store.ApplyVersion(t, st, store.SubOwnerTasksVersion)
	store.ApplyVersion(t, st, store.AuxiliaryAttestationRunsVersion)
	store.ApplyVersion(t, st, store.PlanNeedsRecordedVersion)
	store.ApplyVersion(t, st, store.TaskStartedBaseVersion)
	store.ApplyVersion(t, st, store.ReleasedForDeclaredWaitVersion)
	store.ApplyVersion(t, st, store.PlanTaskSkipsMergeVersion)

	keys := []string{"LEGION-301", "LEGION-303", "LEGION-305", "LEGION-307"}
	const reviewer305 = "legion-legion-legion-305-reviewer"
	runs, standing := legacyRows(t, st, legacyRuns), legacyRows(t, st, legacyStanding)
	if !runsAStep(t, st, reviewer305, "LEGION-305") {
		t.Fatalf("%s works no step of LEGION-305 before the migration, want the uncounted run of generation 1 to name it", reviewer305)
	}
	if got, want := reviewerEntryRuns(t, st, keys...), map[string]string{
		"LEGION-301": "-", "LEGION-303": "generation 1 count 1 entry 2", "LEGION-305": "-", "LEGION-307": "-",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the reviewers' entry runs of the reviewing step before the migration = %q, want %q: neither LEGION-301's, LEGION-305's nor LEGION-307's reviewer has a run of that step that holds an entry", got, want)
	}
	if got := nextReviewerStart(t, st, "LEGION-301", 1, 4); got != 1 {
		t.Fatalf("the next start of LEGION-301's reviewing step before the migration counts %d, want 1", got)
	}
	if got := nextReviewerStart(t, st, "LEGION-305", 2, 6); got != 3 {
		t.Fatalf("the next start of LEGION-305's reviewing step before the migration counts %d, want 3", got)
	}
	if got := legacyRows(t, st, legacyRuns); !reflect.DeepEqual(got, runs) {
		t.Fatalf("the runs after the rolled-back starts = %q, want them as they stood: %q", got, runs)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	want := append(ended(t, runs, "LEGION-305 1 default step 4 2 "+reviewer305+" reviewer"),
		"LEGION-301 1 default step 4 0 legion-legion-legion-301-reviewer reviewer ended 3 'review it' 'the reviewer''s task' 'testing' f '' 0 "+
			"legion/LEGION-301 no-pull-request 2026-11-16T09:00:00Z unrecorded",
		"LEGION-305 2 default step 4 3 "+reviewer305+" reviewer ended 5 'review it again' '' 'testing' f '' 0 "+
			"legion/LEGION-305 no-pull-request 2026-11-18T10:00:00Z unrecorded",
		"LEGION-307 1 default step 4 0 legion-legion-legion-307-reviewer reviewer ended 2 'review it' '' 'testing' f '' 0 "+
			"legion/LEGION-307 no-pull-request 2026-11-16T09:30:00Z unrecorded")
	slices.Sort(want)
	served := map[string]string{
		"LEGION-301": "approved", "LEGION-301 task default": "approved", "LEGION-303": "approved", "LEGION-303 task default": "approved",
		"LEGION-305": "approved", "LEGION-305 task default": "approved", "LEGION-307": "approved", "LEGION-307 task default": "approved",
	}
	assertServed := func(when string) {
		t.Helper()
		got := legacyRows(t, st, legacyRuns)
		slices.Sort(got)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("the runs %s = %q, want every run that stood as it stood, LEGION-305's uncounted one ended, and the three reviewers' runs beside them: %q",
				when, got, want)
		}
		if runsAStep(t, st, reviewer305, "LEGION-305") {
			t.Fatalf("%s works a step of LEGION-305 %s, want none: the run that named it is ended", reviewer305, when)
		}
		if got := legacyRows(t, st, legacyStanding); !reflect.DeepEqual(got, standing) {
			t.Fatalf("the issues, tasks and queued rows %s = %q, want them as they stood: %q", when, got, standing)
		}
		if got := nextReviewerStart(t, st, "LEGION-301", 1, 4); got != 1 {
			t.Fatalf("the next start of LEGION-301's reviewing step %s counts %d, want 1", when, got)
		}
		if got := nextReviewerStart(t, st, "LEGION-305", 2, 6); got != 4 {
			t.Fatalf("the next start of LEGION-305's reviewing step %s counts %d, want 4, one past the run the migration wrote", when, got)
		}
		if got := reviewDecisions(t, st, keys...); !reflect.DeepEqual(got, served) {
			t.Fatalf("the review decisions the state serves %s = %q, want %q", when, got, served)
		}
	}
	assertServed("after the migration")

	back, err := migrations.WayBack(legacyReviewerRunsVersion)
	if err != nil {
		t.Fatalf("read the way back: %v", err)
	}
	for run := range 2 {
		if _, err := st.Pool().Exec(ctx, back); err != nil {
			t.Fatalf("the way back, run %d: %v", run+1, err)
		}
	}
	if got := legacyRows(t, st, legacyVersionRows); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the version rows of the migration after the way back = %q, want none", got)
	}
	assertServed("after the way back")

	if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward = %d migrations, %v; want this one again", applied, err)
	}
	if got := legacyRows(t, st, legacyVersionRows); !reflect.DeepEqual(got, []string{"1"}) {
		t.Fatalf("the version rows of the migration after the roll forward = %q, want one", got)
	}
	assertServed("after the roll forward")
}

// A migrated run keeps a numbered reviewer's recorded claim. A decision without an entry and a
// reviewer's row stamped with an implementer's step name no reviewer run.
func TestTheLegacyReviewerRunsMigrationKeepsClaimsAndRejectsRowsWithoutReviewerEntries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := store.EmptyStore(t)
	store.MigrateThrough(t, st, legacyStepRunsVersion-1)
	for _, statement := range legacyReviewBefore {
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("seed the release before the step runs: %v", err)
		}
	}
	store.MigrateThrough(t, st, legacyReviewerRunsVersion-1)
	const numberedReviewer = "legion-legion-legion-301-reviewer-2"
	for _, row := range []struct {
		query string
		args  []any
	}{
		{`update phases set claim = $1 where issue = 'LEGION-301' and role = 'reviewer'`, []any{numberedReviewer}},
		{`update phases set entry = 0, decision = '{"state": "approved", "head": "h4"}'
			where issue = 'LEGION-304' and role = 'reviewer'`, nil},
		{`update phases set step_place = 2 where issue = 'LEGION-303' and role = 'reviewer'`, nil},
	} {
		tag, err := st.Pool().Exec(ctx, row.query, row.args...)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("seed the reviewer boundary (%s): %d rows, %v; want one", row.query, tag.RowsAffected(), err)
		}
	}
	if got := legacyRows(t, st, `select step_run_role('LEGION-303', 1, 'default', 'step', step_place)
		from phases where issue = 'LEGION-303' and role = 'reviewer'`); !reflect.DeepEqual(got, []string{"implementer"}) {
		t.Fatalf("LEGION-303's reviewer row is stamped with the roles %q, want the implementer's step", got)
	}
	const boundaryRuns = `select concat_ws(' ', issue, task, kind, place, starts, claim, role, run, entry)
		from step_starts where issue in ('LEGION-301', 'LEGION-303', 'LEGION-304') and kind = 'step'
		order by issue, place, starts`
	recorded := "LEGION-303 default step 4 1 legion-legion-legion-303-reviewer reviewer ended 2"
	if got := legacyRows(t, st, boundaryRuns); !reflect.DeepEqual(got, []string{recorded}) {
		t.Fatalf("the boundary runs before the migration = %q, want only the recorded reviewer run: %q", got, recorded)
	}
	store.MigrateThrough(t, st, legacyReviewerRunsVersion)
	if got, want := legacyRows(t, st, boundaryRuns), []string{
		"LEGION-301 default step 4 0 " + numberedReviewer + " reviewer ended 3",
		recorded,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the boundary runs after the migration = %q, want %q: keep the numbered claim, and add no run for an entry of zero or another role's step", got, want)
	}
}

// standingReviewerBefore is plain SQL, not a write of the daemon: one issue as the release before
// 20261207052831_step_runs left it after the roll forward of a rollback below the release that
// records each step, with no plan rows and the open pull request of its branch. The issue stands in
// reviewing at generation 2: the release rolled back to re-admitted it and started its reviewer
// again, counting no start, and the reviewer posted its decision, changes requested, at entry 4.
// Its reviewer's place holds only the run of generation 1 a recording release counted at 2, which
// the roll forward marked uncounted (20261117064152_step_starts_roll_forward).
var standingReviewerBefore = []string{
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-306', 'LEGION-306', 'LEGION', 'reviewing', 'reviewing', 2, 'in_progress', 'F', 1)`,
	`insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record) values
		('LEGION-306', 'default', 'step', 4, 2, 'legion-legion-legion-306-reviewer', '2026-11-16T08:00:00Z', 'uncounted',
			'{"task": "default", "kind": "step", "step": 4, "agent": "legion-legion-legion-306-reviewer", "generation": 1}')`,
	`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, pass, conflict_rounds, backward_moves, cap_told, entry, entry_task,
		entry_given_task, entry_given_entry, entry_given_generation, entry_from, entry_moved_back, entry_raised_at, decision, step_task, step_place) values
		('LEGION-306', 'reviewer', '', '', 0, '', 0, 0, '{}', 0, 4, 'review it again', '', 0, 0, 'testing', false,
			'2026-11-18T10:00:00Z', '{"state": "changes_requested", "head": "h6"}', '', 0)`,
	`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled, fix_attempts, blocked_attempts,
		check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head, required_workflows,
		required_workflows_head, mergeability, merge_state, base) values
		('LEGION-306', 'sjawhar/legion', 56, 'legion/LEGION-306', 'h6', now(), '[]', '[]', 0, 0, '[]',
		2, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE', 'clean', 'main')`,
}

// A reviewer that stands in its step at the upgrade, whose place holds only an earlier
// generation's uncounted run, keeps its review decision through the daemon's boot. The store is
// the release before 20261207052831_step_runs's (standingReviewerBefore), which the upgrade
// converts: the issue gets its plan of one task, default, running at its reviewing step, place 4,
// its reviewer's row that step's stamp, and its uncounted run of generation 1 entry 0, the fill's
// rule for a run of another generation. The upgrade, 20261210084214 among it, writes no run of a
// step a task stands in, so no reviewer's run of that step holds an entry (reviewerEntryRuns): this
// release's state serves the decision even so, from the phases row of the reviewer's highest entry
// (record.TaskRowNow), but a reader that takes it from the reviewer's run alone finds none. The
// boot's pass (workflow.Engine.OpenUncountedRuns) opens the run the uncounted row stands for
// (record.Store.OpenUncountedStep): at generation 2 and count 3, under the reviewer's claim and the
// moment its entry was raised, with the entry facts of the reviewer's row, since the uncounted row
// holds no entry of generation 2, and the record the boot builds. It marks the uncounted row ended
// and keeps its key and count, so the run that row counted keeps its reference, and the state then
// serves the decision. A second boot opens nothing.
//
// The fault it catches: the boot's open taking the uncounted row's own entry, 0, for a run of
// another generation (OpenUncountedStep's `case latest.task.generation == task.generation` read as
// every generation), under which the opened run holds entry 0, not the row's 4 the runs after the
// boot want, and a reader of the decision from the reviewer's run alone still finds none.
func TestTheBootGivesAStandingReviewerAfterAnEarlierGenerationsUncountedRunItsEntry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := store.EmptyStore(t)
	store.MigrateThrough(t, st, legacyStepRunsVersion-1)
	for _, statement := range standingReviewerBefore {
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("seed the release before the step runs: %v", err)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	const uncounted = "LEGION-306 1 default step 4 2 legion-legion-legion-306-reviewer reviewer"
	upgraded := legacyRows(t, st, legacyRuns)
	if want := []string{uncounted + " uncounted 0 '' '' '' f '' 0 legion/LEGION-306 no-pull-request 2026-11-16T08:00:00Z recorded"}; !reflect.DeepEqual(upgraded, want) {
		t.Fatalf("the runs after the upgrade = %q, want %q: the upgrade writes no run of a step a task stands in", upgraded, want)
	}
	if got, want := reviewerEntryRuns(t, st, "LEGION-306"), map[string]string{"LEGION-306": "-"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the reviewer's entry runs of the reviewing step before the boot = %q, want %q: the reviewer has no run of that step that holds an entry", got, want)
	}

	if opened := openUncountedRuns(t, st); opened != 1 {
		t.Fatalf("the boot opened %d runs, want the reviewer's", opened)
	}
	want := append(ended(t, upgraded, uncounted),
		"LEGION-306 2 default step 4 3 legion-legion-legion-306-reviewer reviewer open 4 'review it again' '' 'testing' f '' 0 "+
			"legion/LEGION-306 sjawhar/legion#56 2026-11-18T10:00:00Z recorded")
	if got := legacyRows(t, st, legacyRuns); !reflect.DeepEqual(got, want) {
		t.Fatalf("the runs after the boot = %q, want the uncounted run ended under its own key and the reviewer's run open with its row's entry: %q", got, want)
	}
	if got, want := reviewDecisions(t, st, "LEGION-306"), map[string]string{
		"LEGION-306": "changes_requested", "LEGION-306 task default": "changes_requested",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the review decisions the state serves after the boot = %q, want %q", got, want)
	}
	if again := openUncountedRuns(t, st); again != 0 || !reflect.DeepEqual(legacyRows(t, st, legacyRuns), want) {
		t.Fatalf("a second boot opened %d runs, want none and the runs unchanged", again)
	}
}
