package store

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// stepRunsVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const stepRunsVersion = 20261207052831

// stepRunsRelease names the release whose way back the migration's header carries, as a failure
// to read that block names it.
const stepRunsRelease = "the release that stores one row for each run of a step"

// legacyReviewerRunsVersion is the version of 20261210084214_legacy_reviewer_runs, which writes the
// ended run of a reviewer's step on the run rows this migration makes (step_run_role and each
// run's columns), so every database applies it after this one.
const legacyReviewerRunsVersion = 20261210084214

// legacyReviewerRunsRelease names the release whose way back the header of
// 20261210084214_legacy_reviewer_runs carries, as a failure to read that block names it.
const legacyReviewerRunsRelease = "the release that gives an earlier reviewer's decision its run"

// notOnMainVersions is every migration a database main migrated never ran, in the order the upgrade
// applies them: this one; 20261210084214_legacy_reviewer_runs, which reads the rows this one makes;
// 20261215102522_plan_run_generation_bounds, which replaces the generation check this one writes
// on step_starts, so it cannot apply before this one; 20261217084900_step_sign_off_time, which
// adds a column to step_sign_offs, a table this one makes; 20261217084908_no_round_count, which
// drops the round columns of plan_tasks that this one copies, so it cannot apply before this one
<<<<<<< HEAD
// either; 20261221103934_attestation_pulls, which adds the saved launch and publication
// snapshots; and 20261221211005_attestation_block_identity, whose step backfill reads
// step_starts.generation, which this one adds. The fixture migrates the other embedded
// migrations first, then applies these as the upgrading daemon does.
var notOnMainVersions = []int{stepRunsVersion, legacyReviewerRunsVersion, generationBoundsVersion, signOffTimeVersion, noRoundCountVersion,
	AttestationPullsVersion, AttestationBlockIdentityVersion}
||||||| merged common ancestors
// either. A test of main's order migrates every other embedded migration first, and the upgrade
// then applies these, as the daemon that merges them does.
var notOnMainVersions = []int{stepRunsVersion, legacyReviewerRunsVersion, generationBoundsVersion, signOffTimeVersion, noRoundCountVersion}
=======
// either; and 20261221115720_experiment_owner_plan_selections, which reads each run's generation
// and plan version, columns this one adds to step_starts, so it cannot apply before this one
// either. A test of main's order migrates every other embedded migration first, and the upgrade
// then applies these, as the daemon that merges them does.
var notOnMainVersions = []int{stepRunsVersion, legacyReviewerRunsVersion, generationBoundsVersion, signOffTimeVersion, noRoundCountVersion, ownerPlanSelectionVersion}
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

// notOnMain says whether migration is one a database main migrated never ran (notOnMainVersions).
func notOnMain(migration migrations.Migration) bool {
	return slices.Contains(notOnMainVersions, migration.Version)
}

// stepRunsKey is the columns of the primary key of step_starts, in order.
const stepRunsKey = `select string_agg(a.attname, ',' order by k.n) from pg_index i
	cross join lateral unnest(i.indkey) with ordinality k(attnum, n)
	join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
	where i.indrelid = 'step_starts'::regclass and i.indisprimary`

// stepRunsRows is every run of step_starts with each column the migration fills, the role its step
// runs as among them, by issue, task, kind, place and count of starts.
const stepRunsRows = `select concat_ws(' ', issue, task, kind, place, starts, generation, claim, quote_literal(role), run, entry,
	quote_literal(entry_task), quote_literal(given_task), quote_literal(entry_from), entry_moved_back, quote_literal(plan_artifact),
	plan_version, branch, coalesce(pr_repo, '-'), coalesce(pr_number::text, '-'))
	from step_starts order by issue, task, kind, place, starts`

// stepRunsStates is the issue's own state of every issue (issues.issue_state), by key.
const stepRunsStates = `select key || ' ' || quote_literal(issue_state) from issues order by key`

// stepRunsBefore is the store of the release before 20261207052831 holding running issues, each
// row as that release writes it, one running issue at each phase of today's line: one, with
// plan rows, in planning, its planner's run open; one, with plan rows, in implementing, its
// planner's run ended and its implementer's open, with their phases rows of their steps and the
// pull request of the issue's branch; one, with plan rows, whose tester's run a rollback's
// roll forward left uncounted; one, with no plan rows, in reviewing, its implementer's run
// ended and its reviewer's open, with a phases row of no step for each role, the counts of returns
// on the implementer's, and a row of run_retros of the line of the retro beside the merge;
// one, with plan rows, at its owner's acceptance, which an earlier release started with no
// agent; one, with no plan rows, in its retro; and one, with plan rows, in merging,
// its retro ended and a merge GitHub had made, which the release before started with no agent, and
// the ended run of a checker's step at place 6, which an earlier version of its plan put there and
// the version in force took off its task's line. Beside them, one, with plan rows, held from
// testing for its tester's failed claim, its task held at that step and the run of it an earlier
// release opened with no agent; one, with no plan rows, admitted again at generation 2,
// whose rows of an earlier generation hand it no work at this one; and one in verifying and
// one done, each with plan rows, its task done at its merge and its merger's run ended.
var stepRunsBefore = []string{
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-201', 'LEGION-201', 'LEGION', 'implementing', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-202', 'LEGION-202', 'LEGION', 'merging', 'merging', 1, 'in_progress', 'B', 1),
		('LEGION-203', 'LEGION-203', 'LEGION', 'accepting', 'accepting', 1, 'in_progress', 'C', 1),
		('LEGION-204', 'LEGION-204', 'LEGION', 'testing', 'testing', 1, 'in_progress', 'D', 1),
		('LEGION-205', 'LEGION-205', 'LEGION', 'reviewing', 'reviewing', 1, 'in_progress', 'E', 1),
		('LEGION-206', 'LEGION-206', 'LEGION', 'retro', 'retro', 1, 'in_progress', 'F', 1),
		('LEGION-207', 'LEGION-207', 'LEGION', 'admitted', 'admitted', 2, 'todo', 'G', 1),
		('LEGION-208', 'LEGION-208', 'LEGION', 'planning', 'planning', 1, 'in_progress', 'H', 1),
		('LEGION-210', 'LEGION-210', 'LEGION', 'verifying', 'verifying', 1, 'in_progress', 'J', 1),
		('LEGION-211', 'LEGION-211', 'LEGION', 'done', 'done', 1, 'done', 'K', 1)`,
	`insert into issues (key, tree, project, title, phase, held_from, generation, status, rank, last_dispatch_seq) values
		('LEGION-209', 'LEGION-209', 'LEGION', 'held', 'held', 'testing', 1, 'testing', 'I', 1)`,
	`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		select key, 1, 2, 'owner', 'doc-' || key, 'legion-legion-legion-1-architect', now() from issues
		where key in ('LEGION-201', 'LEGION-202', 'LEGION-203', 'LEGION-204', 'LEGION-208', 'LEGION-209', 'LEGION-210', 'LEGION-211')`,
	`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position) values
		('LEGION-201', 1, 'a', 2, 'a', 'running', 'step', 2), ('LEGION-202', 1, 'a', 2, 'a', 'running', 'merge', 0),
		('LEGION-203', 1, 'a', 2, 'a', 'running', 'step', 5), ('LEGION-204', 1, 'a', 2, 'a', 'running', 'step', 3),
		('LEGION-208', 1, 'a', 2, 'a', 'running', 'step', 1), ('LEGION-209', 1, 'a', 2, 'a', 'held', 'step', 3),
		('LEGION-210', 1, 'a', 2, 'a', 'done', 'merge', 0), ('LEGION-211', 1, 'a', 2, 'a', 'done', 'merge', 0)`,
	`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
		select t.issue, 1, 'a', s.position, s.role, s.type, s.agent_key, s.agent from plan_tasks t
		cross join (values (1, 'planner', 'planning', '', 'planner'), (2, 'implementer', 'implementation', '', 'implementer'),
			(3, 'tester', 'testing', '', 'tester'), (4, 'reviewer', 'review', '', 'reviewer'), (5, 'acceptance', 'review', 'owner', '')) s (position, role, type, agent_key, agent)`,
	`insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record)
		select issue, task, kind, place, starts, agent, '2026-12-01T01:00:00Z', run,
			jsonb_build_object('id', md5(issue || kind || place)::uuid, 'task', task, 'kind', kind, 'step', place, 'agent', agent, 'generation', 1)
		from (values ('LEGION-201', 'a', 'step', 1, 2, 'legion-legion-legion-201-planner', 'ended'),
			('LEGION-201', 'a', 'step', 2, 1, 'legion-legion-legion-201-implementer', 'open'),
			('LEGION-202', 'a', 'retro', 0, 1, 'legion-legion-legion-202-implementer', 'ended'),
			('LEGION-202', 'a', 'merge', 0, 1, '', 'open'),
			('LEGION-202', 'a', 'step', 6, 1, 'legion-legion-legion-202-checker', 'ended'),
			('LEGION-203', 'a', 'step', 5, 1, '', 'open'),
			('LEGION-204', 'a', 'step', 3, 2, 'legion-legion-legion-204-tester', 'uncounted'),
			('LEGION-205', 'default', 'step', 2, 1, 'legion-legion-legion-205-implementer', 'ended'),
			('LEGION-205', 'default', 'step', 4, 1, 'legion-legion-legion-205-reviewer', 'open'),
			('LEGION-206', 'default', 'retro', 0, 1, 'legion-legion-legion-206-implementer', 'open'),
			('LEGION-208', 'a', 'step', 1, 1, 'legion-legion-legion-208-planner', 'open'),
			('LEGION-209', 'a', 'step', 3, 1, '', 'open'),
			('LEGION-210', 'a', 'merge', 0, 1, 'legion-legion-legion-210-merger', 'ended'),
			('LEGION-211', 'a', 'merge', 0, 1, 'legion-legion-legion-211-merger', 'ended')) s (issue, task, kind, place, starts, agent, run)`,
	`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, pass, conflict_rounds, backward_moves, cap_told, entry, entry_task,
		entry_given_task, entry_given_entry, entry_given_generation, entry_from, entry_moved_back, step_task, step_place) values
		('LEGION-201', 'planner', '', '', 0, '', 0, 0, '{}', 0, 2, 'plan it', '', 0, 0, null, false, 'a', 1),
		('LEGION-201', 'implementer', '', '', 0, '', 0, 0, '{}', 0, 3, 'implement it', 'the implementer''s task', 3, 1, 'planning', false, 'a', 2),
		('LEGION-205', 'implementer', '', '', 1, '', 2, 1, '{"reviewing-implementing": 1}', 1, 2, 'implement', '', 2, 1, null, false, '', 0),
		('LEGION-205', 'reviewer', '', '', 0, '', 0, 0, '{}', 0, 3, 'review it', 'the reviewer''s task', 3, 1, 'implementing', true, '', 0),
		('LEGION-205', 'architect', '', '', 0, '', 0, 0, '{}', 0, 1, '', '', 0, 0, null, false, '', 0),
		('LEGION-206', 'implementer', '', '', 0, '', 1, 0, '{}', 0, 4, 'retro it', 'the retro''s task', 4, 1, 'reviewing', false, '', 0),
		('LEGION-207', 'implementer', '', '', 0, '', 3, 0, '{}', 0, 5, '', '', 0, 0, null, false, '', 0)`,
	`insert into run_retros (issue, generation, tree, started_at, retro_beside_merge) values
		('LEGION-205', 1, 'LEGION-205', '2026-12-01T00:00:00Z', true)`,
	`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled, fix_attempts, blocked_attempts,
		check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head, required_workflows,
		required_workflows_head, mergeability, merge_state, base)
		values ('LEGION-201', 'sjawhar/legion', 41, 'legion/LEGION-201', 'h4', now(), '[]', '[]', 0, 0, '[]',
		1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE', 'clean', 'main')`,
}

