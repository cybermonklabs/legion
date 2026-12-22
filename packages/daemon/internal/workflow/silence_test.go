package workflow

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The issue every case of this file stands on, the role that works its phase, and the phase
// entry its run already names with the work that entry was raised with. The role is the tester of
// an issue in testing, which is the shape the incident this work was filed for was read in.
// The entry is above 1 so that a start that wrote some other number than
// the run's reads as a failure.
const (
	silenceIssue     = "LEGION-209"
	silenceEntry     = 3
	silenceEntryTask = "Test LEGION-209 again: the implementer pushed a fix for the round before."
	silenceBound     = 30 * time.Minute
	// backgroundBound is the longer bound the daemon reads a worker's own report of background
	// work against (config.Config.WorkerBackground), which is the shipped default.
	backgroundBound = 4 * time.Hour
)

// silenceRecord is the record one case stands on. aSilentTester is the record of a worker the
// rule names, and each case below changes exactly one field of it, so what the case proves is
// the field it changed.
type silenceRecord struct {
	// unrecorded leaves the issue, its phase row and its claim out of the record altogether.
	unrecorded bool
	phase      phase.Phase
	// generation is the issue's, which the fact's own generation is held against.
	generation uint64
	lingers    bool
	// entry is the entry the run of the role's step names (record.RunEntry.Entry), 0 for none, and
	// entryTask the work it was raised with; given is the entry the claim was last given work of
	// (claims.given_entry, record.RoleClaim.GivenEntry). A given equal to entry is a claim level
	// with its run, one under it a claim behind it (OwedEntry).
	entry     int64
	entryTask string
	given     int64
	// completedAt is the phase row's record of a completion the workflow accepted for this
	// phase entry, zero for a row that carries none (record.PhaseRow.CompletedAt).
	completedAt time.Time
	state       supervise.ClaimState
	// stepped is the moment the claim's agent last stepped as the record holds it, zero for the
	// silenceStep() every fact of these cases names: the moment the sweep read.
	stepped time.Time
	// holdsTask records a task of the issue's generation and phase on the claim, unconfirmed,
	// which is a task the claim still works (supervise.Delivery.StillWorked).
	holdsTask bool
	// queuedStart writes a start of the issue's phase into the outbox before the fact, the row
	// that is already on its way to the worker.
	queuedStart bool
	// reported is the moment the claim's own session last read what it was doing, zero for a
	// session that has reported nothing, and background whether that reading found background
	// work of the session's own still running (record.RoleClaim's ActivityAt and
	// ActivityBackground). since is when the stretch of reports that each said such work runs
	// began, zero where the newest report says nothing runs (ActivityBackgroundSince).
	reported   time.Time
	background bool
	since      time.Time
}

// aSilentTester is the record of a tester nothing will prompt: an issue in testing at work, a
// claim up and between turns holding no task, in no update round, with no supervise row of its
// own, and the run of its step naming the entry that claim was last given the work of, so the
// claim is level with its run.
func aSilentTester() silenceRecord {
	return silenceRecord{phase: phase.Testing, generation: 1, entry: silenceEntry, entryTask: silenceEntryTask,
		given: silenceEntry, state: supervise.StateReady}
}

// silenceToken is the claim token of silenceIssue's role under the test engine's project.
func silenceToken(t *testing.T, role claim.Role) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, silenceIssue, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// seedSilence writes rec as the store holds it: the issue standing at its phase (seedAt; held,
// from testing, the phase of the role these cases read), the admission slot its phase keeps
// (record.KeepsSlot: none in accepting, retro or merging) and its open tree, the role's phase row
// with the completion it carries, the entry on the run of the role's step (seedEntry: the open
// run the seed left, which the silence repair reads, record.RunOfStep), the claim with the moment
// its agent last stepped, the task it holds and the start already queued for it.
func seedSilence(t *testing.T, pool *pgxpool.Pool, rec silenceRecord) record.Issue {
	t.Helper()
	issue := record.Issue{Key: silenceIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: silenceIssue, Project: "LEGION", Title: "a worker that stopped taking turns", Phase: rec.phase,
		Generation: rec.generation, Status: "in_progress", Rank: "U"}
	if rec.phase == phase.Held {
		issue.Hold = &record.Hold{From: phase.Testing}
	}
	if rec.lingers {
		until := silenceClock().Add(time.Hour)
		issue.LingerUntil = &until
	}
	if rec.unrecorded {
		return issue
	}
	seedAt(t, pool, issue, rec.phase)
	if record.KeepsSlot(issue) {
		seedSlot(t, pool, record.Slot{Issue: silenceIssue, Index: 0, AdmittedAt: silenceClock()})
	} else {
		seedTreeLifecycle(t, pool, silenceIssue)
	}
	token := silenceToken(t, claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: silenceIssue, Role: claim.RoleTester, Claim: token, CompletedAt: rec.completedAt})
	if rec.entry > 0 {
		seedEntry(t, pool, silenceIssue, claim.RoleTester, record.RunEntry{Entry: rec.entry, Task: rec.entryTask}, silenceStep())
	}
	stepped := rec.stepped
	if stepped.IsZero() {
		stepped = silenceStep()
	}
	// The activity columns are the claim's own session's report, which the store writes through
	// a call of its own (PutClaimActivity) and the rules read back with the run: a null
	// activity_at is a session that has reported nothing, and a null activity_background_since a
	// newest report that says nothing runs.
	var reported, since *time.Time
	if !rec.reported.IsZero() {
		at := rec.reported
		reported = &at
	}
	if !rec.since.IsZero() {
		at := rec.since
		since = &at
	}
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, update_round, step_at, activity_at, activity_background, activity_background_since, given_entry,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, 'tester', $4, 'ses', '/sessions/ses.jsonl', $5, '', $6, $7, $8, $9, $10, 0, 0, 0, 0)`,
		string(token), "legion", silenceIssue, int64(rec.generation), string(rec.state), stepped,
		reported, rec.background, since, rec.given); err != nil {
		t.Fatalf("seed the tester's claim of %s: %v", silenceIssue, err)
	}
	if rec.holdsTask {
		if _, err := pool.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase)
			values ($1, 'outbox:7', 'Carry on.', $2, $3, $4)`,
			string(token), silenceClock(), int64(rec.generation), string(rec.phase)); err != nil {
			t.Fatalf("seed the task the tester of %s holds: %v", silenceIssue, err)
		}
	}
	if rec.queuedStart {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			engine := testEngine(config.DesignGateRootIssues, nil)
			s, err := firstScope(t.Context(), tx, engine, issue)
			if err != nil {
				return err
			}
			task, err := engine.ResumeTask(t.Context(), tx, s)
			if err != nil {
				return err
			}
			return StartOrOwe(t.Context(), tx, record.NewStore(), silenceIssue, record.SuperviseRequest{Op: "start",
				Tree: silenceIssue, Role: claim.RoleTester, Generation: rec.generation, Phase: rec.phase,
				Task: task, ResumeTask: true}, silenceClock())
		})
	}
	return issue
}

