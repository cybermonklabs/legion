package admit

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// convergeGeneration is the generation every tree of this file runs at. One is enough: what the
// convergence reads is the entry a role stands on, a phase worker's its run's, against the entry
// its claim was given, and both are counted within one generation.
const convergeGeneration = 1

// convergeRow is one shape the convergence is asked about: a running tree, a member of it
// standing in a worker phase and holding a slot, the role standing on seededEntry with the work of
// it, a phase worker on the entry its run stands on, and the claim as the one field this row is
// about leaves it.
//
// A row the convergence sends the work of that entry sets started. A row it leaves alone names a
// flip as well: the same fixture under keys of its own with that one field changed, which must be
// sent the work. Without it a row would read as quiet for a reason nobody stated — a tree the
// fixture never opened, a phase that names no role — and prove nothing about the field it names.
type convergeRow struct {
	name string
	// root and key are the tree's root and the member the convergence judges.
	root, key string
	// flipRoot and flipKey are the tree and member of the flipped copy, seeded beside this row
	// when flip is set.
	flipRoot, flipKey string
	// flip changes the one field this row is about into the shape that is sent the work. It is
	// required of a row that is not started and is never set on one that is.
	flip func(*convergeRow)
	// stands selects the phase of this fixture's default-line step.
	stands phase.Phase
	// closed records the root as a park left it: phase done at a status that is not todo.
	closed bool
	// unslotted leaves the member holding none of the cap's slots.
	unslotted bool
	// claimed records a claim of the role, in state and suspended by suspendedBy. A row without
	// one is a role the daemon holds no claim of at all, which was given nothing.
	claimed     bool
	state       supervise.ClaimState
	suspendedBy supervise.SuspendSource
	// given is the entry the claim was last queued a task of (record.RoleClaim.GivenEntry).
	given int64
	// holdsTask gives the claim a confirmed delivery of the member's own generation and phase:
	// the work of the entry it was given, which it is still holding.
	holdsTask bool
	// started is whether the convergence sends the member's role the work seededEntry names.
	started bool
	// why is what this row reads, and for a row that is left alone, the field its flip changes.
	why string
}

// convergeRows is the whole table: the shapes the convergence sends the work of their entry to,
// and the shapes it leaves alone, each of the second kind with the flip that must be sent it.
func convergeRows() []convergeRow {
	return []convergeRow{
		{
			name: "a live claim behind its entry", root: "LEGION-900", key: "LEGION-901", stands: phase.Testing,
			claimed: true, state: supervise.StateWorking, given: seededEntry - 1, started: true,
			why: "the claim runs and holds none of this entry's work: its turn outlived the phase its task was of, and nothing but this sends the work the entry names",
		},
		{
			name: "a role the daemon holds no claim of", root: "LEGION-902", key: "LEGION-903", stands: phase.Testing,
			started: true,
			why:     "a role with no claim row was given nothing, so it is behind every entry its run stands on, and the start creates the claim (workflow.StartOrOwe)",
		},
		{
			name: "a released claim behind its entry", root: "LEGION-904", key: "LEGION-905", stands: phase.Testing,
			claimed: true, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByReleased,
			given: seededEntry - 1, started: true,
			why: "no wake is armed for work the released claim was never given, so sending that entry's task is what brings its pod back",
		},
		{
			name: "a claim level with its entry", root: "LEGION-910", key: "LEGION-911", stands: phase.Testing,
			flipRoot: "LEGION-912", flipKey: "LEGION-913", flip: func(r *convergeRow) { r.given, r.started = seededEntry-1, true },
			claimed: true, state: supervise.StateWorking, given: seededEntry,
			why: "the claim was queued this entry's task already, and a second start would give the phase two tasks of one entry",
		},
		{
			name: "an idle claim already holding the work of its entry", root: "LEGION-914", key: "LEGION-915", stands: phase.Testing,
			flipRoot: "LEGION-916", flipKey: "LEGION-917", flip: func(r *convergeRow) { r.given, r.started = seededEntry-1, true },
			claimed: true, state: supervise.StateIdle, given: seededEntry, holdsTask: true,
			why: "the outbox held the start's task back because the claim already holds its phase's task and recorded the entry as given (supervise's EntryGiven), so the record says the work arrived and no second copy is sent",
		},
		{
			name: "a retired claim", root: "LEGION-920", key: "LEGION-921", stands: phase.Testing,
			flipRoot: "LEGION-922", flipKey: "LEGION-923",
			flip: func(r *convergeRow) {
				r.state, r.suspendedBy, r.started = supervise.StateSuspended, supervise.SuspendedByDaemon, true
			},
			claimed: true, state: supervise.StateRetired, given: seededEntry - 1,
			why: "this row changes the claim's state alone, to the one a stop leaves: starting the phase again would hand the operator back the worker they stopped",
		},
		{
			name: "a claim an operator suspended", root: "LEGION-924", key: "LEGION-925", stands: phase.Testing,
			flipRoot: "LEGION-926", flipKey: "LEGION-927",
			flip:    func(r *convergeRow) { r.suspendedBy, r.started = supervise.SuspendedByDaemon, true },
			claimed: true, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByOperator, given: seededEntry - 1,
			why: "this row changes suspended_by alone, from the daemon to the operator: a suspension that holds for the operator is woken by no start the daemon queues (supervise's RuleHolds), so only their own resume starts it",
		},
		{
			name: "a released claim level with its entry", root: "LEGION-930", key: "LEGION-931", stands: phase.Testing,
			flipRoot: "LEGION-932", flipKey: "LEGION-933", flip: func(r *convergeRow) { r.given, r.started = seededEntry-1, true },
			claimed: true, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByReleased, given: seededEntry,
			why: "this row changes the entry the claim was given alone, to its row's own: the released pod holds that entry's work and its wake is what brings it back",
		},
		{
			name: "a member of a closed tree", root: "LEGION-934", key: "LEGION-935", stands: phase.Testing,
			flipRoot: "LEGION-936", flipKey: "LEGION-937", flip: func(r *convergeRow) { r.closed, r.started = false, true },
			closed: true, claimed: true, state: supervise.StateWorking, given: seededEntry - 1,
			why: "this row changes the root's own record alone, to the one a park left: nothing of a tree that has left the workflow is started again until its re-admission",
		},
		{
			// The one holder record.AtWork answered false for was a merger whose READY a closed
			// design gate held, and that state is gone with READY: the merger merges the head it
			// read, so merging is a worker's phase and every role this pass reaches is at work.
			// The row stays as the backstop that keeps record.AtWork the one statement of what
			// work is, read here in the phase that used to be the exception.
			name: "a member in merging, the phase that was the exception", root: "LEGION-940", key: "LEGION-941", stands: phase.Merging,
			claimed: true, state: supervise.StateWorking, given: seededEntry - 1, started: true,
			why: "merging is a worker's phase on this release, so its merger is sent the work of the entry its run stands on as any other phase worker is (record.AtWork)",
		},
		{
			name: "a child's own sub-architect", root: "LEGION-944", key: "LEGION-945", stands: phase.Accepting,
			flipRoot: "LEGION-946", flipKey: "LEGION-947", flip: func(r *convergeRow) { r.stands, r.started = phase.Testing, true },
			claimed: true, state: supervise.StateWorking, given: seededEntry - 1,
			why: "this row changes the phase alone, to one a phase worker works: the member is no tree root, so its own sub-architect claim is the one claim the architect's reach leaves out (workflow.ArchitectAtWork), since its start carries no task and raises no entry",
		},
		{
			name: "an issue at work holding no slot", root: "LEGION-950", key: "LEGION-951", stands: phase.Testing,
			flipRoot: "LEGION-952", flipKey: "LEGION-953", flip: func(r *convergeRow) { r.unslotted, r.started = false, true },
			unslotted: true, claimed: true, state: supervise.StateWorking, given: seededEntry - 1,
			why: "this row changes the member's slot alone: the convergence walks the cap's slots, so an issue the daemon holds no slot for is given no delivery whatever its entry says",
		},
	}
}

