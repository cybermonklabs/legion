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

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// sentStatements records every statement a pool's connections send (pgx.QueryTracer).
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

func (s *sentStatements) statements() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sql)
}

// A read the store opens a transaction of its own for, which writes nothing and takes no row or
// advisory lock, opens it read-only (TransactWith, pgx.ReadOnly): PostgreSQL then refuses a write
// the read would make, and the commit costs no read of the transaction's id, which only a
// transaction that may write needs. Each method runs the store on a pool whose connections record
// what they send. Controller is the control: a read that opened read-only before the others were
// held to it.
func TestEachStandaloneReadOfTheStoreOpensReadOnlyAndReadsNoID(t *testing.T) {
	t.Parallel()
	seed := migratedStore(t)
	for _, read := range []struct {
		name string
		run  func(ctx context.Context, s *Store) error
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
		{name: "OpenPausePodHolds", run: func(ctx context.Context, s *Store) error {
			_, err := s.OpenPausePodHolds(ctx, "LEGION")
			return err
		}},
		{name: "ProjectReleaseStopSet", run: func(ctx context.Context, s *Store) error {
			_, err := s.ProjectReleaseStopSet(ctx, "legion")
			return err
		}},
		{name: "PublishedNoticeKeyKept", run: func(ctx context.Context, s *Store) error {
			_, err := PublishedNoticeKeyKept(ctx, s.pool, "legion-outbox:7:1797000000000000")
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
			if err := read.run(ctx, &Store{pool: NewPool(traced)}); err != nil {
				t.Fatalf("%s: %v", read.name, err)
			}
			statements := sent.statements()
			if len(statements) == 0 {
				t.Fatal("UNKNOWN: the pool sent no statement, so nothing says how the read opened its transaction")
			}
			begins, readOnly, ids := 0, 0, 0
			for _, sql := range statements {
				lower := strings.ToLower(strings.TrimSpace(sql))
				if strings.HasPrefix(lower, "begin") {
					begins++
					if strings.Contains(lower, "read only") {
						readOnly++
					}
				}
				if strings.Contains(sql, "pg_current_xact_id_if_assigned") {
					ids++
				}
			}
			if begins != 1 || readOnly != 1 || ids != 0 {
				t.Errorf("%s began %d transactions, %d of them read-only, and read the transaction's id %d times; want one read-only transaction and no id read; sent %q",
					read.name, begins, readOnly, ids, statements)
			}
		})
	}
}

// A read the store opens a transaction of its own for joins the transaction its caller has open
// instead, whatever that transaction's options, rather than being refused for asking for read-only
// ones (pg.ErrJoinOfOtherOptions): inside a write it reads the rows that write has made, and inside
// a repeatable-read snapshot it reads that snapshot. A stored notice's fact transaction reads so
// the claim of an architect no machine holds and the key the outbox published its notice under.
func TestAStandaloneReadJoinsTheTransactionItsCallerHasOpen(t *testing.T) {
	t.Parallel()
	s := migratedStore(t)
	ctx := pg.Track(context.Background(), pg.ClassUnmarked)
	committed := tmuxClaim("legion-LEGION-209-implementer")
	if err := s.PutClaim(ctx, committed); err != nil {
		t.Fatalf("put the committed claim: %v", err)
	}
	const committedKey = "legion-outbox:7:1797000000000000"
	if err := KeepPublishedNoticeKey(ctx, s.pool, committedKey); err != nil {
		t.Fatalf("keep the committed key: %v", err)
	}

	t.Run("a write", func(t *testing.T) {
		written := tmuxClaim("legion-LEGION-209-tester")
		const writtenKey = "legion-outbox:8:1797000000000000"
		err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := s.PutClaimTx(ctx, tx, written); err != nil {
				return err
			}
			if err := KeepPublishedNoticeKey(ctx, s.pool, writtenKey); err != nil {
				return err
			}
			read, found, err := s.ClaimOfProject(ctx, "legion", written.Token)
			if err != nil {
				return err
			}
			if !found || read.Token != written.Token {
				t.Errorf("ClaimOfProject inside the write that put %s = %+v, found %t; want the claim the write put", written.Token, read, found)
			}
			kept, err := PublishedNoticeKeyKept(ctx, s.pool, writtenKey)
			if err != nil {
				return err
			}
			if !kept {
				t.Errorf("PublishedNoticeKeyKept inside the write that kept %s = false, want the key the write kept", writtenKey)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("the reads inside an open write: %v", err)
		}
	})

	t.Run("a repeatable-read snapshot", func(t *testing.T) {
		snapshot := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
		err := TransactWith(ctx, s.pool, snapshot, func(ctx context.Context, tx pgx.Tx) error {
			read, found, err := s.ClaimOfProject(ctx, "legion", committed.Token)
			if err != nil {
				return err
			}
			if !found || read.Token != committed.Token {
				t.Errorf("ClaimOfProject inside the snapshot = %+v, found %t; want the committed claim %s", read, found, committed.Token)
			}
			kept, err := PublishedNoticeKeyKept(ctx, s.pool, committedKey)
			if err != nil {
				return err
			}
			if !kept {
				t.Errorf("PublishedNoticeKeyKept inside the snapshot = false, want the committed key %s", committedKey)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("the reads inside an open snapshot: %v", err)
		}
	})
}
