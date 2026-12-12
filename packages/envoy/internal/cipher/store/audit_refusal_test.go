package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const auditRefusalChildDSN = "ENVOY_TEST_AUDIT_REFUSAL_CHILD_DSN"

type auditRefusalChildReady struct {
	PID       uint32
	Positions []AuditPosition
}

func refusalForStoreTest(answerID string) audit.RequestRefused {
	return audit.RequestRefused{Actor: "broker", Detail: audit.RefusalDetail{AnswerID: answerID, Code: "REQUEST_PENDING", Stage: "pending"}}
}

func appendRefusalForStoreTest(t *testing.T, tx pgx.Tx, answerID string) []AuditPosition {
	t.Helper()
	var positions []AuditPosition
	if err := AppendAudit(t.Context(), tx, &positions, refusalForStoreTest(answerID)); err != nil {
		t.Fatal(err)
	}
	if len(positions) != 1 {
		t.Fatalf("one refusal returned %d positions", len(positions))
	}
	return positions
}

func relayedRefusalStore(t *testing.T, original *Store) (*Store, *pgrelay.Relay) {
	t.Helper()
	raw := original.Pool.Config().ConnString()
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatal("the isolated test database URL does not parse")
	}
	relay := pgrelay.Start(t, server.Host)
	through, err := relay.URL(raw)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), through, func(cfg *pgxpool.Config) {
		cfg.MaxConns, cfg.MinConns, cfg.MinIdleConns = 1, 0, 0
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, relay
}