// convergeCase is one seeded member and what the convergence owes it: its key, the role of its
// phase, whether that role is sent the work of seededEntry, and why.
type convergeCase struct {
	key     string
	role    claim.Role
	started bool
	why     string
}

// seedConvergeRows records every row of the table and the flipped copy of each row that is left
// alone, and answers the cases to read afterwards with the number of the cap's slots the fixture
// took. The cap is that number, so the pass promotes nothing and every start row a case reads is
// the convergence's own.
func seedConvergeRows(t *testing.T, pool *pgxpool.Pool, rows []convergeRow) ([]convergeCase, int) {
	t.Helper()
	var cases []convergeCase
	slots := 0
	seed := func(row convergeRow) {
		seedConvergeRow(t, pool, row)
		if !row.unslotted {
			slots++
		}
		cases = append(cases, convergeCase{key: row.key, role: recordtest.LineRole(row.stands), started: row.started, why: row.why})
	}
	for _, row := range rows {
		if row.started != (row.flip == nil) {
			t.Fatalf("the row %q is started = %t with a flip = %t, want a flip on the rows the convergence leaves alone and none on the rows it sends work to",
				row.name, row.started, row.flip != nil)
		}
		seed(row)
		if row.flip == nil {
			continue
		}
		flipped := row
		flipped.root, flipped.key, flipped.flip = row.flipRoot, row.flipKey, nil
		row.flip(&flipped)
		if !flipped.started {
			t.Fatalf("the flip of %q is not started, want the one field it changes to be what the convergence reads", row.name)
		}
		flipped.why = "the flip of " + row.name + ": " + row.why
		seed(flipped)
	}
	return cases, slots
}

// seedConvergeRow records one row: its tree, the member and its slot, the role's phases row, the
// role standing on seededEntry naming the work of that entry (a phase worker on the run of its
// step, recordtest.SeedEntry; the architect, which runs no step, on its row), and the claim with
// the entry it was given and the task it holds. The phases row names the role's claim token
// whether or not a claim row exists, as a transition writes it.
func seedConvergeRow(t *testing.T, pool *pgxpool.Pool, row convergeRow) {
	t.Helper()
	seedTreeAndMember(t, pool, row.root, row.key, row.stands, convergeGeneration, row.closed)
	if !row.unslotted {
		takeSlot(t, pool, row.key)
	}
	role := recordtest.LineRole(row.stands)
	if role == "" {
		t.Fatalf("the phase %s of %s names no role, and every row of this table stands in a phase one works", row.stands, row.key)
	}
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", testProject, err)
	}
	token, err := claim.NewToken(project, row.key, role)
	if err != nil {
		t.Fatalf("claim token of the %s of %s: %v", role, row.key, err)
	}
	if row.claimed {
		if seeded := putWorkerClaim(t, pool, row.root, row.key, role, convergeGeneration, row.state, row.suspendedBy); seeded != token {
			t.Fatalf("the claim of the %s of %s is %s, want the %s its phases row names", role, row.key, seeded, token)
		}
		if row.given != 0 {
			markGivenEntry(t, pool, token, row.given)
		}
		if row.holdsTask {
			putWorkerTask(t, pool, token, convergeGeneration, row.stands, true)
		}
	}
	seedStandingEntry(t, pool, record.PhaseRow{Issue: row.key, Role: role, Claim: token}, seededEntry, seededEntryTask(row.key), fixedNow)
}

// convergeStart is one start row of a member: its id, which says whether a later run wrote the
// row again — a replacement is a row of its own (record.Store.EnqueueStart) — with the role it
// starts, the task it carries and the entry that task is of.
type convergeStart struct {
	id    int64
	role  claim.Role
	task  string
	entry int64
}

// convergeStarts is every supervise start row of issue, oldest first.
func convergeStarts(t *testing.T, pool *pgxpool.Pool, issue string) []convergeStart {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, coalesce(payload->>'role', ''), coalesce(payload->>'task', ''),
		coalesce((payload->>'entry')::bigint, 0) from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issue)
	if err != nil {
		t.Fatalf("list the start rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var starts []convergeStart
	for rows.Next() {
		var start convergeStart
		var role string
		if err := rows.Scan(&start.id, &role, &start.task, &start.entry); err != nil {
			t.Fatalf("read a start row of %s: %v", issue, err)
		}
		start.role = claim.Role(role)
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the start rows of %s: %v", issue, err)
	}
	return starts
}

// assertConverged reads every case against the start rows its member holds: one row carrying the
// work of its phase entry, at that entry, for a case the convergence sends the work to, and no
// row at all for one it leaves alone.
func assertConverged(t *testing.T, pool *pgxpool.Pool, cases []convergeCase) {
	t.Helper()
	for _, c := range cases {
		starts := convergeStarts(t, pool, c.key)
		if !c.started {
			if len(starts) != 0 {
				t.Errorf("the start rows of %s = %+v, want none: %s", c.key, starts, c.why)
			}
			continue
		}
		if len(starts) != 1 {
			t.Errorf("the start rows of %s = %+v, want the one row the start is written as (workflow.StartOrOwe): %s", c.key, starts, c.why)
			continue
		}
		want := convergeStart{id: starts[0].id, role: c.role, task: seededEntryTask(c.key), entry: seededEntry}
		if starts[0] != want {
			t.Errorf("the start of %s = %+v, want %+v: the convergence sends the role the work of the entry it stands on (a phase worker's on its run, an architect's on its phases row), at that entry, so no completion in flight is refused for an entry nothing delivered. %s",
				c.key, starts[0], want, c.why)
		}
	}
}

// assertNoSecondStart reads that a second run of the convergence wrote nothing: every member
// holds the row ids it held before, so no row was replaced and none was added. A replacement
// carries the earlier row's creation time but an id of its own (record.Store.EnqueueStart), so
// the ids are what tell one write from two where the count cannot.
func assertNoSecondStart(t *testing.T, pool *pgxpool.Pool, cases []convergeCase, before map[string][]convergeStart) {
	t.Helper()
	for _, c := range cases {
		got := convergeStarts(t, pool, c.key)
		want := before[c.key]
		if len(got) != len(want) {
			t.Errorf("the start rows of %s after the second run = %+v, want the %+v the first left: %s", c.key, got, want, c.why)
			continue
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("the start row of %s after the second run = %+v, want the %+v the first wrote: the entry the row carries is the entry the role stands on, so the run that reads it again writes nothing. %s",
					c.key, got[i], want[i], c.why)
			}
		}
	}
}

