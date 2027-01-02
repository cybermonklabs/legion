package redeliver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/dispatch/internal/redeliver"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

type askedGitHub struct {
	redeliver.GitHub
	before func(call string) error
}

func (g askedGitHub) DeliveryPage(ctx context.Context, link string) (githubapp.DeliveryPage, error) {
	if err := g.before("list"); err != nil {
		return githubapp.DeliveryPage{}, err
	}
	return g.GitHub.DeliveryPage(ctx, link)
}

func (g askedGitHub) Redeliver(ctx context.Context, id int64) error {
	if err := g.before("ask"); err != nil {
		return err
	}
	return g.GitHub.Redeliver(ctx, id)
}

type leaseHolder struct {
	t    *testing.T
	conn *pgx.Conn
}

func (h *harness) nextHolder() leaseHolder {
	h.t.Helper()
	conn, err := pgx.Connect(h.t.Context(), h.database.Pool.Config().ConnString())
	if err != nil {
		h.t.Fatalf("connect the lease's next holder: %v", err)
	}
	h.t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return leaseHolder{h.t, conn}
}

func (l leaseHolder) takeOver() error {
	if _, err := l.conn.Exec(testwait.Context(l.t), `
		select pg_terminate_backend(pid) from pg_locks
		where locktype = 'advisory' and granted and objsubid = 2
		  and database = (select oid from pg_database where datname = current_database())
		  and classid = $1::oid and objid = hashtext($2)::oid`, advisorystore.LeaseNamespace, webhookRedeliveryLease); err != nil {
		return err
	}
	_, err := l.conn.Exec(testwait.Context(l.t), `select pg_advisory_lock($1, hashtext($2))`, advisorystore.LeaseNamespace, webhookRedeliveryLease)
	return err
}

func (l leaseHolder) giveBack() {
	l.t.Helper()
	if _, err := l.conn.Exec(l.t.Context(), `select pg_advisory_unlock($1, hashtext($2))`, advisorystore.LeaseNamespace, webhookRedeliveryLease); err != nil {
		l.t.Fatalf("give the lease back: %v", err)
	}
}

type gitHubCalls struct {
	mu    sync.Mutex
	calls []string
}

func (c *gitHubCalls) add(who string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, who)
	n := 0
	for _, call := range c.calls {
		if call == who {
			n++
		}
	}
	return n
}

func (c *gitHubCalls) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

func (c *gitHubCalls) turns() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Compact(slices.Clone(c.calls))
}

func runUntilComplete(t *testing.T, sweeper *redeliver.Sweeper, leases duty.Leases) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		ended <- sweeper.RunUntilComplete(ctx, leases)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the run to return after cancellation", returned)
	})
	return ended
}

//nolint:paralleltest // it replaces the default logger (captureDefaultLogs), where the server's lease logs.
func TestAServersSweepAndARunUntilCompleteNeverSweepAtOnce(t *testing.T) {
	h := newHarness(t)
	h.sweptUpToNow()
	for i := range 3 {
		h.due(fmt.Sprintf("guid-%d", i), "push", http.StatusServiceUnavailable, 0, time.Hour)
	}
	leases := storetest.Leases(t, h.database.Pool)
	serverLogs := captureDefaultLogs(t)
	skipped := func() int {
		return serverLogs.count("dispatch duty: leased pass skipped", "lease="+webhookRedeliveryLease)
	}
	calls := &gitHubCalls{}

	serverListing, serverMayGoOn := make(chan struct{}), make(chan struct{})
	letServerGoOn := sync.OnceFunc(func() { close(serverMayGoOn) })
	t.Cleanup(letServerGoOn)
	serverClock := clocktest.New(h.clock.Now())
	server := h.sweeper()
	server.Clock = serverClock
	server.GitHub = askedGitHub{h.client, func(string) error {
		if calls.add("server") == 1 {
			close(serverListing)
			<-serverMayGoOn
			return errors.New("the server's first listing fails")
		}
		return nil
	}}
	server.Logger = slog.New(slog.DiscardHandler)
	startSweep(t, server, redeliver.Interval, leases)
	testwait.Receive(t, "the server's sweep to list", serverListing)

	run := h.sweeper()
	run.MaxRequests = 1
	run.GitHub = askedGitHub{h.client, func(string) error {
		if calls.add("run") == 1 {
			return errors.New("the run's first listing fails")
		}
		return nil
	}}
	ended := runUntilComplete(t, run, leases)
	h.clock.AwaitArmed(t, "the run to wait for the lease the server holds", 1)
	if got := calls.turns(); !slices.Equal(got, []string{"server"}) {
		t.Fatalf("while the server swept, GitHub was called by %q, want the server alone", got)
	}
	letServerGoOn()
	serverClock.AwaitArmed(t, "the server's wait after its pass", 1)
	h.clock.Advance(5 * time.Second)
	h.clock.AwaitArmed(t, "the run's wait between two passes", 1)
	before := skipped()
	serverClock.Advance(redeliver.Interval)
	serverClock.AwaitArmed(t, "the server's next wait", 1)
	if got := skipped(); got != before+1 {
		t.Errorf("between two passes of the run the server was refused the lease %d times, want once", got-before)
	}
	h.clock.Advance(redeliver.Interval)
	if err := testwait.Receive(t, "the run to complete", ended); err != nil {
		t.Fatalf("the run answered %v, want nil after a complete pass", err)
	}

	serverClock.Advance(redeliver.Interval)
	serverClock.AwaitArmed(t, "the server's wait after the run", 1)
	if got, want := calls.turns(), []string{"server", "run", "server"}; !slices.Equal(got, want) {
		t.Errorf("GitHub was called by %q in turn, want %q", got, want)
	}
	if got := h.requests(); len(got) != 3 {
		t.Errorf("%d requests for 3 deliveries: %v", len(got), got)
	}
}

