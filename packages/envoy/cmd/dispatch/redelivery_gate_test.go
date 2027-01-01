package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRedeliveryHandoffRefusesInvalidFileSettingsBeforeOpeningConnections(t *testing.T) {
	t.Parallel()
	seedPath := filepath.Join(t.TempDir(), "redelivery-seed")
	if err := os.WriteFile(seedPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		seed string
		want string
	}{
		{name: "blank setting", seed: " \t ", want: "is set but empty"},
		{name: "empty file", seed: seedPath, want: "is empty"},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := envGetter(map[string]string{
				"DATABASE_URL":        ":an invalid URL",
				"NATS_NKEY_SEED_FILE": row.seed,
			})
			var stdout, stderr bytes.Buffer
			code := runSubcommand(t.Context(), []string{"redelivery-handoff", "--read"}, env, &stdout, &stderr)
			output := stderr.String()
			if code == 0 || !strings.Contains(output, "NATS_NKEY_SEED_FILE") || !strings.Contains(output, row.want) ||
				strings.Contains(output, seedPath) || strings.Contains(output, "open the database") {
				t.Fatalf("redelivery-handoff: exit %d, stderr %q; want a credential refusal without a file path", code, output)
			}
		})
	}
}

type gateRun struct {
	h       *handoff
	gate    *redeliveryGate
	earlier *pgxpool.Pool
	logs    *logtest.Buffer
}

func leasePool(t *testing.T, h *handoff) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), h.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open a pool for the leases: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func startGate(t *testing.T, h *handoff, afterCheck func()) *gateRun {
	t.Helper()
	return startGateCarrying(t, h, h.carry, afterCheck)
}

func startGateCarrying(t *testing.T, h *handoff, carry *holdCarry, afterCheck func()) *gateRun {
	t.Helper()
	gatePool, earlier := leasePool(t, h), leasePool(t, h)
	logs := &logtest.Buffer{}
	gate := newRedeliveryGate(gatePool, carry)
	gate.logger = slog.New(slog.NewTextHandler(logs, nil))
	gate.afterCheck = afterCheck
	ctx, cancel := context.WithCancel(context.Background())
	go gate.run(ctx)
	t.Cleanup(func() {
		cancel()
		<-gate.stopped
		if t.Failed() {
			t.Logf("the gate's log:\n%s", logs.String())
		}
	})
	return &gateRun{h: h, gate: gate, earlier: earlier, logs: logs}
}

func (r *gateRun) openGate(t *testing.T, after int64) redeliver.GateState {
	t.Helper()
	var gate redeliver.GateState
	testwait.Until(t, "the gate to open under an epoch after "+strconv.FormatInt(after, 10), func() (string, bool) {
		var err error
		gate, _, err = redeliver.ReadGate(r.h.state, r.h.hook)
		if err != nil {
			return err.Error(), false
		}
		return r.logs.String(), gate.Until.After(time.Now()) && gate.Epoch > after
	})
	return gate
}

func (r *gateRun) earlierPass(due time.Time) bool {
	ran := false
	duty.Exclusive(context.Background(), slog.New(slog.DiscardHandler), r.earlier, earlierSweepLease, due, earlierSweepPeriod, func(context.Context) { ran = true })
	return ran
}

func (r *gateRun) killHolder() string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var killed bool
	err := r.h.pool.QueryRow(ctx, `
		select coalesce(bool_or(pg_terminate_backend(pid)), false) from pg_locks
		where locktype = 'advisory' and granted and objsubid = 2
		  and database = (select oid from pg_database where datname = current_database())
		  and classid = $1::oid and objid = hashtext($2)::oid`, earlierSweepLeaseNamespace, earlierSweepLease).Scan(&killed)
	if err != nil || !killed {
		return "end the session holding the lease: killed " + strconv.FormatBool(killed) + " " + errText(err)
	}
	deadline, _ := ctx.Deadline()
	if testwait.Holds(time.Until(deadline), 50*time.Millisecond, func() bool {
		held, err := duty.LeaseHeld(ctx, r.h.pool, earlierSweepLease)
		return err == nil && !held
	}) {
		return ""
	}
	return "the killed session still held the lease after 30 s"
}

