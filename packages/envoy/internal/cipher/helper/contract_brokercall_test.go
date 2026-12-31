//go:build linux

package helper

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func TestContractASlowBrokersEnrollmentAnswersWithItsID(t *testing.T) {
	t.Parallel()
	held := &holdingTransport{base: http.DefaultTransport, method: http.MethodPost, path: "/v1/enrollments", hold: 8 * time.Second, clock: clocktest.New(time.Now())}
	cr := heldContractRig(t, held)
	runtimeID := "slow-box-" + t.Name()

	const what = "enroll-session-key against a broker 8 s slow to answer"
	held.holds.Store(1)
	replies := sendCall(t, cr.sock, Request{Op: "enroll-session-key", RuntimeID: runtimeID, Thumbprint: sessionThumbprint(t)})
	fireArmedAt(t, held.clock, held.clock.Now().Add(held.hold), what+": the transport's hold of the broker's answer")
	resp := replyOf(t, replies, what)
	rows := enrollmentsOf(t, cr, runtimeID)
	if n := held.held.Load(); n != 1 {
		t.Fatalf("the transport held %d answers of POST /v1/enrollments, want 1; answer %+v, the broker's rows %+v", n, resp, rows)
	}
	if !resp.OK || resp.EnrollmentID == "" {
		t.Fatalf("%s: %+v; want OK with an id (the broker's rows %+v)", what, resp, rows)
	}
	if live := liveIDs(rows); len(live) != 1 || live[0] != resp.EnrollmentID {
		t.Fatalf("the broker's rows for %s: %+v; want exactly one live row, %s", runtimeID, rows, resp.EnrollmentID)
	}
}

func TestContractASlowBrokersRevokeAnswersOK(t *testing.T) {
	t.Parallel()
	held := &holdingTransport{base: http.DefaultTransport, method: http.MethodDelete, path: "/v1/enrollments/", hold: 8 * time.Second, clock: clocktest.New(time.Now())}
	cr := heldContractRig(t, held)
	runtimeID := "slow-revoke-box-" + t.Name()
	enrolled := cr.call(t, Request{Op: "enroll-session-key", RuntimeID: runtimeID, Thumbprint: sessionThumbprint(t)})
	if !enrolled.OK || enrolled.EnrollmentID == "" {
		t.Fatalf("enroll-session-key: %+v", enrolled)
	}

	const what = "unenroll-session-key against a broker 8 s slow to answer"
	held.holds.Store(1)
	replies := sendCall(t, cr.sock, Request{Op: "unenroll-session-key", EnrollmentID: enrolled.EnrollmentID})
	fireArmedAt(t, held.clock, held.clock.Now().Add(held.hold), what+": the transport's hold of the broker's answer")
	resp := replyOf(t, replies, what)
	rows := enrollmentsOf(t, cr, runtimeID)
	if n := held.held.Load(); n != 1 {
		t.Fatalf("the transport held %d answers of DELETE /v1/enrollments/{id}, want 1; answer %+v, the broker's rows %+v", n, resp, rows)
	}
	if !resp.OK {
		t.Fatalf("%s: %+v; want OK (the broker's rows %+v)", what, resp, rows)
	}
	if len(rows) != 1 || rows[0].ID != enrolled.EnrollmentID || rows[0].Live {
		t.Fatalf("the broker's rows for %s: %+v; want only %s, revoked", runtimeID, rows, enrolled.EnrollmentID)
	}
}

func TestContractAnEnrollPastTheBoundIsUnknownAndTheSameEnrollAgainAnswersItsRow(t *testing.T) {
	t.Parallel()
	held := &holdingTransport{base: http.DefaultTransport, method: http.MethodPost, path: "/v1/enrollments", clock: clocktest.New(time.Now())}
	cr := heldContractRig(t, held)
	runtimeID := "past-bound-box-" + t.Name()
	req := Request{Op: "enroll-session-key", RuntimeID: runtimeID, Thumbprint: sessionThumbprint(t)}

	const what = "enroll-session-key past its bound"
	held.holds.Store(1)
	replies := sendCall(t, cr.sock, req)
	armBrokerCall(t, held.clock, replies, what)
	testwait.Until(t, "the transport to hold the broker's answer to POST /v1/enrollments", func() (int64, bool) {
		n := held.held.Load()
		return n, n == 1
	})
	held.clock.Advance(DefaultBrokerCallBound)
	first := replyOf(t, replies, what)
	rows := enrollmentsOf(t, cr, runtimeID)
	if n := held.held.Load(); n != 1 {
		t.Fatalf("the transport held %d answers of POST /v1/enrollments, want 1; answer %+v, the broker's rows %+v", n, first, rows)
	}
	wantSettled(t, fmt.Sprintf("%s (the broker's rows %+v)", what, rows), first, CodeEnrollUnknown)
	live := liveIDs(rows)
	if len(live) != 1 {
		t.Fatalf("the broker's rows for %s after the enroll past the bound: %+v; want the one live row it made", runtimeID, rows)
	}

	again := cr.call(t, req)
	rows = enrollmentsOf(t, cr, runtimeID)
	if !again.OK || again.EnrollmentID != live[0] {
		t.Fatalf("the same enroll again: %+v; want OK with %s, the row the first made (the broker's rows %+v)", again, live[0], rows)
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
	first := cr.call(t, Request{Op: "enroll-session-key", RuntimeID: runtimeID, Thumbprint: sessionThumbprint(t)})
	if !first.OK || first.EnrollmentID == "" {
		t.Fatalf("enroll-session-key: %+v", first)
	}
	before := enrollmentsOf(t, cr, runtimeID)

	refused := cr.call(t, Request{Op: "enroll-session-key", RuntimeID: runtimeID, Thumbprint: sessionThumbprint(t)})
	after := enrollmentsOf(t, cr, runtimeID)
	if refused.OK || refused.Code != CodeEnrollFailed {
		t.Fatalf("a second key under a live runtime id: %+v; want %s (the broker's rows %+v)", refused, CodeEnrollFailed, after)
	}
	if len(after) != len(before) {
		t.Fatalf("the broker's rows for %s: %+v before the refused enroll, %+v after; want no new row", runtimeID, before, after)
	}
	if live := liveIDs(after); len(live) != 1 || live[0] != first.EnrollmentID {
		t.Fatalf("the broker's rows for %s after the refused enroll: %+v; want only %s live", runtimeID, after, first.EnrollmentID)
	}
}