// silenceClock is the moment the test engine runs at (testEngine), and silenceStep the moment
// the silent claim last stepped: two hours before it, which is past the bound of every case.
func silenceClock() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) }

func silenceStep() time.Time { return silenceClock().Add(-2 * time.Hour) }

// applySilence applies one silence of role, as the sweep writes it: the claim token and the
// moment of the last step are the fact's identity.
func applySilence(t *testing.T, pool *pgxpool.Pool, engine *Engine, fact intake.WorkerSilent) error {
	t.Helper()
	_, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", silenceEventID(t, fact), fact, engine)
	return err
}

func silenceEventID(t *testing.T, fact intake.WorkerSilent) string {
	t.Helper()
	return fmt.Sprintf("worker-silent:%s:%s", silenceToken(t, fact.Role), fact.LastStep.UTC().Format(time.RFC3339Nano))
}

// aSilenceOf is the fact the sweep writes for role, with the bound it judged the claim by.
func aSilenceOf(role claim.Role, generation uint64) intake.WorkerSilent {
	return intake.WorkerSilent{Issue: silenceIssue, Role: role, Generation: generation, LastStep: silenceStep(), Bound: silenceBound}
}

// silenceSince is when the stalled claim's session first reported its background work running:
// five hours before the clock, which is past the background bound of every case, where
// silenceStep is two hours before it. The two differ because a hung job freezes both and only
// the report says what the worker is waiting on. silenceReport is that session's newest report,
// ten minutes before the clock: a session reports at every turn's end and on each change of what
// it reads, so its newest report says nothing of how long the work has run.
func silenceSince() time.Time { return silenceClock().Add(-5 * time.Hour) }

func silenceReport() time.Time { return silenceClock().Add(-10 * time.Minute) }

// aStalledTester is the record of a tester waiting on background work that has run too long: the
// silent tester above, with its own session reporting background work running in every report
// since silenceSince, the newest at silenceReport. Every structural term is the silent one's,
// since the daemon tells of exactly the worker the silence repair must leave alone.
func aStalledTester() silenceRecord {
	rec := aSilentTester()
	rec.reported, rec.background, rec.since = silenceReport(), true, silenceSince()
	return rec
}

// applyBackground applies one stretch of background work, as the sweep writes it: the claim token
// and the moment that stretch began are the fact's identity.
func applyBackground(t *testing.T, pool *pgxpool.Pool, engine *Engine, fact intake.WorkerBackgroundStalled) error {
	t.Helper()
	_, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", backgroundEventID(t, fact), fact, engine)
	return err
}

func backgroundEventID(t *testing.T, fact intake.WorkerBackgroundStalled) string {
	t.Helper()
	return fmt.Sprintf("worker-background:%s:%s", silenceToken(t, fact.Role), fact.Since.UTC().Format(time.RFC3339Nano))
}

// aStandingReportOf is the fact the sweep writes for role: the moment the stretch it read began,
// the kinds the session named in its newest report, and the bound it judged that moment against.
func aStandingReportOf(role claim.Role, generation uint64) intake.WorkerBackgroundStalled {
	return intake.WorkerBackgroundStalled{Issue: silenceIssue, Role: role, Generation: generation,
		Since: silenceSince(), Kinds: []string{"async-job"}, Bound: backgroundBound}
}

// silenceSuperviseRow is one supervise row of the issue as the outbox holds it, with its entry,
// resume marker and resend marker.
type silenceSuperviseRow struct {
	op          string
	role        claim.Role
	task        string
	stands      phase.Phase
	entry       int64
	resumeTask  bool
	resendEntry bool
}