// startsNow is the start rows every case's member holds, by key.
func startsNow(t *testing.T, pool *pgxpool.Pool, cases []convergeCase) map[string][]convergeStart {
	t.Helper()
	held := make(map[string][]convergeStart, len(cases))
	for _, c := range cases {
		held[c.key] = convergeStarts(t, pool, c.key)
	}
	return held
}

// applySweep applies one entry sweep, the fact the daemon's own ticker applies when nothing else
// of the project does (intake.EntrySweep, the daemon's tickEntrySweep).
func applySweep(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "entry-sweep", eventID, intake.EntrySweep{}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact %s: %v", eventID, err)
	}
}

// The admission pass sends every role of an issue at work whose claim is behind the entry its
// phases row names the work of that entry, and leaves every other role alone. The difference it
// closes is the record's own — the entry the transition raised against the entry the outbox
// recorded as given — so the state of the claim is no part of the answer: a live claim, an idle
// one and a role with no claim row at all are all behind their entry while they hold none of its
// work, and all three are sent it.
//
// What is left alone is each of the shapes a start may not reach: a claim an operator stopped or
// suspended, a released pod holding its own entry's work, a member of a tree that has left the
// workflow, an issue no worker of which has work where it stands, a child's own sub-architect,
// and an issue holding none of the cap's slots. Each of those rows is seeded twice — once as it
// is, and once with the one field it names changed — so none of them is quiet for a reason the
// row never claimed. What the rule does reach of a root's own architect is a table of its own
// (architect_sweep_test.go).
//
// The second pass is the pass that must write nothing: the given entry only moves when the outbox
// queues the delivery, and an admission pass runs again and again (the pass rule,
// Admission.Apply), so a pass that read the start it had just written as missing would write one
// for every pass until the lane ran.
func TestAnAdmissionPassConvergesEveryRoleBehindTheEntryItsRunNames(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cases, slots := seedConvergeRows(t, pool, convergeRows())
	admission := quiet(t, slots)

	tick(t, pool, admission, "converge-pass-1")
	assertConverged(t, pool, cases)

	written := startsNow(t, pool, cases)
	tick(t, pool, admission, "converge-pass-2")
	assertNoSecondStart(t, pool, cases, written)
}

// The sweep is the same convergence run with no fact of the project arriving (intake.EntrySweep,
// which admission answers with convergeEntries): it reads the project's issues, its slots and its
// line facts and sends the same roles the same work, so a quiet project closes the same
// differences a busy one does. Running it twice reads the term that keeps one entry to one start
// row: the second sweep finds the first sweep's row carrying that entry and writes nothing.
//
// It is the same table as the pass's, under a pool of its own, because the two must not be able
// to drift: a shape the pass sends work to and the sweep does not would mean a worker waiting on
// the project's next fact for work the record already names.
func TestTheEntrySweepConvergesEveryRoleBehindItsEntryWithNoFactArriving(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cases, slots := seedConvergeRows(t, pool, convergeRows())
	admission := quiet(t, slots)

	applySweep(t, pool, admission, "converge-sweep-1")
	assertConverged(t, pool, cases)

	written := startsNow(t, pool, cases)
	applySweep(t, pool, admission, "converge-sweep-2")
	assertNoSecondStart(t, pool, cases, written)
}

