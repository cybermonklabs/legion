package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The external tests install the shared writers: recordtest imports record, so internal tests
// that exercise unexported record code cannot import recordtest themselves.
var (
	SeedFixtureAt    func(context.Context, pgx.Tx, Store, Issue, phase.Phase) (Issue, error)
	SeedFixtureEntry func(context.Context, pgx.Tx, Store, string, claim.Role, RunEntry, time.Time) (Run, error)
)

func seedAt(t *testing.T, tx pgx.Tx, issue Issue, at phase.Phase) Issue {
	t.Helper()
	seeded, err := SeedFixtureAt(t.Context(), tx, NewStore(), issue, at)
	if err != nil {
		t.Fatal(err)
	}
	return seeded
}

func seedEntry(t *testing.T, tx pgx.Tx, key string, role claim.Role, entry RunEntry, at time.Time) Run {
	t.Helper()
	run, err := SeedFixtureEntry(t.Context(), tx, NewStore(), key, role, entry, at)
	if err != nil {
		t.Fatal(err)
	}
	return run
}
