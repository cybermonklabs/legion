package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The issue the plugin's task cases stand on (claim_task_test.go), the phase entry its run already
// names and the work that entry was raised with. The role is the tester of an issue in testing.
// The entry is above 1 so that a start that wrote some other number than the run's reads as a
// failure.
const (
	silenceIssue     = "LEGION-209"
	silenceEntry     = 3
	silenceEntryTask = "Test LEGION-209 again: the implementer pushed a fix for the round before."
)

// silenceRecord is the record one case stands on. aSilentTester is the record of a worker that
// owes its phase, sits between turns and holds no task, and each case changes exactly one field
// of it, so what the case proves is the field it changed.
type silenceRecord struct {
	phase phase.Phase
	// generation is the issue's, which the read's own generation is held against.
	generation uint64
	lingers    bool
	// entry is the entry the run of the role's step names (record.RunEntry.Entry), 0 for none, and
	// entryTask the work it was raised with; given is the entry the claim was last given work of
	// (claims.given_entry). A given equal to entry is a claim level with its run, one under it a
	// claim behind it (OwedEntry).
	entry     int64
	entryTask string
	given     int64
	// completedAt is the phase row's record of a completion the workflow accepted for this phase
	// entry, zero for a row that carries none (record.PhaseRow.CompletedAt).
	completedAt time.Time
	state       supervise.ClaimState
	// holdsTask records a task of the issue's generation and phase on the claim, unconfirmed,
	// which is a task the claim still works (supervise.Delivery.StillWorked).
	holdsTask bool
	// queuedStart writes a start of the issue's phase into the outbox first, the row that is
	// already on its way to the worker.
	queuedStart bool
	// nextChangeHead, where set, puts the issue on a next change of its generation that starts
	// from a merge whose pull request's final head it is (record.Issue.NextChange,
	// NextChangeStart), so every start of the generation carries the start at the issue's branch
	// (startAtOf).
	nextChangeHead string
	// nextChangeNoHead puts the issue on a next change of its generation whose merge's final head
	// the record does not hold yet (record.Issue.NextChangeStart with no Head), as a next change
	// stands before its head is read.
	nextChangeNoHead bool
	// releasedForWait records the issue as having given its admission slot back to wait
	// (record.Issue.ReleasedForWaitAt), which one worker's declared wait does for the whole issue,
	// and seeds no slots row for it, since that release deletes the issue's row.
	releasedForWait bool
}

// aSilentTester is the record of a tester that owes its phase with nothing on its way to it: an
// issue in testing at work, a claim up and between turns holding no task, in no update round,
// with no supervise row of its own, and the run of its step naming the entry that claim was last
// given the work of, so the claim is level with its run.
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

// seedSilence writes rec as the store holds it: the issue standing at its phase (seedAt), the
// admission slot its phase keeps (record.KeepsSlot) or its open tree, the role's phase row with
// the completion it carries, the entry on the run of the role's step (seedEntry), the claim, the
// task it holds and the start already queued for it.
func seedSilence(t *testing.T, pool *pgxpool.Pool, rec silenceRecord) record.Issue {
	t.Helper()
	issue := record.Issue{Key: silenceIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: silenceIssue, Project: "LEGION", Title: "a worker between turns with no task", Phase: rec.phase,
		Generation: rec.generation, Status: "in_progress", Rank: "U"}
	if rec.lingers {
		until := silenceClock().Add(time.Hour)
		issue.LingerUntil = &until
	}
	if rec.nextChangeHead != "" || rec.nextChangeNoHead {
		issue.NextChange = rec.generation
		issue.NextChangeStart = record.Merge{Number: 7, Head: rec.nextChangeHead, Base: "main", Repo: "sjawhar/legion"}
	}
	if rec.releasedForWait {
		at := silenceClock().Add(-time.Minute)
		issue.ReleasedForWaitAt = &at
	}
	seedAt(t, pool, issue, rec.phase)
	if issue.ReleasedForWaitAt != nil {
		// The issue write keeps the stored mark (only the slot release writes it), so the fixture
		// writes it as that release does.
		execSQL(t, pool, `update issues set released_for_wait_at = $1 where key = $2`, *issue.ReleasedForWaitAt, silenceIssue)
	}
	if record.KeepsSlot(issue) && issue.ReleasedForWaitAt == nil {
		seedSlot(t, pool, record.Slot{Issue: silenceIssue, Index: 0, AdmittedAt: silenceClock()})
	} else {
		// An issue that gave its slot back to wait holds no slots row (the release deletes it), so
		// its tree stands open by its lifecycle alone, as a tree in a phase that keeps no slot does.
		seedTreeLifecycle(t, pool, silenceIssue)
	}
	token := silenceToken(t, claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: silenceIssue, Role: claim.RoleTester, Claim: token, CompletedAt: rec.completedAt})
	if rec.entry > 0 {
		seedEntry(t, pool, silenceIssue, claim.RoleTester, record.RunEntry{Entry: rec.entry, Task: rec.entryTask}, silenceStep())
	}
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, update_round, step_at, given_entry, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, 'tester', $4, 'ses', '/sessions/ses.jsonl', $5, '', $6, $7, 0, 0, 0, 0)`,
		string(token), "legion", silenceIssue, int64(rec.generation), string(rec.state), silenceStep(), rec.given); err != nil {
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

// silenceClock is the moment the test engine runs at (testEngine), and silenceStep the moment the
// claim last stepped: two hours before it.
func silenceClock() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) }

func silenceStep() time.Time { return silenceClock().Add(-2 * time.Hour) }

// silenceSuperviseRow is one supervise row of the issue as the outbox holds it.
type silenceSuperviseRow struct {
	op   string
	role claim.Role
	task string
}

// silenceSuperviseRows is every supervise row of silenceIssue, oldest first, whatever its
// operation, so a case that asserts nothing was queued is held to the whole table.
func silenceSuperviseRows(t *testing.T, pool *pgxpool.Pool) []silenceSuperviseRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select coalesce(payload->>'op', ''), coalesce(payload->>'role', ''),
		coalesce(payload->>'task', '') from outbox where kind = 'supervise' and issue = $1 order by id`, silenceIssue)
	if err != nil {
		t.Fatalf("read the supervise rows of %s: %v", silenceIssue, err)
	}
	defer rows.Close()
	var read []silenceSuperviseRow
	for rows.Next() {
		var row silenceSuperviseRow
		if err := rows.Scan(&row.op, &row.role, &row.task); err != nil {
			t.Fatalf("scan a supervise row of %s: %v", silenceIssue, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the supervise rows of %s: %v", silenceIssue, err)
	}
	return read
}