func errText(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

// The gate takes the very lease an earlier Dispatch's sweep runs under, and fences that sweep's
// passes for as long as nothing hands it back. duty.LeaseHeld finds the lock the gate takes,
// duty.Exclusive under that lease and the earlier build's period skips beside it, and once the
// holder's session is ended, as a killed pod's is, the lock is free and Exclusive takes it, but
// still skips: every period up to a tick a hundred years on is served (duty.PeriodServed). The
// gate then takes the lease again and opens the gate under a later epoch. The earlier pass never
// runs.
func TestTheGateTakesTheLeaseTheEarlierSweepRunsUnder(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	run := startGate(t, h, nil)
	first := run.openGate(t, 0)
	if held, err := duty.LeaseHeld(t.Context(), h.pool, earlierSweepLease); err != nil || !held {
		t.Fatalf("duty.LeaseHeld(%s) = %v, %v with the gate open, want true", earlierSweepLease, held, err)
	}
	if run.earlierPass(time.Now()) {
		t.Fatal("an earlier sweep's pass ran beside the gate's lock")
	}
	if why := run.killHolder(); why != "" {
		t.Fatal(why)
	}
	for _, due := range []time.Time{time.Now(), time.Now().Add(100 * 365 * 24 * time.Hour)} {
		if served, err := duty.PeriodServed(t.Context(), h.pool, earlierSweepLease, due, earlierSweepPeriod); err != nil || !served {
			t.Fatalf("the earlier sweep's period at %s served %v, %v after the holder was killed, want true: the fence", due.Format(time.RFC3339), served, err)
		}
		if run.earlierPass(due) {
			t.Fatalf("an earlier sweep's pass due at %s ran once the holder was killed", due.Format(time.RFC3339))
		}
	}
	second := run.openGate(t, first.Epoch)
	if second.Holder != first.Holder {
		t.Fatalf("the gate was opened again by %q, want the same process %q", second.Holder, first.Holder)
	}
	if run.earlierPass(time.Now()) {
		t.Fatal("an earlier sweep's pass ran beside the lock taken again")
	}
}

// The check that the gate's session still holds the lock and the gate's write are two stores, so
// the lock can be lost between them, here by ending the session right after a renewal's check: an
// earlier Dispatch takes the free lock at that moment and still runs no pass, since the fence was
// raised under the lock before any gate opened; the gate written after the loss is the last one
// that holder writes, its next check finds the lock gone, it closes the gate under its own epoch,
// takes the lock again and opens the gate under a later epoch.
func TestALockLostBetweenTheCheckAndTheGateWrite(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	var run *gateRun
	var lost atomic.Bool
	type between struct {
		why string
		ran bool
	}
	seen := make(chan between, 1)
	ready := make(chan struct{})
	run = startGate(t, h, func() {
		<-ready
		if !lost.CompareAndSwap(false, true) {
			return
		}
		why := run.killHolder()
		seen <- between{why: why, ran: why == "" && run.earlierPass(time.Now())}
	})
	close(ready)
	first := run.openGate(t, 0)
	got := <-seen
	if got.why != "" {
		t.Fatal(got.why)
	}
	if got.ran {
		t.Fatal("an earlier sweep's pass ran on the lock lost between the gate's check and its write")
	}
	testwait.Until(t, "the holder to find the lock lost", func() (string, bool) {
		out := run.logs.String()
		return out, strings.Contains(out, "lost the earlier sweep's lease")
	})
	second := run.openGate(t, first.Epoch)
	if run.earlierPass(time.Now()) {
		t.Fatal("an earlier sweep's pass ran after the lock was taken again")
	}
	t.Logf("first epoch %d, second epoch %d", first.Epoch, second.Epoch)
}

// The fence writes only from a session that holds the earlier sweep's lease: a process whose lock
// Postgres dropped, and whose fence statement therefore races the process that took the lock after
// it, writes nothing and reads errLeaseLost. Here a session that never took the lock is refused and
// leaves the boundary a holder wrote, and the holder's own fence lowers it: the control that shows
// the same call writes when the lock is held.
func TestTheFenceWritesOnlyFromTheSessionHoldingTheLease(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	holder, _ := leaseSessionOf(t, h)
	if _, err := fence(t.Context(), holder, gateFenceBoundary); err != nil {
		t.Fatalf("the holder's fence: %v", err)
	}
	stranger, err := leasePool(t, h).Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire a session that holds no lease: %v", err)
	}
	t.Cleanup(stranger.Release)
	if _, err := fence(t.Context(), stranger, time.Now()); !errors.Is(err, errLeaseLost) {
		t.Fatalf("a fence from a session that holds no lease answered %v, want errLeaseLost", err)
	}
	if served, err := duty.PeriodServed(t.Context(), h.pool, earlierSweepLease, time.Now().Add(time.Hour), earlierSweepPeriod); err != nil || !served {
		t.Fatalf("after the refused fence a tick an hour on is served %v, %v, want true: the refused write lowered the boundary", served, err)
	}
	lowered := time.Now().UTC()
	if _, err := fence(t.Context(), holder, lowered); err != nil {
		t.Fatalf("the holder lowers the fence: %v", err)
	}
	if served, err := duty.PeriodServed(t.Context(), h.pool, earlierSweepLease, lowered.Add(earlierSweepPeriod), earlierSweepPeriod); err != nil || served {
		t.Fatalf("after the holder lowered the fence a tick a period later is served %v, %v, want false", served, err)
	}
}