// stepRunsWaiting is a released parent the release before left waiting, written in plain SQL in
// that release's columns (no writer of this release made it): an issue with no plan rows, in
// awaiting_children on its open Dispatch child, holding the start of testing with the
// wait's task text, reason, moment and children, its implementer's run ended.
var stepRunsWaiting = []string{
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, children_wait_start,
		children_wait_task, children_wait_reason, children_wait_since, children_wait_children, children_waited_at) values
		('LEGION-212', 'LEGION-212', 'LEGION', 'waiting', 'awaiting_children', 1, 'in_progress', 'L', 1, 'testing',
		'Test the widget.', 'a child is open', '2026-12-01T02:00:00Z', '{LEGION-213}', '2026-12-01T02:00:00Z')`,
	`insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record) values
		('LEGION-212', 'default', 'step', 2, 1, 'legion-legion-legion-212-implementer', '2026-12-01T01:00:00Z', 'ended',
		'{"task": "default", "kind": "step", "step": 2, "agent": "legion-legion-legion-212-implementer", "generation": 1}')`,
}

// stepRunsWaitingKept is the wait of the waiting parent (stepRunsWaiting) as the issue row holds it: the
// phase, the start, the task text, the reason, whether the moments are the release before's, the
// children and the phase a hold is from.
const stepRunsWaitingKept = `select concat_ws(' ', phase, children_wait_start, quote_literal(children_wait_task), quote_literal(children_wait_reason),
	(children_wait_since = '2026-12-01T02:00:00Z')::text, array_to_string(children_wait_children, ','),
	(children_waited_at = '2026-12-01T02:00:00Z')::text, coalesce(held_from, '-')) from issues where key = 'LEGION-212'`

// assertStepRunsWaitingKept fails unless the waiting parent's wait, task and runs (stepRunsWaiting) are,
// after the step runs, the wait as the release before wrote it, the task default running at the
// start the wait holds, testing, step 3 of today's line, and no run but the implementer's it ended:
// the conversion starts no work. when names the moment, which a failure says.
func assertStepRunsWaitingKept(t *testing.T, store *Store, when string) {
	t.Helper()
	if got, want := rowsAsText(t, store, stepRunsWaitingKept), []string{"awaiting_children testing 'Test the widget.' 'a child is open' true LEGION-213 true -"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("LEGION-212's wait %s = %q, want it as the release before wrote it: %q", when, got, want)
	}
	if got, want := rowsAsText(t, store, `select concat_ws(' ', task, state, running_kind, position) from plan_tasks where issue = 'LEGION-212'`),
		[]string{"default running step 3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("LEGION-212's task %s = %q, want %q: the task default at the start its wait holds", when, got, want)
	}
	if got, want := rowsAsText(t, store, `select concat_ws(' ', task, kind, place, starts, run) from step_starts where issue = 'LEGION-212' order by place`),
		[]string{"default step 2 1 ended"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("LEGION-212's runs %s = %q, want %q: no work started for the held start", when, got, want)
	}
}

// stepRunsMigrated is a store of the release before 20261207052831 holding the running issues of
// stepRunsBefore, and then the rows seeds writes, every migration before this one applied by hand
// (migrateThrough), and then this one, as the deploy of the release runs it (migrateStepRuns).
func stepRunsMigrated(t *testing.T, seeds ...string) *Store {
	t.Helper()
	store := emptyStore(t)
	migrateThrough(t, store, stepRunsVersion-1)
	execAll(t, store, stepRunsBefore...)
	execAll(t, store, seeds...)
	if applied, err := migrateStepRuns(t, store); err != nil || applied != 1 {
		t.Fatalf("migrate through the step runs = %d migrations, %v; want this one", applied, err)
	}
	return store
}

// migrateStepRuns is Migrate over the embedded migrations through this one alone (Store.migrate),
// the set the release that ships it deploys, and answers how many it applied. A migration a later
// release adds is never applied here, so each count this file checks is of this migration alone,
// whatever lands above it.
func migrateStepRuns(t *testing.T, store *Store) (int, error) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	through := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version > stepRunsVersion })
	if through < 0 {
		through = len(all)
	}
	return store.migrate(context.Background(), all[:through])
}

// 20261207052831 makes step_starts one row for each run of a step, on a store of running issues as
// the release before left them (stepRunsBefore), and backfills one row for each place's latest run.
// Each row is a run of its own, keyed by the issue, its generation, the task, the step and its
// count of starts, and keeps its count, its mark and its moment. Right after the migration, before
// any move, each run holds the role its step runs as in the plan rows in force at the upgrade
// (step_run_role): the merger's at a merge, the implementer's at a retro, the issue's own
// architect's at the owner's acceptance and the plan step's role at every other step, the steps of
// the plan of one task the migration writes for an issue with no plan rows among them; and the
// empty role for the merging issue's checker, whose step the plan in force no longer names. Every claim
// is a full token: a row the release before started with no agent takes the claim of that role,
// the merger's for a merge GitHub had made, the issue's own architect's for the owner's acceptance
// and the plan step's role's for the held tester's step. A run of the issue's current generation
// takes the entry of the phases row of its step, the plan in force at its generation, its task's
// branch or the issue's, and the pull request of that branch. An issue whose generation has runs
// and no plan rows gets a plan of one task, default, of today's steps (record.TodaysSteps),
// standing where the issue stands, with the counts of returns its implementer's row kept, the line
// of the retro before the merge, and its phases rows of no step stamped with that task's steps; an
// issue whose generation handed no work gets none. The held issue's task stays held at its step.
// Each issue holds its own state (issues.issue_state): admitted, verifying and done for the issues
// standing there, and none for each issue at a working phase and for the held one.
// claim_agent_from_steps reads the claim and the generation of a run: of two steps of the implementing issue's
// task a whose agent has the implementer's name, it answers step 2, the place of that claim's
// latest run, over step 6, which the test adds after the migration and which the function's
// fallback, the latest plan row of the name, would answer. Driving each of these issues on through
// the workflow is internal/workflow's half of this test
// (TestTheStepRunMigrationDrivesEachRunningStepOn), since this package cannot import the workflow.
//
// The faults it catches, each with its control in the migration: the backfill skips an issue with
// no plan rows (`where not exists (select 1 from issue_plans plan ...)` read as `where false and not
// exists (...)`, under which the reviewing and retro issues hold no plan); it gives such an issue the
// project's configured steps, implementer and reviewer, in place of today's (the plan_steps insert
// ending `where step.role in ('implementer', 'reviewer')`, under which their steps are two); it
// leaves the issue's own state empty for an issue at verifying (`update issues set issue_state =
// phase where phase in ('admitted', 'verifying', 'done');` read as `update issues set issue_state =
// phase where phase in ('admitted', 'done');`, under which the verifying issue holds none); it writes
// another role's claim for a running step (the owner's acceptance read as the implementer's,
// under which the accepting issue's run names legion-legion-legion-203-implementer); and its
// claim_agent_from_steps answers the latest plan row of a claim's name over the row at the place
// of the claim's latest run (the function's `order by s.place is not null desc, p.generation desc,
// p.task desc, p.position desc` read without its first term, under which the implementing issue's implementer
// reads step:6:a).
func TestTheStepRunMigrationBackfillsEachRunningStep(t *testing.T) {
	t.Parallel()
	store := stepRunsMigrated(t)

	if got, want := rowsAsText(t, store, stepRunsKey), []string{"issue,generation,task,kind,place,starts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the key of step_starts after the migration = %v, want %v", got, want)
	}
	const pr = "sjawhar/legion 41"
	runs := []string{
		"LEGION-201 a step 1 2 1 legion-legion-legion-201-planner 'planner' ended 2 'plan it' '' '' f 'doc-LEGION-201' 2 legion/LEGION-201 " + pr,
		"LEGION-201 a step 2 1 1 legion-legion-legion-201-implementer 'implementer' open 3 'implement it' 'the implementer''s task' 'planning' f 'doc-LEGION-201' 2 legion/LEGION-201 " + pr,
		"LEGION-202 a merge 0 1 1 legion-legion-legion-202-merger 'merger' open 0 '' '' '' f 'doc-LEGION-202' 2 legion/LEGION-202 - -",
		"LEGION-202 a retro 0 1 1 legion-legion-legion-202-implementer 'implementer' ended 0 '' '' '' f 'doc-LEGION-202' 2 legion/LEGION-202 - -",
		"LEGION-202 a step 6 1 1 legion-legion-legion-202-checker '' ended 0 '' '' '' f 'doc-LEGION-202' 2 legion/LEGION-202 - -",
		"LEGION-203 a step 5 1 1 legion-legion-legion-203-architect 'architect' open 0 '' '' '' f 'doc-LEGION-203' 2 legion/LEGION-203 - -",
		"LEGION-204 a step 3 2 1 legion-legion-legion-204-tester 'tester' uncounted 0 '' '' '' f 'doc-LEGION-204' 2 legion/LEGION-204 - -",
		"LEGION-205 default step 2 1 1 legion-legion-legion-205-implementer 'implementer' ended 2 'implement' '' '' f '' 0 legion/LEGION-205 - -",
		"LEGION-205 default step 4 1 1 legion-legion-legion-205-reviewer 'reviewer' open 3 'review it' 'the reviewer''s task' 'implementing' t '' 0 legion/LEGION-205 - -",
		"LEGION-206 default retro 0 1 1 legion-legion-legion-206-implementer 'implementer' open 4 'retro it' 'the retro''s task' 'reviewing' f '' 0 legion/LEGION-206 - -",
		"LEGION-208 a step 1 1 1 legion-legion-legion-208-planner 'planner' open 0 '' '' '' f 'doc-LEGION-208' 2 legion/LEGION-208 - -",
		"LEGION-209 a step 3 1 1 legion-legion-legion-209-tester 'tester' open 0 '' '' '' f 'doc-LEGION-209' 2 legion/LEGION-209 - -",
		"LEGION-210 a merge 0 1 1 legion-legion-legion-210-merger 'merger' ended 0 '' '' '' f 'doc-LEGION-210' 2 legion/LEGION-210 - -",
		"LEGION-211 a merge 0 1 1 legion-legion-legion-211-merger 'merger' ended 0 '' '' '' f 'doc-LEGION-211' 2 legion/LEGION-211 - -",
	}
	if got := rowsAsText(t, store, stepRunsRows); !reflect.DeepEqual(got, runs) {
		t.Fatalf("the runs after the migration =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(runs, "\n"))
	}
	states := []string{"LEGION-201 ''", "LEGION-202 ''", "LEGION-203 ''", "LEGION-204 ''", "LEGION-205 ''", "LEGION-206 ''",
		"LEGION-207 'admitted'", "LEGION-208 ''", "LEGION-209 ''", "LEGION-210 'verifying'", "LEGION-211 'done'"}
	if got := rowsAsText(t, store, stepRunsStates); !reflect.DeepEqual(got, states) {
		t.Fatalf("the issues' own states after the migration = %q, want admitted, verifying and done where the issue stands there and '' elsewhere: %q", got, states)
	}
	const plans = `select concat_ws(' ', t.issue, t.generation, v.version, v.source, quote_literal(v.artifact_id), t.task, t.state,
		quote_literal(t.running_kind), t.position, quote_literal(t.hold_reason), t.steps_by_default, t.branch, t.pass, t.rounds,
		t.conflict_rounds, t.backward_moves::text, t.cap_told, t.legacy_phase_counts)
		from plan_tasks t join issue_plans v on v.issue = t.issue and v.generation = t.generation and v.version = t.plan_version
		where t.task = 'default' order by t.issue`
	tasks := []string{
		`LEGION-205 1 0 default '' default running 'step' 4 '' t legion/LEGION-205 2 1 1 {"reviewing-implementing": 1} 1 t`,
		`LEGION-206 1 0 default '' default running 'retro' 0 '' t legion/LEGION-206 1 0 0 {} 0 t`,
	}
	if got := rowsAsText(t, store, plans); !reflect.DeepEqual(got, tasks) {
		t.Fatalf("the plans of one task the migration wrote =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tasks, "\n"))
	}
	steps := []string{"1 planner planning '' 'planner'", "2 implementer implementation '' 'implementer'", "3 tester testing '' 'tester'",
		"4 reviewer review '' 'reviewer'", "5 acceptance review 'owner' ''"}
	for _, issue := range []string{"LEGION-205", "LEGION-206"} {
		if got := rowsAsText(t, store, `select concat_ws(' ', position, role, type, quote_literal(agent_key), quote_literal(agent)) from plan_steps
			where issue = $1 and generation = 1 and task = 'default' order by position`, issue); !reflect.DeepEqual(got, steps) {
			t.Fatalf("the steps of %s's task default = %q, want today's line, %q", issue, got, steps)
		}
	}
	if got := rowsAsText(t, store, `select concat_ws(' ', t.state, t.running_kind, t.position, quote_literal(t.hold_reason), i.phase, i.held_from)
		from plan_tasks t join issues i on i.key = t.issue where t.issue = 'LEGION-209'`); !reflect.DeepEqual(got, []string{"held step 3 '' held testing"}) {
		t.Fatalf("LEGION-209 after the migration = %q, want its task held at its tester's step and the issue held from testing", got)
	}
	if got := rowsAsText(t, store, `select issue || ' ' || generation || ' ' || branch || ' ' || one_task from plan_branches order by issue`); !reflect.DeepEqual(got,
		[]string{"LEGION-205 1 legion/LEGION-205 true", "LEGION-206 1 legion/LEGION-206 true"}) {
		t.Fatalf("the branches given after the migration = %q, want the issue's branch of each plan of one task it wrote", got)
	}
	if got := rowsAsText(t, store, `select (count(*) filter (where issue = 'LEGION-207'))::text || ' ' || count(*) from issue_plans`); !reflect.DeepEqual(got, []string{"0 10"}) {
		t.Fatalf("the plans after the migration (LEGION-207's, all) = %q, want none of LEGION-207, whose generation has no runs, and ten", got)
	}
	if got := rowsAsText(t, store, `select retro_beside_merge::text from run_retros where issue = 'LEGION-205'`); !reflect.DeepEqual(got, []string{"false"}) {
		t.Fatalf("LEGION-205's line after the migration = %q, want the retro before the merge, the line it walked with no plan rows", got)
	}
	const phases = `select concat_ws(' ', issue, role, quote_literal(step_task), step_place) from phases
		where issue in ('LEGION-205', 'LEGION-206', 'LEGION-207') order by issue, role`
	stamped := []string{"LEGION-205 architect '' 0", "LEGION-205 implementer 'default' 2", "LEGION-205 reviewer 'default' 4",
		"LEGION-206 implementer 'default' 0", "LEGION-207 implementer '' 0"}
	if got := rowsAsText(t, store, phases); !reflect.DeepEqual(got, stamped) {
		t.Fatalf("the phases rows after the migration = %q, want each worker's row of no step on its step of the task default: %q", got, stamped)
	}
	// A later step of the implementing issue's task a whose agent has the implementer's name too: the latest
	// plan row of that name, which the function answers only where the claim's latest run names no
	// place of a row of the name.
	execAll(t, store, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
		values ('LEGION-201', 1, 'a', 6, 'implementer', 'implementation', '', 'implementer')`)
	if got := rowsAsText(t, store, `select coalesce(claim_agent_from_steps('LEGION-201', 'legion-legion-legion-201-implementer'), '-')`); !reflect.DeepEqual(got,
		[]string{"step:2:a"}) {
		t.Fatalf("claim_agent_from_steps of LEGION-201's implementer = %q, want the agent of the place its latest run named", got)
	}

	// A released parent waiting on its open child keeps its wait through the step runs, in a store
	// of its own so the rows above stay the fixture's (stepRunsWaiting).
	assertStepRunsWaitingKept(t, stepRunsMigrated(t, stepRunsWaiting...), "after the migration")
}

// stepRunsPullRequestsBefore is a store holding two issues of two repositories, each of which
// carries both issues' branch names, each issue with several pull requests, as the release before
// 20261207052831 and main's release both write them: one of acme/widgets and one of
// acme/gadgets, each with plan rows of one task a on the issue's own branch, its planner's run of
// step 1 ended and its implementer's run of step 2 open. On the acme/widgets issue's branch: acme/gadgets#3,
// another repository's, which the issue links; acme/widgets#39, closed; #40, open onto a base of
// its own; and #44, open onto the issue's default branch, the task's own. On the acme/gadgets issue's branch:
// acme/widgets#5, another repository's, which the issue links; acme/gadgets#10, closed; #11,
// merged onto the default branch, the task's own; and #12, open from the branch onto that base
// after the merge.
var stepRunsPullRequestsBefore = []string{
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo, default_branch) values
		('LEGION-220', 'LEGION-220', 'LEGION', 'widgets', 'implementing', 1, 'in_progress', 'A', 1, 'acme/widgets', 'acme/widgets', 'main'),
		('LEGION-221', 'LEGION-221', 'LEGION', 'gadgets', 'implementing', 1, 'in_progress', 'B', 1, 'acme/gadgets', 'acme/gadgets', 'main')`,
	`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		select key, 1, 1, 'owner', 'doc-' || key, 'legion-legion-legion-1-architect', now() from issues where key in ('LEGION-220', 'LEGION-221')`,
	`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, branch) values
		('LEGION-220', 1, 'a', 1, 'a', 'running', 'step', 2, 'legion/LEGION-220'),
		('LEGION-221', 1, 'a', 1, 'a', 'running', 'step', 2, 'legion/LEGION-221')`,
	`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
		select t.issue, 1, 'a', s.position, s.role, s.type, '', s.role from plan_tasks t
		cross join (values (1, 'planner', 'planning'), (2, 'implementer', 'implementation')) s (position, role, type)
		where t.issue in ('LEGION-220', 'LEGION-221')`,
	`insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record)
		select issue, 'a', 'step', place, 1, agent, '2026-12-01T01:00:00Z', run,
			jsonb_build_object('id', md5(issue || 'step' || place)::uuid, 'task', 'a', 'kind', 'step', 'step', place, 'agent', agent, 'generation', 1)
		from (values ('LEGION-220', 1, 'legion-legion-legion-220-planner', 'ended'), ('LEGION-220', 2, 'legion-legion-legion-220-implementer', 'open'),
			('LEGION-221', 1, 'legion-legion-legion-221-planner', 'ended'), ('LEGION-221', 2, 'legion-legion-legion-221-implementer', 'open'))
			s (issue, place, agent, run)`,
	`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled, fix_attempts, blocked_attempts,
		check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head, required_workflows,
		required_workflows_head, mergeability, merge_state, base)
		select issue, repo, number, branch, 'h' || number, now(), '[]', '[]', 0, 0, '[]', 1, '', '', false, 0, state, '', '[]', '', 'MERGEABLE', 'clean', base
		from (values ('LEGION-220', 'acme/gadgets', 3, 'legion/LEGION-220', 'open', 'main'),
			('LEGION-220', 'acme/widgets', 39, 'legion/LEGION-220', 'closed', 'main'),
			('LEGION-220', 'acme/widgets', 40, 'legion/LEGION-220', 'open', 'legion/LEGION-220-base'),
			('LEGION-220', 'acme/widgets', 44, 'legion/LEGION-220', 'open', 'main'),
			('LEGION-221', 'acme/widgets', 5, 'legion/LEGION-221', 'open', 'main'),
			('LEGION-221', 'acme/gadgets', 10, 'legion/LEGION-221', 'closed', 'main'),
			('LEGION-221', 'acme/gadgets', 11, 'legion/LEGION-221', 'merged', 'main'),
			('LEGION-221', 'acme/gadgets', 12, 'legion/LEGION-221', 'open', 'main')) p (issue, repo, number, branch, state, base)`,
	`insert into pull_request_links (issue, repo, number) values ('LEGION-220', 'acme/gadgets', 3), ('LEGION-221', 'acme/widgets', 5)`,
}

// runPullRequests is each run of issues as the record reads it, by issue, place and mark, beside
// the pull request the run names as each reader takes it: its stored run (record.Run.PullRequest),
// its whole read (record.Store.PullRequestOfRun) and its row read (record.Store.PullRequestRowOfRun),
// each owner/name#number, "-" for none, in issue and place order.
func runPullRequests(t *testing.T, store *Store, issues ...string) []string {
	t.Helper()
	named := func(repo string, number int) string { return fmt.Sprintf("%s#%d", repo, number) }
	read := func(pr *record.PullRequest) string {
		if pr == nil {
			return "-"
		}
		return named(pr.Repo, pr.Number)
	}
	var got []string
	if err := Transact(context.Background(), store.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		runs, err := records.Runs(ctx, tx, issues)
		if err != nil {
			return err
		}
		for _, run := range runs {
			stored := "-"
			if run.PullRequest != nil {
				stored = named(run.PullRequest.Repo, run.PullRequest.Number)
			}
			whole, err := records.PullRequestOfRun(ctx, tx, run.Ref)
			if err != nil {
				return err
			}
			row, err := records.PullRequestRowOfRun(ctx, tx, run.Ref)
			if err != nil {
				return err
			}
			got = append(got, fmt.Sprintf("%s %d %s %s %s %s", run.Ref.Task().Issue(), run.Ref.Place().Place, run.Mark, stored, read(whole), read(row)))
		}
		return nil
	}); err != nil {
		t.Fatalf("read the runs of %v and their pull requests: %v", issues, err)
	}
	slices.Sort(got)
	return got
}

// 20261207052831 names on each run of the issue's current generation the own pull request of its
// task's branch, as the record chooses it (record's ownOnBranch over pickOwnRow), in the order a
// fresh database applies it, by its stamp before the step commits, and in the order main's database
// does, every migration main ran recorded first and then this one with the migrations above it that
// main never ran either (notOnMainVersions). Of the pull requests of
// stepRunsPullRequestsBefore, every run of the acme/widgets issue names acme/widgets#44, the lowest of its
// repository's open rows onto the default branch, never the linked acme/gadgets#3 of another
// repository on the same branch name, the closed #39 or #40 onto a base of its own; every run of
// the acme/gadgets issue names acme/gadgets#11, the merge, never the linked acme/widgets#5, the closed #10 or
// #12, which opened after that merge.
// Each reader of a run's pull request reads that one: the stored run, PullRequestOfRun and
// PullRequestRowOfRun. Then #44 closes and acme/widgets#45 opens onto the default branch in its
// place: the open implementer's run names #45, and the ended planner's run keeps #44.
//
// The faults it catches are a fill that takes whichever row of the branch the join meets (the
// release's `pr.issue = w.issue and pr.branch = w.branch` with no repository or ranking, which can
// name acme/gadgets#3 or #12), and a read of an ended run's pull request that reads its branch again,
// which answers #45 for the planner's run.
func TestTheStepRunMigrationNamesEachRunsTaskOwnPullRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	from := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version >= stepRunsVersion })
	if from < 0 || all[from].Version != stepRunsVersion {
		t.Fatalf("the embedded migrations hold no %d", stepRunsVersion)
	}
	for _, order := range []struct {
		name string
		// before migrates the empty store to the database the upgrade finds, and answers how many
		// migrations the upgrade then applies.
		before func(t *testing.T, store *Store) int
	}{
		{"a fresh database, by the stamps", func(t *testing.T, store *Store) int {
			migrateThrough(t, store, stepRunsVersion-1)
			return len(all) - from
		}},
		{"main's database, every migration main ran recorded", func(t *testing.T, store *Store) int {
			mains := slices.DeleteFunc(slices.Clone(all), notOnMain)
			if _, err := store.migrate(ctx, mains); err != nil {
				t.Fatalf("migrate as main did, every migration but %v: %v", notOnMainVersions, err)
			}
			// This one, the legacy reviewer runs, which read its rows, and the generation bounds,
			// which replace its check (notOnMainVersions).
			return len(notOnMainVersions)
		}},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			store := emptyStore(t)
			want := order.before(t, store)
			execAll(t, store, stepRunsPullRequestsBefore...)
			if applied, err := store.migrate(ctx, all); err != nil || applied != want {
				t.Fatalf("the upgrade applied %d migrations, %v; want %d", applied, err, want)
			}
			filled := []string{
				"LEGION-220 1 ended acme/widgets 44", "LEGION-220 2 open acme/widgets 44",
				"LEGION-221 1 ended acme/gadgets 11", "LEGION-221 2 open acme/gadgets 11",
			}
			if got := rowsAsText(t, store, `select concat_ws(' ', issue, place, run, coalesce(pr_repo, '-'), coalesce(pr_number::text, '-'))
				from step_starts where issue in ('LEGION-220', 'LEGION-221') order by issue, place`); !reflect.DeepEqual(got, filled) {
				t.Fatalf("the runs' pull requests after the upgrade = %q, want each run's task-own pull request: %q", got, filled)
			}
			read := []string{
				"LEGION-220 1 ended acme/widgets#44 acme/widgets#44 acme/widgets#44",
				"LEGION-220 2 open acme/widgets#44 acme/widgets#44 acme/widgets#44",
				"LEGION-221 1 ended acme/gadgets#11 acme/gadgets#11 acme/gadgets#11",
				"LEGION-221 2 open acme/gadgets#11 acme/gadgets#11 acme/gadgets#11",
			}
			if got := runPullRequests(t, store, "LEGION-220", "LEGION-221"); !reflect.DeepEqual(got, read) {
				t.Fatalf("the runs' pull requests as the record reads them after the upgrade =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(read, "\n"))
			}

			if err := Transact(ctx, store.pool, func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				for _, pr := range []record.PullRequest{
					{Issue: "LEGION-220", Repo: "acme/widgets", Number: 44, Branch: "legion/LEGION-220", Base: "main", HeadSHA: "h44",
						State: record.PullRequestClosed, Failing: []string{}},
					{Issue: "LEGION-220", Repo: "acme/widgets", Number: 45, Branch: "legion/LEGION-220", Base: "main", HeadSHA: "h45",
						State: record.PullRequestOpen, Failing: []string{}},
				} {
					if err := records.PutPullRequest(ctx, tx, pr); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("close acme/widgets#44 and open #45 in its place: %v", err)
			}
			replaced := []string{
				"LEGION-220 1 ended acme/widgets#44 acme/widgets#44 acme/widgets#44",
				"LEGION-220 2 open acme/widgets#45 acme/widgets#45 acme/widgets#45",
				"LEGION-221 1 ended acme/gadgets#11 acme/gadgets#11 acme/gadgets#11",
				"LEGION-221 2 open acme/gadgets#11 acme/gadgets#11 acme/gadgets#11",
			}
			if got := runPullRequests(t, store, "LEGION-220", "LEGION-221"); !reflect.DeepEqual(got, replaced) {
				t.Fatalf("the runs' pull requests after #45 replaced #44 =\n%s\nwant\n%s: the ended run keeps the pull request it named",
					strings.Join(got, "\n"), strings.Join(replaced, "\n"))
			}
		})
	}
}