func TestEntrySweepResendsOpenTextlessStepObligation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		given int64
		send  bool
	}{
		{name: "already-given", given: 1, send: true},
		{name: "behind", given: 0, send: true},
		{name: "queued", given: 1},
		{name: "queued-level-resume", given: 1},
		{name: "pending", given: 1},
		{name: "pending-level-resume", given: 1},
		{name: "stale-assignment", given: 1, send: true},
		{name: "other-pending-task", given: 1, send: true},
		{name: "live", given: 1},
		{name: "retired", given: 1},
		{name: "declared-wait", given: 1},
		{name: "reported", given: 1},
		{name: "ended", given: 1},
		{name: "old-generation", given: 1},
		{name: "other-claim", given: 1},
		{name: "superseded-entry", given: 1},
		{name: "closed-episode", given: 1},
		{name: "paused", given: 1},
		{name: "backlog", given: 1},
		{name: "closed-tree", given: 1},
		{name: "removed-label", given: 1},
		{name: "loss-limit-before-delivery", given: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			const key, task = "LEGION-884", "default"
			const generation, entry, episode = 1, 1, 17
			const role = claim.RoleTester
			const subject = key + "/default/3/tester/1"
			ctx := t.Context()
			seedSlottedInPhase(t, pool, testProject, key, "U", phase.Testing, nil)
			state := supervise.StateFailed
			switch tc.name {
			case "live":
				state = supervise.StateIdle
			case "retired":
				state = supervise.StateRetired
			}
			token := putWorkerClaim(t, pool, key, key, role, generation, state, "")
			if _, err := pool.Exec(ctx, `update claims set given_entry = $2, served_entry = $2 where token = $1`, token, tc.given); err != nil {
				t.Fatal(err)
			}
			seedEntryRun(t, pool, key, role, record.RunEntry{Entry: entry}, fixedNow)
			run := entryRun(t, pool, key, role)
			if run.Ref.Generation() != generation || run.Ref.Task().String() != task || run.Ref.Position() != 3 ||
				run.Claim != token || run.Mark != record.RunOpen || run.Entry != (record.RunEntry{Entry: entry}) {
				t.Fatalf("seeded run = %+v; want the open, textless tester step 3 at entry 1 on %s", run, token)
			}
			if tc.name != "loss-limit-before-delivery" {
				seedOpenStepObligation(t, pool, run, subject, episode)
			}
			switch tc.name {
			case "queued", "queued-level-resume":
				start := record.SuperviseRequest{Op: "start", Tree: key, Role: role, Generation: generation,
					Phase: phase.Testing, PlanTask: task, Entry: entry, Task: "Testing work already on its way.", ResendEntry: true,
					OwedEffect: episode, ObligationGeneration: generation, Obligation: &record.ObligationRef{Kind: "step", Subject: subject, Episode: episode}}
				if tc.name == "queued-level-resume" {
					start.ResumeTask = true
					start.OwedEffect, start.ObligationGeneration, start.Obligation = 0, 0, nil
				}
				inTx(t, pool, func(tx pgx.Tx) {
					if err := workflow.StartOrOwe(ctx, tx, record.NewStore(), key, start, fixedNow); err != nil {
						t.Fatal(err)
					}
				})
			case "pending":
				putWorkerTask(t, pool, token, generation, phase.Testing, false)
				execSweepFixture(t, pool, `update pending_task_deliveries set plan_task = 'default', entry = 1 where claim_token = $1`, token)
			case "pending-level-resume":
				putWorkerTask(t, pool, token, generation, phase.Testing, false)
				execSweepFixture(t, pool, `update pending_task_deliveries set plan_task = 'default',
					phase_assignment_id = 'outbox:11', phase_assignment_entry = 1 where claim_token = $1`, token)
			case "stale-assignment":
				putWorkerTask(t, pool, token, generation, phase.Testing, false)
				execSweepFixture(t, pool, `update pending_task_deliveries set plan_task = 'default',
					phase_assignment_id = 'outbox:10', phase_assignment_entry = 1 where claim_token = $1`, token)
			case "other-pending-task":
				putWorkerTask(t, pool, token, generation, phase.Testing, false)
				execSweepFixture(t, pool, `update pending_task_deliveries set plan_task = 'other', entry = 1 where claim_token = $1`, token)
			case "declared-wait":
				inTx(t, pool, func(tx pgx.Tx) {
					if err := record.NewStore().PutRunWait(ctx, tx, run.Ref, token, record.RunWait{
						ID: "wait-1", Session: "ses_worker", WaitingOn: "external test", DeclaredAt: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: entry,
					}); err != nil {
						t.Fatal(err)
					}
				})
			case "reported":
				spSeedPhase(t, pool, record.PhaseRow{Issue: key, Role: role, Claim: token, StepTask: task, StepPlace: 3,
					HandoffRecord: "tester-report"})
			case "ended":
				inTx(t, pool, func(tx pgx.Tx) {
					if _, _, err := record.NewStore().EndRun(ctx, tx, run.Ref, ""); err != nil {
						t.Fatal(err)
					}
				})
			case "old-generation":
				execSweepFixture(t, pool, `update core_live_obligations set generation = 0 where issue = $1`, key)
			case "other-claim":
				execSweepFixture(t, pool, `update core_effects set effect = jsonb_set(effect, '{Workflow,Owe,Claim}', to_jsonb($2::text))
					where core = 'workflow' and subject = $1`, key, "legion-legion-legion-884-tester-2")
			case "superseded-entry":
				seedEntryRun(t, pool, key, role, record.RunEntry{Entry: 2}, fixedNow.Add(time.Second))
				execSweepFixture(t, pool, `update claims set given_entry = 2, served_entry = 2 where token = $1`, token)
			case "closed-episode":
				execSweepFixture(t, pool, `update core_obligation_tables set state = jsonb_set(state, '{Table,Entries}', '[]')
					where core = 'workflow' and project = $1`, testProject)
			case "paused":
				pauseTestProject(t, pool, fixedNow)
			case "backlog":
				execSweepFixture(t, pool, `update issues set status = 'backlog', dispatch_status = 'backlog' where key = $1`, key)
			case "closed-tree":
				execSweepFixture(t, pool, `update tree_lifecycles set cleanup_started = true where project = 'legion' and tree = $1`, key)
			case "removed-label":
				execSweepFixture(t, pool, `update issues set handed_over = false where key = $1`, key)
			}
			before := convergeStarts(t, pool, key)
			wantBefore := 0
			if tc.name == "queued" || tc.name == "queued-level-resume" {
				wantBefore = 1
			}
			if len(before) != wantBefore {
				t.Fatalf("start rows before repair = %+v; want %d", before, wantBefore)
			}

			records := record.NewStore()
			lastMove := movedAt(t, pool, key)
			sweepAt := lastMove.Add(time.Minute)
			engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories, LaunchFailureLimit: 1,
				Clock: func() time.Time { return sweepAt }}, nil, workflowtest.Core)
			if tc.name == "loss-limit-before-delivery" {
				applyUnsettled(t, pool, "supervise", "last-worker-loss", intake.ClaimFailed{
					Issue: key, Role: role, Claim: token, Reason: "the launch budget ran out", StartRow: 19,
				}, engine)
				if notices := gateNotices(t, pool, key, "worker-restarts-stopped"); len(notices) != 1 {
					t.Fatalf("at the loss limit, got %+v; want one diagnostic before admission reads the run", notices)
				}
			}
			admission := New(records, engine, 1, testProject, nil)
			admission.now = func() time.Time { return sweepAt }
			gate := entrySweepGateOpens(t, pool, admission)
			applyUnsettled(t, pool, "entry-sweep", "textless-owe", intake.EntrySweep{}, engine, admission)
			rows := convergeStarts(t, pool, key)
			if !tc.send {
				if gate || !slices.Equal(rows, before) {
					t.Fatalf("sweep gate open: %t, starts changed from %+v to %+v; want no replay", gate, before, rows)
				}
				if tc.name == "loss-limit-before-delivery" && len(gateNotices(t, pool, key, "worker-restarts-stopped")) != 1 {
					t.Fatal("the sweep disturbed the loss-limit diagnostic")
				}
				return
			}
			if len(rows) != 1 {
				t.Fatalf("ordinary entry sweep queued %d starts (gate open: %t); want one for the exact open step obligation %s/%d", len(rows), gate, subject, episode)
			}
			var start record.SuperviseRequest
			if err := pool.QueryRow(ctx, `select payload from outbox where id = $1`, rows[0].id).Scan(&start); err != nil {
				t.Fatal(err)
			}
			gotClaim, err := start.ClaimOf("legion", key)
			want := record.ObligationRef{Kind: "step", Subject: subject, Episode: episode}
			if !gate || err != nil || gotClaim != token || start.Generation != generation || start.PlanTask != task ||
				start.Role != role || start.Entry != entry || start.Phase != phase.Testing ||
				start.OwedEffect != episode || start.ObligationGeneration != generation || start.Obligation == nil || *start.Obligation != want ||
				!start.ResendEntry || start.ResumeTask || start.FreshSession || !strings.Contains(start.Task, "Resume the existing phase work.") {
				t.Fatalf("ordinary entry sweep queued %+v on %s (%v), gate open: %t; want rendered same-entry work on %s carrying %+v", start, gotClaim, err, gate, token, want)
			}
			if entrySweepGateOpens(t, pool, admission) {
				t.Fatal("the sweep gate still sees work after the start was queued")
			}
			applyUnsettled(t, pool, "entry-sweep", "textless-owe-again", intake.EntrySweep{}, engine, admission)
			if got := convergeStarts(t, pool, key); len(got) != 1 || got[0] != rows[0] {
				t.Fatalf("second sweep queued or replaced the deliverable start: before %+v, after %+v", rows, got)
			}
			var given, served int64
			if err := pool.QueryRow(ctx, `select given_entry, served_entry from claims where token = $1`, token).Scan(&given, &served); err != nil {
				t.Fatal(err)
			}
			if after := entryRun(t, pool, key, role); after.Ref != run.Ref || after.Entry != run.Entry || after.Mark != run.Mark ||
				given != tc.given || served != tc.given {
				t.Fatalf("repair changed the original run or claim counters: before %+v, after %+v, given/served %d/%d", run, after, given, served)
			}
			if got := movedAt(t, pool, key); !got.Equal(lastMove) {
				t.Fatalf("repair moved the issue at %s; want its previous move at %s", got, lastMove)
			}
			var minted int64
			if err := pool.QueryRow(ctx, `select minted from core_subjects where core = 'workflow' and subject = $1`, key).Scan(&minted); err != nil {
				t.Fatal(err)
			}
			if minted != episode+1 {
				t.Fatalf("repair minted a new effect: subject counter is %d; want %d", minted, episode+1)
			}
		})
	}
}

