package store

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// sentStatements records every statement a pool's connections send (pgx.QueryTracer), each
// statement of a batch included (pgx.BatchTracer): a write sends its BEGIN and its id read in its
// opening batch.
type sentStatements struct {
	mu  sync.Mutex
	sql []string
}

func (s *sentStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sql = append(s.sql, data.SQL)
	return ctx
}

func (*sentStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *sentStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, query := range data.Batch.QueuedQueries {
		s.sql = append(s.sql, query.SQL)
	}
	return ctx
}

func (*sentStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*sentStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *sentStatements) statements() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sql)
}

// opened counts what the statements sent say of the transactions they ran in: the BEGINs, those of
// them READ ONLY, the reads of the transaction's id, and the advisory lock or barrier calls.
func (s *sentStatements) opened() (begins, readOnly, ids, locks int) {
	for _, sql := range s.statements() {
		lower := strings.ToLower(strings.TrimSpace(sql))
		if strings.HasPrefix(lower, "begin") {
			begins++
			if strings.Contains(lower, "read only") {
				readOnly++
			}
		}
		if strings.Contains(lower, "pg_current_xact_id") {
			ids++
		}
		if strings.Contains(lower, "pg_advisory_xact_lock") || strings.HasPrefix(lower, "select legion_take_exclusive(") {
			locks++
		}
	}
	return begins, readOnly, ids, locks
}