// A gate written under an earlier epoch never lands over a later one (writeGate): a process that
// lost the lock and renews late cannot open a gate its successor wrote, closed or open.
func TestAGateWriteFromAnEarlierTakeLandsOverNoLaterTake(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	ctx := t.Context()
	if _, err := writeGate(ctx, h.state, h.hook, redeliver.GateState{Holder: "successor", Epoch: 20}); err != nil {
		t.Fatalf("the successor closes the gate: %v", err)
	}
	_, err := writeGate(ctx, h.state, h.hook, redeliver.GateState{Until: time.Now().Add(gateOpenFor), Holder: "stale", Epoch: 10})
	if err != errGateSuperseded {
		t.Fatalf("the stale holder's write answered %v, want errGateSuperseded", err)
	}
	gate, _, err := redeliver.ReadGate(h.state, h.hook)
	if err != nil || gate.Holder != "successor" || !gate.Until.IsZero() {
		t.Fatalf("the gate reads %+v, %v; want the successor's closed gate", gate, err)
	}
	if _, err := writeGate(ctx, h.state, h.hook, redeliver.GateState{Until: time.Now().Add(gateOpenFor), Holder: "later", Epoch: 30}); err != nil {
		t.Fatalf("a later take's write: %v", err)
	}
}

// A close keeps the latest until the gate was ever opened to (writeGate's LastUntil), so a
// hand-back over a gate a lost holder already closed still waits for a request the listener sent
// under it. Here two renewals open the gate until 20 s and then 25 s on, both inside what a gate
// of this release asks for (gateOpenFor), a holder that lost the lock closes it, and the hand-back
// that comes after finds it closed and still waits until the later until: the 25 s less the 25 s
// the listener keeps ahead of an until it sends under, plus githubapp.RequestTimeout's 20 s for
// the request, the 3 s the listener may take to write the strike its answer calls for,
// gateClockSkew's 1 s for the offset between the clocks, and gateDrainMargin's 1 s.
func TestAClosedGateKeepsTheLatestUntilItWasOpenedTo(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	ctx := t.Context()
	now := time.Now()
	later := now.Add(25 * time.Second)
	for _, until := range []time.Time{now.Add(20 * time.Second), later} {
		if _, err := writeGate(ctx, h.state, h.hook, redeliver.GateState{Until: until, Holder: "lost", Epoch: 1}); err != nil {
			t.Fatalf("open the gate until %s: %v", until.Format(time.RFC3339Nano), err)
		}
	}
	if _, err := writeGate(ctx, h.state, h.hook, redeliver.GateState{Holder: "lost", Epoch: 1}); err != nil {
		t.Fatalf("the lost holder closes the gate: %v", err)
	}
	gate, _, err := redeliver.ReadGate(h.state, h.hook)
	if err != nil || !gate.Until.IsZero() || !gate.LastUntil.Equal(later) {
		t.Fatalf("the closed gate reads %+v, %v; want until zero and last_until %s", gate, err, later.Format(time.RFC3339Nano))
	}
	session, _ := leaseSessionOf(t, h)
	epoch, err := fence(ctx, session, gateFenceBoundary)
	if err != nil {
		t.Fatalf("fence: %v", err)
	}
	var waited []time.Duration
	report, err := handBackEarlierSweep(ctx, session, h.carry, "next", epoch, func(d time.Duration) { waited = append(waited, d) })
	if err != nil {
		t.Fatalf("hand back: %v", err)
	}
	want := later
	if !report.drainedUntil.Equal(want) {
		t.Fatalf("the hand-back over the closed gate drained until %s, want %s", report.drainedUntil.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
	if len(waited) != 1 || waited[0] < 20*time.Second {
		t.Fatalf("the hand-back over the closed gate waited %v, want one wait of about 23 s", waited)
	}
}

// A hand-back at SIGTERM drains within its bound: the holder writes no gate once SIGTERM has come,
// so the latest until is a write before the hand-back starts plus gateOpenFor, and the hand-back
// waits until every request the listener can have started under that until has ended and its
// strike has landed, no later than gateOpenFor after its start (gateDrainCap), which leaves the
// rest of gateHandBackBound for the settle, the carry and the fence. Here the gate was written
// just now, open for gateOpenFor.
func TestAHandBackAtSIGTERMDrainsWithinItsBound(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	session, _ := leaseSessionOf(t, h)
	epoch, err := fence(t.Context(), session, gateFenceBoundary)
	if err != nil {
		t.Fatalf("fence: %v", err)
	}
	written := time.Now()
	if _, err := redeliver.WriteGate(h.state, h.hook, redeliver.GateState{Until: written.Add(gateOpenFor), Holder: "renewed", Epoch: epoch}, 0); err != nil {
		t.Fatalf("open the gate: %v", err)
	}
	report, err := handBackEarlierSweep(t.Context(), session, h.carry, "renewed", epoch, func(time.Duration) {})
	if err != nil {
		t.Fatalf("hand back: %v", err)
	}
	if took := report.drainedUntil.Sub(written); took > gateOpenFor || took >= gateHandBackBound-gateStatementTimeout {
		t.Fatalf("a hand-back at SIGTERM right after a renewal drains until %s, %s after the renewal; want no more than gateOpenFor %s, which leaves a statement's %s inside gateHandBackBound %s",
			report.drainedUntil.Format(time.RFC3339Nano), took, gateOpenFor, gateStatementTimeout, gateHandBackBound)
	}
}

// A hand-back drains no further than a gate this release can write (gateDrainCap), so a gate
// opened far ahead, which no Dispatch of this release wrote, does not hold the exit for as long as
// its until names. Here the bucket's gate is open for an hour and the hand-back's drain ends
// within gateOpenFor of its start, not an hour on.
func TestAHandBackDrainsNoFurtherThanAGateThisReleaseCanWrite(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	session, _ := leaseSessionOf(t, h)
	epoch, err := fence(t.Context(), session, gateFenceBoundary)
	if err != nil {
		t.Fatalf("fence: %v", err)
	}
	hour := time.Now().Add(time.Hour)
	if _, err := redeliver.WriteGate(h.state, h.hook, redeliver.GateState{Until: hour, Holder: "a gate no Dispatch of this release wrote", Epoch: epoch}, 0); err != nil {
		t.Fatalf("open the gate for an hour: %v", err)
	}
	report, err := handBackEarlierSweep(t.Context(), session, h.carry, "test", epoch, func(time.Duration) {})
	if err != nil {
		t.Fatalf("hand back: %v", err)
	}
	if returned := time.Now(); report.drainedUntil.After(returned.Add(gateOpenFor)) {
		t.Fatalf("the hand-back over a gate open until %s drains until %s, past gateOpenFor %s after it returned at %s; want no further than what a gate this release writes asks",
			hour.Format(time.RFC3339), report.drainedUntil.Format(time.RFC3339), gateOpenFor, returned.Format(time.RFC3339Nano))
	}
}

func leaseSessionOf(t *testing.T, h *handoff) (*pgxpool.Conn, func()) {
	t.Helper()
	conn, err := leasePool(t, h).Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_, _ = conn.Exec(context.Background(), freeEarlierSweepLease, earlierSweepLeaseNamespace, earlierSweepLease)
			conn.Release()
		})
	}
	t.Cleanup(release)
	var held bool
	if err := conn.QueryRow(t.Context(), takeEarlierSweepLease, earlierSweepLeaseNamespace, earlierSweepLease).Scan(&held); err != nil || !held {
		t.Fatalf("take the lease: %v, %v", held, err)
	}
	return conn, release
}