// Seed the durable state the hold conversion leaves before the first sweep.
func seedOpenStepObligation(t *testing.T, pool *pgxpool.Pool, run record.Run, subject string, episode int64) {
	t.Helper()
	ctx := t.Context()
	key, generation := run.Ref.Issue(), int64(run.Ref.Generation())
	atPhase, ok := run.Phase()
	if !ok {
		t.Fatalf("seed owe for run without a phase: %+v", run)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		at := fixedNow.UnixMilli()
		if _, err := tx.Exec(ctx, `insert into core_obligation_tables(core, project, now, state)
			select 'workflow', $1, $4, jsonb_build_object('Table', jsonb_build_object(
				'Entries', jsonb_build_array(jsonb_build_object('ID', ref, 'Created', $4::bigint,
					'WorkPoint', $4 + 120000, 'AlertPoint', $4 + 2000000, 'OutagePoint', $4 + 2010000, 'Deadline', $4 + 2020000)),
				'Highest', jsonb_build_array(ref), 'LastEffect', 3))
			from (select jsonb_build_object('Kind', 'step', 'Subject', $2::text, 'Episode', $3::bigint) as ref) id
			on conflict (core, project) do update set state = jsonb_set(
				jsonb_set(core_obligation_tables.state, '{Table,Entries}',
					(core_obligation_tables.state#>'{Table,Entries}') || (excluded.state#>'{Table,Entries}')),
				'{Table,Highest}', (core_obligation_tables.state#>'{Table,Highest}') || (excluded.state#>'{Table,Highest}'))`,
			testProject, subject, episode, at); err != nil {
			t.Fatalf("seed the project's open obligation table: %v", err)
		}
		if _, err := tx.Exec(ctx, `insert into core_subjects(core, subject, now, minted) values ('workflow', $1, $2, $3)
			on conflict (core, subject) do update set minted = greatest(core_subjects.minted, excluded.minted)`,
			key, at, episode+1); err != nil {
			t.Fatalf("seed the workflow runner's subject: %v", err)
		}
		if _, err := tx.Exec(ctx, `insert into core_effects(core, subject, id, kind, effect)
			values ('workflow', $1, $2, 'owe_entry', jsonb_build_object('Part', 'workflow', 'Issue', $1::text,
				'Workflow', jsonb_build_object('ID', $2::bigint, 'Kind', 'owe_entry',
					'Owe', jsonb_build_object('Task', $4::text, 'Claim', $3::text, 'Place', $5::int,
						'Role', $6::text, 'Phase', $7::text, 'Entry', $8::bigint))))`,
			key, episode, run.Claim, run.Ref.Task().String(), run.Ref.Position(), run.Role, atPhase, run.Entry.Entry); err != nil {
			t.Fatalf("seed the workflow runner's kept owed entry: %v", err)
		}
		if _, err := tx.Exec(ctx, `insert into core_live_obligations(core, project, issue, generation, kind, subject, episode)
			values ('workflow', $1, $2, $5, 'step', $3, $4)`, testProject, key, subject, episode, generation); err != nil {
			t.Fatalf("seed the workflow runner's live obligation projection: %v", err)
		}
	})
}

func execSweepFixture(t *testing.T, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	result, err := pool.Exec(t.Context(), query, args...)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("change sweep fixture: %v, %d rows changed; want one", err, result.RowsAffected())
	}
}