func beginRefusalTest(t *testing.T, s *Store) pgx.Tx {
	t.Helper()
	tx, err := s.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func requireRefusalCount(t *testing.T, s *Store, answerID string, want int) {
	t.Helper()
	var n int
	if err := s.Pool.QueryRow(t.Context(), `select count(*) from audit where detail->>'answer_id'=$1`, answerID).Scan(&n); err != nil || n != want {
		t.Fatalf("answer %q has %d committed rows, %v; want %d, with no replay", answerID, n, err, want)
	}
}

func requireUnknownRefusal(t *testing.T, confirmed bool, err error, wantConfirmed bool) *AuditError {
	t.Helper()
	var failed *AuditError
	if !errors.Is(err, ErrAuditOutcomeUnknown) || errors.Is(err, ErrAuditUnavailable) || !errors.As(err, &failed) || !failed.Unknown || confirmed != wantConfirmed || failed.Confirmed != wantConfirmed {
		t.Fatalf("commit observation = confirmed %t, error %v; want an original unknown reply, confirmed=%t", confirmed, err, wantConfirmed)
	}
	return failed
}

func awaitExecutingRefusalCommit(t *testing.T, watch *pgx.Conn, pid, holder uint32) {
	t.Helper()
	testwait.Until(t, "the known refusal backend executing COMMIT behind the deferred trigger's lock", func() (bool, bool) {
		var executing bool
		err := watch.QueryRow(t.Context(), `select exists(select from pg_stat_activity a where a.pid=$1
			and a.state='active' and lower(btrim(a.query))='commit'
			and $2=any(pg_blocking_pids(a.pid)) and `+lockwaittest.Waiting+`)`, int32(pid), int32(holder)).Scan(&executing)
		if err != nil {
			t.Fatal(err)
		}
		return executing, executing
	})
}

// TestUnknownCommitReconcilesWithoutReplay is the private store proof, not an
// HTTP/status or canonical-wire proof. Every fault crosses real PostgreSQL or the
// existing wire relay. In particular the invisible-row case observes the known
// backend actually executing COMMIT in a deferred trigger, loses that client's
// socket, reads independently while COMMIT remains blocked, and then releases
// that same COMMIT. Absence never becomes evidence of rollback.
func TestUnknownCommitReconcilesWithoutReplay(t *testing.T) {
	if dsn := os.Getenv(auditRefusalChildDSN); dsn != "" {
		runRefusalCommitChild(t, dsn)
		return
	}
	s := expandedStore(t)
	ctx := testwait.Context(t)
	var visiblePosition AuditPosition
	var batchPositions []AuditPosition

	t.Run("captured batch association despite reversed RETURNING rows", func(t *testing.T) {
		through, relay := relayedRefusalStore(t, s)
		stop := relay.Steer(func(start pgrelay.StatementStart) pgrelay.Steering {
			if strings.HasPrefix(start.SQL, appendAudit) {
				return pgrelay.Steering{ReverseRows: true}
			}
			return pgrelay.Steering{}
		})
		defer stop()
		tx := beginRefusalTest(t, through)
		var positions []AuditPosition
		events := []audit.Event{
			loginEvent("capture-first"),
			refusalForStoreTest("capture-request"),
			audit.GrantReleaseRefused{Actor: "broker", Detail: audit.RefusalDetail{AnswerID: "capture-release", Code: "GRANT_CHAIN_INVALID", Stage: "chain"}},
			refusalForStoreTest("capture-last"),
		}
		if err := AppendAudit(ctx, tx, &positions, events...); err != nil {
			t.Fatal(err)
		}
		if len(positions) != len(events) {
			t.Fatalf("batch captured %d positions for %d events", len(positions), len(events))
		}
		for i, want := range []struct{ kind, answer string }{
			{"launcher_credential.token_login", ""}, {"request.refused", "capture-request"},
			{"grant.release_refused", "capture-release"}, {"request.refused", "capture-last"},
		} {
			if i > 0 && positions[i-1].ID >= positions[i].ID {
				t.Fatalf("positions do not follow input insertion IDs: %+v", positions)
			}
			var at time.Time
			var kind, answer string
			if err := tx.QueryRow(ctx, `select at, kind, coalesce(detail->>'answer_id','') from audit where at=$1 and id=$2`, positions[i].At, positions[i].ID).Scan(&at, &kind, &answer); err != nil || !at.Equal(positions[i].At) || kind != want.kind || answer != want.answer {
				t.Fatalf("input %d captured %+v -> %q/%q at %v, %v; want its actual %q/%q row", i, positions[i], kind, answer, at, err, want.kind, want.answer)
			}
		}
		steered := relay.Steered()
		if len(steered) != 1 || steered[0].Steered != pgrelay.ActionRewrite || steered[0].Rows != len(events) {
			t.Fatalf("the real returning batch was not reversed: %+v", steered)
		}
		if confirmed, err := through.CommitRefusal(ctx, tx, positions, audit.KindRequestRefused, "capture-request"); err != nil || !confirmed {
			t.Fatalf("successful batch commit = %t, %v", confirmed, err)
		}
		visiblePosition, batchPositions = positions[1], positions[1:3]
		for _, answer := range []string{"capture-request", "capture-release", "capture-last"} {
			requireRefusalCount(t, s, answer, 1)
		}
		if visible, err := s.AuditRefusalVisible(ctx, positions, audit.KindGrantReleaseRefused, "capture-release"); err != nil || !visible {
			t.Fatalf("the exact release inside the captured batch is not visible: %t, %v", visible, err)
		}
		// Cross-pairing real timestamps and IDs must not discover another row.
		wrong := []AuditPosition{{At: positions[0].At, ID: positions[1].ID}, {At: positions[1].At, ID: positions[0].ID}}
		if positions[0].At.Equal(positions[1].At) {
			wrong[0].At = wrong[0].At.Add(time.Microsecond)
			wrong[1].At = wrong[1].At.Add(time.Microsecond)
		}
		if visible, err := s.AuditRefusalVisible(ctx, wrong, audit.KindRequestRefused, "capture-request"); err != nil || visible {
			t.Fatalf("cross-paired positions confirmed a row: %t, %v", visible, err)
		}
	})

	t.Run("visible exact identity and rejected mismatches", func(t *testing.T) {
		for _, row := range []struct {
			name      string
			positions []AuditPosition
			kind      audit.Kind
			answer    string
			visible   bool
		}{
			{"exact", []AuditPosition{visiblePosition}, audit.KindRequestRefused, "capture-request", true},
			{"wrong timestamp", []AuditPosition{{At: visiblePosition.At.Add(time.Microsecond), ID: visiblePosition.ID}}, audit.KindRequestRefused, "capture-request", false},
			{"wrong ID", []AuditPosition{{At: visiblePosition.At, ID: -1}}, audit.KindRequestRefused, "capture-request", false},
			{"wrong answer", []AuditPosition{visiblePosition}, audit.KindRequestRefused, "another-answer", false},
			{"wrong kind", []AuditPosition{visiblePosition}, audit.KindGrantReleaseRefused, "capture-request", false},
			{"missing answer identity", []AuditPosition{visiblePosition}, audit.KindRequestRefused, "", false},
			{"no captured position", nil, audit.KindRequestRefused, "capture-request", false},
		} {
			t.Run(row.name, func(t *testing.T) {
				if visible, err := s.AuditRefusalVisible(ctx, row.positions, row.kind, row.answer); err != nil || visible != row.visible {
					t.Fatalf("exact-position observation = %t, %v; want %t", visible, err, row.visible)
				}
			})
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if visible, err := s.AuditRefusalVisible(cancelled, []AuditPosition{visiblePosition}, audit.KindRequestRefused, "capture-request"); visible || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled original context = %t, %v; want no confirmation and context.Canceled", visible, err)
		}
	})

	t.Run("real append and deferred COMMIT failures", func(t *testing.T) {
		mustExec(t, s.Pool, `create function refusal_append_fails() returns trigger language plpgsql as $$ begin
			if new.detail->>'answer_id'='append-fails' then raise exception 'refusal append failure' using errcode='23514'; end if; return new; end $$;
			create trigger refusal_append_fails before insert on audit for each row execute function refusal_append_fails();
			create function refusal_commit_fails() returns trigger language plpgsql as $$ begin raise exception 'refusal deferred commit failure' using errcode='23514'; end $$;
			create constraint trigger refusal_commit_fails after insert on audit deferrable initially deferred
			for each row when (new.detail->>'answer_id'='commit-fails') execute function refusal_commit_fails()`)
		tx := beginRefusalTest(t, s)
		unchanged := AuditPosition{At: time.Unix(1, 0).UTC(), ID: -99}
		positions := []AuditPosition{unchanged}
		err := AppendAudit(ctx, tx, &positions, loginEvent("append-before-failure"), refusalForStoreTest("append-fails"))
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || len(positions) != 1 || positions[0] != unchanged {
			t.Fatalf("failed INSERT = positions %+v, %v; want the real failure and no published positions", positions, err)
		}
		if confirmed, err := s.CommitRefusal(ctx, tx, nil, audit.KindRequestRefused, "append-fails"); confirmed || !errors.Is(err, ErrAuditUnavailable) || errors.Is(err, ErrAuditOutcomeUnknown) {
			t.Fatalf("aborted append transaction = %t, %v; want definite failure", confirmed, err)
		}
		requireRefusalCount(t, s, "append-fails", 0)
		var prefix int
		if err := s.Pool.QueryRow(ctx, `select count(*) from audit where actor='launcher:append-before-failure'`).Scan(&prefix); err != nil || prefix != 0 {
			t.Fatalf("the failed batch kept %d earlier rows, %v", prefix, err)
		}
		tx = beginRefusalTest(t, s)
		positions = appendRefusalForStoreTest(t, tx, "commit-fails")
		confirmed, err := s.CommitRefusal(ctx, tx, positions, audit.KindRequestRefused, "commit-fails")
		var failed *AuditError
		if confirmed || !errors.Is(err, ErrAuditUnavailable) || errors.Is(err, ErrAuditOutcomeUnknown) || !errors.As(err, &failed) || !errors.As(failed.Cause, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("real deferred failure = %t, %v; want definite COMMIT failure", confirmed, err)
		}
		requireRefusalCount(t, s, "commit-fails", 0)
	})

	t.Run("COMMIT lost before server execution", func(t *testing.T) {
		through, relay := relayedRefusalStore(t, s)
		tx := beginRefusalTest(t, through)
		positions := appendRefusalForStoreTest(t, tx, "before-server")
		pid := tx.Conn().PgConn().PID()
		stop := relay.Steer(func(start pgrelay.StatementStart) pgrelay.Steering {
			if start.PID == pid && strings.EqualFold(strings.TrimSpace(start.SQL), "commit") {
				return pgrelay.Steering{Lose: pgrelay.LoseBeforeSend}
			}
			return pgrelay.Steering{}
		})
		defer stop()
		confirmed, err := through.CommitRefusal(ctx, tx, positions, audit.KindRequestRefused, "before-server")
		requireUnknownRefusal(t, confirmed, err, false)
		steered := relay.Steered()
		if len(steered) != 1 || steered[0].Steered != pgrelay.ActionLoseBefore {
			t.Fatalf("COMMIT was not actually lost before forwarding: %+v", steered)
		}
		requireRefusalCount(t, s, "before-server", 0)
	})

	for _, observation := range []string{"visible", "read connection lost", "original context cancelled"} {
		t.Run("COMMIT reply lost after durability/"+observation, func(t *testing.T) {
			through, relay := relayedRefusalStore(t, s)
			tx := beginRefusalTest(t, through)
			answerID := "after-server/" + observation
			positions := appendRefusalForStoreTest(t, tx, answerID)
			cut, err := relay.Arm(tx.Conn().PgConn().PID(), pgrelay.CommitAnswer)
			if err != nil {
				t.Fatal(err)
			}
			original, cancel := context.WithCancel(ctx)
			defer cancel()
			hold := make(chan struct{})
			defer close(hold)
			stop := relay.Steer(func(start pgrelay.StatementStart) pgrelay.Steering {
				if start.SQL == auditRefusalVisibleSQL {
					switch observation {
					case "read connection lost":
						return pgrelay.Steering{Lose: pgrelay.LoseBeforeSend}
					case "original context cancelled":
						cancel()
						return pgrelay.Steering{Hold: hold}
					}
				}
				return pgrelay.Steering{}
			})
			defer stop()
			confirmed, err := through.CommitRefusal(original, tx, positions, audit.KindRequestRefused, answerID)
			failed := requireUnknownRefusal(t, confirmed, err, observation == "visible")
			if lost := testwait.Receive(t, "the actual committed reply to be dropped", cut); lost.Kind != pgrelay.CommitAnswer || lost.Dropped == 0 {
				t.Fatalf("no committed reply was dropped: %+v", lost)
			}
			if visible, readErr := s.AuditRefusalVisible(ctx, positions, audit.KindRequestRefused, answerID); readErr != nil || !visible {
				t.Fatalf("independent exact read of the durable row = %t, %v", visible, readErr)
			}
			if !errors.Is(err, ErrAuditOutcomeUnknown) || !failed.Unknown {
				t.Fatal("later durability observation rewrote the original lost-reply outcome")
			}
			requireRefusalCount(t, s, answerID, 1)
		})
	}

	t.Run("executing invisible COMMIT later becomes visible without replay", func(t *testing.T) {
		mustExec(t, s.Pool, `create function refusal_commit_waits() returns trigger language plpgsql as $$ begin
			perform set_config('lock_timeout','0',true); perform pg_advisory_xact_lock(712300823); return null; end $$;
			create constraint trigger refusal_commit_waits after insert on audit deferrable initially deferred
			for each row when (new.detail->>'answer_id'='executing-commit') execute function refusal_commit_waits()`)
		holder := beginRefusalTest(t, s)
		// The holder is idle in its transaction while the test reads; no
		// idle-session bound may release the trigger's lock behind its back.
		mustExec(t, holder, `select set_config('idle_in_transaction_session_timeout', '0', true), pg_advisory_xact_lock(712300823)`)
		through, relay := relayedRefusalStore(t, s)
		tx := beginRefusalTest(t, through)
		positions := appendRefusalForStoreTest(t, tx, "executing-commit")
		pid := tx.Conn().PgConn().PID()
		type result struct {
			confirmed bool
			err       error
		}
		done := make(chan result, 1)
		go func() {
			confirmed, err := through.CommitRefusal(ctx, tx, positions, audit.KindRequestRefused, "executing-commit")
			done <- result{confirmed, err}
		}()
		watch := observer(t, s)
		awaitExecutingRefusalCommit(t, watch, pid, holder.Conn().PgConn().PID())
		if visible, err := s.AuditRefusalVisible(ctx, positions, audit.KindRequestRefused, "executing-commit"); err != nil || visible {
			t.Fatalf("independent read while PostgreSQL executes the held COMMIT = %t, %v; want invisible", visible, err)
		}
		if err := relay.LoseClient(pid); err != nil {
			t.Fatal(err)
		}
		unknown := testwait.Receive(t, "unknown result while the same server COMMIT remains held", done)
		failed := requireUnknownRefusal(t, unknown.confirmed, unknown.err, false)
		// pgconn sends a CancelRequest as it closes the broken connection. The lost
		// host cannot deliver it, so it must be recorded and must cancel nothing.
		testwait.Until(t, "the broken client's CancelRequest to be absorbed as lost", func() (bool, bool) {
			for _, cancel := range relay.Cancels() {
				if cancel.PID == pid && cancel.Forwarded.IsZero() && !cancel.Closed.IsZero() {
					return true, true
				}
			}
			return false, false
		})
		awaitExecutingRefusalCommit(t, watch, pid, holder.Conn().PgConn().PID())
		if visible, err := s.AuditRefusalVisible(ctx, positions, audit.KindRequestRefused, "executing-commit"); err != nil || visible {
			t.Fatalf("independent read after the lost reply while COMMIT still executes = %t, %v; want invisible", visible, err)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "that exact held COMMIT's refusal to become visible", func() (bool, bool) {
			visible, err := s.AuditRefusalVisible(ctx, positions, audit.KindRequestRefused, "executing-commit")
			if err != nil {
				t.Fatal(err)
			}
			return visible, visible
		})
		if failed.Confirmed || !failed.Unknown || !errors.Is(unknown.err, ErrAuditOutcomeUnknown) {
			t.Fatalf("the original invisible observation changed after visibility: %+v", failed)
		}
		requireRefusalCount(t, s, "executing-commit", 1)
	})

	t.Run("process death after lost reply before reconciliation", func(t *testing.T) {
		through, relay := relayedRefusalStore(t, s)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUnknownCommitReconcilesWithoutReplay$")
		cmd.Env = append(os.Environ(), auditRefusalChildDSN+"="+through.Pool.Config().ConnString())
		stderr := &logtest.Buffer{}
		cmd.Stderr = stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		finished := make(chan struct{})
		var waitErr error
		go func() { waitErr = cmd.Wait(); close(finished) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-finished })
		type readyResult struct {
			ready auditRefusalChildReady
			err   error
		}
		readied := make(chan readyResult, 1)
		go func() {
			var ready auditRefusalChildReady
			err := json.NewDecoder(stdout).Decode(&ready)
			readied <- readyResult{ready, err}
		}()
		ready := testwait.Receive(t, "the child process's real captured position", readied)
		if ready.err != nil || ready.ready.PID == 0 || len(ready.ready.Positions) != 1 {
			t.Fatalf("child capture = %+v, %v; stderr %s", ready.ready, ready.err, stderr.String())
		}
		cut, err := relay.Arm(ready.ready.PID, pgrelay.CommitAnswer)
		if err != nil {
			t.Fatal(err)
		}
		heldRead := make(chan struct{})
		releaseRead := make(chan struct{})
		defer close(releaseRead)
		var once sync.Once
		stop := relay.Steer(func(start pgrelay.StatementStart) pgrelay.Steering {
			if start.SQL == auditRefusalVisibleSQL {
				once.Do(func() { close(heldRead) })
				return pgrelay.Steering{Hold: releaseRead}
			}
			return pgrelay.Steering{}
		})
		defer stop()
		if _, err := stdin.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the child's committed reply to be lost", cut)
		testwait.Receive(t, "the child to enter its bounded reconciliation read", heldRead)
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the actual child process to exit", finished)
		if waitErr == nil {
			t.Fatal("the killed child process reported successful completion")
		}
		if visible, err := s.AuditRefusalVisible(ctx, ready.ready.Positions, audit.KindRequestRefused, "process-death"); err != nil || !visible {
			t.Fatalf("independent read after process death = %t, %v; want its one already committed row", visible, err)
		}
		requireRefusalCount(t, s, "process-death", 1)
	})

	t.Run("the real position observation is an exact indexed lookup", func(t *testing.T) {
		// Populate and analyze real writer rows, leaving every planner choice
		// enabled. Each read must hold its audit_at_id scan to the captured
		// (at, id) itself, an absent position with later rows included, which a
		// read bounded only below walks past.
		tx := beginRefusalTest(t, s)
		events := make([]audit.Event, 4096)
		for i := range events {
			events[i] = loginEvent(fmt.Sprintf("position-plan-%d", i))
		}
		if err := AppendAudit(ctx, tx, nil, events...); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		mustExec(t, s.Pool, `analyze audit`)
		explain := func(sql string, args ...any) []byte {
			var raw []byte
			if err := s.Pool.QueryRow(ctx, `explain (analyze, buffers, format json) `+sql, args...).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			return raw
		}
		rowBound := regexp.MustCompile(`ROW\(at, id\) ([<>]=) ROW\(([^()]*)\)`)
		// pointAccess answers whether raw, an analyzed plan, reads audit with no
		// sequential scan and by an audit_at_id scan held to one (at, id), by
		// equality on both columns or by both inclusive row bounds on the same
		// operand, that answered at most rows a loop.
		pointAccess := func(raw []byte, rows float64) bool {
			plan := explaintest.OnePlan(t, raw)
			if explaintest.SeqScansRelation(t, plan, "audit") {
				return false
			}
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Index != "audit_at_id" || node.Rows > rows {
					continue
				}
				if strings.Contains(node.IndexCond, "(at = ") && strings.Contains(node.IndexCond, "(id = ") {
					return true
				}
				lower, upper := map[string]bool{}, map[string]bool{}
				for _, bound := range rowBound.FindAllStringSubmatch(node.IndexCond, -1) {
					if bound[1] == ">=" {
						lower[bound[2]] = true
					} else {
						upper[bound[2]] = true
					}
				}
				for operand := range lower {
					if upper[operand] {
						return true
					}
				}
			}
			return false
		}
		// No row holds id 0, and rows of larger ids share each absent position's
		// at (the population's, and the captured batch's), so rows follow each
		// in (at, id) order.
		var populated time.Time
		if err := s.Pool.QueryRow(ctx, `select at from audit where actor = 'launcher:position-plan-0'`).Scan(&populated); err != nil {
			t.Fatal(err)
		}
		absent := []AuditPosition{{At: populated, ID: 0}, {At: visiblePosition.At, ID: 0}}
		for _, lookup := range []struct {
			name, sql string
			args      []any
			rows      float64
		}{
			{"one position", auditRefusalVisibleSQL, []any{visiblePosition.At, visiblePosition.ID, string(audit.KindRequestRefused), "capture-request"}, 1},
			{"a captured batch", auditRefusalBatchVisibleSQL, []any{
				[]time.Time{batchPositions[0].At, batchPositions[1].At}, []int64{batchPositions[0].ID, batchPositions[1].ID},
				string(audit.KindGrantReleaseRefused), "capture-release"}, 1},
			{"an absent position", auditRefusalVisibleSQL, []any{absent[0].At, absent[0].ID, string(audit.KindRequestRefused), "capture-request"}, 0},
			{"a batch of absent positions", auditRefusalBatchVisibleSQL, []any{
				[]time.Time{absent[0].At, absent[1].At}, []int64{absent[0].ID, absent[1].ID},
				string(audit.KindGrantReleaseRefused), "capture-release"}, 0},
		} {
			if raw := explain(lookup.sql, lookup.args...); !pointAccess(raw, lookup.rows) {
				t.Errorf("%s reconciliation did not read audit_at_id at its captured (at, id) alone: %s", lookup.name, raw)
			}
		}
		// The control bounds the read only below, so from an absent position it
		// reads the next row and filters it away. It is held to a visible
		// lookup's row bound, so only its access, not its output, can fail it.
		const lowerBoundOnly = `select exists (
		select from (
			select at, id, kind, detail from audit
			where (at, id) >= ($1, $2) order by at, id limit 1) a
		where a.at = $1 and a.id = $2 and a.kind = $3 and a.detail->>'answer_id' = $4)`
		if raw := explain(lowerBoundOnly, absent[0].At, absent[0].ID, string(audit.KindRequestRefused), "capture-request"); pointAccess(raw, 1) {
			t.Errorf("the lower-bound-only control, which reads past an absent position, passed the point-access check, which so cannot tell a read held to the captured (at, id) from one that walks later rows: %s", raw)
		}
	})
}

func runRefusalCommitChild(t *testing.T, dsn string) {
	t.Helper()
	ctx := testwait.Context(t)
	s, err := Open(ctx, dsn, func(cfg *pgxpool.Config) { cfg.MaxConns, cfg.MinConns, cfg.MinIdleConns = 1, 0, 0 })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	tx := beginRefusalTest(t, s)
	positions := appendRefusalForStoreTest(t, tx, "process-death")
	if err := json.NewEncoder(os.Stdout).Encode(auditRefusalChildReady{PID: tx.Conn().PgConn().PID(), Positions: positions}); err != nil {
		t.Fatal(err)
	}
	var proceed [1]byte
	if _, err := io.ReadFull(os.Stdin, proceed[:]); err != nil {
		t.Fatal(err)
	}
	_, err = s.CommitRefusal(ctx, tx, positions, audit.KindRequestRefused, "process-death")
	if err != nil {
		t.Fatal(err)
	}
	t.Fatal("the process-death fixture unexpectedly returned from its held reconciliation read")
}