// A read the store opens a transaction of its own for, which writes nothing and takes no row lock,
// opens it read-only (pgx.ReadOnly): PostgreSQL then refuses a write the read would
// make, and the commit costs no read of the transaction's id, which only a transaction that may
// write needs. A read that serializes with writes takes the project barrier inside that read-only
// transaction (locks). Each method runs the store on a pool whose connections record what they
// send. Controller is the control: a read that opened read-only before the others were held to it.
func TestEachStandaloneReadOfTheStoreOpensReadOnlyAndReadsNoID(t *testing.T) {
	t.Parallel()
	seed := migratedStore(t)
	for _, read := range []struct {
		name  string
		run   func(ctx context.Context, s *Store) error
		locks int
	}{
		{name: "Controller", run: func(ctx context.Context, s *Store) error {
			_, _, err := s.Controller(ctx, "LEGION")
			return err
		}},
		{name: "SessionConflicts", run: func(ctx context.Context, s *Store) error {
			_, err := s.SessionConflicts(ctx, "legion", "LEGION", time.Now().UTC())
			return err
		}},
		{name: "IssueReleaseStop", run: func(ctx context.Context, s *Store) error {
			_, err := s.IssueReleaseStop(ctx, "legion", "LEGION-208", 1)
			return err
		}},
		{name: "IssueReleaseCheck", run: func(ctx context.Context, s *Store) error {
			_, err := s.IssueReleaseCheck(ctx, "legion", "LEGION-208", 1)
			return err
		}},
		// The reads that run through ReadOnly, the one form of a standalone read.
		{name: "SchemaVersion", run: func(ctx context.Context, s *Store) error {
			_, err := s.SchemaVersion(ctx)
			return err
		}},
		{name: "FleetAlertLines", run: func(ctx context.Context, s *Store) error {
			_, err := s.FleetAlertLines(ctx, "legion")
			return err
		}},
		{name: "Boots", run: func(ctx context.Context, s *Store) error {
			_, _, err := s.Boots(ctx, "legion")
			return err
		}},
		{name: "LiveClaims", run: func(ctx context.Context, s *Store) error {
			_, err := s.LiveClaims(ctx, "legion")
			return err
		}},
		{name: "IssueClaims", run: func(ctx context.Context, s *Store) error {
			_, err := s.IssueClaims(ctx, "legion", "LEGION-208")
			return err
		}},
		{name: "IssuesClaims", run: func(ctx context.Context, s *Store) error {
			_, err := s.IssuesClaims(ctx, "legion", []string{"LEGION-208"})
			return err
		}},
		{name: "TreeLiveClaims", run: func(ctx context.Context, s *Store) error {
			_, err := s.TreeLiveClaims(ctx, "legion", "LEGION-208")
			return err
		}},
		{name: "ClaimOfProject", run: func(ctx context.Context, s *Store) error {
			_, _, err := s.ClaimOfProject(ctx, "legion", "legion-legion-legion-208-implementer")
			return err
		}},
		{name: "GrantClaim", run: func(ctx context.Context, s *Store) error {
			_, _, err := s.GrantClaim(ctx, "legion", "LEGION-208", "LEGION-208", "ses-1")
			return err
		}},
		{name: "ShownClaimsPage", run: func(ctx context.Context, s *Store) error {
			_, _, err := s.ShownClaimsPage(ctx, "legion", "LEGION", time.Now().UTC(), "", ClaimsPageLimit)
			return err
		}},
		{name: "StuckPodResumes", run: func(ctx context.Context, s *Store) error {
			_, err := s.StuckPodResumes(ctx, "legion", time.Now())
			return err
		}},
		{name: "OpenPodHold", run: func(ctx context.Context, s *Store) error {
			_, err := s.OpenPodHold(ctx, "legion", "LEGION-208")
			return err
		}},
		{name: "PodReleaseRecords", run: func(ctx context.Context, s *Store) error {
			_, err := s.PodReleaseRecords(ctx, "legion", time.Time{})
			return err
		}},
		{name: "DuePodBackstops", run: func(ctx context.Context, s *Store) error {
			_, err := s.DuePodBackstops(ctx, "legion", time.Now())
			return err
		}},
		{name: "PodKeepOf", run: func(ctx context.Context, s *Store) error {
			_, err := s.PodKeepOf(ctx, "legion", "LEGION-1")
			return err
		}},
		// The close, confirmation and release checks take the exclusive project barrier
		// inside their read-only transaction (locks: 1).
		{name: "IssueSuspension", locks: 1, run: func(ctx context.Context, s *Store) error {
			_, err := s.IssueSuspension(ctx, "legion", IssueClose{Issue: "LEGION-1", Tree: "LEGION-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1}, func(string) bool { return false })
			return err
		}},
		{name: "PodReplacements", run: func(ctx context.Context, s *Store) error {
			_, err := s.PodReplacements(ctx, "legion")
			return err
		}},
		{name: "PodReleaseConfirmationNow", locks: 1, run: func(ctx context.Context, s *Store) error {
			_, _, err := s.PodReleaseConfirmationNow(ctx, "legion", "LEGION-1", "pod-1")
			return err
		}},
		{name: "IssueRelease", locks: 1, run: func(ctx context.Context, s *Store) error {
			_, err := s.IssueRelease(ctx, "legion", IssueReleased{Issue: "LEGION-1", Tree: "LEGION-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1}, func(string) bool { return false })
			return err
		}},
		{name: "OpenPausePodHolds", run: func(ctx context.Context, s *Store) error {
			_, err := s.OpenPausePodHolds(ctx, "LEGION")
			return err
		}},
		{name: "ProjectReleaseStopSet", run: func(ctx context.Context, s *Store) error {
			_, err := s.ProjectReleaseStopSet(ctx, "legion")
			return err
		}},
	} {
		t.Run(read.name, func(t *testing.T) {
			ctx := context.Background()
			sent := &sentStatements{}
			cfg := seed.Pool().Config()
			cfg.ConnConfig.Tracer = sent
			traced, err := pgxpool.NewWithConfig(ctx, cfg)
			if err != nil {
				t.Fatalf("open the recording pool: %v", err)
			}
			t.Cleanup(traced.Close)
			s := &Store{pool: NewPool(traced)}
			s.Pool().UseProject(seed.Pool().Project())
			if err := read.run(ctx, s); err != nil {
				t.Fatalf("%s: %v", read.name, err)
			}
			statements := sent.statements()
			if len(statements) == 0 {
				t.Fatal("UNKNOWN: the pool sent no statement, so nothing says how the read opened its transaction")
			}
			if begins, readOnly, ids, locks := sent.opened(); begins != 1 || readOnly != 1 || ids != 0 || locks != read.locks {
				t.Errorf("%s began %d transactions, %d of them read-only, read the transaction's id %d times and took %d advisory locks; want one read-only transaction, no id read and %d locks; sent %q",
					read.name, begins, readOnly, ids, locks, read.locks, statements)
			}
		})
	}
}