func TestEntrySweepResendsOnlyTheOwedJoinedMember(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                          string
		reported, technical, approved bool
	}{
		{name: "missing-reviewer"},
		{name: "reported-reviewer", reported: true},
		{name: "technical-review-undecided", technical: true},
		{name: "technical-review-approved", technical: true, approved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			const key, task, episode = "LEGION-885", "default", 18
			const subject = key + "/default/4/reviewer/4"
			const testerSubject, testerEpisode = key + "/default/3/tester/3", 17
			records := record.NewStore()
			seedSlottedInPhase(t, pool, testProject, key, "U", phase.Testing, nil)
			tester := putWorkerClaim(t, pool, key, key, claim.RoleTester, 1, supervise.StateIdle, "")
			reviewer := putWorkerClaim(t, pool, key, key, claim.RoleReviewer, 1, supervise.StateFailed, "")
			markGivenEntry(t, pool, reviewer, 4)
			execSweepFixture(t, pool, `update plan_steps set together = true
				where issue = $1 and generation = 1 and task = 'default' and position = 4`, key)
			const head = "joined-review-head"
			if tc.technical {
				execSweepFixture(t, pool, `update claims set served_entry = given_entry where token = $1`, reviewer)
				requested := 0
				pr := record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch(key),
					HeadSHA: head, CheckedHead: head, State: record.PullRequestOpen, Base: "main", Generation: 1,
					Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
					ReviewsRequested: &requested, HeadChecks: record.HeadChecksConcluded, StateReadAt: fixedNow, EvidenceReadAt: fixedNow}
				inTx(t, pool, func(tx pgx.Tx) {
					if err := records.PutPullRequest(ctx, tx, pr); err != nil {
						t.Fatal(err)
					}
				})
				row := record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: reviewer, StepTask: task, StepPlace: 4,
					HandoffCommit: head, HandoffRecord: "joined-technical-review", HandoffVersion: 1,
					HandoffSession: "ses_reviewer", CompletedAt: fixedNow.Add(time.Second)}
				if tc.approved {
					row.Decision = &record.ReviewDecision{State: "approved", Head: head, Person: true}
					row.ReviewedHead = head
				}
				spSeedPhase(t, pool, row)
			}
			seedEntryRun(t, pool, key, claim.RoleTester, record.RunEntry{Entry: 3, Task: "Run the existing checks."}, fixedNow)
			if tc.technical {
				seedOpenStepObligation(t, pool, entryRun(t, pool, key, claim.RoleTester), testerSubject, testerEpisode)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				startStepRun(t, tx, records, key, 1, task, record.TaskPlace{Kind: record.PlaceStep, Position: 4},
					reviewer, record.RunEntry{Entry: 4, Task: "Review the current joined work."}, fixedNow)
				live := record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleTester, Generation: 1,
					Phase: phase.Testing, PlanTask: task, Entry: 3, Task: "Run the existing checks."}
				if tc.technical {
					live.OwedEffect, live.ObligationGeneration = testerEpisode, 1
					live.Obligation = &record.ObligationRef{Kind: "step", Subject: testerSubject, Episode: testerEpisode}
				}
				if err := workflow.StartOrOwe(ctx, tx, records, key, live, fixedNow); err != nil {
					t.Fatal(err)
				}
			})
			run := entryRun(t, pool, key, claim.RoleReviewer)
			if run.Ref.Position() != 4 || run.Role != claim.RoleReviewer || run.Claim != reviewer || run.Mark != record.RunOpen {
				t.Fatalf("seeded reviewer run = %+v; want the open later member at step 4", run)
			}
			if tc.technical && !run.PullRequest.Names("acme/widgets", 42) {
				t.Fatalf("the joined review run named %+v; want its own pull request acme/widgets#42", run.PullRequest)
			}
			seedOpenStepObligation(t, pool, run, subject, episode)
			if tc.reported {
				inTx(t, pool, func(tx pgx.Tx) {
					if err := records.ReportJoinedStep(ctx, tx, key, 1, task, 4, 0); err != nil {
						t.Fatal(err)
					}
				})
			}
			current := issue(t, pool, key)
			wantRunning := 2
			if tc.reported {
				wantRunning = 1
			}
			before := convergeStarts(t, pool, key)
			if current.Phase != phase.Testing || len(current.Running) != wantRunning ||
				len(before) != 1 || before[0].role != claim.RoleTester || before[0].entry != 3 {
				t.Fatalf("joined fixture phase %s, running %+v, starts %+v; want %d running and only tester queued on entry 3", current.Phase, current.Running, before, wantRunning)
			}
			if !tc.reported && !slices.ContainsFunc(current.Running, func(step record.RunningStep) bool {
				return step.Role == claim.RoleReviewer && step.Place.Position == 3 && step.At.Position == 4
			}) {
				t.Fatalf("reviewer did not stand at member step 4 of tester's group: %+v", current.Running)
			}

			engine := twoStepsEngine()
			admission := New(records, engine, 1, testProject, nil)
			applyUnsettled(t, pool, "entry-sweep", "joined-entry-owe", intake.EntrySweep{}, engine, admission)
			if tc.technical {
				var given, served int64
				if err := pool.QueryRow(ctx, `select given_entry, served_entry from claims where token = $1`, reviewer).Scan(&given, &served); err != nil {
					t.Fatal(err)
				}
				if given != 4 || served != 4 {
					t.Fatalf("the technical review counters changed to %d/%d; want 4/4", given, served)
				}
			}
			starts := convergeStarts(t, pool, key)
			if tc.approved {
				if !slices.Equal(starts, before) {
					t.Fatalf("deciding the reviewer changed the tester's queued start: before %+v, after %+v", before, starts)
				}
				var leadUnchanged, onlyReviewTaken, reviewOwed, testerOwed bool
				if err := pool.QueryRow(ctx, `select position = 3 and running_kind = 'step',
						cardinality(join_reported) = 1 and 4 = any(join_reported),
						exists(select 1 from core_live_obligations where core = 'workflow' and project = $2
							and issue = $1 and subject = $3 and episode = $4),
						exists(select 1 from core_live_obligations where core = 'workflow' and project = $2
							and issue = $1 and subject = $5 and episode = $6)
					from plan_tasks where issue = $1 and generation = 1 and task = 'default'`,
					key, testProject, subject, int64(episode), testerSubject, int64(testerEpisode)).
					Scan(&leadUnchanged, &onlyReviewTaken, &reviewOwed, &testerOwed); err != nil {
					t.Fatal(err)
				}
				if !leadUnchanged || !onlyReviewTaken || reviewOwed || !testerOwed {
					t.Fatalf("approved member: tester still leads %t, only review taken %t, review debt live %t, tester debt live %t; want only the review finished",
						leadUnchanged, onlyReviewTaken, reviewOwed, testerOwed)
				}
				applyUnsettled(t, pool, "entry-sweep", "joined-entry-owe-again", intake.EntrySweep{}, engine, admission)
				if again := convergeStarts(t, pool, key); !slices.Equal(again, before) {
					t.Fatalf("another sweep changed the tester's start: before %+v, after %+v", before, again)
				}
				return
			}
			if tc.reported {
				if !slices.Equal(starts, before) {
					t.Fatalf("reported joined member changed the starts: before %+v, after %+v", before, starts)
				}
				return
			}
			if len(starts) != 2 || starts[0] != before[0] {
				t.Fatalf("joined sweep starts = %+v; want original tester %+v and one reviewer resend", starts, before[0])
			}
			var start record.SuperviseRequest
			if err := pool.QueryRow(ctx, `select payload from outbox where id = $1`, starts[1].id).Scan(&start); err != nil {
				t.Fatal(err)
			}
			token, err := start.ClaimOf("legion", key)
			if err != nil || token != reviewer || token == tester || start.Entry != 4 || start.PlanTask != task ||
				start.Phase != phase.Testing || start.Role != claim.RoleReviewer || start.OwedEffect != episode ||
				start.ObligationGeneration != 1 || start.Obligation == nil || *start.Obligation != (record.ObligationRef{Kind: "step", Subject: subject, Episode: episode}) ||
				!start.ResendEntry || !strings.Contains(start.Task, "Review the current joined work.") {
				t.Fatalf("joined sweep queued %+v for %s (%v); want the exact reviewer obligation %s", start, token, err, subject)
			}
			if tc.technical {
				if !strings.Contains(start.Task, "acme/widgets#42 with no review that decides it") {
					t.Fatalf("the resent member entry does not tell the reviewer why its round is stuck: %q", start.Task)
				}
				if told := gateNotices(t, pool, key, "review-stuck"); len(told) != 0 {
					t.Fatalf("judging the member's owed entry told the architect of the round again: %+v", told)
				}
				if got := issue(t, pool, key); got.Phase != phase.Testing || len(got.Running) != 2 {
					t.Fatalf("resending an unreported reviewer changed the group: phase %s, running %+v", got.Phase, got.Running)
				}
				applyUnsettled(t, pool, "entry-sweep", "joined-entry-owe-again", intake.EntrySweep{}, engine, admission)
				if again := convergeStarts(t, pool, key); !slices.Equal(again, starts) {
					t.Fatalf("another sweep changed the joined starts: before %+v, after %+v", starts, again)
				}
			}
		})
	}
}

