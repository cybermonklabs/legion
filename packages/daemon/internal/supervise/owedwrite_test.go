package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/testpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type countingStore struct {
	Store
	mu    sync.Mutex
	calls []string
	fails int
	err   error
}

func (s *countingStore) record(method string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, method)
}

func (s *countingStore) failNext(n int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fails, s.err = n, err
}

func (s *countingStore) PutClaim(ctx context.Context, c Claim) error {
	s.record("PutClaim")
	s.mu.Lock()
	failing, err := s.fails > 0, s.err
	if failing {
		s.fails--
	}
	s.mu.Unlock()
	if failing {
		return err
	}
	return s.Store.PutClaim(ctx, c)
}

func (s *countingStore) ReleaseHolds(ctx context.Context, c Claim, holds []Hold) ([]Hold, error) {
	s.record("ReleaseHolds")
	return s.Store.ReleaseHolds(ctx, c, holds)
}

func (s *countingStore) PutDelivery(ctx context.Context, token claim.Token, d Delivery) error {
	s.record("PutDelivery")
	return s.Store.PutDelivery(ctx, token, d)
}

func (s *countingStore) PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) error {
	s.record("PutClaimAndDelivery")
	return s.Store.PutClaimAndDelivery(ctx, c, d)
}

func (s *countingStore) RetireDelivery(ctx context.Context, c Claim, deliveryID string) error {
	s.record("RetireDelivery")
	return s.Store.RetireDelivery(ctx, c, deliveryID)
}

func (s *countingStore) MarkDeliveryRan(ctx context.Context, token claim.Token, deliveryID string) error {
	s.record("MarkDeliveryRan")
	return s.Store.MarkDeliveryRan(ctx, token, deliveryID)
}

func (s *countingStore) writes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func (s *countingStore) mark() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func newCountedHarness(t *testing.T) (*harness, *countingStore) {
	t.Helper()
	h := newBareHarness(t)
	counted := &countingStore{Store: h.store}
	h.deps.Store = counted
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h, counted
}

func dialFailure(t *testing.T) error {
	t.Helper()
	pool, err := testpool.NewPool(context.Background(), "postgres://u:p@127.0.0.1:1/db")
	if err != nil {
		t.Fatalf("build a pool at an address nothing listens on: %v", err)
	}
	defer pool.Close()
	_, err = pool.Exec(context.Background(), "select 1")
	if err == nil {
		t.Fatal("a statement against 127.0.0.1:1 succeeded; the test needs an address nothing listens on")
	}
	var connErr *pgconn.ConnectError
	if !errors.As(err, &connErr) {
		t.Fatalf("the dial failure is %T (%v), want a *pgconn.ConnectError", err, err)
	}
	return err
}

func refusingServer(t *testing.T, code, message string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				backend := pgproto3.NewBackend(conn, conn)
				for {
					startup, err := backend.ReceiveStartupMessage()
					if err != nil {
						return
					}
					switch startup.(type) {
					case *pgproto3.SSLRequest, *pgproto3.GSSEncRequest:
						if _, err := conn.Write([]byte("N")); err != nil {
							return
						}
						continue
					}
					break
				}
				backend.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: code, Message: message})
				_ = backend.Flush()
			}()
		}
	}()
	return listener.Addr().String()
}

func refusedConnection(t *testing.T, code, message string) error {
	t.Helper()
	pool, err := testpool.NewPool(context.Background(), "postgres://u:p@"+refusingServer(t, code, message)+"/db?sslmode=disable")
	if err != nil {
		t.Fatalf("build a pool at a server that refuses every connection: %v", err)
	}
	defer pool.Close()
	_, err = pool.Exec(context.Background(), "select 1")
	if err == nil {
		t.Fatalf("a statement against a server refusing with %s succeeded", code)
	}
	var connErr *pgconn.ConnectError
	var pgErr *pgconn.PgError
	if !errors.As(err, &connErr) || !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("the refused connection is %T (%v), want a *pgconn.ConnectError carrying a *pgconn.PgError of code %s", err, err, code)
	}
	return err
}

func brokenConnection() *pgconn.PgError {
	return &pgconn.PgError{Code: "08006", Message: "server closed the connection unexpectedly", Severity: "FATAL"}
}

func checkRefusal() *pgconn.PgError {
	return &pgconn.PgError{Code: "23514", Message: `new row for relation "claims" violates check constraint "claims_state_check"`,
		Severity: "ERROR", ConstraintName: "claims_state_check"}
}

