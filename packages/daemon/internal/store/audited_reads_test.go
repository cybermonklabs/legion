package store

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tracer := &auditStatements{}
			store := statementTracedStore(t, migratedStore(t), tracer)
			if err := tc.read(context.Background(), store); err != nil {
				t.Fatal(err)
			}
			tracer.mu.Lock()
			defer tracer.mu.Unlock()
			var begins, readonly, idReads, locks int
			for _, sql := range tracer.statements {
				lower := strings.ToLower(strings.TrimSpace(sql))
				if strings.HasPrefix(lower, "begin") {
					begins++
					if strings.Contains(lower, "read only") {
						readonly++
					}
				}
				if strings.Contains(lower, "pg_current_xact_id_if_assigned") {
					idReads++
				}
				if strings.Contains(lower, "pg_advisory_xact_lock") {
					locks++
				}
			}
			wantLocks := 0
			if tc.lock {
				wantLocks = 1
			}
			if begins != 1 || readonly != 1 || idReads != 0 || locks != wantLocks {
				t.Fatalf("begins=%d read-only=%d ID reads=%d locks=%d; want 1,1,0,%d", begins, readonly, idReads, locks, wantLocks)
			}
		})
	}
}