// Only converted generations that could no longer take a first plan used phases-owned counters.
// Native defaults can have the same version, task, steps and counts as a converted generation.
// Admitted and awaiting-person conversions, including a hold from admitted, become native at
// their first step. An unknown-origin hold still stands at held and keeps the legacy reset rule.
func TestTheStepRunMigrationMarksOnlyPhasesOwnedCounters(t *testing.T) {
	t.Parallel()
	store := stepRunsMigrated(t,
		`insert into issues (key, tree, project, title, phase, held_from, generation, status, rank, last_dispatch_seq) values
			('LEGION-231', 'LEGION-231', 'LEGION', 'admitted with an old place', 'admitted', null, 1, 'todo', 'L', 1),
			('LEGION-232', 'LEGION-232', 'LEGION', 'awaiting a person', 'admitted', null, 1, 'todo', 'M', 1),
			('LEGION-233', 'LEGION-233', 'LEGION', 'held from admitted', 'held', 'admitted', 1, 'todo', 'N', 1),
			('LEGION-234', 'LEGION-234', 'LEGION', 'held with no origin', 'held', null, 1, 'in_progress', 'O', 1),
			('LEGION-235', 'LEGION-235', 'LEGION', 'held from reviewing', 'held', 'reviewing', 1, 'needs_review', 'P', 1),
			('LEGION-236', 'LEGION-236', 'LEGION', 'admitted with architect entry', 'admitted', null, 1, 'todo', 'Q', 1),
			('LEGION-238', 'LEGION-238', 'LEGION', 'native default', 'reviewing', null, 1, 'needs_review', 'S', 1)`,
		`update issues set phase = 'awaiting_person', awaiting_ask = 'ask-q', awaiting_since_seq = 1,
			awaiting_since = '2026-12-01T00:00:00Z' where key = 'LEGION-232'`,
		`insert into step_starts (issue, task, kind, place, starts, agent, run, record)
			values ('LEGION-231', 'default', 'step', 1, 1, 'legion-legion-legion-231-planner', 'ended', '{}')`,
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry_given_entry, entry_given_generation, entry_moved_back)
			values ('LEGION-232', 'architect', '', '', 0, '', 1, 1, false),
				('LEGION-236', 'architect', '', '', 0, '', 1, 1, false)`,
		`update issues set generation = 2 where key = 'LEGION-205'`,
		`update step_starts set record = jsonb_set(record, '{generation}', '2') where issue = 'LEGION-205'`,
		`update phases set entry_given_generation = 2 where issue = 'LEGION-205' and entry_given_generation = 1`,
		`update run_retros set generation = 2 where issue = 'LEGION-205'`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-205', 1, 0, 'default', '', '', now()), ('LEGION-238', 1, 0, 'default', '', '', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default, state, running_kind,
			position, branch, pass, rounds, conflict_rounds, backward_moves, cap_told)
			values ('LEGION-205', 1, 'default', 0, 'The project''s default steps.', true, 'running', 'step',
				4, 'legion/LEGION-205', 2, 1, 1, '{"reviewing-implementing": 1}', 1),
				('LEGION-238', 1, 'default', 0, 'The project''s default steps.', true, 'running', 'step',
					4, 'legion/LEGION-238', 2, 1, 1, '{"reviewing-implementing": 1}', 1)`,
		`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
			select native.issue, 1, 'default', step.position, step.role, step.type, step.agent_key, step.agent
			from plan_steps step cross join (values ('LEGION-205'), ('LEGION-238')) native(issue)
			where step.issue = 'LEGION-201' and step.generation = 1`)

	if got, want := rowsAsText(t, store, `select issue || ' ' || generation from plan_tasks
		where legacy_phase_counts order by issue, generation`),
		[]string{"LEGION-205 2", "LEGION-206 1", "LEGION-234 1", "LEGION-235 1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tasks with phases-owned counters = %q, want only started no-plan conversions: %q", got, want)
	}
	if got, want := rowsAsText(t, store, `select concat_ws(' ', issue, state, quote_literal(running_kind), position, legacy_phase_counts)
		from plan_tasks where issue between 'LEGION-231' and 'LEGION-236' order by issue`),
		[]string{"LEGION-231 waiting '' 0 f", "LEGION-232 waiting '' 0 f", "LEGION-233 held '' 0 f",
			"LEGION-234 held '' 0 t", "LEGION-235 held 'step' 4 t", "LEGION-236 waiting '' 0 f"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the converted tasks = %q, want each conversion with its lifecycle's reset rule: %q", got, want)
	}
	if got := rowsAsText(t, store, `select ((to_jsonb(native) - 'generation' - 'legacy_phase_counts') =
		(to_jsonb(converted) - 'generation' - 'legacy_phase_counts'))::text
		from plan_tasks native join plan_tasks converted on converted.issue = native.issue
		where native.issue = 'LEGION-205' and native.generation = 1 and converted.generation = 2`); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("native and converted default task rows differ beyond generation and provenance: %q", got)
	}
	if got := rowsAsText(t, store, `select ((to_jsonb(native) - 'generation' - 'given_at') =
		(to_jsonb(converted) - 'generation' - 'given_at'))::text
		from issue_plans native join issue_plans converted on converted.issue = native.issue
		where native.issue = 'LEGION-205' and native.generation = 1 and converted.generation = 2`); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("native and converted default versions differ beyond generation and time: %q", got)
	}
	if got := rowsAsText(t, store, `select (array_agg(to_jsonb(s) - 'generation' order by position) =
		(select array_agg(to_jsonb(c) - 'generation' order by position) from plan_steps c
			where c.issue = 'LEGION-205' and c.generation = 2))::text
		from plan_steps s where s.issue = 'LEGION-205' and s.generation = 1`); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("native and converted default steps differ beyond generation: %q", got)
	}
}