type claimWriteFailure struct {
	name string
	err  error
	owed bool
}

func claimWriteFailures() []claimWriteFailure {
	return []claimWriteFailure{
		{name: "refused", err: checkRefusal()},
		{name: "owed", err: brokenConnection(), owed: true},
	}
}

func serverError(code, message string) func(*testing.T) error {
	return func(*testing.T) error {
		return &pgconn.PgError{Code: code, Message: message, Severity: "FATAL"}
	}
}

// The rule for a claim write the store did not take is put to the error identities a daemon of
// this cluster meets, each injected on the claim-only write of a turn start — the decision the
// measured incident lost, and one that leaves its state standing in memory whether or not the row
// takes it.
//
// The owed ones leave the write owed, and the claim's next decision makes it: the row catches up
// with what memory has held all along. The refused ones are the server reading the row and
// deciding against it, which it would decide the same way again: the write is attempted once,
// memory is built again over the row the store holds, which reads ready, nothing is owed, and
// nothing is written again.
//
// What the owed ones share is not a type: one is a pgx type, one is the standard library's, two
// are a server's answer about a connection it refused, carried inside a pgx type, and the rest
// are a server's answer on a live connection. It is that the row memory holds is not what failed,
// which is the one question the ClaimWrite policy asks.
//
// The two connections the server itself refused are the rows the rule's order is for, and they
// are built from a listener that speaks the startup message rather than written out, since what
// they hold is the shape pgx wraps such an answer in. The rotated password is the one that decides
// the order: its class is the server judging something, and a rule that read the SQLSTATE before
// the wrapper would drop the write of a claim fact only memory holds for a statement no server
// ever read.
func TestTheOwedWriteErrorsAreTheOnesNoServerAnsweredAbout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  func(t *testing.T) error
		owed bool
	}{
		{
			name: "a pool that could not dial its server",
			err:  dialFailure,
			owed: true,
		},
		{
			name: "a restarting server refusing the connection",
			err: func(t *testing.T) error {
				return refusedConnection(t, "57P03", "the database system is starting up")
			},
			owed: true,
		},
		{
			name: "a rotated password refusing the connection",
			err: func(t *testing.T) error {
				return refusedConnection(t, "28P01", `password authentication failed for user "legion"`)
			},
			owed: true,
		},
		{
			name: "a write the deadline cut short",
			err:  func(*testing.T) error { return context.DeadlineExceeded },
			owed: true,
		},
		{
			name: "a connection exception",
			err:  func(*testing.T) error { return brokenConnection() },
			owed: true,
		},
		{
			name: "a transaction the server rolled back",
			err:  serverError("40001", "could not serialize access due to concurrent update"),
			owed: true,
		},
		{
			name: "resources the server had not got",
			err:  serverError("53300", "sorry, too many clients already"),
			owed: true,
		},
		{
			name: "an object another session holds",
			err:  serverError("55P03", "could not obtain lock on row in relation \"claims\""),
			owed: true,
		},
		{
			name: "the backend terminated under the statement",
			err:  serverError("57P01", "terminating connection due to administrator command"),
			owed: true,
		},
		{
			name: "a system error of the server's own",
			err:  serverError("58030", "could not read block 7 in file \"base/16384/2619\""),
			owed: true,
		},
		{
			name: "a server that takes no write",
			err: func(*testing.T) error {
				return &pgconn.PgError{Code: "25006", Message: "cannot execute UPDATE in a read-only transaction", Severity: "ERROR"}
			},
			owed: true,
		},
		{
			name: "a column the server has not got yet",
			err: func(*testing.T) error {
				return &pgconn.PgError{Code: "42703", Message: `column "turn_started_at" of relation "claims" does not exist`, Severity: "ERROR"}
			},
			owed: true,
		},
		{
			name: "a table the server has not got yet",
			err: func(*testing.T) error {
				return &pgconn.PgError{Code: "42P01", Message: `relation "claims" does not exist`, Severity: "ERROR"}
			},
			owed: true,
		},
		{
			name: "a unique index another row holds",
			err: func(*testing.T) error {
				return &pgconn.PgError{Code: "23505", Message: "duplicate key value violates unique constraint", Severity: "ERROR",
					ConstraintName: "claims_boot_token_hash_key"}
			},
		},
		{
			name: "a check the row breaks",
			err:  func(*testing.T) error { return checkRefusal() },
		},
		{
			name: "a foreign key no row holds",
			err: func(*testing.T) error {
				return &pgconn.PgError{Code: "23503", Message: `insert or update on table "claims" violates foreign key constraint`,
					Severity: "ERROR", ConstraintName: "claims_tree_fkey"}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, counted := newCountedHarness(t)
			h.reach(StateReady)
			refusal := tc.err(t)
			stored := h.store.load(testToken)
			attempted := counted.mark()

			h.store.fail("PutClaim", refusal)
			if err := h.handle(StreamTurnStart{Claim: testToken}); !errors.Is(err, refusal) {
				t.Fatalf("the turn start returned %v, want the store's refusal %v", err, refusal)
			}
			if asked := counted.writes()[attempted:]; !slices.Equal(asked, []string{"PutClaim"}) {
				t.Fatalf("the failed decision asked for %v, want the one claim write", asked)
			}
			if owed := h.m.owedWrite != nil; owed != tc.owed {
				t.Fatalf("the write is owed = %v, want %v", owed, tc.owed)
			}
			if tc.owed {
				h.wantState(StateWorking)
			} else {
				h.wantState(stored.State)
			}

			h.store.fail("PutClaim", nil)
			attempted = counted.mark()
			h.observe(runtime.Alive)

			asked := counted.writes()[attempted:]
			if !tc.owed {
				if len(asked) != 0 {
					t.Fatalf("a write the store refused was asked for again as %v; nothing is owed for it", asked)
				}
				if now := h.store.load(testToken); now.State != stored.State {
					t.Fatalf("the stored claim reads %s, want %s: a refused write is not made again", now.State, stored.State)
				}
				h.wantState(stored.State)
				return
			}
			if !slices.Equal(asked, []string{"PutClaim"}) {
				t.Fatalf("the next decision asked for %v, want the one owed claim write", asked)
			}
			if h.m.owedWrite != nil {
				t.Fatal("the write is still owed after the repair made it")
			}
			if now := h.store.load(testToken); now.State != StateWorking {
				t.Fatalf("the stored claim reads %s, want working: the owed write records the turn that started", now.State)
			}
		})
	}
}