// silenceSuperviseRows is every supervise row of silenceIssue, oldest first. It reads every
// operation and not starts alone, so a case that asserts the handler wrote no row is held to
// the whole table rather than to one kind of row in it.
func silenceSuperviseRows(t *testing.T, pool *pgxpool.Pool) []silenceSuperviseRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select coalesce(payload->>'op', ''), coalesce(payload->>'role', ''),
		coalesce(payload->>'task', ''), coalesce(payload->>'phase', ''), coalesce((payload->>'entry')::bigint, 0),
		coalesce((payload->>'resumeTask')::boolean, false), coalesce((payload->>'resendEntry')::boolean, false)
		from outbox where kind = 'supervise' and issue = $1 order by id`, silenceIssue)
	if err != nil {
		t.Fatalf("read the supervise rows of %s: %v", silenceIssue, err)
	}
	defer rows.Close()
	var read []silenceSuperviseRow
	for rows.Next() {
		var row silenceSuperviseRow
		if err := rows.Scan(&row.op, &row.role, &row.task, &row.stands, &row.entry, &row.resumeTask, &row.resendEntry); err != nil {
			t.Fatalf("scan a supervise row of %s: %v", silenceIssue, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the supervise rows of %s: %v", silenceIssue, err)
	}
	return read
}

// namesTheSilence is every part of the record R2 asks the notice to name and that the case's
// own clause adds: the issue, the role, the phase, the moment of the last step and the length
// of the silence, then what the daemon wrote about it (workerSilentDid).
func namesTheSilence(t *testing.T, reason string, outcome string, absent string) {
	t.Helper()
	for _, part := range []string{silenceIssue, string(claim.RoleTester), string(phase.Testing),
		silenceStep().Format(time.RFC3339), "2h0m0s", outcome} {
		if !strings.Contains(reason, part) {
			t.Errorf("the notice's reason %q names no %q, which the architect needs to act on it", reason, part)
		}
	}
	if absent != "" && strings.Contains(reason, absent) {
		t.Errorf("the notice's reason %q says %q, which is not what the daemon did", reason, absent)
	}
}

// A silent worker level with its phase entry is sent its phase's resume task with that entry as
// the start-row fence and a resend mark. Its architect is told what the daemon read and did.
// The delivery itself carries entry zero. The task is the phase's resume task (Engine.ResumeTask):
// the phase the worker is in is already under way, and no handoff begins it again. A silent
// worker behind that entry is sent the entry's own work instead
// (TestASilentWorkerIsSentTheWorkOfTheEntryItIsBehind).
func TestASilentWorkerIsSentItsPhasesTaskAgainOnTheEntryItsRowNames(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSilence(t, pool, aSilentTester())
	engine := testEngine(config.DesignGateRootIssues, nil)

	if err := applySilence(t, pool, engine, aSilenceOf(claim.RoleTester, 1)); err != nil {
		t.Fatalf("apply the silence: %v", err)
	}

	want := []silenceSuperviseRow{{op: "start", role: claim.RoleTester, task: phaseResumeTask(t, pool, engine, silenceIssue),
		stands: phase.Testing, entry: silenceEntry, resumeTask: true, resendEntry: true}}
	if got := silenceSuperviseRows(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("the supervise rows of %s = %+v, want %+v: the resume start uses the existing entry as its fence",
			silenceIssue, got, want)
	}
	notices := noticesOfKind(t, pool, silenceIssue, workerSilentNotice)
	if len(notices) != 1 {
		t.Fatalf("the %s notices of %s = %d, want the one its architect is owed", workerSilentNotice, silenceIssue, len(notices))
	}
	if notices[0].Role != claim.RoleTester || notices[0].Phase != phase.Testing {
		t.Errorf("the notice names role %q and phase %q, want the tester of testing", notices[0].Role, notices[0].Phase)
	}
	namesTheSilence(t, notices[0].Reason, fmt.Sprintf("phase entry %d", silenceEntry), "")
	if rows := noticeRows(t, pool); len(rows) != 1 {
		t.Fatalf("the notice rows = %d, want the architect's one: the project's controller is told this fact on its own periodic wake", len(rows))
	}
}

func TestTakeoverSilenceReadsTheGateOfTheRootItUses(t *testing.T) {
	t.Parallel()
	const receiving = "LEGION-278"
	pool := migratedPool(t)
	seedSilence(t, pool, aSilentTester())
	liveRootOf(t, pool, receiving, 1)
	seedGate(t, pool, record.DesignGate{Issue: silenceIssue, ArtifactID: "old-spec", LatestVersion: 2, ApprovedVersion: new(2)})
	seedGate(t, pool, record.DesignGate{Issue: receiving, ArtifactID: "receiving-spec", LatestVersion: 3, ApprovedVersion: new(2)})
	engine := testEngine(config.DesignGateRootIssues, nil)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutIssueManager(t.Context(), tx, silenceIssue, record.Manager{
			Tree: receiving, ManagedAway: true, Operation: "2b5337cc-7e40-43a3-af39-3a26842e3953",
		}); err != nil {
			return err
		}
		read, err := engine.phaseWorkerRecord(t.Context(), tx, silenceIssue, 1, claim.RoleTester, silenceToken(t, claim.RoleTester))
		if err != nil || read == nil || read.root.Key != receiving || read.scope.issue.Tree != silenceIssue {
			t.Fatalf("read of original tester = %+v, %v; want the old environment governed by %s", read, err, receiving)
		}
		if got := read.gate.Rows[record.DesignStepSpec].ArtifactID; got != "receiving-spec" {
			t.Errorf("the silence snapshot reads %q under root %s; want receiving-spec", got, read.root.Key)
		}
		return nil
	})
	if err := applySilence(t, pool, engine, aSilenceOf(claim.RoleTester, 1)); err != nil {
		t.Fatalf("apply the taken-over tester's silence: %v", err)
	}
	var trees []string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(t.Context(), `select payload->>'tree' from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'tester'`, silenceIssue)
		if err != nil {
			return err
		}
		trees, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if len(trees) != 1 || trees[0] != silenceIssue {
		t.Fatalf("silence repair queued tester starts in %v; want one in the original environment %s", trees, silenceIssue)
	}
}

// Every reading that says there is nothing to do leaves the record exactly as it stood: no
// supervise row of the handler's and no notice at all. Each row changes one term of the told
// case above; the claim's state and its update round are the rule's own rows in
// silent_phase_worker_test.go.
func TestASilenceTheRecordAnswersForChangesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rec  silenceRecord
		fact func(silenceRecord) intake.WorkerSilent
	}{
		{name: "the record holds no such issue", rec: func() silenceRecord {
			rec := aSilentTester()
			rec.unrecorded = true
			return rec
		}()},
		{name: "the issue's generation has moved past the fact's", rec: func() silenceRecord {
			rec := aSilentTester()
			rec.generation = 2
			return rec
		}(), fact: func(silenceRecord) intake.WorkerSilent { return aSilenceOf(claim.RoleTester, 1) }},
		{name: "the claim is working", rec: func() silenceRecord {
			rec := aSilentTester()
			rec.state = supervise.StateWorking
			return rec
		}()},
		{name: "the claim holds a task it still works", rec: func() silenceRecord {
			rec := aSilentTester()
			rec.holdsTask = true
			return rec
		}()},
		// The claim took a turn between the sweep's read and this apply — an Envoy message, a
		// person's steer, a background result — and is back to ready with a step of its own.
		// The step is still older than the bound, so the rule answers true and the handler's
		// own reading of the fact's moment against the record's is what ends it.
		{name: "the claim stepped after the moment the fact names", rec: func() silenceRecord {
			rec := aSilentTester()
			rec.stepped = silenceClock().Add(-time.Hour)
			return rec
		}()},
		// A completion the workflow accepted that moved nothing: an implementing completion
		// with no pull request, or a reviewing round no review has decided. That worker
		// finished its phase entry and is owed no turn.
		{name: "the role's completion of this phase entry was accepted", rec: func() silenceRecord {
			rec := aSilentTester()
			rec.completedAt = silenceClock().Add(-time.Hour)
			return rec
		}()},
		{name: "a start for the phase is already queued", rec: func() silenceRecord {
			rec := aSilentTester()
			rec.queuedStart = true
			return rec
		}()},
		{name: "the issue is accepting", rec: func() silenceRecord {
			rec := aSilentTester()
			rec.phase = phase.Accepting
			return rec
		}()},
		{name: "the issue is held", rec: func() silenceRecord {
			rec := aSilentTester()
			rec.phase = phase.Held
			return rec
		}()},
		{name: "the role does not work the issue's phase", rec: func() silenceRecord {
			rec := aSilentTester()
			rec.phase = phase.Implementing
			return rec
		}()},
		{name: "the tree lingers", rec: func() silenceRecord {
			rec := aSilentTester()
			rec.lingers = true
			return rec
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedSilence(t, pool, tc.rec)
			engine := testEngine(config.DesignGateRootIssues, nil)
			before := silenceSuperviseRows(t, pool)
			fact := aSilenceOf(claim.RoleTester, tc.rec.generation)
			if tc.fact != nil {
				fact = tc.fact(tc.rec)
			}

			if err := applySilence(t, pool, engine, fact); err != nil {
				t.Fatalf("apply the silence: %v", err)
			}

			if got := silenceSuperviseRows(t, pool); !reflect.DeepEqual(got, before) {
				t.Errorf("the supervise rows of %s = %+v, want the %+v the fixture left: this reading says there is nothing to do",
					silenceIssue, got, before)
			}
			if rows := noticeRows(t, pool); len(rows) != 0 {
				t.Errorf("the notice rows = %+v, want none: a reading that shows the worker needs nothing tells nobody", rows)
			}
		})
	}
}

// refusedStart and refusedNotice are the errors a refusingStore answers the refused write with.
var (
	refusedStart  = errors.New("the store refused the start row")
	refusedNotice = errors.New("the store refused the notice")
)

// refusingStore is the record store with the enqueue of one outbox kind refused with err. Every
// other call is the real store's, so what the handler reads is the record the fixture seeded. A
// start of a phase worker is written through EnqueueStart (StartOrOwe) and every other row
// through Enqueue, so both are refused for the kind.
type refusingStore struct {
	record.Store
	kind record.OutboxKind
	err  error
}

func (s refusingStore) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if row.Kind == s.kind {
		return s.err
	}
	return s.Store.Enqueue(ctx, tx, row)
}

func (s refusingStore) EnqueueStart(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if row.Kind == s.kind {
		return s.err
	}
	return s.Store.EnqueueStart(ctx, tx, row)
}

// A repair the store refuses writes nothing at all, and the fact is not recorded as applied.
// The notice, the start row and the mark that the fact was applied are one transaction
// (intake.ApplyFact), so the handler returns the error rather than writing a notice over it:
// nothing commits, and the next sweep's identical fact runs the handler again, which is the
// retry. A notice written in its place would be the last word on this silence for ever, the
// fact's identity being the claim token and a last step that does not move.
func TestAStartRowTheStoreRefusesWritesNoNoticeAndLeavesTheFactUnapplied(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSilence(t, pool, aSilentTester())
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.store = refusingStore{Store: record.NewStore(), kind: record.OutboxKindSupervise, err: refusedStart}
	fact := aSilenceOf(claim.RoleTester, 1)

	err := applySilence(t, pool, engine, fact)

	if !errors.Is(err, refusedStart) {
		t.Fatalf("the apply of a silence whose start row the store refuses = %v, want the store's own error", err)
	}
	if rows := noticeRows(t, pool); len(rows) != 0 {
		t.Errorf("the notice rows = %+v, want none: a notice must never commit while the repair it reports failed", rows)
	}
	if got := silenceSuperviseRows(t, pool); len(got) != 0 {
		t.Errorf("the supervise rows of %s = %+v, want none", silenceIssue, got)
	}
	applied, err := intake.Applied(context.Background(), pool, "supervise", []string{silenceEventID(t, fact)})
	if err != nil {
		t.Fatalf("read which facts are applied: %v", err)
	}
	if applied[silenceEventID(t, fact)] {
		t.Errorf("the fact is recorded as applied, so the next sweep's identical fact would be skipped and this silence would never be repaired")
	}
}

// A worker whose own session has reported background work running for longer than the bound is
// named to its architect, once, and sent nothing at all: no start row, no task, nothing. The
// notice carries the record the daemon read — the issue, the role, the phase, the kinds the
// session named, and since when and for how long it has reported the work running — and says
// plainly that nothing was sent and nothing will be. That is R6 of dispatch://INFRA-3163: nothing
// can tell a background job that hung from a long one, so the daemon tells and the architect
// decides. Its session's newest report is ten minutes old, as one that reports at every turn's
// end leaves it, and the notice counts from the first report of the stretch all the same.
func TestAStalledBackgroundWorkerIsToldToItsArchitectAndSentNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSilence(t, pool, aStalledTester())
	engine := testEngine(config.DesignGateRootIssues, nil)

	if err := applyBackground(t, pool, engine, aStandingReportOf(claim.RoleTester, 1)); err != nil {
		t.Fatalf("apply the standing report: %v", err)
	}

	if got := silenceSuperviseRows(t, pool); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: this worker is told of and never prompted", silenceIssue, got)
	}
	notices := noticesOfKind(t, pool, silenceIssue, record.WorkerBackgroundStalledNotice)
	if len(notices) != 1 {
		t.Fatalf("the %s notices of %s = %d, want the one its architect is owed", record.WorkerBackgroundStalledNotice, silenceIssue, len(notices))
	}
	if notices[0].Role != claim.RoleTester || notices[0].Phase != phase.Testing {
		t.Errorf("the notice names role %q and phase %q, want the tester of testing", notices[0].Role, notices[0].Phase)
	}
	for _, part := range []string{silenceIssue, string(claim.RoleTester), string(phase.Testing), "async-job",
		silenceSince().Format(time.RFC3339), "5h0m0s",
		"sent that worker nothing and will send it nothing for this"} {
		if !strings.Contains(notices[0].Reason, part) {
			t.Errorf("the notice's reason %q names no %q, which the architect needs to act on it", notices[0].Reason, part)
		}
	}
	if rows := noticeRows(t, pool); len(rows) != 1 {
		t.Fatalf("the notice rows = %d, want the architect's one", len(rows))
	}
}

// The stretch moved between the sweep's read and this apply: the work the fact names stopped, the
// session said so, and it reported work running again, a stretch that began after the one the
// fact names. The record's own stretch is what the architect would be told about, so this fact
// writes nothing, and the standing of the new stretch is for the fact the sweep mints under its
// own start to carry.
func TestABackgroundStretchTheSessionHasBegunAgainChangesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rec  silenceRecord
	}{
		{name: "the new stretch began after the moment the fact names", rec: func() silenceRecord {
			rec := aStalledTester()
			rec.since = silenceClock().Add(-time.Minute)
			rec.reported = rec.since
			return rec
		}()},
		{name: "the new stretch began at a moment still past the bound", rec: func() silenceRecord {
			rec := aStalledTester()
			rec.since = silenceClock().Add(-4*time.Hour - time.Minute)
			return rec
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedSilence(t, pool, tc.rec)
			engine := testEngine(config.DesignGateRootIssues, nil)

			if err := applyBackground(t, pool, engine, aStandingReportOf(claim.RoleTester, 1)); err != nil {
				t.Fatalf("apply the standing report: %v", err)
			}

			if rows := noticeRows(t, pool); len(rows) != 0 {
				t.Errorf("the notice rows = %+v, want none: the stretch this fact names is not the one the record holds", rows)
			}
			if got := silenceSuperviseRows(t, pool); len(got) != 0 {
				t.Errorf("the supervise rows of %s = %+v, want none", silenceIssue, got)
			}
		})
	}
}

// Every reading that says there is nothing to tell leaves the record exactly as it stood: no
// notice and no supervise row. Each row changes one term of the told case above: the report's
// own terms, then one of the structural terms this handler shares with the silence handler.
func TestABackgroundReportTheRecordAnswersForChangesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rec  silenceRecord
		fact func(silenceRecord) intake.WorkerBackgroundStalled
	}{
		// The work ended: the session's latest reading says nothing of its own is running, which
		// ends the stretch too (store's PutClaimActivity), and the worker is the silence
		// handler's to judge from here, not this one's.
		{name: "the session reports no background work running", rec: func() silenceRecord {
			rec := aStalledTester()
			rec.background, rec.since = false, time.Time{}
			return rec
		}()},
		{name: "the session has reported nothing at all", rec: func() silenceRecord {
			rec := aStalledTester()
			rec.reported, rec.background, rec.since = time.Time{}, false, time.Time{}
			return rec
		}()},
		{name: "the stretch began inside the bound", rec: func() silenceRecord {
			rec := aStalledTester()
			rec.since = silenceClock().Add(-3 * time.Hour)
			return rec
		}(), fact: func(rec silenceRecord) intake.WorkerBackgroundStalled {
			fact := aStandingReportOf(claim.RoleTester, rec.generation)
			fact.Since = rec.since
			return fact
		}},
		// One structural term stands for all of them: both handlers read the record through
		// phaseWorkerRecord and judge it by unpromptedPhaseWorker, whose every term the rule's
		// own table and the silence handler's table already hold.
		{name: "the claim is working", rec: func() silenceRecord {
			rec := aStalledTester()
			rec.state = supervise.StateWorking
			return rec
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedSilence(t, pool, tc.rec)
			engine := testEngine(config.DesignGateRootIssues, nil)
			before := silenceSuperviseRows(t, pool)
			fact := aStandingReportOf(claim.RoleTester, tc.rec.generation)
			if tc.fact != nil {
				fact = tc.fact(tc.rec)
			}

			if err := applyBackground(t, pool, engine, fact); err != nil {
				t.Fatalf("apply the standing report: %v", err)
			}

			if got := silenceSuperviseRows(t, pool); !reflect.DeepEqual(got, before) {
				t.Errorf("the supervise rows of %s = %+v, want the %+v the fixture left: this handler sends nothing in any reading",
					silenceIssue, got, before)
			}
			if rows := noticeRows(t, pool); len(rows) != 0 {
				t.Errorf("the notice rows = %+v, want none: a reading that shows nothing standing tells nobody", rows)
			}
		})
	}
}

// A notice the store refuses leaves the fact unapplied, as a refused start row does for a
// silence: the notice and the mark that the fact was applied are one transaction
// (intake.ApplyFact), so the next sweep reads the same stretch and applies the identical fact,
// which is the retry. The stretch's start does not move while the job hangs, so a fact marked
// applied over a failed write would be the last word on that job for ever.
func TestANoticeTheStoreRefusesLeavesTheBackgroundFactUnapplied(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSilence(t, pool, aStalledTester())
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.store = refusingStore{Store: record.NewStore(), kind: record.OutboxKindNotice, err: refusedNotice}
	fact := aStandingReportOf(claim.RoleTester, 1)

	err := applyBackground(t, pool, engine, fact)

	if !errors.Is(err, refusedNotice) {
		t.Fatalf("the apply of a report whose notice the store refuses = %v, want the store's own error", err)
	}
	applied, err := intake.Applied(context.Background(), pool, "supervise", []string{backgroundEventID(t, fact)})
	if err != nil {
		t.Fatalf("read which facts are applied: %v", err)
	}
	if applied[backgroundEventID(t, fact)] {
		t.Errorf("the fact is recorded as applied, so the next sweep's identical fact would be skipped and this architect would never be told")
	}
}

// The fact's identity is the start of the stretch it names (internal/daemon's
// workerBackgroundEventID), which no later report of the same work moves, so a fact spent on a
// refusal is the last word on that stretch: the next sweep's identical fact is skipped. The first
// apply past the bound here finds the tester not tellable, holding a task it still works or with a
// start queued for it. The fact is left unspent, and once the task or the start is gone the same
// fact, under the same id the sweep mints again, tells the architect once and is spent. This is
// the review probe of #11082, with its two controls.
//
// The controls: with no refusal, the first apply tells. Refused, then applied under a fresh id once
// the task is gone, it tells too: what a same-id retry lacks is the id, not a tellable worker. And
// a stretch that ended before the retry, as the session said nothing runs, tells nobody and is
// spent, since a stretch that began again is a later fact's.
func TestARefusedBackgroundStretchIsJudgedAgainUnderItsOwnID(t *testing.T) {
	t.Parallel()
	token := silenceToken(t, claim.RoleTester)
	dropTask := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `delete from pending_task_deliveries where claim_token = $1`, string(token)); err != nil {
			t.Fatalf("take the tester's task back: %v", err)
		}
	}
	dropStart := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1`, silenceIssue); err != nil {
			t.Fatalf("run the tester's queued start: %v", err)
		}
	}
	holdsTask := func() silenceRecord {
		rec := aStalledTester()
		rec.holdsTask = true
		return rec
	}
	for _, tc := range []struct {
		name string
		rec  func() silenceRecord
		// clear ends the refusal between the two applies, nil for a case with no refusal, which
		// applies once.
		clear func(*testing.T, *pgxpool.Pool)
		// control marks a case that holds at the base too, so its first apply's standing is not
		// asserted.
		control, freshID, ends bool
	}{
		{name: "control: the first apply finds the worker unprompted", rec: aStalledTester, control: true},
		{name: "holding a task, then the same id once it is gone", rec: holdsTask, clear: dropTask},
		{name: "with a start queued, then the same id once it has run", rec: func() silenceRecord {
			rec := aStalledTester()
			rec.queuedStart = true
			return rec
		}, clear: dropStart},
		{name: "control: holding a task, then a fresh id once it is gone", rec: holdsTask, clear: dropTask, control: true, freshID: true},
		{name: "control: holding a task, its stretch ended before the retry", rec: holdsTask, clear: dropTask, control: true, ends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedSilence(t, pool, tc.rec())
			engine := testEngine(config.DesignGateRootIssues, nil)
			fact := aStandingReportOf(claim.RoleTester, 1)
			id := backgroundEventID(t, fact)
			apply := func(id string) {
				t.Helper()
				if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", id, fact, engine); err != nil {
					t.Fatalf("apply the stretch under %s: %v", id, err)
				}
			}
			applied := func(id string) bool {
				t.Helper()
				got, err := intake.Applied(t.Context(), pool, "supervise", []string{id})
				if err != nil {
					t.Fatalf("read which facts are applied: %v", err)
				}
				return got[id]
			}

			if tc.clear != nil {
				apply(id)
				if rows := noticeRows(t, pool); len(rows) != 0 {
					t.Fatalf("the notice rows = %+v while the tester is not tellable, want none", rows)
				}
				if !tc.control && applied(id) {
					t.Fatalf("the fact is applied after a refusal while its stretch stands, so the next sweep's identical fact is skipped and this stretch is never told")
				}
				tc.clear(t, pool)
				if tc.ends {
					if _, err := pool.Exec(t.Context(), `update claims set activity_at = $2, activity_background = false,
						activity_background_since = null, activity_kinds = '' where token = $1`, string(token), silenceClock().Add(-time.Minute)); err != nil {
						t.Fatalf("report that nothing of the tester runs: %v", err)
					}
				}
			}
			if tc.freshID {
				id += ":again"
			}
			apply(id)

			want := 1
			if tc.ends {
				want = 0
			}
			if notices := noticesOfKind(t, pool, silenceIssue, record.WorkerBackgroundStalledNotice); len(notices) != want ||
				want == 1 && !strings.Contains(notices[0].Reason, silenceSince().Format(time.RFC3339)) {
				t.Fatalf("the %s notices = %+v, want %d of the stretch that began at %s",
					record.WorkerBackgroundStalledNotice, notices, want, silenceSince().Format(time.RFC3339))
			}
			if !applied(id) {
				t.Fatalf("the fact under %s is unapplied after its last apply, want it spent: the stretch is told, or it has ended", id)
			}
		})
	}
}