// A hand-back closes the gate, then waits until every request the listener can have sent under it
// has ended, then carries the listener's hold into the GitHub rate limits the earlier sweep reads,
// and only then lowers the fence, to the end of that hold. Here the listener's sweep, waiting for
// the open gate, meets GitHub's limit of ten minutes; at the drain the gate is closed and the
// ledger does not hold the limit yet, after it the ledger's backoff ends with the listener's hold,
// an earlier sweep's period before that end is still served and one after it is not.
func TestAHandBackClosesTheGateDrainsCarriesAndLowersTheFence(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	session, _ := leaseSessionOf(t, h)
	epoch, err := fence(t.Context(), session, gateFenceBoundary)
	if err != nil {
		t.Fatalf("fence: %v", err)
	}
	until := time.Now().Add(gateOpenFor)
	if _, err := writeGate(t.Context(), h.state, h.hook, redeliver.GateState{Until: until, Holder: "test", Epoch: epoch}); err != nil {
		t.Fatalf("open the gate: %v", err)
	}
	h.listener.Gate = true
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	if _, listings, _ := h.sweep(); listings != 1 {
		t.Fatalf("the listener's sweep under the open gate sent %d listings, want the one GitHub limited", listings)
	}
	h.webhook.Limit(http.MethodGet, 0, nil)
	hold := h.bucketHold()
	if hold.Until.Before(time.Now().Add(9 * time.Minute)) {
		t.Fatalf("the listener's hold ends %s, want about ten minutes on", hold.Until.Format(time.RFC3339))
	}
	var drained []time.Duration
	report, err := handBackEarlierSweep(t.Context(), session, h.carry, "test", epoch, func(d time.Duration) {
		drained = append(drained, d)
		gate, _, err := redeliver.ReadGate(h.state, h.hook)
		if err != nil || !gate.Until.IsZero() {
			t.Errorf("at the drain the gate reads %+v, %v; want it closed", gate, err)
		}
		if limit, found := h.earlierDispatchHeld(); found {
			t.Errorf("at the drain the ledger already holds %+v; the carry comes after the drain", limit)
		}
	})
	if err != nil {
		t.Fatalf("hand back: %v", err)
	}
	if want := until; len(drained) != 1 || !report.drainedUntil.Equal(want) || drained[0] < gateOpenFor-5*time.Second {
		t.Fatalf("the hand-back waited %v until %s, want one wait until %s", drained, report.drainedUntil.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
	limit, found := h.earlierDispatchHeld()
	if !found || !limit.Until.Equal(hold.Until) {
		t.Fatalf("after the hand-back the earlier sweep reads %+v (found %v), want the listener's hold until %s", limit, found, hold.Until.Format(time.RFC3339Nano))
	}
	if !report.closed || !report.fence.Equal(hold.Until) {
		t.Fatalf("the hand-back reports %+v, want the gate closed and the fence at %s", report, hold.Until.Format(time.RFC3339Nano))
	}
	if served, err := duty.PeriodServed(t.Context(), h.pool, earlierSweepLease, hold.Until.Add(-earlierSweepPeriod), earlierSweepPeriod); err != nil || !served {
		t.Fatalf("a tick a period before the hold's end is served %v, %v, want true", served, err)
	}
	if served, err := duty.PeriodServed(t.Context(), h.pool, earlierSweepLease, hold.Until.Add(earlierSweepPeriod), earlierSweepPeriod); err != nil || served {
		t.Fatalf("a tick a period after the hold's end is served %v, %v, want false", served, err)
	}
}

// `envoy-dispatch redelivery-handoff` refuses while another session holds the lease past --wait,
// naming it, and changes nothing; once the lease is free it hands the sweep back as a SIGTERM
// does: the gate closed, the listener's hold carried, the fence lowered to that hold's end, and
// the lease free. --read prints the state and changes nothing.
func TestRedeliveryHandoffHandsTheSweepBackOnceTheLeaseIsFree(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	session, release := leaseSessionOf(t, h)
	epoch, err := fence(t.Context(), session, gateFenceBoundary)
	if err != nil {
		t.Fatalf("fence: %v", err)
	}
	if _, err := writeGate(t.Context(), h.state, h.hook, redeliver.GateState{Until: time.Now(), Holder: "killed", Epoch: epoch}); err != nil {
		t.Fatalf("open the gate: %v", err)
	}
	until := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)
	if _, _, err := redeliver.CarryHold(t.Context(), h.state, h.hook, redeliver.Hold{Until: until, Strikes: 1, StruckAt: time.Now().UTC().Truncate(time.Second)}); err != nil {
		t.Fatalf("write the listener's hold: %v", err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": h.pool.Config().ConnString(), "NATS_URLS": h.natsURL})
	handoff := func(args ...string) (int, string) {
		var stdout, stderr bytes.Buffer
		code := runSubcommand(t.Context(), append([]string{"redelivery-handoff"}, args...), env, &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	code, out := handoff("--wait", "1s")
	if code != 1 || !strings.Contains(out, "is held by session pid=") {
		t.Fatalf("redelivery-handoff beside a holder: exit %d, want 1 naming the holder:\n%s", code, out)
	}
	if gate, _, _ := redeliver.ReadGate(h.state, h.hook); gate.Until.IsZero() {
		t.Fatalf("the refused hand-back closed the gate:\n%s", out)
	}
	code, out = handoff("--read")
	if code != 0 || !strings.Contains(out, "redelivery-handoff: lease webhook-redelivery held=true") ||
		!strings.Contains(out, "redelivery-handoff: fence webhook-redelivery/108000000000 period_ns=108000000000 boundary=9999-12-31T00:00:00Z") ||
		!strings.Contains(out, "redelivery-handoff: listener hold until="+until.Format(time.RFC3339Nano)) {
		t.Fatalf("redelivery-handoff --read: exit %d, want 0 naming the holder, the fence and the hold:\n%s", code, out)
	}
	release()
	code, out = handoff()
	if code != 0 || !strings.Contains(out, "redelivery-handoff: handed back: gate_closed=true hold_until="+until.Format(time.RFC3339Nano)) ||
		!strings.Contains(out, "fence="+until.Format(time.RFC3339Nano)) {
		t.Fatalf("redelivery-handoff with the lease free: exit %d, want 0 with the gate closed and the fence at %s:\n%s", code, until.Format(time.RFC3339Nano), out)
	}
	limit, found, err := h.limits.Get(t.Context(), ratelimit.RedeliveryScope(h.hook))
	if err != nil || !found || !limit.Until.Equal(until) {
		t.Fatalf("after the hand-back the earlier sweep's backoff reads %+v (found %v, %v), want until %s", limit, found, err, until.Format(time.RFC3339Nano))
	}
	if held, err := duty.LeaseHeld(t.Context(), h.pool, earlierSweepLease); err != nil || held {
		t.Fatalf("after the hand-back the lease is held %v, %v, want free", held, err)
	}
	if gate, _, _ := redeliver.ReadGate(h.state, h.hook); !gate.Until.IsZero() {
		t.Fatalf("after the hand-back the gate reads %+v, want closed", gate)
	}
}

var gateKeyWarning = logLine("dispatch: webhook redelivery gate: the listener's sweep sends only while this process keeps this key open, so the listener's ENVOY_WEBHOOK_REDELIVERY_HOOK must equal DISPATCH_REDELIVERY_HOOK", "key", "gate", "hook", "").at("WARNING")

// A Dispatch of this release takes the earlier sweep's lease only once it is admitted to serve, so
// a start that fails, at any of the fatal steps before admission, leaves the earlier sweep
// unfenced. Here a live peer with another signing key, and no NATS so no gate of its own, keeps
// the process waiting for admission (processes.Register's wait, which gives up after
// processes.LiveWindow and a heartbeat); for five seconds of that wait, a try for the lease and
// two renewals, the lease stays free and no period of the earlier sweep is served, and a SIGTERM
// then stops the process cleanly with the lease still free. As its gate starts it warns which key
// the listener's sweep must wait on. It has the App's key (gateAppEnv), without which it keeps no
// gate (TestADispatchWithNoAppKeyKeepsNoRedeliveryGate). Admitted processes taking the lease and
// handing it back are the two-image rows' (twobuild_redelivery_gate_test.go).
func TestAProcessTakesTheEarlierSweepsLeaseOnlyOnceAdmitted(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	dsn := database.Pool.Config().ConnString()
	peer := startDispatchProcessWith(t, dsn, dispatchOptions{SigningKey: "the-live-peers-key"})
	peer.waitHealthy(t)
	_, natsURL := multiprocessNATS(t)
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := redeliver.OpenState(t.Context(), conn, js, 1); err != nil {
		t.Fatalf("open the redelivery bucket as the listener's sweep does: %v", err)
	}
	waiting := startDispatchProcessWith(t, dsn, dispatchOptions{NATSURL: natsURL, SkipProvision: true, SigningKey: "a-key-the-peer-does-not-share",
		Env: gateAppEnv(t)})
	waiting.awaitLoggedLine(t, registryRefusalLine)
	free := func(when string) {
		t.Helper()
		held, err := duty.LeaseHeld(t.Context(), database.Pool, earlierSweepLease)
		if err != nil {
			t.Fatalf("read the earlier sweep's lease: %v", err)
		}
		served, err := duty.PeriodServed(t.Context(), database.Pool, earlierSweepLease, time.Now().Add(time.Hour), earlierSweepPeriod)
		if err != nil {
			t.Fatalf("read the earlier sweep's period: %v", err)
		}
		if held || served {
			t.Fatalf("%s the process holds the earlier sweep's lease %v, and that sweep's period an hour on is served %v: a start that fails now leaves the earlier sweep fenced:\n%s",
				when, held, served, waiting.Output.String())
		}
	}
	if testwait.Holds(5*time.Second, 250*time.Millisecond, func() bool {
		free("while it waits for admission")
		select {
		case <-waiting.Exited:
			return true
		default:
			return false
		}
	}) {
		t.Fatalf("the process exited before the admission wait was exercised:\n%s", waiting.Output.String())
	}
	waiting.Terminate(t)
	waiting.WaitExit(t, "SIGTERM")
	free("after its SIGTERM in the admission wait")
	output := waiting.Output.String()
	if !waiting.loggedLine(logLine("dispatch: stopped while waiting for admission to the registry of live server processes").at("INFO")) {
		t.Fatalf("the process did not stop in its admission wait:\n%s", output)
	}
	if !waiting.loggedLine(gateKeyWarning) {
		t.Fatalf("the process did not warn which key the listener's sweep must wait on, want %s:\n%s", gateKeyWarning, output)
	}
}

// gateAppEnv is the GitHub App a Dispatch process needs to keep the webhook redelivery gate, as
// main's Dispatch needed the App's key to run the sweep; its GitHub answers every request 404.
func gateAppEnv(t *testing.T) map[string]string {
	t.Helper()
	github := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(github.Close)
	return githubAppEnv(t, github.URL)
}

// A Dispatch with no GitHub App private key keeps no webhook redelivery gate, as main's Dispatch
// with no key ran no sweep: its webhookSweeper built no sweeper, since githubapp.New answers no
// client for an App with no key, and it logged the redelivery off. Here such a Dispatch runs with
// NATS and the listener's bucket for a take of the lease and two renewals of the gate after it
// serves, in which a Dispatch with the key opens the gate (TestTheGateTakesTheLeaseTheEarlierSweepRunsUnder):
// it starts neither the gate nor the hold carry, takes no lease of the earlier sweep and writes no
// gate, so a listener's sweep with a key of its own then sends GitHub no request, as main sent
// none. Fails if a Dispatch with no key starts either job, takes the lease or opens the gate, or
// if the listener's sweep sends GitHub anything.
func TestADispatchWithNoAppKeyKeepsNoRedeliveryGate(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	bustest.ProvisionURL(t, h.natsURL, 1)
	dispatch := startDispatchProcessWith(t, h.pool.Config().ConnString(), dispatchOptions{NATSURL: h.natsURL})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", dispatch.Output.String())
		}
	})
	started := dispatch.startedJobs(t)
	for _, job := range []jobID{jobRedeliveryGate, jobRedeliveryHoldCarry} {
		if slices.Contains(started, jobs[job].name) {
			t.Errorf("a Dispatch with no App key started %q: %v", jobs[job].name, started)
		}
	}
	if testwait.Holds(gateTakeRetry+2*gateRenewEvery, 250*time.Millisecond, func() bool {
		held, err := duty.LeaseHeld(t.Context(), h.pool, earlierSweepLease)
		if err != nil {
			t.Fatalf("read the earlier sweep's lease: %v", err)
		}
		gate, _, err := redeliver.ReadGate(h.state, h.hook)
		if err != nil {
			t.Fatalf("read the gate: %v", err)
		}
		if held || gate.Holder != "" || !gate.Until.IsZero() {
			t.Errorf("a Dispatch with no App key holds the earlier sweep's lease (%t) or wrote the gate %+v", held, gate)
			return true
		}
		return false
	}) {
		t.FailNow()
	}
	if !dispatch.loggedLine(logLine("dispatch: webhook redelivery hold not carried and gate not kept: they need the GitHub App private key")) {
		t.Errorf("a Dispatch with no App key did not log why it keeps no redelivery gate")
	}
	h.listener.Gate = true
	if report, listings, redeliveries := h.sweep(); listings != 0 || redeliveries != 0 || !report.Gated {
		t.Fatalf("beside a Dispatch with no App key the listener's sweep sent %d listing and %d redelivery requests and reported %+v, want none and the gate closed, as main's Dispatch with no key swept nothing",
			listings, redeliveries, report)
	}
}

// A gate this database wrote before it was restored from a backup, or moved, does not stop the
// next take: the reviewer's case at 0f2066e0858, whose epochs were transaction ids, which such a
// database draws again from below the one stored. Here the bucket's gate names an epoch a million
// transaction ids above this database's, and a gate that runs must open its own within 20 s.
func TestAGateStoredBeforeARestoreDoesNotStopTheNextTake(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	var txid int64
	if err := h.pool.QueryRow(t.Context(), `select txid_current()`).Scan(&txid); err != nil {
		t.Fatalf("read the database's transaction id: %v", err)
	}
	stored := redeliver.GateState{Until: time.Now().Add(time.Hour), Holder: "before the restore", Epoch: txid + 1_000_000}
	if _, err := redeliver.WriteGate(h.state, h.hook, stored, 0); err != nil {
		t.Fatalf("write the gate from before the restore: %v", err)
	}
	run := startGate(t, h, nil)
	var gate redeliver.GateState
	if testwait.Holds(20*time.Second, 250*time.Millisecond, func() bool {
		read, _, err := redeliver.ReadGate(h.state, h.hook)
		if err != nil {
			t.Fatalf("read the gate: %v", err)
		}
		gate = read
		return gate.Holder == run.gate.holder && gate.Until.After(time.Now())
	}) {
		return
	}
	t.Fatalf("20 s after the gate started the bucket's gate reads %+v, want one this run opened: a gate stored under epoch %d stops every take of this database:\n%s",
		gate, stored.Epoch, run.logs.String())
}

// `envoy-dispatch redelivery-handoff` closes any gate, whatever epoch it names: it holds the lease,
// so whoever wrote that gate holds it no longer. Here the bucket's gate names the largest epoch
// there is, which no take can pass; the command hands the sweep back, and a gate that runs after it
// opens its own.
func TestRedeliveryHandoffClosesAGateNoTakeCanPass(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	if _, err := redeliver.WriteGate(h.state, h.hook, redeliver.GateState{Until: time.Now(), Holder: "unpassable", Epoch: math.MaxInt64}, 0); err != nil {
		t.Fatalf("write the gate no take can pass: %v", err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": h.pool.Config().ConnString(), "NATS_URLS": h.natsURL})
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"redelivery-handoff"}, env, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "redelivery-handoff: handed back: gate_closed=true") {
		t.Fatalf("redelivery-handoff over a gate no take can pass: exit %d, want 0 with the gate closed:\n%s%s", code, stdout.String(), stderr.String())
	}
	run := startGate(t, h, nil)
	if gate := run.openGate(t, 0); gate.Holder != run.gate.holder || gate.Epoch == math.MaxInt64 {
		t.Fatalf("after the command the gate reads %+v, want the run's own", gate)
	}
}

// A holder that cannot open the gate gives the lease up, its fence left standing, so a process that
// can takes it: the bug-finder's probe at 0f2066e0858 (run 20261222T000520Z-0f2066e08581-6309),
// where a pod that held the lease and could not open the bucket kept the lease for good. Here the
// first gate's every open of the bucket fails; once it holds the lease, a second, healthy gate
// starts beside it, and within 40 s the gate in the bucket must be open, which only the second can
// open. Through the move the earlier sweep's period an hour on stays served: the fence stays.
func TestAHolderThatCannotOpenTheGateGivesTheLeaseUp(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	broken := *h.carry
	broken.open = func(context.Context) (bus.KeyValue, error) {
		return bus.KeyValue{}, errors.New("the bucket cannot be opened")
	}
	first := startGateCarrying(t, h, &broken, nil)
	testwait.Until(t, "the first gate to hold the lease and fence the earlier sweep", func() (string, bool) {
		served, err := duty.PeriodServed(t.Context(), h.pool, earlierSweepLease, time.Now().Add(time.Hour), earlierSweepPeriod)
		return first.logs.String(), err == nil && served
	})
	second := startGate(t, h, nil)
	if testwait.Holds(40*time.Second, 250*time.Millisecond, func() bool {
		if served, err := duty.PeriodServed(t.Context(), h.pool, earlierSweepLease, time.Now().Add(time.Hour), earlierSweepPeriod); err != nil || !served {
			t.Fatalf("while the lease moved the earlier sweep's period an hour on is served %v, %v; want the fence to stay", served, err)
		}
		gate, _, err := redeliver.ReadGate(h.state, h.hook)
		if err != nil {
			t.Fatalf("read the gate: %v", err)
		}
		return gate.Until.After(time.Now())
	}) {
		return
	}
	t.Fatalf("40 s after a healthy gate started beside a holder that cannot open the bucket, no gate is open:\nthe first gate's log:\n%s\nthe second's:\n%s",
		first.logs.String(), second.logs.String())
}
