//go:build linux

package helper

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type holdingTransport struct {
	base   http.RoundTripper
	method string
	path   string
	hold   time.Duration
	clock  *clocktest.Fake
	holds  atomic.Int64
	held   atomic.Int64
}

func (h *holdingTransport) matches(req *http.Request) bool {
	if req.Method != h.method {
		return false
	}
	if strings.HasSuffix(h.path, "/") {
		return strings.HasPrefix(req.URL.Path, h.path)
	}
	return req.URL.Path == h.path
}

func (h *holdingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := h.base.RoundTrip(req)
	if err != nil || !h.matches(req) || h.holds.Add(-1) < 0 {
		return resp, err
	}
	h.held.Add(1)
	var done <-chan time.Time
	if h.hold > 0 {
		timer := h.clock.NewTimer(h.hold)
		defer timer.Stop()
		done = timer.C()
	}
	select {
	case <-done:
		return resp, nil
	case <-req.Context().Done():
		resp.Body.Close()
		return nil, req.Context().Err()
	}
}

func heldContractRig(t *testing.T, held *holdingTransport) *contractRig {
	t.Helper()
	cr := startContractHelper(t, ciphertest.NewRig(t), filepath.Join(t.TempDir(), "agent-secrets", "machine.json"), &http.Client{Transport: held},
		func(s *Server) {
			s.Clock = held.clock
			s.Broker.Clock = clocktest.New(time.Now())
		})
	cr.login(t)
	return cr
}

type brokerEnrollment struct {
	ID   string
	Live bool
}

func enrollmentsOf(t *testing.T, cr *contractRig, runtimeID string) []brokerEnrollment {
	t.Helper()
	rows, _ := cr.broker.Store.Pool.Query(context.Background(),
		`select id::text, revoked_at is null and lease_expires_at > now() from enrollments where runtime_id = $1 order by created_at`, runtimeID)
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[brokerEnrollment])
	if err != nil {
		t.Fatalf("read the broker's enrollments of %s: %v", runtimeID, err)
	}
	return got
}

func liveIDs(rows []brokerEnrollment) []string {
	var ids []string
	for _, e := range rows {
		if e.Live {
			ids = append(ids, e.ID)
		}
	}
	return ids
}

type enrollResult struct {
	id  string
	err error
}

func enrollInBackground(t *testing.T, ctx context.Context, cr *contractRig, runtimeID, thumbprint string) <-chan enrollResult {
	t.Helper()
	done := make(chan enrollResult, 1)
	go func() {
		id, _, err := cr.srv.Broker.EnrollIdentity(ctx, identity{RuntimeID: runtimeID, Thumbprint: thumbprint})
		done <- enrollResult{id: id, err: err}
	}()
	return done
}

func TestContractASlowBrokersEnrollmentAnswersWithItsID(t *testing.T) {
	t.Parallel()
	held := &holdingTransport{base: http.DefaultTransport, method: http.MethodPost, path: "/v1/enrollments", hold: 8 * time.Second, clock: clocktest.New(time.Now())}
	cr := heldContractRig(t, held)
	runtimeID := "slow-box-" + t.Name()

	const what = "an enrollment against a broker 8 s slow to answer"
	held.holds.Store(1)
	done := enrollInBackground(t, context.Background(), cr, runtimeID, sessionThumbprint(t))
	fireArmedAt(t, held.clock, held.clock.Now().Add(held.hold), what+": the transport's hold of the broker's answer")
	got := testwait.Receive(t, what, done)
	rows := enrollmentsOf(t, cr, runtimeID)
	if n := held.held.Load(); n != 1 {
		t.Fatalf("the transport held %d answers of POST /v1/enrollments, want 1; the enrollment answered %q %v, the broker's rows %+v", n, got.id, got.err, rows)
	}
	if got.err != nil || got.id == "" {
		t.Fatalf("%s: %q %v; want an enrollment id (the broker's rows %+v)", what, got.id, got.err, rows)
	}
	if live := liveIDs(rows); len(live) != 1 || live[0] != got.id {
		t.Fatalf("the broker's rows for %s: %+v; want exactly one live row, %s", runtimeID, rows, got.id)
	}
}