func TestARunThatLosesItsLeaseAsksGitHubNothingUntilItHoldsItAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweptUpToNow()
	for i := range 3 {
		h.due(fmt.Sprintf("guid-%d", i), "push", http.StatusServiceUnavailable, 0, time.Hour)
	}
	next, lost := h.nextHolder(), false
	calls := &gitHubCalls{}
	run := h.sweeper()
	run.GitHub = askedGitHub{h.client, func(call string) error {
		calls.add("run")
		if call == "ask" && len(h.requests()) == 1 && !lost {
			lost = true
			return next.takeOver()
		}
		return nil
	}}
	ended := runUntilComplete(t, run, storetest.Leases(t, h.database.Pool))

	for try := range 2 {
		h.clock.AwaitArmed(t, "the run's wait for its lease", 1)
		if got := h.requests(); len(got) != 1 {
			t.Fatalf("after try %d the run had sent %d requests, want 1: the one before it lost its lease", try, len(got))
		}
		h.clock.Advance(5 * time.Second)
	}
	h.clock.AwaitArmed(t, "the run's third wait for its lease", 1)
	held := calls.count()
	next.giveBack()
	h.clock.Advance(5 * time.Second)
	if err := testwait.Receive(t, "the run to complete", ended); err != nil {
		t.Fatalf("the run answered %v, want nil after a complete pass", err)
	}
	if calls.count() == held {
		t.Error("the run called GitHub no more once it held the lease again")
	}
	got := h.requests()
	slices.Sort(got)
	if len(got) != 3 || len(slices.Compact(slices.Clone(got))) != 3 {
		t.Errorf("requests %v, want each of the 3 deliveries asked for once", got)
	}
}

