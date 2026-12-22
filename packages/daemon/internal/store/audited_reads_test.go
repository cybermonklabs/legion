package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// The standalone forms of these reads open read-only (TestEachStandaloneReadOfTheStoreOpensReadOnlyAndReadsNoID);
// inside a caller's write they join it, whose access mode a read-only join would refuse.
func TestAuditedReadsJoinTheCallerWriteTransaction(t *testing.T) {
	t.Parallel()
	s := migratedStore(t)
	ctx := pg.InClass(context.Background(), pg.ClassFacts)
	err := Transact(ctx, s.Pool(), func(ctx context.Context, tx pgx.Tx) error {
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

func TestIssueReleaseCommitKeepsAWriteTransaction(t *testing.T) {
	t.Parallel()
	sent := &sentStatements{}
	s := statementTracedStore(t, migratedStore(t), sent)
	_, err := s.CommitIssueRelease(context.Background(), "legion", IssueReleased{Issue: "LEGION-1", Tree: "LEGION-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1}, func(string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	if _, readOnly, ids, _ := sent.opened(); readOnly != 0 || ids != 1 {
		t.Fatalf("read-only begins=%d ID reads=%d; want 0,1", readOnly, ids)
	}
}
