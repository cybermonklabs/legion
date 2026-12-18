package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// An issue an earlier release left in verifying with no stored wait gets one at the boot, entered
// then: a read of its checks counts only when it begins after the issue's entry into verifying, and
// an issue with no stored wait has no entry, so the zero time stands in for it and a read made at
// any time counts, those made before the merge too. The issue's merge snapshot is complete, so the
// boot's sweep has nothing else to fill; after the boot the issue's stored wait names an entry at
// or after the moment the boot began.
//
// The fault it catches is a boot that leaves the wait missing (its control: the sweep that only
// completes snapshots, which leaves CloseWait empty).
func TestAnIssueInVerifyingWithNoStoredWaitGetsOneAtTheBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-208"
	merged := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: key, Title: "root", Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing",
			HandedOver: true}, phase.Verifying); err != nil {
			return err
		}
		_, err := records.PutMergeSnapshot(ctx, tx, key, record.Merge{Repo: "acme/widgets", Number: 44, Base: "main",
			Head: strings.Repeat("4", 40), SHA: strings.Repeat("6", 40), MergedAt: merged})
		return err
	}); err != nil {
		t.Fatalf("seed %s in verifying: %v", key, err)
	}
	// stored is the issue as the record holds it, and its stored wait, as the engine reads it: an
	// empty column and a JSON null are both no wait, with the zero entry.
	stored := func() (record.Issue, record.StoredWait) {
		t.Helper()
		var issue *record.Issue
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			issue, err = records.Issue(ctx, tx, key)
			return err
		}); err != nil || issue == nil {
			t.Fatalf("read %s: %v", key, err)
		}
		var wait record.StoredWait
		if len(issue.CloseWait) > 0 {
			if err := json.Unmarshal(issue.CloseWait, &wait); err != nil {
				t.Fatalf("decode %s's stored wait: %v", key, err)
			}
		}
		return *issue, wait
	}
	if issue, wait := stored(); !wait.Entered.IsZero() || issue.Phase != phase.Verifying || !issue.Merge.Complete() {
		t.Fatalf("%s before the boot = %+v with wait %+v, want it in verifying with a complete merge and no stored wait: the case is not seeded",
			key, issue, wait)
	}

	booted := time.Now().UTC().Truncate(time.Millisecond)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger())
	if err := coreRuntime(t, pool, engine).booted(ctx, 42); err != nil {
		t.Fatalf("boot: %v", err)
	}

	if _, wait := stored(); wait.Entered.Before(booted) {
		t.Fatalf("%s's stored wait after the boot is entered at %s, want an entry at or after the boot at %s: with the zero entry every read of its checks counts",
			key, wait.Entered, booted)
	}
}
