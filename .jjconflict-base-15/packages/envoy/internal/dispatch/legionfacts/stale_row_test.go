package legionfacts

import (
	"testing"
	"time"
)

func TestAnIssueThatLosesItsPhaseWorkLosesItsStoredRow(t *testing.T) {
	seeded := seed(t, 3)
	project := seeded.fixture.Project
	pool := seeded.database.Pool

	if len(seeded.fixture.NoPhaseWork) == 0 || len(seeded.fixture.PhaseWork) == 0 {
		t.Fatalf("the rig wrote %d issues with no phase work and %d with it, so this test examined nothing",
			len(seeded.fixture.NoPhaseWork), len(seeded.fixture.PhaseWork))
	}
	worked := seeded.fixture.NoPhaseWork[0]
	other := seeded.fixture.PhaseWork[0]
	const session = "s-one-role"

	writeRoleEvent(t, seeded, session, worked, seeded.now.Add(-2*time.Hour))
	rows, _, err := ComputeProject(t.Context(), pool, project, seeded.now)
	if err != nil {
		t.Fatalf("compute the project's facts: %v", err)
	}
	if _, err := WriteProject(t.Context(), pool, ProjectWrite{Project: project, Rows: rows, Whole: true}); err != nil {
		t.Fatalf("write the facts: %v", err)
	}
	stored, err := readStored(t.Context(), pool, project, seeded.now)
	if err != nil {
		t.Fatalf("read the facts back: %v", err)
	}
	if _, has := stored[worked]; !has {
		t.Fatalf("%s carries Legion phase work and has no stored row, so this test examined nothing", worked)
	}

	writeRoleEvent(t, seeded, session, other, seeded.now.Add(-time.Hour))
	moved, _, err := ComputeProject(t.Context(), pool, project, seeded.now)
	if err != nil {
		t.Fatalf("compute the project's facts again: %v", err)
	}
	for _, row := range moved {
		if row.Issue == worked {
			t.Fatalf("%s still carries Legion phase work after its session moved, so this test examined nothing", worked)
		}
	}
	if _, err := WriteProject(t.Context(), pool, ProjectWrite{Project: project, Rows: moved, Whole: true}); err != nil {
		t.Fatalf("write the facts again: %v", err)
	}

	after, err := readStored(t.Context(), pool, project, seeded.now)
	if err != nil {
		t.Fatalf("read the facts back: %v", err)
	}
	if _, has := after[worked]; has {
		t.Errorf("%s carries no Legion phase work and keeps its stored row: the computation answers %d issues and the table holds %d rows",
			worked, len(moved), len(after))
	}
	t.Logf("%d issues carried phase work with %s worked, %d after its session moved to %s, and the table holds %d rows",
		len(rows), worked, len(moved), other, len(after))
}

func writeRoleEvent(t *testing.T, seeded history, session, issue string, at time.Time) {
	t.Helper()
	if _, err := seeded.database.Pool.Exec(t.Context(), `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1),
		        'comment.created',
		        jsonb_build_object('kind', 'session', 'id', $2::text,
		          'origin', jsonb_build_object('session_title', 'Legion implementer · ' || $1)),
		        '{}'::jsonb, false, $3)`, issue, session, at); err != nil {
		t.Fatalf("write session %s's event on %s: %v", session, issue, err)
	}
}
