package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	silenceIssue     = "LEGION-209"
	silenceEntry     = 3
	silenceEntryTask = "Test LEGION-209 again: the implementer pushed a fix for the round before."
)

type silenceRecord struct {
	phase            phase.Phase
	generation       uint64
	lingers          bool
	entry            int64
	entryTask        string
	given            int64
	completedAt      time.Time
	state            supervise.ClaimState
	holdsTask        bool
	queuedStart      bool
	nextChangeHead   string
	nextChangeNoHead bool
	releasedForWait  bool
}

func aSilentTester() silenceRecord {
	return silenceRecord{phase: phase.Testing, generation: 1, entry: silenceEntry, entryTask: silenceEntryTask,
		given: silenceEntry, state: supervise.StateReady}
}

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
		execSQL(t, pool, `update issues set released_for_wait_at = $1 where key = $2`, *issue.ReleasedForWaitAt, silenceIssue)
	}
	if record.KeepsSlot(issue) && issue.ReleasedForWaitAt == nil {
		seedSlot(t, pool, record.Slot{Issue: silenceIssue, Index: 0, AdmittedAt: silenceClock()})
	} else {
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

func silenceClock() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) }

func silenceStep() time.Time { return silenceClock().Add(-2 * time.Hour) }

type silenceSuperviseRow struct {
	op   string
	role claim.Role
	task string
}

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