// The way back of 20261207052831, the last paragraph of the migration's header
// (migrations.WayBack), leaves a store the release before runs: it folds step_starts back to one
// row for each place, the latest run of each, writes the key (issue, task, kind, place) again,
// names the claim agent again, drops every column the migration added, the role of each run among
// them, and the function step_run_role, and adds again the seven columns of plan_tasks it drops, so
// the release before's own statements over step_starts, over the plan rows and over those columns
// run as it wrote them; the plans of one task the backfill wrote stay. Run twice, as a second
// rollback before any roll forward runs it, it leaves the store as the first run left it. The roll
// forward then runs the migration again, which fills each run's role again from the plan rows.
//
// The fault it catches is a way back that leaves the release before a statement it cannot run. Its
// control drops from the way back its add of part_of,
//
//	add column if not exists part_of text not null default '',
//
// under which the release before's write of a plan task fails on part_of.
func TestTheStepRunMigrationWayBackRestoresTheReleaseBefore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := stepRunsMigrated(t)
	const keptCounts = `select concat_ws(' ', issue, generation, pass, rounds, conflict_rounds, backward_moves::text, cap_told)
		from plan_tasks where issue in ('LEGION-205', 'LEGION-206') order by issue, generation`
	counts := rowsAsText(t, store, keptCounts)

	// A later run of the implementing issue's planner, which the way back folds into its place's one row.
	execAll(t, store, `insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, record, entry, branch, role)
		values ('LEGION-201', 1, 'a', 'step', 1, 3, 'legion-legion-legion-201-planner', '2026-12-02T01:00:00Z', 'ended',
		'{"id": "planner run 3", "generation": 1}', 4, 'legion/LEGION-201', 'planner')`)
	execAll(t, store, wayBackOf(t, stepRunsVersion, stepRunsRelease))
	execAll(t, store, wayBackOf(t, stepRunsVersion, stepRunsRelease))
	if got, want := rowsAsText(t, store, stepRunsKey), []string{"issue,task,kind,place"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the key of step_starts after the way back = %v, want %v", got, want)
	}
	columns := `select string_agg(column_name, ',' order by column_name) from information_schema.columns
		where table_schema = current_schema() and table_name = 'step_starts'`
	if got, want := rowsAsText(t, store, columns), []string{"agent,issue,kind,owner_notice_ended_at,owner_told_launch,owner_told_session,place,record," +
		"run,sign_off_generation,sign_off_placeholder,sign_off_unproved,start_totals,started_at,starts,task"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the columns of step_starts after the way back = %v, want the release before's %v", got, want)
	}
	folded := []string{
		"LEGION-201 a step 1 3 legion-legion-legion-201-planner ended", "LEGION-201 a step 2 1 legion-legion-legion-201-implementer open",
		"LEGION-202 a merge 0 1 legion-legion-legion-202-merger open", "LEGION-202 a retro 0 1 legion-legion-legion-202-implementer ended",
		"LEGION-202 a step 6 1 legion-legion-legion-202-checker ended",
		"LEGION-203 a step 5 1 legion-legion-legion-203-architect open", "LEGION-204 a step 3 2 legion-legion-legion-204-tester uncounted",
		"LEGION-205 default step 2 1 legion-legion-legion-205-implementer ended", "LEGION-205 default step 4 1 legion-legion-legion-205-reviewer open",
		"LEGION-206 default retro 0 1 legion-legion-legion-206-implementer open", "LEGION-208 a step 1 1 legion-legion-legion-208-planner open",
		"LEGION-209 a step 3 1 legion-legion-legion-209-tester open",
		"LEGION-210 a merge 0 1 legion-legion-legion-210-merger ended", "LEGION-211 a merge 0 1 legion-legion-legion-211-merger ended",
	}
	if got := rowsAsText(t, store, `select concat_ws(' ', issue, task, kind, place, starts, agent, run) from step_starts
		order by issue, task, kind, place`); !reflect.DeepEqual(got, folded) {
		t.Fatalf("step_starts after the way back =\n%s\nwant the latest run of each place:\n%s", strings.Join(got, "\n"), strings.Join(folded, "\n"))
	}
	if got := timesRecorded(t, store, stepRunsVersion); got != 0 {
		t.Fatalf("the version rows of the migration after the way back = %d, want none", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from pg_proc where proname = 'step_run_role'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the functions step_run_role after the way back = %v, want none: the release before names no such function", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from plan_tasks where task = 'default'`); !reflect.DeepEqual(got, []string{"2"}) {
		t.Fatalf("the plans of one task after the way back = %v, want the two the migration wrote, which the release before reads", got)
	}
	if got := rowsAsText(t, store, `select column_name from information_schema.columns
		where table_schema = current_schema() and table_name = 'plan_tasks' and column_name = 'legacy_phase_counts'`); len(got) != 0 {
		t.Fatalf("the provenance columns after the twice-run way back = %q, want none", got)
	}
	if got := rowsAsText(t, store, keptCounts); !reflect.DeepEqual(got, counts) {
		t.Fatalf("the converted task counts after the way back = %q, want %q", got, counts)
	}

	// The release before's own statements over step_starts (record's step_starts.go, fact_writes.go
	// and step_agent.go, and claim_agent_from_steps): a start of a place, its kept write, its read,
	// the read of every run, the read of an agent's runs, and the agent of a claim.
	var starts int64
	if err := store.Pool().QueryRow(ctx, `insert into step_starts (issue, task, kind, place, starts, agent, run) values ($1, $2, $3, $4, 1, '', 'open')
		on conflict (issue, task, kind, place) do update set starts = step_starts.starts + 1, run = 'open', start_totals = null,
		owner_told_launch = 0, owner_told_session = '', owner_notice_ended_at = null
		returning starts`, "LEGION-201", "a", "step", 1).Scan(&starts); err != nil || starts != 4 {
		t.Fatalf("the release before's count of a start of LEGION-201's planner = %d, %v; want 4", starts, err)
	}
	execAll(t, store, `update step_starts set agent = 'legion-legion-legion-201-planner', started_at = now(), record = '{"generation": 1}'
		where issue = 'LEGION-201' and task = 'a' and kind = 'step' and place = 1`)
	if got := rowsAsText(t, store, `select concat_ws(' ', starts, agent, run, start_totals is null) from step_starts
		where issue = 'LEGION-201' and task = 'a' and kind = 'step' and place = 1`); !reflect.DeepEqual(got, []string{"4 legion-legion-legion-201-planner open t"}) {
		t.Fatalf("the release before's read of the place = %q, want the fourth start, open", got)
	}
	if got := rowsAsText(t, store, `select concat_ws(' ', issue, task, kind, place, starts, agent, run, coalesce((record->>'generation')::bigint, 0),
		owner_notice_ended_at is null) from step_starts where issue = any($1) order by issue, kind, place`, []string{"LEGION-205"}); !reflect.DeepEqual(got,
		[]string{"LEGION-205 default step 2 1 legion-legion-legion-205-implementer ended 1 t", "LEGION-205 default step 4 1 legion-legion-legion-205-reviewer open 1 t"}) {
		t.Fatalf("the release before's read of LEGION-205's runs = %q", got)
	}
	if got := rowsAsText(t, store, `select exists(select 1 from step_starts where agent = $1 and run <> 'ended')::text`,
		"legion-legion-legion-202-merger"); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("the release before's read of whether the merger runs a step = %q, want true", got)
	}
	if got := rowsAsText(t, store, `select coalesce(claim_agent_from_steps($1, $2), '')`, "LEGION-201", "legion-legion-legion-201-implementer"); !reflect.DeepEqual(got,
		[]string{"step:2:a"}) {
		t.Fatalf("the release before's claim_agent_from_steps of LEGION-201's implementer = %q, want step:2:a", got)
	}

	// The release before's own statements over the plan rows and the seven columns of plan_tasks the
	// migration drops (record's PutPlan, planTaskColumns, SetHeldStart and MoveTask): a write of a
	// plan task naming them, its read, the write of a task's held start and its clear, and a move.
	execAll(t, store,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-207', 2, 1, 'owner', 'doc-LEGION-207', 'legion-legion-legion-207-architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, part_of, owner_role, parent_ref, merges,
			steps_by_default, state, stopped_reason, running_kind, position, children_wait_start, children_wait_task,
			children_wait_reason, children_wait_readmission)
			values ('LEGION-207', 2, 'a', 1, 'Do a.', '{}', '', '', '', true, false, 'waiting', '', '', 0, '', '', '', null)`,
		`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
			values ('LEGION-207', 2, 'a', 1, 'implementer', 'implementation', '', 'implementer')`)
	if got := rowsAsText(t, store, `select concat_ws('|', task, quote_literal(part_of), quote_literal(owner_role), quote_literal(parent_ref),
		quote_literal(children_wait_start), coalesce(children_wait_readmission::text, 'null'), state) from plan_tasks
		where issue = 'LEGION-207' and generation = 2`); !reflect.DeepEqual(got, []string{"a|''|''|''|''|null|waiting"}) {
		t.Fatalf("the release before's read of LEGION-207's task = %q", got)
	}
	execAll(t, store,
		`update plan_tasks set children_wait_start = 'reviewing', children_wait_task = 'Review it.', children_wait_reason = 'a child is open'
			where issue = 'LEGION-209' and generation = 1 and task = 'a'`,
		`update plan_tasks set children_wait_start = '', children_wait_task = '', children_wait_reason = ''
			where issue = 'LEGION-209' and generation = 1 and task = 'a'`,
		`update plan_tasks set state = 'running', running_kind = 'step', position = 1 where issue = 'LEGION-207' and generation = 2 and task = 'a'`)
	if got := rowsAsText(t, store, `select concat_ws(' ', state, running_kind, position) from plan_tasks where issue = 'LEGION-207' and generation = 2`); !reflect.DeepEqual(got,
		[]string{"running step 1"}) {
		t.Fatalf("the release before's move of LEGION-207's task = %q, want it running at step 1", got)
	}

	// A no-plan run left by the release before during the rollback window is converted afresh.
	execAll(t, store, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-237', 'LEGION-237', 'LEGION', 'ran during rollback', 'reviewing', 1, 'needs_review', 'R', 1)`)

	if applied, err := migrateStepRuns(t, store); err != nil || applied != 1 {
		t.Fatalf("the roll forward = %d migrations, %v; want this one again", applied, err)
	}
	if got, want := rowsAsText(t, store, stepRunsKey), []string{"issue,generation,task,kind,place,starts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the key of step_starts after the roll forward = %v, want %v", got, want)
	}
	if got := rowsAsText(t, store, `select count(*)::text from step_starts where claim = '' or generation is null`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the runs of no claim or no generation after the roll forward = %v, want none", got)
	}
	if got := rowsAsText(t, store, `select concat_ws(' ', task, kind, place, starts, quote_literal(role)) from step_starts
		where issue = 'LEGION-201' order by task, kind, place, starts`); !reflect.DeepEqual(got, []string{"a step 1 4 'planner'", "a step 2 1 'implementer'"}) {
		t.Fatalf("the roles of LEGION-201's runs after the roll forward = %q, want each filled again from the plan rows in force", got)
	}
	if got := rowsAsText(t, store, keptCounts); !reflect.DeepEqual(got, counts) {
		t.Fatalf("the converted task counts after the roll forward = %q, want %q", got, counts)
	}
	if got, want := rowsAsText(t, store, `select issue || ' ' || legacy_phase_counts from plan_tasks
		where task = 'default' order by issue`), []string{"LEGION-205 false", "LEGION-206 false", "LEGION-237 true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the reset provenance after the roll forward = %q, want retained plans native and the new conversion legacy: %q", got, want)
	}

	// A released parent waiting on its open child keeps its wait through the way back, run twice,
	// and the roll forward, in a store of its own (stepRunsWaiting).
	waiting := stepRunsMigrated(t, stepRunsWaiting...)
	execAll(t, waiting, wayBackOf(t, stepRunsVersion, stepRunsRelease))
	execAll(t, waiting, wayBackOf(t, stepRunsVersion, stepRunsRelease))
	if got, want := rowsAsText(t, waiting, stepRunsWaitingKept), []string{"awaiting_children testing 'Test the widget.' 'a child is open' true LEGION-213 true -"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("LEGION-212's wait after the way back = %q, want it as the release before wrote it: %q", got, want)
	}
	if got := rowsAsText(t, waiting, `select concat_ws(' ', task, state) from plan_tasks where issue = 'LEGION-212'`); !reflect.DeepEqual(got, []string{"default running"}) {
		t.Fatalf("LEGION-212's plan after the way back = %q, want the plan of one task the migration wrote, which the release before reads", got)
	}
	if applied, err := migrateStepRuns(t, waiting); err != nil || applied != 1 {
		t.Fatalf("the roll forward over the waiting parent = %d migrations, %v; want this one again", applied, err)
	}
	assertStepRunsWaitingKept(t, waiting, "after the roll forward")
}