func TestACallerFaultIsNotRetried(t *testing.T) {
	t.Parallel()
	h, counted := newCountedHarness(t)
	h.reach(StateReady)
	err := &RowRefusedError{Rule: RuleBigintFit, Err: errors.New("the generation does not fit")}
	classified := claimWriteFault(err)
	if classified.Class != fault.CallerFault || classified.Code != err.Rule {
		t.Fatalf("claim write fault = %+v, want caller fault %q", classified, err.Rule)
	}
	if got := writeFailureOf(err); got != WriteRefused {
		t.Fatalf("write disposition = %v, want refused immediately, not owed", got)
	}
	mark := counted.mark()
	h.store.fail("PutClaim", err)
	if got := h.handle(StreamTurnStart{Claim: testToken}); !errors.Is(got, err) {
		t.Fatalf("the turn start returned %v, want %v", got, err)
	}
	if h.m.owedWrite != nil {
		t.Fatal("the refused write was owed")
	}
	h.store.fail("PutClaim", nil)
	h.observe(runtime.Alive)
	if writes := counted.writes()[mark:]; !slices.Equal(writes, []string{"PutClaim"}) {
		t.Fatalf("writes = %v, want just the first attempt", writes)
	}
}

func owedTurnStart(t *testing.T) (*harness, *countingStore) {
	t.Helper()
	h, counted := newCountedHarness(t)
	h.reach(StateReady)
	h.store.fail("PutClaim", brokenConnection())
	if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
		t.Fatal("the turn start whose write failed returned no error")
	}
	h.wantState(StateWorking)
	if h.m.owedWrite == nil {
		t.Fatal("the failed claim write left no mark")
	}
	return h, counted
}

