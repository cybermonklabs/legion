package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const convergeGeneration = 1

type convergeRow struct {
	name              string
	root, key         string
	flipRoot, flipKey string
	flip              func(*convergeRow)
	stands            phase.Phase
	lingers           bool
	unslotted         bool
	claimed           bool
	state             supervise.ClaimState
	suspendedBy       supervise.SuspendSource
	given             int64
	holdsTask         bool
	started           bool
	why               string
}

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
			name: "a member of a tree that lingers", root: "LEGION-934", key: "LEGION-935", stands: phase.Testing,
			flipRoot: "LEGION-936", flipKey: "LEGION-937", flip: func(r *convergeRow) { r.lingers, r.started = false, true },
			lingers: true, claimed: true, state: supervise.StateWorking, given: seededEntry - 1,
			why: "this row changes the root's own record alone, to the one a park left: nothing of a tree that has left the workflow is started again until its re-admission",
		},
		{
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

type convergeCase struct {
	key     string
	role    claim.Role
	started bool
	why     string
}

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

func seedConvergeRow(t *testing.T, pool *pgxpool.Pool, row convergeRow) {
	t.Helper()
	seedTreeAndMember(t, pool, row.root, row.key, row.stands, convergeGeneration, row.lingers)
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

type convergeStart struct {
	id    int64
	role  claim.Role
	task  string
	entry int64
}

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

func startsNow(t *testing.T, pool *pgxpool.Pool, cases []convergeCase) map[string][]convergeStart {
	t.Helper()
	held := make(map[string][]convergeStart, len(cases))
	for _, c := range cases {
		held[c.key] = convergeStarts(t, pool, c.key)
	}
	return held
}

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