func TestARunThatLosesItsLeaseWhileItTakesUpAListingDoesNotGiveThatListingUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep(redeliver.Options{})
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	progress, err := json.Marshal(map[string]any{"at": now.Add(-time.Minute), "owed": []map[string]any{{
		"next": h.webhook.URL() + "/app/hook/deliveries?per_page=100&cursor=v1_1", "bound": now.Add(-4 * time.Minute),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.state.Put("listing", progress); err != nil {
		t.Fatalf("write the listing's progress: %v", err)
	}
	next, listings := h.nextHolder(), 0
	run := h.sweeper()
	run.GitHub = askedGitHub{h.client, func(call string) error {
		if listings++; call == "list" && listings == 2 {
			return next.takeOver()
		}
		return nil
	}}
	runUntilComplete(t, run, storetest.Leases(t, h.database.Pool))
	h.clock.AwaitArmed(t, "the run's wait for its lease", 1)
	if listings != 2 {
		t.Errorf("the run asked for %d pages, want 2: the newest and the one it took up when it lost its lease", listings)
	}
	if logs := h.logs.String(); strings.Contains(logs, "cannot take up the listing") {
		t.Errorf("the run gave the listing up, though GitHub refused nothing:\n%s", logs)
	}
}

func TestARunIsNotOverWhileAClaimThatAKilledProcessLeftStillRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweptUpToNow()
	var failed []int64
	for i := range 3 {
		failed = append(failed, h.due(fmt.Sprintf("guid-%d", i), "push", http.StatusServiceUnavailable, 0, time.Hour).ID)
	}
	h.sweepAndDie(false)
	ended := runUntilComplete(t, h.sweeper(), storetest.Leases(t, h.database.Pool))
	h.clock.AwaitArmed(t, "the run's wait for the killed process's claim to end", 1)
	if got := h.requests(); len(got) != 2 {
		t.Fatalf("while the claim ran the run asked for %v, want the 2 deliveries it does not cover", got)
	}
	h.clock.Advance(redeliver.Interval)
	if err := testwait.Receive(t, "the run to complete", ended); err != nil {
		t.Fatalf("the run answered %v, want nil", err)
	}
	got := h.requests()
	slices.Sort(got)
	slices.Sort(failed)
	if !slices.Equal(got, failed) {
		t.Errorf("requests %v, want each of %v once", got, failed)
	}
}

func TestARunThatLosesItsLeaseWhileItReadsTheLimitsAsksForNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweptUpToNow()
	failed := h.due("guid-claimed", "push", http.StatusServiceUnavailable, 0, time.Hour)
	next, lost := h.nextHolder(), make(chan error, 1)
	loseTheLeaseInTheRead := sync.OnceFunc(func() {
		lock, err := h.database.Pool.Begin(t.Context())
		if err != nil {
			lost <- err
			return
		}
		if _, err := lock.Exec(t.Context(), `lock table github_rate_limits in access exclusive mode`); err != nil {
			lost <- errors.Join(err, lock.Rollback(t.Context()))
			return
		}
		go func() {
			if err := testwait.InHelper(t.Name(), "the run to read the limits after its claim", func() bool {
				waiting, err := rateLimitsLockWaits(t.Context(), next.conn)
				return err == nil && waiting
			}); err != nil {
				lost <- errors.Join(err, lock.Rollback(t.Context()))
				return
			}
			lost <- errors.Join(next.takeOver(), lock.Rollback(t.Context()))
		}()
	})
	run, _ := h.sweeperOver(refusingCall{call: "Update", prefix: "guid." + failed.GUID}.running(h.state.Legacy(), loseTheLeaseInTheRead))
	ended := runUntilComplete(t, run, storetest.Leases(t, h.database.Pool))
	if err := testwait.Receive(t, "the lease to change hands while the run reads the limits", lost); err != nil {
		t.Fatal(err)
	}
	h.clock.AwaitArmed(t, "the run's wait for its lease", 1)
	if got := h.requests(); len(got) != 0 {
		t.Errorf("the run sent the requests %v without its lease, want none", got)
	}
	next.giveBack()
	h.clock.Advance(5 * time.Second)
	if err := testwait.Receive(t, "the run to complete", ended); err != nil {
		t.Fatalf("the run answered %v, want nil after a complete pass", err)
	}
	if got := h.requests(); !slices.Equal(got, []int64{failed.ID}) {
		t.Errorf("requests %v, want one of %d once the run held its lease again", got, failed.ID)
	}
}

// rateLimitsLockWaits is whether a session waits for a lock of github_rate_limits. It reads the locks of its own database
// alone: pg_locks holds those of every database on the server, and each copy of the template holds github_rate_limits
// under the same oid.
func rateLimitsLockWaits(ctx context.Context, q store.Queryer) (waiting bool, err error) {
	err = q.QueryRow(ctx, `select exists (select 1 from pg_locks where relation = 'github_rate_limits'::regclass and not granted
		and database = (select oid from pg_database where datname = current_database()))`).Scan(&waiting)
	return waiting, err
}

// TestTheRateLimitsWaitIsReadInItsOwnDatabase: every copy of the template holds github_rate_limits under the same oid,
// so a wait for it in another database is no wait in this one. The control reads the same wait in the database where
// it is.
func TestTheRateLimitsWaitIsReadInItsOwnDatabase(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	waits, quiet := storetest.Open(t), storetest.Open(t)
	lock, err := waits.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background())
	if _, err := lock.Exec(ctx, `lock table github_rate_limits in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := waits.Pool.Exec(ctx, `select count(*) from github_rate_limits`)
		done <- err
	}()
	testwait.Eventually(t, "a second session of the first database to wait for github_rate_limits", func() bool {
		waiting, err := rateLimitsLockWaits(ctx, lock)
		return err == nil && waiting
	})
	if waiting, err := rateLimitsLockWaits(ctx, quiet.Pool); err != nil || waiting {
		t.Errorf("in the database where nobody waits, a session waits for github_rate_limits: %t (%v); want none", waiting, err)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the waiting session's read", done); err != nil {
		t.Fatalf("the waiting session: %v", err)
	}
}
