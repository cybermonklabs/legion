//go:build testhooks

package testserver

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cireconcile"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func (r *CheckStatesRig) Reconciler(t *testing.T, client *githubapp.Client, wrap func(cireconcile.Writer) cireconcile.Writer) *cireconcile.Reconciler {
	t.Helper()
	js, err := r.Listener.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	logger := logging.New("reconcile")
	requests := cirecord.NewVerifyWatch(logger)
	testcleanup.Add(t, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		requests.End(ctx)
	})
	return &cireconcile.Reconciler{
		Pool: r.Database.Pool, GitHub: client,
		Open: func() (cireconcile.Writer, error) {
			writer, err := cirecord.OpenWriter(r.Listener.Conn, js, logger, requests, cirecord.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
			if err != nil {
				return nil, err
			}
			if wrap != nil {
				return wrap(writer), nil
			}
			return writer, nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func (r *CheckStatesRig) StoredExpiry(t *testing.T, number int) time.Time {
	t.Helper()
	var at time.Time
	if err := r.Database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads where repo = $1 and number = $2`,
		apitest.CiJobRepository, number).Scan(&at); err != nil {
		t.Fatalf("read the expiry of #%d: %v", number, err)
	}
	return at
}

func (r *CheckStatesRig) ExpireKey(t *testing.T, owner, repo string, number int, sha string) {
	t.Helper()
	r.Listener.Expire(owner, repo, number, sha)
	r.Exec(t, `update check_states_owed set due_at = now() where issue_key = $1 and due_at > now()`, r.Issue)
}

func (r *CheckStatesRig) CountRows(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var count int
	if err := r.Database.Pool.QueryRow(context.Background(), sql, args...).Scan(&count); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return count
}
