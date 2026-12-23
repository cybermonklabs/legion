package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEngineSnapshotReplacesCurrentProjectAndWatermarkTogether(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := pg.InClass(t.Context(), pg.ClassFacts)
	const issue = "TEST-215"
	write := func(snapshot engineevent.EngineSnapshot) error {
		return store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return ReplaceEngineSnapshot(ctx, tx, snapshot)
		})
	}
	other := engineevent.EngineSnapshot{Project: "OTHER", Watermark: 7, Issues: []engineevent.EngineSnapshotIssue{
		{IssueKey: "OTHER-1", Status: "todo", Revision: 1, RunEpoch: 1, Mode: "a1", ModeEpoch: 1, ModeState: "active", CreatedAt: "2026-01-01T00:00:00Z"},
	}}
	if err := write(other); err != nil {
		t.Fatal(err)
	}
	first := engineevent.EngineSnapshot{Project: "TEST", Watermark: 10, Issues: []engineevent.EngineSnapshotIssue{
		{IssueKey: issue, Status: "backlog", Revision: 6, RunEpoch: 2, Mode: "a2", ModeEpoch: 1, ModeState: "active", CreatedAt: "2026-01-01T00:00:00Z"},
		{IssueKey: "TEST-216", Status: "todo", Revision: 1, RunEpoch: 1, Mode: "a1", ModeEpoch: 1, ModeState: "active", CreatedAt: "2026-01-01T00:00:00Z"},
	}}
	if err := write(first); err != nil {
		t.Fatal(err)
	}
	latest := first
	latest.Watermark = 13
	current := first.Issues[0]
	current.Status, current.Revision, current.RunEpoch = "todo", 8, 3
	current.Eligible, current.EligibilityRevision = true, 8
	latest.Issues = []engineevent.EngineSnapshotIssue{current}
	latest.Rank = engineevent.EngineSnapshotRank{RankRevision: 4, OrderedKeys: []string{issue}}
	latest.Obligations = []engineevent.EngineSnapshotObligation{{ObligationID: "00000000-0000-4000-8000-000000000012", IssueKey: issue, OwedSince: "2026-01-01T00:00:00Z", Deadline: "2026-01-01T00:04:00Z"}}
	if err := write(latest); err != nil {
		t.Fatal(err)
	}
	bad := latest
	bad.Watermark++
	bad.Issues = nil
	bad.Obligations = []engineevent.EngineSnapshotObligation{{ObligationID: "not-a-uuid", IssueKey: issue, OwedSince: "2026-01-01T00:00:00Z", Deadline: "2026-01-01T00:04:00Z"}}
	if err := write(bad); err == nil {
		t.Fatal("an invalid obligation committed a partial snapshot")
	}
	if err := write(first); err != nil {
		t.Fatal(err)
	}
	got, found, err := ReadEngineIssue(ctx, st.Pool(), issue)
	if err != nil || !found || got.Status != "todo" || got.RunEpoch != 3 || got.Revision != 8 || !got.Eligible || got.EligibilityRevision != 8 || got.AppliedEventSeq != 13 {
		t.Fatalf("issue after reconciliation = %+v, found %t, error %v", got, found, err)
	}
	for key, wantFound := range map[string]bool{"TEST-216": false, "OTHER-1": true} {
		if _, found, err := ReadEngineIssue(ctx, st.Pool(), key); err != nil || found != wantFound {
			t.Fatalf("read issue %s: found %t, error %v, want found %t", key, found, err, wantFound)
		}
	}
	if got, err := EngineFeedCursor(ctx, st.Pool(), "TEST"); err != nil || got != 13 {
		t.Fatalf("project watermark = %d, error %v; want 13", got, err)
	}
	var obligations int
	if err := st.Pool().QueryRow(ctx, `select count(*) from engine_obligations where issue_key = $1 and state = 'open'`, issue).Scan(&obligations); err != nil || obligations != 1 {
		t.Fatalf("open obligations = %d, error %v; want one", obligations, err)
	}
	var rank int64
	var keys []string
	if err := st.Pool().QueryRow(ctx, `select rank_revision, ordered_keys from engine_rank where project = 'TEST'`).Scan(&rank, &keys); err != nil || rank != 4 || len(keys) != 1 || keys[0] != issue {
		t.Fatalf("rank = %d, %v, error %v; want version 4 with %s", rank, keys, err, issue)
	}
}

func TestEngineSnapshotKeepsNewerEligibilityAndCloseBasis(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const issue = "TEST-215"
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		row := EngineIssue{
			IssueKey: issue, Project: "TEST", Status: "in_progress", Revision: 8, RunEpoch: 1,
			Mode: "a2", ModeEpoch: 1, AppliedEventSeq: 8,
		}
		if _, err := PutEngineIssue(ctx, tx, row); err != nil {
			return err
		}
		row.AppliedEventSeq, row.Eligible, row.EligibilityRevision = 9, true, 5
		if _, err := ApplyEngineIssueEligibility(ctx, tx, row); err != nil {
			return err
		}
		row.AppliedEventSeq, row.CloseBasisHolds, row.BasisRevision = 10, true, 3
		_, err := ApplyEngineIssueCloseBasis(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, incoming := range []struct {
		seq, eligibility, basis int64
		wantEligible, wantBasis bool
		wantEligibilityRev      int64
		wantBasisRev            int64
	}{
		{seq: 11, eligibility: 0, basis: 2, wantEligible: true, wantBasis: true, wantEligibilityRev: 5, wantBasisRev: 3},
		{seq: 12, eligibility: 6, basis: 3, wantEligibilityRev: 6, wantBasisRev: 3},
	} {
		snapshot := engineevent.EngineSnapshot{Project: "TEST", Watermark: incoming.seq, Issues: []engineevent.EngineSnapshotIssue{{
			IssueKey: issue, Status: "testing", Revision: 9, RunEpoch: 1, Mode: "a2", ModeEpoch: 1,
			ModeState: "active", CreatedAt: "2026-01-01T00:00:00Z",
			EligibilityRevision: incoming.eligibility, BasisRevision: incoming.basis,
		}}}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return ReplaceEngineSnapshot(ctx, tx, snapshot)
		}); err != nil {
			t.Fatal(err)
		}
		got, found, err := ReadEngineIssue(ctx, pool, issue)
		if err != nil || !found || got.Status != "testing" || got.AppliedEventSeq != incoming.seq ||
			got.Eligible != incoming.wantEligible || got.EligibilityRevision != incoming.wantEligibilityRev ||
			got.CloseBasisHolds != incoming.wantBasis || got.BasisRevision != incoming.wantBasisRev {
			t.Fatalf("snapshot at %d left %+v, found %t, error %v", incoming.seq, got, found, err)
		}
	}
}
