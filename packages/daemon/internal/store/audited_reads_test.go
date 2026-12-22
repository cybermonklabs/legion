package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// The standalone forms of these reads open read-only (TestEachStandaloneReadOfTheStoreOpensReadOnlyAndReadsNoID);
// inside a caller's write they join it, whose access mode a read-only join would refuse.
func TestAuditedReadsJoinTheCallerWriteTransaction(t *testing.T) {
	t.Parallel()
	s := migratedStore(t)
	err := TransactScoped(context.Background(), s.Pool(), "audit joined reads", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := s.PodReleaseConfirmationNow(ctx, "legion", "LEGION-1", "pod-1"); err != nil {
			return err
		}
		if _, err := s.IssueRelease(ctx, "legion", IssueReleased{Issue: "LEGION-1", Tree: "LEGION-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1}, func(string) bool { return false }); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "create temporary table audit_joined_write (id integer)")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAuditedReadJoinsAReadOnlyScopedTransaction(t *testing.T) {
	t.Parallel()
	sent := &sentStatements{}
	s := statementTracedStore(t, migratedStore(t), sent)
	s.Pool().UseProject(testProject)
	err := TransactScopedReadOnly(t.Context(), s.Pool(), "audit nested read", treelock.Exclusive(), func(ctx context.Context, _ pgx.Tx) error {
		_, _, err := s.PodReleaseConfirmationNow(ctx, "legion", "LEGION-1", "pod-1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if begins, readOnly, ids, locks := sent.opened(); begins != 1 || readOnly != 1 || ids != 0 || locks != 1 {
		t.Fatalf("begins=%d read-only begins=%d ID reads=%d barrier calls=%d; want 1,1,0,1", begins, readOnly, ids, locks)
	}
}

func TestScopedWriteRefusesAnOpeningStatementBeforeTheBarrier(t *testing.T) {
	t.Parallel()
	sent := &sentStatements{}
	s := statementTracedStore(t, migratedStore(t), sent)
	s.Pool().UseProject(testProject)
	ctx := pg.WithFirst(t.Context(), pg.Write("update daemon_boot set stopped_at = stopped_at where false"))
	err := TransactScoped(ctx, s.Pool(), "audit opening statement", treelock.Exclusive(), func(context.Context, pgx.Tx) error {
		t.Fatal("the callback ran despite its declared opening statement")
		return nil
	})
	if !errors.Is(err, pg.ErrFirstUnsent) || len(sent.statements()) != 0 {
		t.Fatalf("scoped write = %v; sent %q; want ErrFirstUnsent before any SQL", err, sent.statements())
	}
}

func TestIssueReleaseCommitKeepsAWriteTransaction(t *testing.T) {
	t.Parallel()
	sent := &sentStatements{}
	s := statementTracedStore(t, migratedStore(t), sent)
	s.Pool().UseProject(testProject)
	_, err := s.CommitIssueRelease(context.Background(), "legion", IssueReleased{Issue: "LEGION-1", Tree: "LEGION-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1}, func(string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	if _, readOnly, ids, _ := sent.opened(); readOnly != 0 || ids != 1 {
		t.Fatalf("read-only begins=%d ID reads=%d; want 0,1", readOnly, ids)
	}
}