// Before the way back of 20261207052831 folds step_starts back to one row for each place, it copies
// the entry each place's runs raised onto the phases rows the release before reads it from, since
// this release raises a phase worker's entry on the run its start opens alone and leaves the
// worker's row as it stood (record.Store.PutPhase). Onto the row of each run's step (its role, task
// and place) go the facts of the place's latest run that raised an entry, the one of its highest
// entry: the number, the task sent, the task given with the entry and the generation it was given
// for, the phase the start moved from, whether that move was a move back, and the moment the run
// started, when its entry was raised. A role whose runs' highest entry no row of it holds, as a
// role whose rows a new generation folded into its row of no step, takes that run's facts on its
// row now as the release before picks it (the highest entry, then the later step). So the release
// before reads the entry this release raised, and its next raise rises above it. Here the implementing issue's
// implementer started its step 2 again on entry 5, on a move back from testing, and then its retro
// on entry 6, beside its rows of both steps, which still hold entry 3 and none; and the planning issue's
// planner, whose one row is the row of no step on entry 1, started its step 1 again on entry 2.
// Run twice, as a second rollback before any roll forward runs it, the way back leaves the rows as
// the first run left them.
//
// The fault it catches is a copy of an earlier run of the place than its latest (its control: the
// way back's first update of phases reading `order by issue, role, task, place, entry) e` in place
// of `order by issue, role, task, place, entry desc) e`, under which the row of the implementing issue's
// implementer's step 2 holds entry 3, 'implement it', its first run's).
func TestTheStepRunMigrationWayBackCopiesEachPlacesEntryOntoItsPhasesRow(t *testing.T) {
	t.Parallel()
	store := stepRunsMigrated(t)
	execAll(t, store,
		// The implementing issue's implementer moves back into its step 2 and then on into its retro: each
		// start ends the run of the place before it and raises its entry on the run it opens alone.
		`update step_starts set run = 'ended' where issue = 'LEGION-201' and task = 'a' and kind = 'step' and place = 2 and starts = 1`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, record, entry, entry_task, given_task,
			entry_from, entry_moved_back, branch, role) values
			('LEGION-201', 1, 'a', 'step', 2, 2, 'legion-legion-legion-201-implementer', '2026-12-02T02:00:00Z', 'ended', '{"generation": 1}',
				5, 'implement it again', 'the task composed again', 'testing', true, 'legion/LEGION-201', 'implementer'),
			('LEGION-201', 1, 'a', 'retro', 0, 1, 'legion-legion-legion-201-implementer', '2026-12-02T03:00:00Z', 'open', '{"generation": 1}',
				6, 'retro it', '', 'implementing', false, 'legion/LEGION-201', 'implementer')`,
		// The implementer's row of its retro, as this release writes a phase worker's row it
		// inserts: no entry, and no move back (record.Postgres.PutPhase).
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry_moved_back, step_task, step_place)
			values ('LEGION-201', 'implementer', '', '', 0, '', false, 'a', 0)`,
		// The planning issue's planner holds one row, of no step, on entry 1, as a new generation's fold
		// leaves it, and its step 1 starts again on entry 2.
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, entry_task, entry_moved_back)
			values ('LEGION-208', 'planner', '', '', 0, '', 1, 'plan it', false)`,
		`update step_starts set run = 'ended' where issue = 'LEGION-208' and task = 'a' and kind = 'step' and place = 1 and starts = 1`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, record, entry, entry_task, given_task,
			entry_from, entry_moved_back, branch, role) values
			('LEGION-208', 1, 'a', 'step', 1, 2, 'legion-legion-legion-208-planner', '2026-12-02T04:00:00Z', 'open', '{"generation": 1}',
				2, 'plan it again', 'the plan composed', '', false, 'legion/LEGION-208', 'planner')`,
	)
	// rows is each phases row of the two roles with the entry facts the release before reads of it.
	const rows = `select concat_ws(' ', issue, role, quote_literal(step_task), step_place, entry, quote_literal(entry_task),
		quote_literal(entry_given_task), entry_given_entry, entry_given_generation, coalesce(entry_from, '-'), entry_moved_back,
		coalesce(to_char(entry_raised_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), '-'))
		from phases where (issue, role) in (('LEGION-201', 'implementer'), ('LEGION-208', 'planner')) order by issue, role, step_task, step_place`
	copied := []string{
		"LEGION-201 implementer 'a' 0 6 'retro it' '' 0 0 implementing f 2026-12-02T03:00:00Z",
		"LEGION-201 implementer 'a' 2 5 'implement it again' 'the task composed again' 5 1 testing t 2026-12-02T02:00:00Z",
		"LEGION-208 planner '' 0 2 'plan it again' 'the plan composed' 2 1 - f 2026-12-02T04:00:00Z",
	}
	// now is each role's row now as the release before reads it of the rows of one issue and in its
	// statements over many: the highest entry, then the later step, by task and then place.
	const now = `select distinct on (issue, role) concat_ws(' ', issue, role, quote_literal(step_task), step_place, entry) from phases
		where (issue, role) in (('LEGION-201', 'implementer'), ('LEGION-208', 'planner'))
		order by issue, role, entry desc, step_task collate "C" desc, step_place desc`
	wayBack := wayBackOf(t, stepRunsVersion, stepRunsRelease)
	for run := 1; run <= 2; run++ {
		execAll(t, store, wayBack)
		if got := rowsAsText(t, store, rows); !reflect.DeepEqual(got, copied) {
			t.Fatalf("the phases rows after run %d of the way back =\n%s\nwant the entry of each place's latest run on the row of its step, and the role's highest on its row now where no row held it:\n%s",
				run, strings.Join(got, "\n"), strings.Join(copied, "\n"))
		}
		if got, want := rowsAsText(t, store, now), []string{"LEGION-201 implementer 'a' 0 6", "LEGION-208 planner '' 0 2"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the release before's rows now after run %d of the way back = %q, want %q: the rows of the entries the runs raised last", run, got, want)
		}
	}
}

