package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func seedBootTree(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 4, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U"}, phase.Planning)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
}

func recordedStatus(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var status string
	if err := pool.QueryRow(t.Context(), "select status from issues where key = $1", key).Scan(&status); err != nil {
		t.Fatalf("read the status of %s: %v", key, err)
	}
	return status
}

func waitingNow(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var keys []string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		issues, err := store.Issues(t.Context(), tx)
		if err != nil {
			return err
		}
		slots, err := store.Slots(t.Context(), tx)
		if err != nil {
			return err
		}
		facts, err := record.ReadLineFacts(t.Context(), tx, store, "LEGION", issues, config.DesignGateRootIssues.Steps())
		if err != nil {
			return err
		}
		line, _ := record.Waiting(issues, slots, facts)
		for _, issue := range line {
			keys = append(keys, issue.Issue.Key)
		}
		return nil
	})
	return keys
}