// releaseSlotForAWait is admission's release of key's admission slot for a wait on another issue
// (admit's releaseSlotsForWaits): the slot row deleted and the mark written in one statement
// (record.Store.ReleaseSlotForWait). The issue holds its slot first, as every issue a wait takes
// one from does.
func releaseSlotForAWait(t *testing.T, pool *pgxpool.Pool, key string, at time.Time) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutSlot(t.Context(), tx, record.Slot{Issue: key, Index: 0, AdmittedAt: at}); err != nil {
			return err
		}
		return records.ReleaseSlotForWait(t.Context(), tx, key, at)
	})
}

// giveTheSlotBack is admission's grant of a slot to key once its wait ended (admit's
// promoteHolds): the slot row put back and the mark cleared (record.Store.ClearReleasedForWait),
// in one transaction.
func giveTheSlotBack(t *testing.T, pool *pgxpool.Pool, key string, at time.Time) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutSlot(t.Context(), tx, record.Slot{Issue: key, Index: 0, AdmittedAt: at}); err != nil {
			return err
		}
		return records.ClearReleasedForWait(t.Context(), tx, key)
	})
}

// applyWaitNotice applies the wait notice of one silence, as the sweep writes it for a claim of an
// issue waiting on another issue (internal/daemon's workerSilentWaitEventID): the claim token and
// the moment of the last step are its identity, under an id of its own beside the repair's.
func applyWaitNotice(t *testing.T, pool *pgxpool.Pool, engine *Engine, fact intake.WorkerSilent) error {
	t.Helper()
	_, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", waitNoticeEventID(t, fact), fact, engine)
	return err
}

