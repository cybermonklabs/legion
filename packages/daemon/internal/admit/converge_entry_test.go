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
			why: "the claim runs and holds none of this entry's work",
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
		if seeded := putWorkerClaim(t, pool, row.root, row.key, role, convergeGeneration, row.state); seeded != token {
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

func applyLingerDeadline(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "linger", eventID, intake.LingerDeadline{}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact %s: %v", eventID, err)
	}
}