// A turn start whose claim write the database did not take is the incident this change was
// written for: the agent said it was working, the daemon believed it, and the row went on reading
// ready until something else happened to write the claim. These hold what the mark is worth.
func TestTheWriteATurnStartOwedIsMadeAtTheClaimsNextDecision(t *testing.T) {
	t.Parallel()
	t.Run("the decision fails after one write and no other", func(t *testing.T) {
		h, counted := newCountedHarness(t)
		h.reach(StateReady)
		attempted := counted.mark()
		h.store.fail("PutClaim", brokenConnection())

		err := h.handle(StreamTurnStart{Claim: testToken})

		if err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		if asked := counted.writes()[attempted:]; !slices.Equal(asked, []string{"PutClaim"}) {
			t.Fatalf("the failed decision asked for %v, want the one claim write", asked)
		}
	})

	t.Run("the claim stands working while the write is owed", func(t *testing.T) {
		h, _ := owedTurnStart(t)

		h.wantState(StateWorking)
		if stored := h.store.load(testToken); stored.State != StateReady {
			t.Fatalf("the stored claim reads %s, want ready: the write the store refused changed nothing there", stored.State)
		}
		if h.m.owedWrite == nil {
			t.Fatal("the failed claim write left no mark")
		}
		owed := h.records.of(owedWriteLine)
		if len(owed) != 1 {
			t.Fatalf("the owed write is logged %d times, want once", len(owed))
		}
		if store, ok := owed[0].attr("store"); !ok || store.String() != "PutClaim" {
			t.Fatalf("the owed line names the store method %v, want PutClaim", store)
		}
	})

	t.Run("a write of the delivery alone leaves the mark standing", func(t *testing.T) {
		h, counted := owedTurnStart(t)
		attempted := counted.mark()

		h.must(RequestDeliver{Claim: testToken, Task: "the task"})

		if asked := counted.writes()[attempted:]; !slices.Equal(asked, []string{"PutClaim", "PutDelivery"}) {
			t.Fatalf("the deliver decision asked for %v, want the owed claim write and the delivery's own", asked)
		}
		if _, ok := h.store.delivery(testToken); !ok {
			t.Fatal("the task's delivery was not written")
		}
		if h.m.unsaved {
			t.Fatal("the delivery reads unsaved after its own write landed")
		}
		if h.m.owedWrite == nil {
			t.Fatal("the delivery's write cleared the mark the claim write left")
		}
	})

	t.Run("the repair writes the claim the machine holds then", func(t *testing.T) {
		h, counted := owedTurnStart(t)

		_ = h.handle(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
		if h.m.owedWrite == nil {
			t.Fatal("the turn's end, whose own write the same outage refused, cleared the mark")
		}

		h.store.fail("PutClaim", nil)
		attempted := counted.mark()
		h.observe(runtime.Alive)

		if asked := counted.writes()[attempted:]; !slices.Equal(asked, []string{"PutClaim"}) {
			t.Fatalf("the repairing decision asked for %v, want the one owed claim write", asked)
		}
		if stored := h.store.load(testToken); stored.State != StateIdle {
			t.Fatalf("the repaired row reads %s, want idle: the claim as the machine holds it now", stored.State)
		}
		if h.m.owedWrite != nil {
			t.Fatal("the write is still owed after the repair made it")
		}
	})
}

// A claim write the daemon's own stop cut short is owed as any write left unanswered is, and its
// line is at Info: the stop cancelled the machine's context, the database refused nothing, and a
// Warn there is one every rollout writes for whichever decision it meets mid-write, sending an
// operator to a database with nothing wrong. A write that ran out its deadline while the daemon
// stops did wait on the database, and a cancellation the stop did not make is no stop's, so both
// keep the Warn.
func TestAClaimWriteTheDaemonsStopCutShortIsOwedAtInfo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		stopping bool
		err      error
		want     slog.Level
	}{
		{name: "cancelled by the stop", stopping: true, err: context.Canceled, want: slog.LevelInfo},
		{name: "out of its deadline while the daemon stops", stopping: true, err: context.DeadlineExceeded, want: slog.LevelWarn},
		{name: "cancelled while the daemon runs", stopping: false, err: context.Canceled, want: slog.LevelWarn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newCountedHarness(t)
			h.reach(StateReady)
			h.store.fail("PutClaim", fmt.Errorf("put claim %s: %w", testToken, tc.err))
			if tc.stopping {
				h.shutdown()
			}

			if err := h.handle(StreamTurnStart{Claim: testToken}); !errors.Is(err, tc.err) {
				t.Fatalf("the turn start whose write ended = %v, want the write's own %v", err, tc.err)
			}

			if h.m.owedWrite == nil {
				t.Fatal("the write left no mark")
			}
			owed := h.records.of(owedWriteLine)
			if len(owed) != 1 {
				t.Fatalf("the owed write is logged %d times, want once", len(owed))
			}
			if owed[0].level != tc.want {
				t.Fatalf("the owed write is logged at %s, want %s", owed[0].level, tc.want)
			}
		})
	}
}