// A run whose role holds no row of its step takes its entry from that role's row of no step: the
// release before read the step's entry there (record.StepRowOf) until the step's own row stood, as
// a planned issue's role does whose row a release before the plan rows wrote. A role that holds
// both takes the row of its step. The way back puts the entry back on that same row, so a roll
// forward after a rollback fills the run from it again, and a late report of the run still finds
// the entry its start raised. The planning issue's planner holds only a row of no step, on entry 1;
// the implementing issue's planner holds the row of its step 1 on entry 2 and a row of no step on entry 1.
//
// The faults it catches, each with its control in the migration's fill: a fill that reads only the
// row of the step, its condition
//
//	and (p.step_task = w.task and p.step_place = w.place or p.step_task = '' and p.step_place = 0)
//
// read as `and p.step_task = w.task and p.step_place = w.place`, under which the planning issue's run holds
// entry 0; and one that prefers the row of no step, its order
//
//	order by p.step_task = '' limit 1
//
// read as
//
//	order by p.step_task = '' desc limit 1
//
// under which the implementing issue's run holds entry 1, 'an earlier start'.
func TestTheStepRunMigrationTakesARunsEntryFromItsRolesRowOfNoStep(t *testing.T) {
	t.Parallel()
	store := stepRunsMigrated(t, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, pass, conflict_rounds, backward_moves, cap_told,
		entry, entry_task, entry_given_task, entry_given_entry, entry_given_generation, entry_from, entry_moved_back, step_task, step_place) values
		('LEGION-208', 'planner', '', '', 0, '', 0, 0, '{}', 0, 1, 'plan it', 'the plan''s task', 1, 1, 'admitted', false, '', 0),
		('LEGION-201', 'planner', '', '', 0, '', 0, 0, '{}', 0, 1, 'an earlier start', '', 0, 0, null, false, '', 0)`)
	const runs = `select concat_ws(' ', issue, task, kind, place, starts, role, entry, quote_literal(entry_task), quote_literal(given_task),
		quote_literal(entry_from)) from step_starts where issue in ('LEGION-201', 'LEGION-208') and kind = 'step' and place = 1 order by issue`
	want := []string{"LEGION-201 a step 1 2 planner 2 'plan it' '' ''", "LEGION-208 a step 1 1 planner 1 'plan it' 'the plan''s task' 'admitted'"}
	if got := rowsAsText(t, store, runs); !reflect.DeepEqual(got, want) {
		t.Fatalf("the planners' runs after the migration = %q, want each run's entry from the row of its step, else its role's row of no step: %q", got, want)
	}
	execAll(t, store, wayBackOf(t, stepRunsVersion, stepRunsRelease))
	if applied, err := migrateStepRuns(t, store); err != nil || applied != 1 {
		t.Fatalf("the roll forward after the way back = %d migrations, %v; want this one again", applied, err)
	}
	if got := rowsAsText(t, store, runs); !reflect.DeepEqual(got, want) {
		t.Fatalf("the planners' runs after the way back and the roll forward = %q, want the entries their starts raised: %q", got, want)
	}
}

// The table itself refuses a run of no claim (step_starts_claim_check): every run names the claim
// that runs it, so a writer that left the claim empty, by any route, is refused at its insert. The
// same row with a full claim is taken.
//
// The fault it catches is a table that takes a run of no claim. Its control drops from the
// migration
//
//	add constraint step_starts_claim_check check (claim <> ''),
//
// under which the insert of no claim is taken.
func TestTheStepRunTableRefusesAnEmptyClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	const insert = `insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role)
		values ('LEGION-1', 1, 'default', 'step', 3, $1, $2, 'ended', 0, 'legion/LEGION-1', 'tester')`
	if _, err := store.Pool().Exec(ctx, insert, 1, ""); !refusedBy(err, "23514", "step_starts_claim_check") {
		t.Fatalf("a run of no claim = %v, want step_starts_claim_check to refuse it (23514)", err)
	}
	if _, err := store.Pool().Exec(ctx, insert, 2, "legion-legion-legion-1-tester"); err != nil {
		t.Fatalf("the same run with a full claim: %v", err)
	}
	if got := rowsAsText(t, store, `select concat_ws(' ', starts, claim) from step_starts where issue = 'LEGION-1'`); !reflect.DeepEqual(got,
		[]string{"2 legion-legion-legion-1-tester"}) {
		t.Fatalf("the runs of LEGION-1 = %q, want the one of a full claim alone", got)
	}
}

// stepRunsHolds is the plan task and the copy of the hold of the two held issues, which the
// release before held with no phase for the hold and from admitted: where each task stands, its
// hold's reason, whether its hold's origin is unknown, and the issue's phase, held_from and
// hold_reason ('-' for null).
const stepRunsHolds = `select concat_ws(' ', t.issue, t.state, quote_literal(t.running_kind), t.position, quote_literal(t.hold_reason),
	t.hold_origin_unknown::text, i.phase, coalesce(i.held_from, '-'), coalesce(i.hold_reason, '-'))
	from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
	where t.issue in ('LEGION-221', 'LEGION-222') order by t.issue`

// stepRunsCopies is the copy of the hold of the two held issues alone: phase, held_from and
// hold_reason ('-' for null).
const stepRunsCopies = `select concat_ws(' ', key, phase, coalesce(held_from, '-'), coalesce(hold_reason, '-')) from issues
	where key in ('LEGION-221', 'LEGION-222') order by key`

// stepRunsPlans is the count of plan versions, tasks and steps the two held issues hold at
// their generation, and stepRunsStamps the step of the implementer row of the issue held with no phase.
const (
	stepRunsPlans = `select concat_ws(' ', i.key,
		(select count(*) from issue_plans plan where plan.issue = i.key and plan.generation = i.generation),
		(select count(*) from plan_tasks t where t.issue = i.key and t.generation = i.generation),
		(select count(*) from plan_steps s where s.issue = i.key and s.generation = i.generation))
		from issues i where i.key in ('LEGION-221', 'LEGION-222') order by i.key`
	stepRunsStamps = `select concat_ws(' ', issue, role, quote_literal(step_task), step_place) from phases
		where issue = 'LEGION-221' order by role`
)

// stepRunsCounterProvenance is the counter reset rule of each task in the held-origin fixture.
const stepRunsCounterProvenance = `select issue || ' ' || legacy_phase_counts from plan_tasks order by issue`

// heldWithNoPhaseAndAPlan is each issue that stands held with no phase for its hold (held_from
// null) and holds plan rows at its generation. The release before's aggregate write
// (workflow.Engine.WriteIssue there) refuses an issue whose plan rows derive another phase or hold
// than its copy names, and it derives a task held at no act as held from admitted, so it refuses
// every write of such an issue: after the way back none may stand.
const heldWithNoPhaseAndAPlan = `select i.key from issues i where i.phase = 'held' and i.held_from is null
	and exists (select 1 from issue_plans plan where plan.issue = i.key and plan.generation = i.generation) order by i.key`

// 20261207052831 keeps that the origin of a hold is unknown on the task it holds: the first issue, which
// the release before held with no phase for its hold, gets its plan of one task held at no act with
// plan_tasks.hold_origin_unknown true, and the second, held from admitted, its task held at the same
// no act with the column false, its origin known. The table holds the column to a held or stopped
// task at no act whose hold is not for its children (plan_tasks_hold_origin_unknown_check): it
// refuses the task running, at a step or held for its children, and takes it stopped. The reason of
// a hold ends with the hold, the issue's standing in held (issues_hold_reason_follows_hold): a hold
// with no held_from keeps its reason, and an issue that leaves held loses it. The way back, run
// twice, gives the first issue back the record the release before held of it, a hold of no phase with no
// plan rows and its implementer's phases row of no step, so no issue held with no phase holds a
// plan the release before's writer refuses; it keeps the second issue's plan, drops the column and writes
// 0020's body back, which leaves the copy as it stands until its next write clears the reason of a
// hold with no held_from. The roll forward writes the first issue's plan of one task again, held, as its
// copy, whose reason that write cleared, now says, with its origin unknown and its implementer's
// row stamped again, and keeps the origin admitted known.
//
// The faults it catches are a roll forward that loses the unknown origin (its control: the
// migration's `update plan_tasks t set hold_origin_unknown = true` read as `update plan_tasks t set
// hold_origin_unknown = false`, under which the first issue's task reads false after the migration), and
// a way back that keeps the plan of a hold of no phase (its control: the way back's delete of that
// plan removed, under which the first issue holds its plan after the way back).
func TestTheStepRunMigrationKeepsTheUnknownOriginOfAHoldOnItsTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	counterProvenance := []string{"LEGION-221 true", "LEGION-222 false"}
	store := emptyStore(t)
	migrateThrough(t, store, stepRunsVersion-1)
	execAll(t, store, `insert into issues (key, tree, project, title, phase, held_from, generation, status, rank, last_dispatch_seq) values
		('LEGION-221', 'LEGION-221', 'LEGION', 'held with no phase', 'held', null, 1, 'in_progress', 'A', 1),
		('LEGION-222', 'LEGION-222', 'LEGION', 'held from admitted', 'held', 'admitted', 1, 'in_progress', 'B', 1)`,
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry_moved_back)
			values ('LEGION-221', 'implementer', '', '', 0, '', false)`)
	if applied, err := migrateStepRuns(t, store); err != nil || applied != 1 {
		t.Fatalf("migrate through the step runs = %d migrations, %v; want this one", applied, err)
	}
	if got, want := rowsAsText(t, store, stepRunsHolds), []string{"LEGION-221 held '' 0 '' true held - -",
		"LEGION-222 held '' 0 '' false held admitted -"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the holds after the migration = %q, want %q", got, want)
	}
	if got := rowsAsText(t, store, stepRunsCounterProvenance); !reflect.DeepEqual(got, counterProvenance) {
		t.Fatalf("the holds' counter provenance after the migration = %q, want %q", got, counterProvenance)
	}
	if got, want := rowsAsText(t, store, stepRunsStamps), []string{"LEGION-221 implementer 'default' 2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the phases rows of LEGION-221 after the migration = %q, want %q: the fill stamps its task's step", got, want)
	}

	for _, refused := range []struct{ name, statement string }{
		{"running", `update plan_tasks set state = 'running' where issue = 'LEGION-221'`},
		{"at a step", `update plan_tasks set running_kind = 'step', position = 1 where issue = 'LEGION-221'`},
		{"held for its children", `update plan_tasks set hold_reason = 'children' where issue = 'LEGION-221'`},
	} {
		if _, err := store.Pool().Exec(ctx, refused.statement); !refusedBy(err, "23514", "plan_tasks_hold_origin_unknown_check") {
			t.Fatalf("a task whose hold's origin is unknown, %s = %v, want plan_tasks_hold_origin_unknown_check to refuse it (23514)", refused.name, err)
		}
	}
	execAll(t, store, `update plan_tasks set state = 'stopped', stopped_reason = 'stopped by its owner' where issue = 'LEGION-221'`,
		`update issues set hold_reason = 'task-stopped' where key = 'LEGION-221'`)
	if got, want := rowsAsText(t, store, stepRunsHolds), []string{"LEGION-221 stopped '' 0 '' true held - task-stopped",
		"LEGION-222 held '' 0 '' false held admitted -"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the holds after the stop = %q, want %q: the stopped task keeps its unknown origin, its copy its reason", got, want)
	}

	wayBack := wayBackOf(t, stepRunsVersion, stepRunsRelease)
	execAll(t, store, wayBack, wayBack)
	if got := rowsAsText(t, store, heldWithNoPhaseAndAPlan); len(got) != 0 {
		t.Fatalf("the issues held with no phase and a plan after the way back = %q, want none: the release before's writer refuses each", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'plan_tasks' and column_name = 'hold_origin_unknown'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the columns hold_origin_unknown after the way back = %q, want none", got)
	}
	if got, want := rowsAsText(t, store, stepRunsPlans), []string{"LEGION-221 0 0 0", "LEGION-222 1 1 5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan rows after the way back = %q, want %q: the hold of no phase has none, the hold from admitted keeps its plan", got, want)
	}
	if got, want := rowsAsText(t, store, stepRunsStamps), []string{"LEGION-221 implementer '' 0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the phases rows of LEGION-221 after the way back = %q, want %q: a row of no step, as the release before held it", got, want)
	}
	if got, want := rowsAsText(t, store, stepRunsCopies), []string{"LEGION-221 held - task-stopped", "LEGION-222 held admitted -"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the copies after the way back = %q, want %q: the way back leaves each copy as it stands", got, want)
	}
	execAll(t, store, `update issues set title = title where key = 'LEGION-221'`)
	if got, want := rowsAsText(t, store, stepRunsCopies), []string{"LEGION-221 held - -", "LEGION-222 held admitted -"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the copies after the release before's write of LEGION-221 = %q, want %q: 0020's body clears the reason of a hold with no held_from", got, want)
	}

	if applied, err := migrateStepRuns(t, store); err != nil || applied != 1 {
		t.Fatalf("the roll forward = %d migrations, %v; want this one again", applied, err)
	}
	if got, want := rowsAsText(t, store, stepRunsHolds), []string{"LEGION-221 held '' 0 '' true held - -",
		"LEGION-222 held '' 0 '' false held admitted -"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the holds after the roll forward = %q, want %q: the default task written again held with its origin unknown, the origin admitted known", got, want)
	}
	if got := rowsAsText(t, store, stepRunsCounterProvenance); !reflect.DeepEqual(got, counterProvenance) {
		t.Fatalf("the holds' counter provenance after the roll forward = %q, want the unknown hold reclassified: %q", got, counterProvenance)
	}
	if got, want := rowsAsText(t, store, stepRunsStamps), []string{"LEGION-221 implementer 'default' 2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the phases rows of LEGION-221 after the roll forward = %q, want %q: the fill stamps its task's step again", got, want)
	}
	execAll(t, store, `update issues set hold_reason = 'task-stopped' where key = 'LEGION-221'`,
		`update issues set hold_reason = 'escalated' where key = 'LEGION-222'`,
		`update issues set phase = 'admitted', held_from = null where key = 'LEGION-222'`)
	if got, want := rowsAsText(t, store, stepRunsCopies), []string{"LEGION-221 held - task-stopped", "LEGION-222 admitted - -"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the copies after the roll forward's writes = %q, want %q: a reason stays while its issue stands held and ends as it leaves", got, want)
	}
}

// main's marker-only count-0 rows are indistinguishable from ended uncounted runs, so their
// obligations move but their rows remain. Only placeholders this branch's way back marks can
// be removed on the roll forward. Disabling that marked-row delete fails the no-runs assertion;
// disabling the obligation copy fails the exact obligation roster.
func TestTheStepRunMigrationMovesSignOffsAndRestoresMainOnTheWayBack(t *testing.T) {
	t.Parallel()
	for _, rollback := range []struct {
		name         string
		belowSignOff bool
	}{
		{"step-run way back alone", false},
		{"step-run way back then main sign-off way back", true},
	} {
		t.Run(rollback.name, func(t *testing.T) {
			t.Parallel()
			st := emptyStore(t)
			migrateThrough(t, st, stepRunsVersion-1)
			s := signOffSeed{t: t, st: st}
			for _, key := range []string{"LEGION-501", "LEGION-502", "LEGION-503", "LEGION-504"} {
				s.issue(key, "retro", 1, nil, nil)
			}
			s.exec(`insert into step_starts (issue, task, kind, place, starts, agent, run, sign_off_generation, sign_off_unproved)
				values ('LEGION-501', 'default', 'step', 5, 0, '', 'ended', 1, null),
					('LEGION-502', 'default', 'step', 5, 0, '', 'ended', 1, 'unproved'),
					('LEGION-504', 'default', 'step', 5, 0, '', 'ended', 1, null)`)
			s.start("LEGION-503", "default", "step", 5, "ended", "acceptance", 1, nil)
			s.exec(`update step_starts set sign_off_generation = 1 where issue = 'LEGION-503'`)
			want := []string{"LEGION-501 1 owed", "LEGION-502 1 unproved", "LEGION-503 1 owed", "LEGION-504 1 owed"}
			obligations := func() []string {
				t.Helper()
				return rowsAsText(t, st, `select issue || ' ' || generation || ' ' || coalesce(unproved, 'owed')
					from step_sign_offs order by issue`)
			}
			if applied, err := migrateStepRuns(t, st); err != nil || applied != 1 {
				t.Fatalf("upgrade main's sign-offs = %d migrations, %v; want the step-run migration alone", applied, err)
			}
			if got := obligations(); !slices.Equal(got, want) {
				t.Fatalf("the main-era obligation roster = %v; want %v", got, want)
			}
			if got := rowsAsText(t, st, `select issue || ' ' || starts || ' ' || run from step_starts order by issue`); !slices.Equal(got,
				[]string{"LEGION-501 0 ended", "LEGION-502 0 ended", "LEGION-503 1 ended", "LEGION-504 0 ended"}) {
				t.Fatalf("the upgrade lost an ambiguous count-0 row or the real acceptance: %v", got)
			}

			// These obligations have no acceptance run. A runtime sign-off needs no fabricated run.
			for _, key := range []string{"LEGION-505", "LEGION-506"} {
				s.issue(key, "retro", 1, nil, nil)
				s.plan(key, 1, "running", "", "retro", 0, "implementer", "acceptance")
			}
			s.exec(`insert into step_sign_offs (issue, task, kind, place, generation, unproved)
				values ('LEGION-505', 'a', 'step', 2, 1, null), ('LEGION-506', 'a', 'step', 2, 1, 'unproved')`)
			want = append(want, "LEGION-505 1 owed", "LEGION-506 1 unproved")
			wayBack, err := migrations.WayBack(stepRunsVersion)
			if err != nil {
				t.Fatal(err)
			}
			execAll(t, st, wayBack)
			if got := rowsAsText(t, st, `select issue || ' ' || merges from plan_tasks order by issue`); !slices.Equal(got,
				[]string{"LEGION-501 true", "LEGION-502 true", "LEGION-503 true", "LEGION-504 true", "LEGION-505 true", "LEGION-506 true"}) {
				t.Fatalf("the way back left the tasks that main's sign-off backfill reads as merging %v; want each plan's one task", got)
			}
			if got := rowsAsText(t, st, `select concat_ws(' ', starts, run, agent, record->>'role',
				record->>'generation', (started_at is null)::text) from step_starts where issue = 'LEGION-503'`); !slices.Equal(got,
				[]string{"1 ended legion-legion-legion-503-architect acceptance 1 true"}) {
				t.Fatalf("the way back left the real acceptance as %v; want its count, ended mark, architect's claim, acceptance record and unknown moment", got)
			}
			if got := rowsAsText(t, st, `select issue || ' ' || sign_off_generation || ' ' || coalesce(sign_off_unproved, 'owed')
				from step_starts where sign_off_generation is not null order by issue`); !slices.Equal(got, want) {
				t.Fatalf("the way back did not restore main's exact obligation roster: %v; want %v", got, want)
			}
			if got := rowsAsText(t, st, `select issue || ' ' || starts || ' ' || run || ' ' || sign_off_placeholder
				from step_starts where issue in ('LEGION-504', 'LEGION-505', 'LEGION-506') order by issue`); !slices.Equal(got,
				[]string{"LEGION-504 0 ended false", "LEGION-505 0 ended true", "LEGION-506 0 ended true"}) {
				t.Fatalf("the way back did not distinguish its placeholders from the ambiguous run: %v", got)
			}
			if rollback.belowSignOff {
				older, err := migrations.WayBack(signOffWakeVersion)
				if err != nil {
					t.Fatal(err)
				}
				execAll(t, st, older)
				if owed, unproved := signOffsOwed(t, st), signOffsUnproved(t, st); len(owed) != 0 || len(unproved) != 0 {
					t.Fatalf("main's sign-off way back left %v owed and %v unproved", owed, unproved)
				}
				if applied, err := migrateStepRuns(t, st); err != nil || applied != 2 {
					t.Fatalf("both roll forwards = %d migrations, %v; want main's sign-off and step runs", applied, err)
				}
				if got := signOffsOwed(t, st); !slices.Equal(got, []string{"LEGION-503 1"}) {
					t.Fatalf("main's backfill after its way back owes %v; want the real acceptance alone", got)
				}
				if got := signOffsUnproved(t, st); !slices.Equal(got,
					[]string{"LEGION-501 1", "LEGION-502 1", "LEGION-504 1", "LEGION-505 1", "LEGION-506 1"}) {
					t.Fatalf("main's backfill after its way back left %v unproved; want each marker-only acceptance", got)
				}
			} else {
				if applied, err := migrateStepRuns(t, st); err != nil || applied != 1 {
					t.Fatalf("the step-run roll forward = %d migrations, %v; want one", applied, err)
				}
				if got := obligations(); !slices.Equal(got, want) {
					t.Fatalf("the roll forward dropped an obligation: %v; want %v", got, want)
				}
			}
			if got := rowsAsText(t, st, `select issue from step_starts where issue in ('LEGION-505', 'LEGION-506')`); len(got) != 0 {
				t.Fatalf("the roll forward kept marked placeholders as runs: %v; want no runs for either acceptance", got)
			}
			if got := rowsAsText(t, st, `select issue || ' ' || starts from step_starts where issue = 'LEGION-504'`); !slices.Equal(got,
				[]string{"LEGION-504 0"}) {
				t.Fatalf("the roll forward discarded the ambiguous ended uncounted run: %v", got)
			}
		})
	}
}