// TestEntrySweepJudgesATechnicalReviewBeforeResending starts from the held reviewer an earlier
// release wrote (its technical handoff taken on entry 7, its claim failed with entry 7 given and
// served, no start queued) as the obsolete-holds migration leaves it: the task back in reviewing,
// one bare open step debt on the same entry. The review round, not the sweep, decides what that
// debt comes to: a round stuck on the reviewer resends that entry once with the reason it is stuck
// for; a round its decision ends moves and finishes the debt; an approval that waits on GitHub
// alone finishes it in place. A completion of an earlier round is no answer of this run's. A round
// that waits on what its reviewer does not give keeps the debt, which opens the entry sweep's gate
// until a sweep has judged it, and not after (OwesEntryWork): each later sweep would judge it again
// and send nothing.
func TestEntrySweepJudgesATechnicalReviewBeforeResending(t *testing.T) {
	t.Parallel()
	const head, earlier = "review-head", "earlier-head"
	for _, tc := range []struct {
		name string
		// decision is the verdict the reviewer's row holds, "" for none; decided is the head it
		// decides and completed the head the reviewer completed at, the pull request's head
		// where "".
		decision, decided, completed string
		person                       bool
		// waitingRead leaves GitHub's answer whether the head merges unread.
		waitingRead bool
		// earlierRound has the reviewer's completion stand from before this run was raised.
		earlierRound bool
		// deferredRead has the reviewer's completion defer the round's notice to a read of GitHub
		// at the pull request's head; mergeForward has the head conflict, with its merge forward
		// asked of the implementer. Either is a wait of the undecided round on another than its
		// reviewer (the engine's undecidedRoundWaits), which keeps the debt and sends nothing.
		deferredRead, mergeForward bool
		wantPhase                  phase.Phase
		// wantReason is the part of the round's stuck reason the resent entry names, "" where the
		// sweep sends the reviewer nothing.
		wantReason string
		// wantOpen is whether the reviewer's debt is still live after the sweep.
		wantOpen   bool
		savedRetry bool
	}{
		{name: "missing-verdict", wantPhase: phase.Reviewing, wantReason: "acme/widgets#42 with no review that decides it", wantOpen: true},
		{name: "missing-verdict-after-explicit-retry", wantPhase: phase.Reviewing, wantReason: "acme/widgets#42 with no review that decides it",
			wantOpen: true, savedRetry: true},
		{name: "approved-current-head", decision: "approved", person: true, wantPhase: phase.Accepting},
		{name: "changes-requested", decision: "changes_requested", wantPhase: phase.Implementing},
		{name: "approved-stale-head", decision: "approved", decided: earlier, completed: earlier, wantPhase: phase.Reviewing,
			wantReason: "which does not approve head " + head, wantOpen: true},
		{name: "person-approved-unread-head", decision: "approved", person: true, completed: earlier, wantPhase: phase.Reviewing,
			wantReason: "so it has not read the approved code", wantOpen: true},
		{name: "approved-awaits-mergeability", decision: "approved", person: true, waitingRead: true, wantPhase: phase.Reviewing},
		{name: "earlier-round-handoff", earlierRound: true, wantPhase: phase.Reviewing, wantOpen: true},
		{name: "undecided-awaits-deferred-read", deferredRead: true, wantPhase: phase.Reviewing, wantOpen: true},
		{name: "undecided-awaits-merge-forward", mergeForward: true, wantPhase: phase.Reviewing, wantOpen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			const key, task = "LEGION-886", "default"
			const generation, place, entry, episode = 1, 4, 7, 19
			const subject = key + "/default/4/reviewer/7"
			const role = claim.RoleReviewer
			const work = "Review this task's recorded head."
			records := record.NewStore()
			seedSlottedInPhase(t, pool, testProject, key, "U", phase.Reviewing, nil)
			requested := 0
			pr := record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch(key),
				HeadSHA: head, CheckedHead: head, State: record.PullRequestOpen, Base: "main", Generation: generation,
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
				ReviewsRequested: &requested, HeadChecks: record.HeadChecksConcluded, StateReadAt: fixedNow, EvidenceReadAt: fixedNow}
			if tc.waitingRead {
				pr.Mergeability, pr.MergeState = record.MergeabilityUnknown, ""
			}
			if tc.mergeForward {
				pr.ConflictingHead = head
				pr.MergeForward = &record.MergeForward{Head: head, Base: "main", Role: claim.RoleImplementer, Phase: phase.Reviewing,
					Why: record.ConflictMergeNext, AskedAt: fixedNow}
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if err := records.PutPullRequest(ctx, tx, pr); err != nil {
					t.Fatal(err)
				}
			})
			token := putWorkerClaim(t, pool, key, key, role, generation, supervise.StateFailed, "")
			execSweepFixture(t, pool, `update claims set given_entry = $2, served_entry = $2 where token = $1`, token, int64(entry))
			raised, completedAt := fixedNow.Add(-time.Minute), fixedNow
			if tc.earlierRound {
				completedAt = raised.Add(-time.Minute)
			}
			row := record.PhaseRow{Issue: key, Role: role, Claim: token, StepTask: task, StepPlace: place,
				HandoffCommit: cmp.Or(tc.completed, head), HandoffRecord: "technical-review", HandoffVersion: 1,
				HandoffSession: "ses_worker", CompletedAt: completedAt}
			if tc.decision != "" {
				decided := cmp.Or(tc.decided, head)
				row.Decision = &record.ReviewDecision{State: tc.decision, Head: decided, Person: tc.person}
				row.ReviewedHead = decided
			}
			if tc.deferredRead {
				row.Decision = &record.ReviewDecision{DeferredStuck: &record.DeferredReviewStuck{Repo: pr.Repo, Number: pr.Number,
					Head: head, HandoffRecord: row.HandoffRecord, HandoffVersion: row.HandoffVersion}}
			}
			seedStandingEntry(t, pool, row, entry, work, raised)
			run := entryRun(t, pool, key, role)
			if tc.savedRetry {
				const given = "Review this task's recorded head. Reason: the operator retried this phase's worker."
				pull := record.PullRequestSnapshot{Known: true, Repo: pr.Repo, Number: pr.Number}
				inTx(t, pool, func(tx pgx.Tx) {
					if err := records.GiveRunTask(ctx, tx, run.Ref, given, pull); err != nil {
						t.Fatal(err)
					}
				})
				run = entryRun(t, pool, key, role)
				if run.Entry.Given != given || run.Entry.GivenPull != pull {
					t.Fatalf("precondition: missing saved operator retry: %+v", run.Entry)
				}
			}
			if run.Ref.Position() != place || run.Ref.Task().String() != task || run.Ref.Generation() != generation ||
				run.Claim != token || run.Entry.Entry != entry || run.Mark != record.RunOpen || !run.PullRequest.Names(pr.Repo, pr.Number) {
				t.Fatalf("precondition: have %+v, want the current open reviewer entry %d of %s at its exact pull request", run, entry, task)
			}
			seedOpenStepObligation(t, pool, run, subject, episode)
			if got := convergeStarts(t, pool, key); len(got) != 0 {
				t.Fatalf("precondition: no start is pending, got %+v", got)
			}
			liveDebt := func() bool {
				t.Helper()
				var open bool
				if err := pool.QueryRow(ctx, `select exists(select 1 from core_live_obligations
					where core='workflow' and project=$1 and issue=$2 and subject=$3 and episode=$4)`,
					testProject, key, subject, int64(episode)).Scan(&open); err != nil {
					t.Fatal(err)
				}
				return open
			}
			// The handoff the reviewer gave is its work of this entry; no answer of the round
			// takes it back or rewrites it.
			handoff := func() string {
				t.Helper()
				var got string
				if err := pool.QueryRow(ctx, `select concat_ws('|', handoff_commit, handoff_record, handoff_version,
						handoff_session, completed_at)
					from phases where (issue, step_task, step_place, role, claim) = ($1, $2, $3, $4, $5)`,
					key, task, place, role, token).Scan(&got); err != nil {
					t.Fatalf("read the reviewer's handoff: %v", err)
				}
				return got
			}
			saved := handoff()

			engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
				Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			admission := New(records, engine, 1, testProject, nil)
			gate := entrySweepGateOpens(t, pool, admission)
			applyUnsettled(t, pool, "entry-sweep", "technical-review-owe", intake.EntrySweep{}, engine, admission)
			if got := issue(t, pool, key); got.Phase != tc.wantPhase {
				t.Fatalf("the sweep left the review in %s (gate %t); want %s for verdict %q", got.Phase, gate, tc.wantPhase, tc.decision)
			}
			if open := liveDebt(); open != tc.wantOpen {
				t.Fatalf("after the sweep the reviewer's debt is live %t; want %t", open, tc.wantOpen)
			}
			if told := gateNotices(t, pool, key, "review-stuck"); len(told) != 0 {
				t.Fatalf("judging the owed entry told the architect of the round again: %+v", told)
			}
			starts := convergeStarts(t, pool, key)
			rows := slices.DeleteFunc(slices.Clone(starts), func(start convergeStart) bool { return start.role != role })
			if tc.wantReason == "" {
				if len(rows) != 0 {
					t.Fatalf("the sweep queued a reviewer start though the round needs no reviewer: %+v", rows)
				}
			} else {
				if !gate || len(rows) != 1 {
					t.Fatalf("the sweep queued %d reviewer starts for a round stuck on its reviewer (gate %t); want one", len(rows), gate)
				}
				var start record.SuperviseRequest
				if err := pool.QueryRow(ctx, `select payload from outbox where id = $1`, rows[0].id).Scan(&start); err != nil {
					t.Fatal(err)
				}
				gotClaim, err := start.ClaimOf("legion", key)
				want := record.ObligationRef{Kind: "step", Subject: subject, Episode: episode}
				if err != nil || gotClaim != token || start.Generation != generation || start.PlanTask != task || start.Role != role ||
					start.Entry != entry || !strings.Contains(start.Task, work) || !start.ResendEntry || start.OwedEffect != episode ||
					start.ObligationGeneration != generation || start.Obligation == nil || *start.Obligation != want {
					t.Fatalf("the sweep queued %+v on %s (%v); want the same review entry carrying %+v", start, gotClaim, err, want)
				}
				if !strings.Contains(start.Task, tc.wantReason) {
					t.Fatalf("the resent entry does not tell the reviewer why its round is stuck: task %q, want %q in it", start.Task, tc.wantReason)
				}
			}
			applyUnsettled(t, pool, "entry-sweep", "technical-review-owe-again", intake.EntrySweep{}, engine, admission)
			if got := convergeStarts(t, pool, key); !slices.Equal(got, starts) {
				t.Fatalf("another sweep changed the queued starts: before %+v, after %+v", starts, got)
			}
			if told := gateNotices(t, pool, key, "review-stuck"); len(told) != 0 {
				t.Fatalf("another sweep told the architect of the round: %+v", told)
			}
			if got, open := issue(t, pool, key), liveDebt(); got.Phase != tc.wantPhase || open != tc.wantOpen {
				t.Fatalf("another sweep moved the review to %s with its debt live %t; want %s and %t", got.Phase, open, tc.wantPhase, tc.wantOpen)
			}
			if got := handoff(); got != saved {
				t.Fatalf("the judgement changed the reviewer's handoff: before %s, after %s", saved, got)
			}
			if tc.wantPhase == phase.Reviewing {
				if after := entryRun(t, pool, key, role); after.Ref != run.Ref || after.Entry != run.Entry || after.Mark != record.RunOpen {
					t.Fatalf("the repair changed the original review run: before %+v, after %+v", run, after)
				}
				if tc.wantReason == "" {
					// The round that still stands owes the sweep nothing more: its debt was
					// finished, is no debt the round judges, or waits on what its reviewer does not
					// give, which the next pass judges again. A gate that counted the waiting debt
					// would apply a sweep a minute for as long as the round waits, each judging it
					// again and sending nothing. Before any pass judged it, the waiting debt opened
					// the gate.
					if waits := tc.deferredRead || tc.mergeForward; waits && !gate {
						t.Fatalf("before the first sweep the gate stood shut for the reviewer's debt no pass had judged; want it open")
					}
					if entrySweepGateOpens(t, pool, admission) {
						t.Fatalf("after the sweeps judged the round, the entry sweep's gate still opens with the reviewer's debt live %t; want it shut until a pass finds the round changed", tc.wantOpen)
					}
				}
			}
		})
	}
}
