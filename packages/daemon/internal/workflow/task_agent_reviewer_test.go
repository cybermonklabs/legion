package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The point of task b's review must name rev-b, not task a's rev-a, whose reviewer run
// raised the higher entry.
func TestDeferredReviewExpiryNamesTheTasksOwnReviewer(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Reviewing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
	revB := agentClaim(t, "LEGION-208", "rev-b")

	// Record a due deferred review on task b's reviewer row (entry 1), while task a's reviewer row
	// (entry 2, seeded by twoAgentTasks) stands as the role's row now.
	seedPhase(t, pool, record.PhaseRow{
		Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: revB,
		StepTask: "b", StepPlace: 3, Entry: 1,
		CompletedAt:    engine.now().Add(-30 * time.Minute),
		HandoffRecord:  "review-b",
		HandoffVersion: 1,
		Decision: &record.ReviewDecision{
			DeferredStuck: &record.DeferredReviewStuck{
				Repo: "sjawhar/legion", Number: 45, Head: ownTaskHeadB,
				HandoffRecord: "review-b", HandoffVersion: 1,
			},
		},
	})

	migrateLegacyTechnicalReads(t, pool)
	if applied := heldReleaseDuePoints(t, pool, engine, "LEGION-208"); len(applied) != 1 ||
		applied[0] != "technical_read LEGION-208/b/3/technical-read work" {
		t.Fatalf("points applied = %q, want task b's work point", applied)
	}

	var topic string
	if err := pool.QueryRow(t.Context(),
		`select payload->>'topic' from outbox where issue = 'LEGION-208' and kind = 'notice' and payload->>'kind' = 'review-stuck'`).Scan(&topic); err != nil {
		t.Fatalf("read the expired deferred review's notice: %v", err)
	}
	if want := notify.RoleTopicPrefix + string(revB); topic != want {
		t.Fatalf("expired deferred review notice topic = %s, want task b's reviewer %s", topic, want)
	}
}

// migrateLegacyTechnicalReads backfills the old-format rows seeded after the test database was
// cloned from its already upgraded template.
func migrateLegacyTechnicalReads(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		if strings.HasSuffix(migration.Name, "_legacy_technical_reads.up.sql") {
			if _, err := pool.Exec(t.Context(), migration.SQL, pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("legacy technical read migration not found")
}