func waitNoticeEventID(t *testing.T, fact intake.WorkerSilent) string {
	t.Helper()
	return fmt.Sprintf("worker-silent-wait:%s:%s", silenceToken(t, fact.Role), fact.LastStep.UTC().Format(time.RFC3339Nano))
}

// silenceSpent is whether the fact under id is recorded as applied: a spent fact is skipped by
// every later sweep, and one left unspent applies again at the next.
func silenceSpent(t *testing.T, pool *pgxpool.Pool, id string) bool {
	t.Helper()
	applied, err := intake.Applied(context.Background(), pool, "supervise", []string{id})
	if err != nil {
		t.Fatalf("read which facts are applied: %v", err)
	}
	return applied[id]
}

// R9 of dispatch://INFRA-2746, the silence handler's half. While the daemon records the issue as
// waiting on another issue (record.Issue.ReleasedForWaitAt), the repair fact of its quiet worker
// writes nothing at any length of quiet and is left unspent, since the start it would write
// cannot be delivered before the issue holds a slot and holds the pod while it waits. Past
// WaitSilenceBound the wait notice fact, an id of its own, tells the architect once, naming that
// bound, and writes no start row; the next minute's sweep applies both facts again under their
// ids and writes nothing more. Once admission gives the issue its slot back, which clears the
// mark, the same repair fact writes the start row and the notice that names
// `worker_silence_minutes`, and a wait notice applied after that writes nothing.
//
// The control is the same worker of an issue with no mark, which gets the start row and the
// notice at the configured bound.
func TestSilentPhaseWorkerOfAnIssueWaitingOnAnotherGetsNothingUntilADayOrTheWaitsEnd(t *testing.T) {
	t.Parallel()
	quietPastADay := silenceStep().Add(WaitSilenceBound + time.Hour)
	// nothingWritten fails the test unless the record holds no supervise row and no notice.
	nothingWritten := func(t *testing.T, pool *pgxpool.Pool, when string) {
		t.Helper()
		if got := silenceSuperviseRows(t, pool); len(got) != 0 {
			t.Fatalf("%s: the supervise rows of %s = %+v, want none: the start would wait for a slot the issue gave back and hold its pod meanwhile",
				when, silenceIssue, got)
		}
		if rows := noticeRows(t, pool); len(rows) != 0 {
			t.Fatalf("%s: the notice rows = %+v, want none", when, rows)
		}
	}
	// repaired fails the test unless the repair wrote the worker's start row and a notice naming
	// the configured bound as the last notice of the issue.
	repaired := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, notices int) {
		t.Helper()
		want := []silenceSuperviseRow{{op: "start", role: claim.RoleTester, task: phaseResumeTask(t, pool, engine, silenceIssue),
			stands: phase.Testing, entry: silenceEntry, resumeTask: true, resendEntry: true}}
		if got := silenceSuperviseRows(t, pool); !reflect.DeepEqual(got, want) {
			t.Fatalf("the supervise rows of %s = %+v, want %+v: the repair sends the worker its phase's task again", silenceIssue, got, want)
		}
		told := noticesOfKind(t, pool, silenceIssue, workerSilentNotice)
		if len(told) != notices {
			t.Fatalf("the %s notices of %s = %+v, want %d", workerSilentNotice, silenceIssue, told, notices)
		}
		if reason := told[len(told)-1].Reason; !strings.Contains(reason, "worker_silence_minutes") ||
			!strings.Contains(reason, "wrote the start row") {
			t.Errorf("the repair's notice %q names no worker_silence_minutes and no start row", reason)
		}
	}

	t.Run("an issue waiting on another", func(t *testing.T) {
		pool := migratedPool(t)
		seedSilence(t, pool, aSilentTester())
		releaseSlotForAWait(t, pool, silenceIssue, silenceStep())
		clock := &checkClock{now: silenceClock()}
		engine := testEngine(config.DesignGateRootIssues, nil)
		engine.cfg.Clock = clock.Now
		repair := aSilenceOf(claim.RoleTester, 1)
		wait := repair
		wait.Waiting = true

		// Quiet two hours: past the configured half hour, under a day.
		if err := applySilence(t, pool, engine, repair); err != nil {
			t.Fatalf("apply the repair fact under a day: %v", err)
		}
		nothingWritten(t, pool, "under a day")
		if silenceSpent(t, pool, silenceEventID(t, repair)) {
			t.Fatalf("the repair fact is spent under a day, want it unspent: spent, no later sweep applies it, and the worker is never sent its task once the wait ends")
		}

		// Quiet past a day: the repair still writes nothing, at any length of quiet.
		clock.now = quietPastADay
		if err := applySilence(t, pool, engine, repair); err != nil {
			t.Fatalf("apply the repair fact past a day: %v", err)
		}
		nothingWritten(t, pool, "the repair past a day")
		if silenceSpent(t, pool, silenceEventID(t, repair)) {
			t.Fatalf("the repair fact is spent past a day, want it unspent while the issue waits")
		}

		// The wait notice tells the architect once, naming the day, and starts nothing.
		if err := applyWaitNotice(t, pool, engine, wait); err != nil {
			t.Fatalf("apply the wait notice: %v", err)
		}
		if got := silenceSuperviseRows(t, pool); len(got) != 0 {
			t.Fatalf("the supervise rows of %s after the wait notice = %+v, want none", silenceIssue, got)
		}
		told := noticesOfKind(t, pool, silenceIssue, workerSilentNotice)
		if len(told) != 1 {
			t.Fatalf("the %s notices of %s = %+v, want the one the wait notice writes", workerSilentNotice, silenceIssue, told)
		}
		if told[0].Role != claim.RoleTester || told[0].Phase != phase.Testing {
			t.Errorf("the wait notice names role %q and phase %q, want the tester of testing", told[0].Role, told[0].Phase)
		}
		if strings.Contains(told[0].Reason, "wrote the start row") {
			t.Errorf("the wait notice %q says the daemon wrote a start row, which it did not", told[0].Reason)
		}
		for _, part := range []string{silenceIssue, string(claim.RoleTester), string(phase.Testing),
			silenceStep().Format(time.RFC3339), quietPastADay.Sub(silenceStep()).String(), "wrote no start row",
			"WaitSilenceBound", "24 hours", "waiting on another issue"} {
			if !strings.Contains(told[0].Reason, part) {
				t.Errorf("the wait notice %q names no %q: it says which bound the silence passed", told[0].Reason, part)
			}
		}
		if !silenceSpent(t, pool, waitNoticeEventID(t, wait)) {
			t.Fatalf("the wait notice is unspent, want it spent: unspent, every later sweep would tell the architect again")
		}

		// The next minute's sweep applies both facts again, under their ids.
		clock.now = quietPastADay.Add(time.Minute)
		if err := applySilence(t, pool, engine, repair); err != nil {
			t.Fatalf("apply the repair fact at the next sweep: %v", err)
		}
		if err := applyWaitNotice(t, pool, engine, wait); err != nil {
			t.Fatalf("apply the wait notice at the next sweep: %v", err)
		}
		if got := silenceSuperviseRows(t, pool); len(got) != 0 {
			t.Fatalf("the supervise rows of %s after the next sweep = %+v, want none", silenceIssue, got)
		}
		if told := noticesOfKind(t, pool, silenceIssue, workerSilentNotice); len(told) != 1 {
			t.Fatalf("the %s notices of %s after the next sweep = %d, want the one: one silence is one notice", workerSilentNotice, silenceIssue, len(told))
		}

		// The wait ends: the issue takes its slot back, and the same repair fact sends the task.
		giveTheSlotBack(t, pool, silenceIssue, clock.now)
		if err := applySilence(t, pool, engine, repair); err != nil {
			t.Fatalf("apply the repair fact once the wait ended: %v", err)
		}
		repaired(t, pool, engine, 2)
		if !silenceSpent(t, pool, silenceEventID(t, repair)) {
			t.Errorf("the repair fact is unspent once it wrote its start row, want it spent")
		}
	})

	// The wait ended before the sweep read it: a wait notice of that silence applied after the
	// issue took its slot back tells nobody, and the repair of the same silence is what writes.
	t.Run("a wait notice after the wait ended", func(t *testing.T) {
		pool := migratedPool(t)
		seedSilence(t, pool, aSilentTester())
		releaseSlotForAWait(t, pool, silenceIssue, silenceStep())
		engine := testEngine(config.DesignGateRootIssues, nil)
		engine.cfg.Clock = func() time.Time { return quietPastADay }
		repair := aSilenceOf(claim.RoleTester, 1)
		wait := repair
		wait.Waiting = true
		giveTheSlotBack(t, pool, silenceIssue, quietPastADay)

		if err := applyWaitNotice(t, pool, engine, wait); err != nil {
			t.Fatalf("apply the wait notice: %v", err)
		}
		nothingWritten(t, pool, "a wait notice once the wait ended")

		if err := applySilence(t, pool, engine, repair); err != nil {
			t.Fatalf("apply the repair fact: %v", err)
		}
		repaired(t, pool, engine, 1)
	})

	t.Run("the control: an issue with no mark", func(t *testing.T) {
		pool := migratedPool(t)
		seedSilence(t, pool, aSilentTester())
		engine := testEngine(config.DesignGateRootIssues, nil)

		if err := applySilence(t, pool, engine, aSilenceOf(claim.RoleTester, 1)); err != nil {
			t.Fatalf("apply the repair fact: %v", err)
		}
		repaired(t, pool, engine, 1)
	})
}