func TestContractASlowBrokersRevokeAnswersOK(t *testing.T) {
	t.Parallel()
	held := &holdingTransport{base: http.DefaultTransport, method: http.MethodDelete, path: "/v1/enrollments/", hold: 8 * time.Second, clock: clocktest.New(time.Now())}
	cr := heldContractRig(t, held)
	runtimeID := "slow-revoke-box-" + t.Name()
	enrolled, _, err := cr.srv.Broker.EnrollIdentity(context.Background(), identity{RuntimeID: runtimeID, Thumbprint: sessionThumbprint(t)})
	if err != nil || enrolled == "" {
		t.Fatalf("the enrollment this test revokes: %q %v", enrolled, err)
	}

	const what = "a revoke against a broker 8 s slow to answer"
	held.holds.Store(1)
	revoked := make(chan error, 1)
	go func() { revoked <- cr.srv.Broker.Revoke(context.Background(), enrolled) }()
	fireArmedAt(t, held.clock, held.clock.Now().Add(held.hold), what+": the transport's hold of the broker's answer")
	failure := testwait.Receive(t, what, revoked)
	rows := enrollmentsOf(t, cr, runtimeID)
	if n := held.held.Load(); n != 1 {
		t.Fatalf("the transport held %d answers of DELETE /v1/enrollments/{id}, want 1; the revoke answered %v, the broker's rows %+v", n, failure, rows)
	}
	if failure != nil {
		t.Fatalf("%s: %v; want it to answer with no error (the broker's rows %+v)", what, failure, rows)
	}
	if len(rows) != 1 || rows[0].ID != enrolled || rows[0].Live {
		t.Fatalf("the broker's rows for %s: %+v; want only %s, revoked", runtimeID, rows, enrolled)
	}
}

func TestContractAnEnrollWhoseAnswerNeverArrivesIsUnknownAndTheSameEnrollAgainAnswersItsRow(t *testing.T) {
	t.Parallel()
	held := &holdingTransport{base: http.DefaultTransport, method: http.MethodPost, path: "/v1/enrollments", clock: clocktest.New(time.Now())}
	cr := heldContractRig(t, held)
	runtimeID := "answer-lost-box-" + t.Name()
	thumbprint := sessionThumbprint(t)

	const what = "an enrollment whose answer never reaches the helper"
	held.holds.Store(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := enrollInBackground(t, ctx, cr, runtimeID, thumbprint)
	testwait.Until(t, "the transport to hold the broker's answer to POST /v1/enrollments", func() (int64, bool) {
		n := held.held.Load()
		return n, n == 1
	})
	cancel()
	first := testwait.Receive(t, what, done)
	rows := enrollmentsOf(t, cr, runtimeID)
	if n := held.held.Load(); n != 1 {
		t.Fatalf("the transport held %d answers of POST /v1/enrollments, want 1; the enrollment answered %q %v, the broker's rows %+v", n, first.id, first.err, rows)
	}
	if first.err == nil || !outcomeUnknown(first.err) {
		t.Fatalf("%s: %q %v; want a failure whose outcome is unknown (the broker's rows %+v)", what, first.id, first.err, rows)
	}
	live := liveIDs(rows)
	if len(live) != 1 {
		t.Fatalf("the broker's rows for %s after the enrollment whose answer was lost: %+v; want the one live row it made", runtimeID, rows)
	}

	again, _, err := cr.srv.Broker.EnrollIdentity(context.Background(), identity{RuntimeID: runtimeID, Thumbprint: thumbprint})
	rows = enrollmentsOf(t, cr, runtimeID)
	if err != nil || again != live[0] {
		t.Fatalf("the same enroll again: %q %v; want %s, the row the first made (the broker's rows %+v)", again, err, live[0], rows)
	}
	if now := liveIDs(rows); len(now) != 1 || now[0] != live[0] {
		t.Fatalf("the broker's rows for %s after the same enroll again: %+v; want exactly one live row, %s", runtimeID, rows, live[0])
	}
}

func TestContractAnEnrollTheBrokerRefusesIsAKnownFailureThatAddsNoRow(t *testing.T) {
	t.Parallel()
	cr := newContractRig(t)
	cr.login(t)
	runtimeID := "refused-box-" + t.Name()
	first, _, err := cr.srv.Broker.EnrollIdentity(context.Background(), identity{RuntimeID: runtimeID, Thumbprint: sessionThumbprint(t)})
	if err != nil || first == "" {
		t.Fatalf("the first enrollment: %q %v", first, err)
	}
	before := enrollmentsOf(t, cr, runtimeID)

	_, _, refused := cr.srv.Broker.EnrollIdentity(context.Background(), identity{RuntimeID: runtimeID, Thumbprint: sessionThumbprint(t)})
	after := enrollmentsOf(t, cr, runtimeID)
	if refused == nil || outcomeUnknown(refused) {
		t.Fatalf("a second key under a live runtime id: %v; want a known failure (the broker's rows %+v)", refused, after)
	}
	if len(after) != len(before) {
		t.Fatalf("the broker's rows for %s: %+v before the refused enroll, %+v after; want no new row", runtimeID, before, after)
	}
	if live := liveIDs(after); len(live) != 1 || live[0] != first {
		t.Fatalf("the broker's rows for %s after the refused enroll: %+v; want only %s live", runtimeID, after, first)
	}
}
