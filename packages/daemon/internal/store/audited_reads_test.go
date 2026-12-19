package store

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

type auditStatements struct {
	mu         sync.Mutex
	statements []string
}

func (s *auditStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	s.statements = append(s.statements, data.SQL)
	s.mu.Unlock()
	return ctx
}

func (*auditStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// counts is the statements the tracer saw: BEGINs, read-only BEGINs, id reads and advisory locks.
func (s *auditStatements) counts() (begins, readOnly, idReads, locks int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sql := range s.statements {
		lower := strings.ToLower(strings.TrimSpace(sql))
		if strings.HasPrefix(lower, "begin") {
			begins++
			if strings.Contains(lower, "read only") {
				readOnly++
			}
		}
		if strings.Contains(lower, "pg_current_xact_id_if_assigned") {
			idReads++
		}
		if strings.Contains(lower, "pg_advisory_xact_lock") {
			locks++
		}
	}
	return begins, readOnly, idReads, locks
}

func TestAuditedStoreReadsOpenReadOnly(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		read func(context.Context, *Store) error
		lock bool
	}{
		{"pod keep", func(ctx context.Context, s *Store) error {
			_, err := s.PodKeepOf(ctx, "legion", "LEGION-1")
			return err
		}, false},
		{"issue suspension", func(ctx context.Context, s *Store) error {
			_, err := s.IssueSuspension(ctx, "legion", IssueClose{Issue: "LEGION-1", Tree: "LEGION-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1}, func(string) bool { return false })
			return err
		}, true},
		{"pod replacements", func(ctx context.Context, s *Store) error { _, err := s.PodReplacements(ctx, "legion"); return err }, false},
		{"release confirmation", func(ctx context.Context, s *Store) error {
			_, _, err := s.PodReleaseConfirmationNow(ctx, "legion", "LEGION-1", "pod-1")
			return err
		}, true},
		{"issue release", func(ctx context.Context, s *Store) error {
			_, err := s.IssueRelease(ctx, "legion", IssueReleased{Issue: "LEGION-1", Tree: "LEGION-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1}, func(string) bool { return false })
			return err
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tracer := &auditStatements{}
			store := statementTracedStore(t, migratedStore(t), tracer)
			if err := tc.read(context.Background(), store); err != nil {
				t.Fatal(err)
			}
			wantLocks := 0
			if tc.lock {
				wantLocks = 1
			}
			if begins, readOnly, idReads, locks := tracer.counts(); begins != 1 || readOnly != 1 || idReads != 0 || locks != wantLocks {
				t.Fatalf("begins=%d read-only=%d ID reads=%d locks=%d; want 1,1,0,%d", begins, readOnly, idReads, locks, wantLocks)
			}
		})
	}
}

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
	tracer := &auditStatements{}
	s := statementTracedStore(t, migratedStore(t), tracer)
	_, err := s.CommitIssueRelease(context.Background(), "legion", IssueReleased{Issue: "LEGION-1", Tree: "LEGION-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1}, func(string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	if _, readOnly, idReads, _ := tracer.counts(); readOnly != 0 || idReads != 1 {
		t.Fatalf("read-only begins=%d ID reads=%d; want 0,1", readOnly, idReads)
	}
}
