package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_REDELIVERY_HOOK": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.RedeliveryHook != "" {
			t.Errorf("unset: RedeliveryHook = %q, want the App hook's empty name", boot.RedeliveryHook)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_REDELIVERY_HOOK": " app-5341240 "})
		if boot.RedeliveryHook != "app-5341240" {
			t.Errorf("RedeliveryHook = %q, want app-5341240", boot.RedeliveryHook)
		}
		if carry := newHoldCarry(nil, nil, boot.RedeliveryHook); carry.hook != "app-5341240" {
			t.Errorf("the carry built from the boot keeps the hold of hook %q, want app-5341240", carry.hook)
		}
		for _, value := range []string{"two.tokens", "a b", strings.Repeat("h", 65), "guid", "hold", "gate"} {
			refusedWith(t, map[string]string{"DISPATCH_REDELIVERY_HOOK": value}, "DISPATCH_REDELIVERY_HOOK")
		}
	},
})

func TestRedeliveryAdmissionReportsDatabaseWait(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	const hook = "admission-test"
	authority := redeliveryAuthority{hook: hook, limits: limits}
	admit := bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryAdmit, Hook: hook}
	if answer, err := authority.handle(ctx, admit); err != nil || answer.Held || answer.Wait != 0 || !answer.Until.IsZero() {
		t.Fatalf("before a hold, the answer was %+v, %v", answer, err)
	}
	if _, err := limits.Strike(ctx, ratelimit.RedeliveryScope(hook), time.Minute, githubrate.CauseOwnBackoff); err != nil {
		t.Fatal(err)
	}
	const wait = 2 * time.Minute
	appHold, err := limits.RecordRESTPrimary(ctx, githubapp.AppScope, wait, githubrate.CausePrimaryLimit)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := authority.handle(ctx, admit)
	if err != nil || !answer.Held || answer.Wait <= time.Minute || answer.Wait > wait || !answer.Until.Equal(appHold.Until) {
		t.Fatalf("Dispatch answered %+v, %v, want Held, two minutes left and database deadline %s", answer, err, appHold.Until)
	}
}

// An App hold a listener's sweep forwards lasts the whole wait GitHub gave, as main's Dispatch
// recorded a limited answer of its sweep (githubapp's recordRESTLimit wrote limited.Wait, uncapped).
// Here the wait is five hours, past the two hours a cap once allowed. Fails if Dispatch records less.
func TestRedeliveryRecordsForwardedAppHoldsAsGitHubGaveThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		primary bool
		cause   githubrate.Cause
	}{
		{"primary", true, githubrate.CausePrimaryLimit},
		{"secondary", false, githubrate.CauseSecondaryLimit},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			limits := ratelimit.New(storetest.Open(t).Pool)
			const hook = "forwarded-hold-test"
			authority := redeliveryAuthority{hook: hook, limits: limits}
			const wait = 5 * time.Hour
			request := bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryHold, Hook: hook, Until: time.Now().Add(wait), Wait: wait, Primary: row.primary}
			if _, err := authority.handle(ctx, request); err != nil {
				t.Fatal(err)
			}
			held, found, err := limits.InForce(ctx, githubapp.AppScope)
			if err != nil || !found || held.Wait <= wait-time.Minute || held.Wait > wait || held.Cause != row.cause || held.RESTOnly != row.primary {
				t.Fatalf("forwarded App hold = %+v, present=%t, err=%v, want the five-hour %s hold GitHub gave", held, found, err, row.name)
			}
		})
	}
}

// A listener's sweep that GitHub limits for longer than two hours holds Dispatch's App calls for
// as long as main's Dispatch held them when it ran the sweep. On main the sweep's App client wrote
// GitHub's Retry-After to the App's ledger as GitHub gave it; here the listener's sweep forwards
// the same answer, a five-hour Retry-After, to Dispatch (redeliveryAuthority), which acknowledges
// it, so the bucket owes Dispatch nothing after it, and the App's ledger must then hold what main's
// client recorded. Fails if Dispatch records less than GitHub gave while the listener clears the
// limit it owed, as a two-hour cap did, which let Dispatch's App calls reach GitHub inside the limit.
func TestAForwardedAppLimitHoldsDispatchAsLongAsMainsSweepRecordedIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const retryAfter = 5 * time.Hour
	onMain := newHandoff(t, "")
	onMain.limitApp(retryAfter)
	mainHeld, found, err := onMain.limits.InForce(ctx, githubapp.AppScope)
	if err != nil || !found || mainHeld.Wait <= retryAfter-time.Minute {
		t.Fatalf("UNKNOWN: main's App client left the App's ledger holding %+v (present %t, %v) after a five-hour limit", mainHeld, found, err)
	}

	h := newHandoff(t, "")
	authority := redeliveryAuthority{hook: h.hook, limits: h.limits, attempts: githubreads.NewAttempts(h.pool)}
	stop, err := bus.ServeDispatchRedelivery(ctx, connectSettingsBus(t, h.natsURL), authority.handle)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	h.listener.Dispatch = connectSettingsBus(t, h.natsURL)
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {strconv.Itoa(int(retryAfter.Seconds()))}})
	report, listings, _ := h.sweep()
	h.webhook.Limit(http.MethodGet, 0, nil)
	if report.RateLimitedUntil.IsZero() || listings != 1 {
		t.Fatalf("UNKNOWN: the listener's sweep returned %+v after %d GETs, want one limited GET", report, listings)
	}
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch the App limits %v: Dispatch did not acknowledge the forward", owed)
	}
	held, found, err := h.limits.InForce(ctx, githubapp.AppScope)
	if err != nil || !found || held.Cause != mainHeld.Cause || held.Wait <= mainHeld.Wait-time.Minute || held.Wait > retryAfter+redeliver.StatedEndMargin {
		t.Fatalf("after the acknowledged forward the App's ledger holds %+v (present %t, %v), want what main's sweep recorded, %s of %s",
			held, found, err, mainHeld.Wait.Round(time.Second), mainHeld.Cause)
	}
}

// A listener's clock need not agree with Dispatch's. The App hold a sweep forwards lasts its Wait on
// Dispatch's clock, even when its Until is already past there, and a Wait that ran out on the
// sweep's clock holds nothing, even when its Until is still ahead on Dispatch's.
func TestAForwardedAppHoldLastsItsWaitOnDispatchsClock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		until time.Time
		wait  time.Duration
		held  bool
	}{
		{"a listener clock an hour behind", time.Now().Add(-time.Hour), 10 * time.Minute, true},
		{"a limit that ended on the listener's clock", time.Now().Add(10 * time.Minute), -time.Second, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			limits := ratelimit.New(storetest.Open(t).Pool)
			const hook = "skewed-hold-test"
			authority := redeliveryAuthority{hook: hook, limits: limits}
			request := bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryHold, Hook: hook, Until: row.until, Wait: row.wait}
			if _, err := authority.handle(ctx, request); err != nil {
				t.Fatal(err)
			}
			held, found, err := limits.InForce(ctx, githubapp.AppScope)
			if err != nil || found != row.held || found && (held.Wait <= 9*time.Minute || held.Wait > row.wait || held.Cause != githubrate.CauseSecondaryLimit) {
				t.Fatalf("the forwarded App hold = %+v, present=%t, err=%v; want present %t, for the %s Wait on Dispatch's clock", held, found, err, row.held, row.wait)
			}
		})
	}
}

// A sweep that GitHub limits owes Dispatch the App's limit until Dispatch acknowledges its forward.
// When Dispatch ran the sweep, it stored that limit in the App's ledger at the refusal, so its own
// App calls held. Here the forward fails and no sweep runs again: the carry stores the limit in the
// ledger from the bucket and clears it there, and Dispatch's own App call then sends GitHub nothing.
func TestTheCarryStoresAnAppLimitTheSweepCouldNotForward(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	stop, err := bus.ServeDispatchRedelivery(ctx, connectSettingsBus(t, h.natsURL), func(_ context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		if request.Operation == bus.RedeliveryHold {
			return bus.DispatchRedeliveryAnswer{}, errors.New("the App's ledger is unavailable")
		}
		return bus.DispatchRedeliveryAnswer{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	h.listener.Dispatch = connectSettingsBus(t, h.natsURL)
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	report, listings, _ := h.sweep()
	h.webhook.Limit(http.MethodGet, 0, nil)
	if report.RateLimitedUntil.IsZero() || listings != 1 {
		t.Fatalf("UNKNOWN: the sweep returned %+v after %d GETs, want one limited GET", report, listings)
	}
	if _, found, err := h.limits.InForce(ctx, githubapp.AppScope); err != nil || found {
		t.Fatalf("UNKNOWN: the App's ledger holds a limit (%t, %v) before the carry: the forward was not refused", found, err)
	}
	if owed := h.owedAppLimits(); len(owed) != 1 {
		t.Fatalf("UNKNOWN: the bucket owes Dispatch the App limits %v, want the one GitHub answered", owed)
	}
	h.carryOnce()
	held, found, err := h.limits.InForce(ctx, githubapp.AppScope)
	if err != nil || !found || held.Cause != githubrate.CauseSecondaryLimit || held.Wait <= 9*time.Minute || held.Wait > 10*time.Minute+redeliver.StatedEndMargin {
		t.Fatalf("after the carry the App's ledger holds %+v (present %t, err %v), want GitHub's ten-minute secondary limit", held, found, err)
	}
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Errorf("after the carry the bucket still owes Dispatch the App limits %v", owed)
	}
	listed := h.webhook.Listings()
	if _, err := h.app.DeliveryPage(ctx, ""); err == nil || h.webhook.Listings() != listed {
		t.Errorf("Dispatch's App call answered %v after %d more GETs, want the held limit and none", err, h.webhook.Listings()-listed)
	}
}

// owedAppLimits reads the App limits the bucket's hold owes Dispatch.
func (h *handoff) owedAppLimits() []string {
	h.t.Helper()
	key := "hold"
	if h.hook != "" {
		key = h.hook + ".hold"
	}
	entry, err := h.state.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return nil
	}
	if err != nil {
		h.t.Fatalf("read the bucket's %s: %v", key, err)
	}
	var stored struct {
		Dispatch map[string]time.Time `json:"dispatch"`
	}
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		h.t.Fatalf("decode the bucket's %s (%q): %v", key, entry.Value(), err)
	}
	return slices.Sorted(maps.Keys(stored.Dispatch))
}

// owedAppLimit reads when the listener's sweep met the App limit of cause that the bucket's hold
// owes Dispatch, and its end, both on the sweep's clock.
func (h *handoff) owedAppLimit(cause githubrate.Cause) (start, until time.Time) {
	h.t.Helper()
	key := "hold"
	if h.hook != "" {
		key = h.hook + ".hold"
	}
	entry, err := h.state.Get(key)
	if err != nil {
		h.t.Fatalf("read the bucket's %s: %v", key, err)
	}
	var stored struct {
		Dispatch   map[githubrate.Cause]time.Time `json:"dispatch"`
		DispatchAt map[githubrate.Cause]time.Time `json:"dispatch_at"`
	}
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		h.t.Fatalf("decode the bucket's %s (%q): %v", key, entry.Value(), err)
	}
	start, until = stored.DispatchAt[cause], stored.Dispatch[cause]
	if start.IsZero() || until.IsZero() {
		h.t.Fatalf("UNKNOWN: the bucket's %s owes Dispatch no %s limit with a start (%q)", key, cause, entry.Value())
	}
	return start, until
}

const handoffClientID = "Iv1.handoff"

type handoff struct {
	t        *testing.T
	pool     *store.Pool
	limits   *ratelimit.Store
	state    bus.KeyValue
	carry    *holdCarry
	webhook  *githubtest.Webhook
	clock    *clocktest.Fake
	listener *redeliver.Sweeper
	app      *githubapp.Client
	hook     string
	natsURL  string
	pem      string
}

func newHandoff(t *testing.T, hook string) *handoff {
	t.Helper()
	database := storetest.Open(t)
	limits := ratelimit.New(database.Pool)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := redeliver.OpenState(t.Context(), conn, js, 1)
	if err != nil {
		t.Fatalf("open the redelivery bucket as the listener's sweep does: %v", err)
	}
	key, pemText := githubtest.Key(t)
	webhook := githubtest.NewWebhook(t, &key.PublicKey, handoffClientID, nil)
	fake := clocktest.New(time.Now().UTC().Truncate(time.Second))
	webhook.SetClock(fake.Now)
	app := &auth.AppConfig{ClientID: handoffClientID, PEM: pemText}
	listenerApp, err := githubapp.New(app, webhook.URL(), githubapptest.WithRateLimitClock(clocktest.WithNow(clock.Real(), fake.Now)))
	if err != nil {
		t.Fatalf("the listener's App client: %v", err)
	}
	dispatchApp, err := githubapp.New(app, webhook.URL(), githubapp.WithLimits(limits))
	if err != nil {
		t.Fatalf("Dispatch's App client: %v", err)
	}
	// The carry reports each App limit it records, as the server's does (startup_github_loops.go), so
	// it clears the limit from the bucket (redeliver.CarryAppHolds).
	carry := newHoldCarry(connectSettingsBus(t, url), limits, hook)
	carry.report = func(limitstate.Limit) {}
	h := &handoff{
		t: t, pool: database.Pool, limits: limits, state: state, webhook: webhook, clock: fake, app: dispatchApp, hook: hook, natsURL: url, pem: pemText,
		carry: carry,
		listener: &redeliver.Sweeper{
			GitHub: listenerApp, Hook: hook, Clock: fake, Logger: slog.New(slog.NewTextHandler(t.Output(), nil)),
			Open: func(context.Context) (bus.KeyValue, error) { return state, nil },
		},
	}
	webhook.Record(githubtest.Attempt{GUID: "guid-held", Event: "check_run", Payload: []byte(`{}`)}, "completed", 7,
		http.StatusServiceUnavailable, fake.Now().Add(-time.Minute))
	return h
}

func (h *handoff) carryOnce() {
	h.t.Helper()
	if err := h.carry.carry(h.t.Context()); err != nil {
		h.t.Fatalf("carry the hold: %v", err)
	}
}

func (h *handoff) sweep() (report redeliver.Report, listings, redeliveries int) {
	h.t.Helper()
	listed, requested := h.webhook.Listings(), len(h.webhook.Requests())
	report, err := h.listener.Sweep(context.Background())
	if err != nil {
		h.t.Fatalf("the listener's sweep at %s: %v", h.clock.Now().Format(time.RFC3339Nano), err)
	}
	return report, h.webhook.Listings() - listed, len(h.webhook.Requests()) - requested
}

func (h *handoff) bucketHold() redeliver.Hold {
	h.t.Helper()
	key := "hold"
	if h.hook != "" {
		key = h.hook + ".hold"
	}
	entry, err := h.state.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return redeliver.Hold{}
	}
	if err != nil {
		h.t.Fatalf("read the bucket's %s: %v", key, err)
	}
	var stored struct {
		Until    time.Time            `json:"until"`
		Strikes  int                  `json:"strikes"`
		StruckAt time.Time            `json:"struck_at"`
		Owed     map[string]time.Time `json:"owed"`
	}
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		h.t.Fatalf("decode the bucket's %s (%q): %v", key, entry.Value(), err)
	}
	return redeliver.Hold(stored)
}

func (h *handoff) row(scope string) (ratelimit.Row, bool) {
	h.t.Helper()
	limit, found, err := h.limits.Get(h.t.Context(), scope)
	if err != nil {
		h.t.Fatalf("read the GitHub rate limit of %s: %v", scope, err)
	}
	return limit, found
}

func (h *handoff) strike(scope string, wait time.Duration) {
	h.t.Helper()
	if _, err := h.limits.Strike(h.t.Context(), scope, wait, githubrate.CauseOwnBackoff); err != nil {
		h.t.Fatalf("strike %s: %v", scope, err)
	}
}

func (h *handoff) limitApp(wait time.Duration) {
	h.t.Helper()
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {strconv.Itoa(int(wait.Seconds()))}})
	defer h.webhook.Limit(http.MethodGet, 0, nil)
	if _, err := h.app.DeliveryPage(h.t.Context(), ""); err == nil {
		h.t.Fatal("Dispatch's App client met no limit")
	} else if _, limited := githubapp.AsRateLimit(err); !limited {
		h.t.Fatalf("Dispatch's App client: %v, want GitHub's limit", err)
	}
}

func (h *handoff) age(scope string, d time.Duration) {
	h.t.Helper()
	tag, err := h.pool.Exec(h.t.Context(), `
		update github_rate_limits
		set until = until - make_interval(secs => $2), struck_at = struck_at - make_interval(secs => $2),
			updated_at = updated_at - make_interval(secs => $2)
		where scope = $1
	`, scope, d.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		h.t.Fatalf("age the row of %s by %s: %d rows, %v", scope, d, tag.RowsAffected(), err)
	}
}

func (h *handoff) earlierDispatchHeld() (limitstate.Limit, bool) {
	h.t.Helper()
	limit, found, err := h.limits.InForce(h.t.Context(), ratelimit.RedeliveryScope(h.hook), githubapp.AppScope, githubapp.AppScope)
	if err != nil {
		h.t.Fatalf("read the earlier Dispatch's limits: %v", err)
	}
	return limit, found
}

// An earlier Dispatch's rate limit holds the listener's sweep after the handoff. That build held
// its sweep by the ledger: its own doubling backoff, here the third strike of a run, four minutes,
// and the App's limit its App client recorded at GitHub's limited answer, here a minute. Once this
// release's Dispatch has carried them (holdCarry), the bucket holds the later of the two with that
// run's strikes, and the listener's sweep sends GitHub nothing before it, a millisecond before it
// included, and asks for the failed delivery at it. Its running loop starts a sweep at most
// redeliver.Interval after the one before (redeliver.Sweeper.Run), so it resumes within two minutes
// of the deadline. The App's limit alone holds the sweep too: the listener signs as the App, whose
// limit GitHub answers every call of with.
func TestAnEarlierDispatchsRateLimitHoldsTheListenersSweepAfterTheHandoff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		meet  func(h *handoff)
		scope string
	}{
		{"the earlier sweep's own backoff, longer than the App's limit", func(h *handoff) {
			h.limitApp(time.Minute)
			for range 3 {
				h.strike(ratelimit.RedeliveryScope(""), time.Minute)
			}
		}, ratelimit.RedeliveryScope("")},
		{"the App's limit alone", func(h *handoff) { h.limitApp(10 * time.Minute) }, githubapp.AppScope},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHandoff(t, "")
			row.meet(h)
			deadline, found := h.row(row.scope)
			if !found {
				t.Fatalf("the ledger holds no limit of %s", row.scope)
			}
			h.carryOnce()
			if held := h.bucketHold(); !held.Until.Equal(deadline.Until) || held.Strikes != deadline.Strikes || !held.StruckAt.Equal(deadline.StruckAt) {
				t.Fatalf("after the handoff the bucket holds %+v, want the ledger's limit of %s: until %s, %d strikes, struck at %s",
					held, row.scope, deadline.Until.Format(time.RFC3339Nano), deadline.Strikes, deadline.StruckAt.Format(time.RFC3339Nano))
			}
			for _, at := range []time.Time{h.clock.Now(), deadline.Until.Add(-time.Millisecond)} {
				h.clock.Set(at)
				report, listings, redeliveries := h.sweep()
				if listings != 0 || redeliveries != 0 {
					t.Fatalf("the listener's sweep at %s, before the carried deadline %s, sent GitHub %d listing and %d redelivery requests, want none",
						at.Format(time.RFC3339Nano), deadline.Until.Format(time.RFC3339Nano), listings, redeliveries)
				}
				if !report.RateLimitedUntil.Equal(deadline.Until) {
					t.Fatalf("the listener's sweep at %s reported a limit until %s, want the carried %s",
						at.Format(time.RFC3339Nano), report.RateLimitedUntil.Format(time.RFC3339Nano), deadline.Until.Format(time.RFC3339Nano))
				}
			}
			h.clock.Set(deadline.Until)
			if _, listings, redeliveries := h.sweep(); listings == 0 || redeliveries != 1 {
				t.Fatalf("the listener's sweep at the deadline %s sent %d listing and %d redelivery requests, want its listing and the failed delivery asked for",
					deadline.Until.Format(time.RFC3339Nano), listings, redeliveries)
			}
		})
	}
}

// The listener's rate limit holds an earlier Dispatch after a rollback. The listener's sweep meets
// GitHub's limit, which asks ten minutes, and holds every sweep in its bucket; this release's
// Dispatch carries the hold into the ledger (holdCarry), where a Dispatch rolled back to a build
// that ran the sweep itself reads it before every request (earlierDispatchHeld). That build sends
// GitHub nothing until the deadline, five seconds before it included, by the database's clock, and
// is clear at it; its loop sweeps at most two minutes apart, so it resumes within two minutes of
// the deadline. The hold is carried into the backoff's scope alone: the App's own scope holds
// nothing, so no other call of Dispatch's as the App waits for it, and a hook's hold goes to that
// hook's scope alone. The carried strike continues the run: the ledger held a run of five strikes
// three hours old that the earlier build's last sweep had not cleared, and that build's next limit
// after the deadline is the carried run's second strike, two minutes, and neither a run of six
// (32 minutes) nor a new run (one minute).
func TestTheListenersRateLimitHoldsAnEarlierDispatchAfterARollback(t *testing.T) {
	t.Parallel()
	hooks := []string{"", "app-5341240"}
	for i, hook := range hooks {
		t.Run("hook "+strconv.Quote(hook), func(t *testing.T) {
			t.Parallel()
			scope, other := ratelimit.RedeliveryScope(hook), ratelimit.RedeliveryScope(hooks[1-i])
			h := newHandoff(t, hook)
			for range 5 {
				h.strike(scope, 0)
			}
			h.age(scope, 3*time.Hour)
			h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
			if report, listings, _ := h.sweep(); listings != 1 || report.RateLimitedUntil.IsZero() {
				t.Fatalf("the listener's sweep sent %d listings and reported %+v, want one listing GitHub limited", listings, report)
			}
			h.webhook.Limit(http.MethodGet, 0, nil)
			hold := h.bucketHold()
			if want := h.clock.Now().Add(10 * time.Minute); !hold.Until.Equal(want) || hold.Strikes != 1 {
				t.Fatalf("the listener's limit held %+v, want its first strike until %s", hold, want.Format(time.RFC3339Nano))
			}

			h.carryOnce()
			if carried, _ := h.row(scope); !carried.Until.Equal(hold.Until) || carried.Strikes != hold.Strikes || !carried.StruckAt.Equal(hold.StruckAt) {
				t.Fatalf("after the handoff the ledger's %s holds until %s, %d strikes, struck at %s; want the bucket's %+v",
					scope, carried.Until.Format(time.RFC3339Nano), carried.Strikes, carried.StruckAt.Format(time.RFC3339Nano), hold)
			}
			if app, found := h.row(githubapp.AppScope); found {
				t.Fatalf("the handoff wrote the App's scope, until %s: it holds Dispatch's other calls as the App", app.Until.Format(time.RFC3339Nano))
			}
			if wrong, found := h.row(other); found {
				t.Fatalf("the handoff of hook %q wrote %s, until %s", hook, other, wrong.Until.Format(time.RFC3339Nano))
			}
			limit, held := h.earlierDispatchHeld()
			if !held || !limit.Until.Equal(hold.Until) {
				t.Fatalf("the earlier Dispatch's read after the handoff: held %v until %s, want held until %s",
					held, limit.Until.Format(time.RFC3339Nano), hold.Until.Format(time.RFC3339Nano))
			}
			h.age(scope, limit.Wait-5*time.Second)
			if _, held := h.earlierDispatchHeld(); !held {
				t.Fatal("five seconds before the deadline the earlier Dispatch is clear to ask GitHub")
			}
			h.age(scope, 5*time.Second)
			if limit, held := h.earlierDispatchHeld(); held {
				t.Fatalf("at the deadline the earlier Dispatch is still held, until %s", limit.Until.Format(time.RFC3339Nano))
			}

			strike, err := h.limits.Strike(t.Context(), scope, 0, githubrate.CauseOwnBackoff)
			if err != nil {
				t.Fatalf("the earlier Dispatch's next strike: %v", err)
			}
			if next, _ := h.row(scope); next.Strikes != 2 || strike.Wait < 2*time.Minute-5*time.Second || strike.Wait > 2*time.Minute+5*time.Second {
				t.Fatalf("the earlier Dispatch's next limit is strike %d, held %s; want the carried run's second, about two minutes", next.Strikes, strike.Wait)
			}
		})
	}
}

// A deadline already past holds nothing after a handoff, either way. The ledger holds the earlier
// sweep's backoff and an App limit that each ended a minute ago: the backoff ended less than
// ratelimit.StrikeReset ago, so the carry gives the bucket that ended hold, its until and strikes
// as they were, which holds no sweep, and the App limit, which ended, adds nothing; the next strike
// keeps the run where its last strike is within that hour (redeliver's hold.struck, the ledger's
// Strike). A backoff that ended more than that hour ago carries nothing. The bucket holds a hold
// of the listener's that ended a minute ago, which no sweep has cleared yet, and the carry writes
// nothing of it into the ledger.
func TestAHandoffCarriesNoDeadlineAlreadyPast(t *testing.T) {
	t.Parallel()
	t.Run("from the ledger", func(t *testing.T) {
		t.Parallel()
		h := newHandoff(t, "")
		scope := ratelimit.RedeliveryScope("")
		h.strike(scope, time.Minute)
		h.limitApp(time.Minute)
		h.age(scope, 2*time.Minute)
		h.age(githubapp.AppScope, 2*time.Minute)
		ended, _ := h.row(scope)
		h.carryOnce()
		held := h.bucketHold()
		if !held.Until.Equal(ended.Until) || held.Strikes != ended.Strikes {
			t.Fatalf("the handoff carried %+v into the bucket, want the ended backoff until %s with its %d strikes, as it was",
				held, ended.Until.Format(time.RFC3339Nano), ended.Strikes)
		}
		if !held.Until.Before(time.Now()) {
			t.Fatalf("the handoff carried a hold until %s, which has not passed, from limits that had ended", held.Until.Format(time.RFC3339Nano))
		}
	})
	t.Run("from the ledger, a run that ended over an hour ago", func(t *testing.T) {
		t.Parallel()
		h := newHandoff(t, "")
		h.strike(ratelimit.RedeliveryScope(""), time.Minute)
		h.limitApp(time.Minute)
		h.age(ratelimit.RedeliveryScope(""), ratelimit.StrikeReset+2*time.Minute)
		h.age(githubapp.AppScope, ratelimit.StrikeReset+2*time.Minute)
		h.carryOnce()
		if held := h.bucketHold(); !held.Until.IsZero() {
			t.Fatalf("the handoff carried %+v into the bucket from a run that ended more than an hour ago", held)
		}
	})
	t.Run("from the bucket", func(t *testing.T) {
		t.Parallel()
		h := newHandoff(t, "")
		ended := time.Now().Add(-time.Minute)
		if _, _, err := redeliver.CarryHold(t.Context(), h.state, "", redeliver.Hold{Until: ended, Strikes: 2, StruckAt: ended.Add(-2 * time.Minute)}); err != nil {
			t.Fatalf("write the listener's ended hold: %v", err)
		}
		h.carryOnce()
		if limit, found := h.row(ratelimit.RedeliveryScope("")); found {
			t.Fatalf("the handoff carried a hold that had ended into the ledger, until %s", limit.Until.Format(time.RFC3339Nano))
		}
	})
}

// A carry shortens no hold. The listener's sweep holds ten minutes on GitHub's answer, and then a
// call of Dispatch's as the App meets a limit of a minute, which its client records in the ledger.
// After the handoff the bucket still holds the ten minutes, so the listener's sweep sends GitHub
// nothing a second past the App's minute, and the ledger's backoff holds the ten minutes too.
func TestAHandoffShortensNoHold(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	h.sweep()
	h.webhook.Limit(http.MethodGet, 0, nil)
	hold := h.bucketHold()
	h.limitApp(time.Minute)
	app, _ := h.row(githubapp.AppScope)
	h.carryOnce()
	if held := h.bucketHold(); !held.Until.Equal(hold.Until) {
		t.Fatalf("after the handoff the bucket holds until %s, want the listener's %s", held.Until.Format(time.RFC3339Nano), hold.Until.Format(time.RFC3339Nano))
	}
	h.clock.Set(app.Until.Add(time.Second))
	if _, listings, redeliveries := h.sweep(); listings != 0 || redeliveries != 0 {
		t.Fatalf("the listener's sweep a second past the App's limit sent %d listing and %d redelivery requests, want none before %s",
			listings, redeliveries, hold.Until.Format(time.RFC3339Nano))
	}
	if backoff, _ := h.row(ratelimit.RedeliveryScope("")); !backoff.Until.Equal(hold.Until) {
		t.Fatalf("after the handoff the ledger's backoff holds until %s, want the listener's %s", backoff.Until.Format(time.RFC3339Nano), hold.Until.Format(time.RFC3339Nano))
	}
}

// A deployment no sweep has run in has no redelivery bucket. The handoff then has nothing to carry
// into or out of, and answers no error, so a process logs nothing at each pass; and it makes no
// bucket, which only the listener's sweep makes (redeliver.OpenState).
func TestAHandoffWithNoBucketCarriesNothingAndMakesNone(t *testing.T) {
	t.Parallel()
	limits := ratelimit.New(storetest.Open(t).Pool)
	if _, err := limits.Strike(t.Context(), ratelimit.RedeliveryScope(""), time.Minute, githubrate.CauseOwnBackoff); err != nil {
		t.Fatalf("strike: %v", err)
	}
	_, url := testnats.Start(t)
	client := connectSettingsBus(t, url)
	if err := newHoldCarry(client, limits, "").carry(t.Context()); err != nil {
		t.Fatalf("the handoff with no bucket: %v, want no error", err)
	}
	if _, err := bus.OpenKeyValue(t.Context(), client.ConnectedConn(), client.JS(), bus.WebhookRedeliveryBucket); !bus.BucketMissing(err) {
		t.Fatalf("open the redelivery bucket after the handoff: %v, want it missing", err)
	}
}

// A pass of the running loop (holdCarry.pass) logs a carry it could not make: at INFO while the
// process has no NATS connection, as at boot before its first one, and at WARN for any other
// failure, which says the two sweeps may not hold each other; a pass a shutdown cut short logs
// nothing. Each pass is due again holdCarryInterval on.
func TestAHoldCarryPassLogsTheCarryItCouldNotMake(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		open     error
		shutdown bool
		want     []slog.Level
	}{
		{"no NATS connection", errNATSNotConnected, false, []slog.Level{slog.LevelInfo}},
		{"a refused open", errors.New(`bus: NATS denied the publish to "$JS.API.STREAM.INFO.KV_envoy_webhook_redelivery"`), false, []slog.Level{slog.LevelWarn}},
		{"a shutdown", context.Canceled, true, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			log := &logtest.Recorder{}
			carry := &holdCarry{logger: slog.New(log), open: func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, row.open }}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.shutdown {
				cancel()
			}
			before := time.Now()
			next := carry.pass(ctx)
			if next.Before(before.Add(holdCarryInterval)) || next.After(time.Now().Add(holdCarryInterval)) {
				t.Errorf("the pass is due again at %s, want %s after it", next.Format(time.RFC3339Nano), holdCarryInterval)
			}
			var got []slog.Level
			for _, record := range log.Records() {
				got = append(got, record.Level)
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("the pass logged at %v, want %v: %v", got, row.want, log.Records())
			}
		})
	}
}

// The carry continues a run of strikes whose hold has ended less than ratelimit.StrikeReset ago,
// and the next strike keeps the run where its last strike is within that hour, the rule both
// sides' strikes follow (redeliver's hold.struck, the ledger's Strike), so a limit the listener
// meets soon after doubles the earlier sweep's run rather than starting at one minute. The hold it
// carries is the ended one, so it holds no sweep back: a hold whose until has passed stops no
// request (redeliver's limitHeld), and the carry never moves that until forward. Here the earlier
// Dispatch's sweep met three limits, so its last hold was four minutes, and that hold ended six
// minutes ago; after the carry the bucket's hold is that ended one with its three strikes, the
// ledger's row is not moved forward, a sweep sends its listing, and the limit GitHub answers it
// with, a wait of one second, makes the run's fourth strike, eight minutes.
func TestTheCarryContinuesARunOfStrikesWhoseHoldEndedLessThanAnHourAgo(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	scope := ratelimit.RedeliveryScope(h.hook)
	for range 3 {
		h.strike(scope, 0)
	}
	limit, _ := h.row(scope)
	h.age(scope, time.Until(limit.Until)+6*time.Minute)
	ended, _ := h.row(scope)
	h.carryOnce()
	carried := h.bucketHold()
	if !carried.Until.Equal(ended.Until) || carried.Strikes != 3 {
		t.Fatalf("after the carry the listener's hold is %+v, want the ended hold until %s with its three strikes: the carry moves no deadline forward",
			carried, ended.Until.Format(time.RFC3339Nano))
	}
	if !carried.Until.Before(time.Now()) {
		t.Fatalf("the carried hold ends %s, which has not passed: an ended hold carried as one in force would hold the listener's sweep again", carried.Until.Format(time.RFC3339Nano))
	}
	if after, found := h.row(scope); !found || !after.Until.Equal(ended.Until) {
		t.Fatalf("after the carry the earlier sweep's backoff is %+v (found %v), want the ended row until %s unmoved", after, found, ended.Until.Format(time.RFC3339Nano))
	}
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"1"}})
	if _, listings, _ := h.sweep(); listings != 1 {
		t.Fatalf("the listener's sweep sent %d listings, want the one GitHub limited: the carried hold held it back", listings)
	}
	hold := h.bucketHold()
	if hold.Strikes != 4 || hold.Until.Sub(hold.StruckAt) < 8*time.Minute {
		t.Fatalf("the listener's hold after its limit is %+v, a %s hold of strike %d; want the earlier run's fourth strike, eight minutes",
			hold, hold.Until.Sub(hold.StruckAt), hold.Strikes)
	}
}

// listenerHoldAwaitingForwarding has the listener's sweep meet GitHub's ten-minute secondary App
// limit while Dispatch's hold service refuses the forward, so the limit waits in the bucket's hold
// for Dispatch, and the App's ledger in the database holds nothing.
func (h *handoff) listenerHoldAwaitingForwarding() {
	h.t.Helper()
	h.listenerLimitAwaitingForwarding("600")
}

// listenerLimitAwaitingForwarding is listenerHoldAwaitingForwarding for a secondary App limit whose
// Retry-After is retryAfter, in seconds.
func (h *handoff) listenerLimitAwaitingForwarding(retryAfter string) {
	h.t.Helper()
	h.listenerLimitAwaitingForwardingWith(http.Header{"Retry-After": {retryAfter}})
}

// listenerLimitAwaitingForwardingWith is listenerLimitAwaitingForwarding for a refusal with header:
// a Date set there is GitHub's, in place of the one the test's server writes.
func (h *handoff) listenerLimitAwaitingForwardingWith(header http.Header) {
	h.t.Helper()
	h.listenerLimitMetWith(header)
	if _, found, err := h.limits.InForce(h.t.Context(), githubapp.AppScope); err != nil || found {
		h.t.Fatalf("UNKNOWN: the App's ledger holds a limit (%t, %v) before Dispatch read the bucket: the forward was not refused", found, err)
	}
	if owed := h.owedAppLimits(); len(owed) != 1 {
		h.t.Fatalf("UNKNOWN: the bucket owes Dispatch the App limits %v, want the one GitHub answered", owed)
	}
}

// listenerLimitMetWith has the listener's sweep meet the App limit GitHub refuses it with, under
// header, while Dispatch's hold service refuses the forward, so the limit waits in the bucket's
// hold for Dispatch. It checks only the sweep's one limited GET, so a Dispatch process that
// watches the hold may carry the limit as it lands.
func (h *handoff) listenerLimitMetWith(header http.Header) {
	h.t.Helper()
	stop, err := bus.ServeDispatchRedelivery(h.t.Context(), connectSettingsBus(h.t, h.natsURL), func(_ context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		if request.Operation == bus.RedeliveryHold {
			return bus.DispatchRedeliveryAnswer{}, errors.New("Dispatch's hold service is down")
		}
		return bus.DispatchRedeliveryAnswer{}, nil
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(stop)
	h.listener.Dispatch = connectSettingsBus(h.t, h.natsURL)
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, header)
	report, listings, _ := h.sweep()
	h.webhook.Limit(http.MethodGet, 0, nil)
	if report.RateLimitedUntil.IsZero() || listings != 1 {
		h.t.Fatalf("UNKNOWN: the sweep returned %+v after %d GETs, want one limited GET", report, listings)
	}
}

// appJWTGitHub answers the App calls of a repository token, the installation lookup, the
// installation's grant and the mint, and counts every request it gets.
type appJWTGitHub struct {
	url      string
	requests atomic.Int64
}

func newAppJWTGitHub(t *testing.T) *appJWTGitHub {
	t.Helper()
	g := &appJWTGitHub{}
	installation := `{"id":7,"account":{"login":"acme","type":"Organization"},"repository_selection":"all","suspended_at":null,` +
		`"permissions":{"actions":"read","checks":"read","contents":"read","metadata":"read","pull_requests":"read","statuses":"read"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/repos/acme/widgets/installation" || r.URL.Path == "/app/installations/7"):
			_, _ = w.Write([]byte(installation))
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_handoff","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) +
				`","permissions":{"actions":"read","checks":"read","contents":"read","metadata":"read","pull_requests":"read","statuses":"read"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	g.url = server.URL
	return g
}

func (h *handoff) dispatchClient(base string, holds githubapp.AppHolds) *githubapp.Client {
	h.t.Helper()
	client, err := githubapp.New(&auth.AppConfig{ClientID: handoffClientID, PEM: h.pem}, base, githubapp.WithLimits(h.limits), githubapp.WithAppHolds(holds))
	if err != nil || client == nil {
		h.t.Fatalf("Dispatch's App client: %v, %v", client, err)
	}
	return client
}

// currentAppHolds is a Dispatch process's App holds over its own NATS connection, which report
// what they record with report, once their watch of the listener's hold is current (awaitCurrent),
// so that they have carried what the hold owes.
func (h *handoff) currentAppHolds(report func(limitstate.Limit)) *listenerAppHolds {
	h.t.Helper()
	holds := newProcessAppHolds(connectSettingsBus(h.t, h.natsURL), h.limits, h.hook, report)
	holds.watch(h.t.Context())
	awaitCurrent(h.t, holds)
	return holds
}

// awaitCurrent waits until holds' watch of the listener's hold is current
// (listenerAppHolds.current).
func awaitCurrent(t *testing.T, holds *listenerAppHolds) {
	t.Helper()
	testwait.Until(t, "the App holds' watch of the listener's hold to be current", func() (struct{}, bool) {
		return struct{}{}, holds.current()
	})
}

// D1: main's Dispatch ran the sweep and wrote the App limit GitHub answered it to the shared limits
// before the sweep's refusal returned, so each of Dispatch's other App calls held at once. Here the
// listener's sweep meets the limit while Dispatch's hold service is down, so the limit waits in the
// bucket; Dispatch's App calls, an App call of the deliveries listing and the App calls of a
// repository token, must hold for it, which the process's watch of the hold carries, and send
// GitHub nothing. Fails at 7fd6caff, whose Dispatch reads only the database before an App call, and
// with the control that drops the read (controls/d1.patch).
func TestADispatchAppCallSendsNothingWhileAListenerHoldAwaitsForwarding(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.listenerHoldAwaitingForwarding()
	// The holds report what they record, as the server's do (startup_services.go), so they clear it.
	holds := h.currentAppHolds(func(limitstate.Limit) {}).read
	listed := h.webhook.Listings()
	if _, err := h.dispatchClient(h.webhook.URL(), holds).DeliveryPage(ctx, ""); err == nil || h.webhook.Listings() != listed {
		t.Fatalf("Dispatch's App call answered %v after %d GETs, want the listener's held limit and none", err, h.webhook.Listings()-listed)
	}
	github := newAppJWTGitHub(t)
	if _, err := h.dispatchClient(github.url, holds).RepositoryToken(ctx, "acme", "widgets"); err == nil || github.requests.Load() != 0 {
		t.Fatalf("Dispatch's repository token answered %v after %d App calls, want the listener's held limit and none", err, github.requests.Load())
	}
	held, found, err := h.limits.InForce(ctx, githubapp.AppScope)
	if err != nil || !found || held.Cause != githubrate.CauseSecondaryLimit || held.Wait <= 9*time.Minute || held.Wait > 10*time.Minute+redeliver.StatedEndMargin {
		t.Errorf("the App's ledger holds %+v (present %t, err %v), want the listener's ten-minute secondary limit, recorded as main recorded it", held, found, err)
	}
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Errorf("the bucket still owes Dispatch the App limits %v after Dispatch read them", owed)
	}
}

// Fail-open: where Dispatch cannot read the bucket (its NATS is down) while the listener's App limit
// waits there, a Dispatch App call that GitHub accepts goes out as on main, and a repeat of it that
// the client's caches answer sends GitHub nothing: the repository's installation for
// installationsCacheTTL, ten minutes (githubapp's installations.go, the TTL caches that
// githubapp.New makes), and the token until tokenExpirySlack, five minutes, before it expires
// (githubapp's installation_tokens.go, read by Client.token). This shows the caches' reuse, not a
// bound on refused calls: TestAtMostOneAppCallIsRefusedWhileTheBucketCannotBeRead shows that bound.
func TestADispatchAppCallGoesOutWhileTheBucketCannotBeRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.listenerHoldAwaitingForwarding()
	down := newBucketAppHolds(func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, errNATSNotConnected }, h.limits, h.hook, nil)
	github := newAppJWTGitHub(t)
	client := h.dispatchClient(github.url, down.read)
	first, err := client.RepositoryToken(ctx, "acme", "widgets")
	sent := github.requests.Load()
	if err != nil || first == "" || sent == 0 {
		t.Fatalf("the first repository token answered %q, %v after %d App calls, want a token and its App calls sent", first, err, sent)
	}
	second, err := client.RepositoryToken(ctx, "acme", "widgets")
	if err != nil || second != first || github.requests.Load() != sent {
		t.Fatalf("the second repository token answered %q, %v after %d more App calls, want the cached token and none", second, err, github.requests.Load()-sent)
	}
	if owed := h.owedAppLimits(); len(owed) != 1 {
		t.Errorf("the bucket owes Dispatch the App limits %v, want the listener's one still owed", owed)
	}
}

// High 1: main's sweep wrote the App limit it met to the rate limits at the refusal, so
// ci-backfill --compare, which read them before each App call, held its App calls for it. Here the
// listener's sweep meets GitHub's ten-minute App limit while Dispatch's hold service is down, so
// the limit waits in the bucket and the rate limits hold nothing. The comparison's App client, with
// its App holds current, must answer the installation lookup held and send GitHub nothing; it must
// write nothing, so the App's row stays absent and the bucket still owes the limit. In the control
// row no listener limit waits, and the lookup goes to GitHub. Fails with the controls that drop
// the comparison's App holds (controls/fd1/fd1-h1-no-compare-holds.patch: the lookup goes out) and
// that let them record (controls/fd1/fd1-h1-compare-records.patch: the App's row is written).
func TestTheComparisonsAppCallsHoldForAListenerLimitAndWriteNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		held bool
	}{
		{name: "a listener limit awaits forwarding", held: true},
		{name: "control: no listener limit"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h := newHandoff(t, "")
			if row.held {
				h.listenerHoldAwaitingForwarding()
			}
			holds := newCompareAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook)
			holds.watch(ctx)
			awaitCurrent(t, holds)
			github := newAppJWTGitHub(t)
			client, err := newCompareClient(&auth.AppConfig{ClientID: handoffClientID, PEM: h.pem}, github.url, h.limits, holds.read,
				githubrate.NewCounter(), nil)
			if err != nil || client == nil {
				t.Fatalf("UNKNOWN: the comparison's App client: %v, %v", client, err)
			}
			_, err = client.RepositoryInstallation(ctx, "acme", "widgets")
			if !row.held {
				if err != nil || github.requests.Load() == 0 {
					t.Fatalf("with no listener limit the lookup answered %v after %d requests, want the installation from GitHub", err, github.requests.Load())
				}
				return
			}
			var held *githubapp.RateLimitError
			if !errors.As(err, &held) || !held.Held || github.requests.Load() != 0 {
				t.Fatalf("the comparison's lookup answered %v after %d requests, want the listener's limit held and none", err, github.requests.Load())
			}
			if limit, found, err := h.limits.InForce(ctx, githubapp.AppScope); err != nil || found {
				t.Fatalf("the App's ledger holds %+v (present %t, err %v) after the comparison, want nothing written", limit, found, err)
			}
			if owed := h.owedAppLimits(); len(owed) != 1 {
				t.Fatalf("the bucket owes Dispatch the App limits %v after the comparison, want the listener's one still owed", owed)
			}
		})
	}
}

// High 3: the comparison started the watch of the hold and made its first App call at once, so the
// call could go out blind before the watch carried a limit the hold owes: one App-JWT request that
// main's comparison, which read the listener's limit in the rate limits, did not send. Here the
// bucket opens late, and the test waits for nothing before the lookup: the comparison's first
// lookup must answer the listener's limit held and send GitHub nothing. Fails with the control
// that lets the first App call go before the watch's first pass
// (controls/compare/compare-first-call-blind.patch: the lookup goes to GitHub).
func TestTheComparisonsFirstAppCallWaitsForTheWatchsFirstPass(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.listenerHoldAwaitingForwarding()
	holds := newCompareAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook)
	// The bucket opens a second late, or at once after the lookup returns, so a first call that
	// does not wait for the watch's first pass goes out before the watch reads the hold.
	lookedUp := make(chan struct{})
	open := holds.open
	holds.open = func(ctx context.Context) (bus.KeyValue, error) {
		select {
		case <-lookedUp:
		case <-time.After(time.Second):
		}
		return open(ctx)
	}
	holds.watchFirst(ctx)
	github := newAppJWTGitHub(t)
	client, err := newCompareClient(&auth.AppConfig{ClientID: handoffClientID, PEM: h.pem}, github.url, h.limits, holds.read,
		githubrate.NewCounter(), nil)
	if err != nil || client == nil {
		close(lookedUp)
		t.Fatalf("UNKNOWN: the comparison's App client: %v, %v", client, err)
	}
	_, err = client.RepositoryInstallation(ctx, "acme", "widgets")
	close(lookedUp)
	var held *githubapp.RateLimitError
	if !errors.As(err, &held) || !held.Held || github.requests.Load() != 0 {
		t.Fatalf("the comparison's first lookup answered %v after %d requests, want the listener's limit held and none",
			err, github.requests.Load())
	}
	if owed := h.owedAppLimits(); len(owed) != 1 {
		t.Fatalf("the bucket owes Dispatch the App limits %v after the comparison, want the listener's one still owed", owed)
	}
}

// Item 4: main's Dispatch counted the calls of the sweep it ran on its GitHub rate counter under the
// caller kind webhook_redelivery (main's webhookSweeper gave the sweep's App client the counter).
// The listener's sweep reports its calls over NATS, and Dispatch's webhook redelivery service
// counts them there. Fails at 7fd6caff, whose sweep reports none, and with the control that drops
// the report (controls/item4.patch).
func TestTheListenersSweepCallsCountOnDispatchsGitHubCounter(t *testing.T) {
	t.Parallel()
	// The sweep asks GitHub to redeliver 281 failed deliveries: more calls than one report request
	// of bus.DispatchRedeliveryRequestBytes holds, so the listener reports them in several requests.
	// The listener's transport fails three POSTs as main's native receipts tell them apart: a network
	// timeout, a cancellation and a reset connection. Dispatch's counter must record each call once,
	// count each answered one under the App's JWT, and give each unanswered one the outcome main's
	// receipt gave it, replaying the calls with no request to GitHub. Fails with the control that
	// replays each unanswered call as one generic failure (controls/counter-generic-outcome.patch).
	sweep := startCountedSweep(t, map[int64]error{
		10: sweepCallTimeout{},
		20: context.Canceled,
		30: errors.New("the test reset the listener's connection to GitHub"),
	}, 0)
	// Dispatch records all the calls only once the sweep sends the last report request: until then
	// the report holds at least the call it took last.
	for deadline := time.Now().Add(30 * time.Second); sweep.recorded.Load() == 0 || sweep.recorded.Load() != sweep.faults.sent.Load(); {
		if time.Now().After(deadline) {
			t.Fatalf("Dispatch's counter recorded %d calls under webhook_redelivery after the listener's sweep sent %d, want each call",
				sweep.recorded.Load(), sweep.faults.sent.Load())
		}
		time.Sleep(50 * time.Millisecond)
	}
	sweep.cancel()
	<-sweep.done
	sent, answered := sweep.faults.sent.Load(), sweep.faults.answered.Load()
	if posts := sweep.faults.posts.Load(); posts < 30 || sent-answered != 3 {
		t.Fatalf("UNKNOWN: the sweep sent %d POSTs, %d of its %d requests unanswered, want at least 30 POSTs and the 3 the test failed",
			posts, sent-answered, sent)
	}
	if got := sweep.recorded.Load(); got != sent {
		t.Errorf("Dispatch's counter recorded %d calls under webhook_redelivery, want the %d the sweep sent", got, sent)
	}
	if got := int64(sweep.counter.AppJWT()[string(githubreads.WebhookRedelivery)]); got != answered {
		t.Errorf("Dispatch's counter counted %d App JWT calls under webhook_redelivery, want the %d GitHub answered", got, answered)
	}
	receipts := &sweep.receipts
	if receipts.attempts.Load() != sent || receipts.answers.Load() != answered {
		t.Errorf("Dispatch's native receipts hold %d attempts and %d answers, want the sweep's %d calls and %d answers",
			receipts.attempts.Load(), receipts.answers.Load(), sent, answered)
	}
	if receipts.timeout.Load() != 1 || receipts.canceled.Load() != 1 || receipts.transport.Load() != 1 || receipts.other.Load() != 0 {
		t.Errorf("Dispatch's native receipts hold %d timeout, %d canceled, %d transport and %d other unanswered calls, want one of each of the first three, as main's receipts",
			receipts.timeout.Load(), receipts.canceled.Load(), receipts.transport.Load(), receipts.other.Load())
	}
	if sweep.requests.Load() < 2 || sweep.carried.Load() != sent || sweep.unnamed.Load() != 0 || sweep.repeated.Load() != 0 {
		t.Errorf("the listener reported %d calls in %d requests, %d with no batch and %d repeating one, want the %d calls in at least 2 requests, each with a batch of its own",
			sweep.carried.Load(), sweep.requests.Load(), sweep.unnamed.Load(), sweep.repeated.Load(), sent)
	}
}

// A listener stopped while its sweep still asks GitHub leaves counted on Dispatch's GitHub rate
// counter each batch of calls it reported before it stopped, as main's counter had each call it
// counted as GitHub answered it. The count is exact per batch: the reports Dispatch counted are
// numbered 1, 2, ... with no gap, and their calls carry GitHub's X-RateLimit-Used 1, 2, ..., one for
// each request GitHub's stand-in answered, so a batch lost between two others shows as a gap; and
// the calls not yet counted are at most one batch, the one the listener was filling. Fails with the
// control that reports the calls only when the sweep ends (controls/round3/counter-report-only-at-end.patch)
// and with the one that drops the second full batch (controls/round3/counter-drop-one-batch.patch).
//
// The stop comes from the batches, not from a count of requests: the test holds the first POST the
// sweep sends after Dispatch has counted three report requests of calls, so at least three full
// batches went out before the stop whatever a batch holds (about 55 calls in 8 KiB), and a batch
// dropped between the first and the third leaves a gap in the calls' X-RateLimit-Used. The sweep
// has 281 deliveries to ask for, past four batches, so the stop also comes with a batch dropped.
func TestAListenerStoppedMidSweepLeavesItsReportedBatchesCounted(t *testing.T) {
	t.Parallel()
	const stopAfter = 3
	sweep := startCountedSweep(t, nil, stopAfter)
	select {
	case <-sweep.faults.held:
	case <-time.After(30 * time.Second):
		t.Fatalf("the sweep sent %d POSTs in 30 seconds and Dispatch counted %d report requests of calls, want a POST held after %d: the listener did not report its batches as they filled",
			sweep.faults.posts.Load(), sweep.requests.Load(), stopAfter)
	}
	// The listener sends each batch it fills, and Dispatch counts it, before the sweep sends its
	// next request: what Dispatch has counted while the held POST is open is what a listener killed
	// now leaves counted.
	counted, before := sweep.recorded.Load(), sweep.faults.sent.Load()-1
	reports := sweep.countedReports()
	full := 0
	for _, report := range reports {
		if report.calls > 0 {
			full++
		}
	}
	if full < stopAfter {
		t.Fatalf("UNKNOWN: Dispatch counted %d report requests of calls before the held POST, want at least %d full batches", full, stopAfter)
	}
	sweep.stop()
	sweep.cancel()
	<-sweep.done
	var used []int64
	largest := 0
	for i, report := range reports {
		if report.seq != i+1 {
			t.Errorf("Dispatch counted the listener's report %d as its report number %d, want %d: a report before it was lost", i+1, report.seq, i+1)
		}
		used = append(used, report.used...)
		largest = max(largest, report.calls)
	}
	for i, n := range used {
		if n != int64(i+1) {
			t.Fatalf("the %d-th call Dispatch counted carries X-RateLimit-Used %d, want %d: the calls between were not counted", i+1, n, i+1)
		}
	}
	if len(reports) == 0 || counted != int64(len(used)) || before-counted < 0 || before-counted > int64(largest) {
		t.Fatalf("Dispatch counted %d calls (%d carried) in %d report requests while the held POST was open, after %d calls, want every call but those of the batch the listener was filling, at most %d",
			counted, len(used), len(reports), before, largest)
	}
	if got := sweep.recorded.Load(); got != counted {
		t.Errorf("Dispatch's counter recorded %d calls after it stopped, want the %d it had counted", got, counted)
	}
}

// Two Dispatch processes take the webhook redelivery service's requests as one queue group, so a
// report the listener sends again after an answer it did not get can reach a process that did not
// count it. The report must count once across both, as main counted each call once: each process
// creates the report's key in the redelivery bucket before it counts, and counts nothing where the
// key exists. Fails with the control that keeps the reports counted in each process alone
// (controls/round3/counter-dedupe-per-process.patch).
func TestAReportSentAgainCountsOnceAcrossDispatchProcesses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	var recorded atomic.Int64
	process := func(open func(context.Context) (bus.KeyValue, error)) *redeliveryCallCounter {
		counter := githubrate.NewCounter()
		counter.SetRecorder(func(call githubrate.Call) {
			if call.Caller == string(githubreads.WebhookRedelivery) {
				recorded.Add(1)
			}
		})
		return newRedeliveryCallCounter(counter, &auth.AppConfig{ClientID: handoffClientID}, open)
	}
	bucket := func(context.Context) (bus.KeyValue, error) { return h.state, nil }
	first, second := process(bucket), process(bucket)
	call := bus.RedeliveryCall{Method: http.MethodPost, Path: "/app/hook/deliveries/{delivery_id}/attempts", Status: http.StatusAccepted}
	report := bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: h.hook, Batch: "SENTAGAIN.1", Calls: []bus.RedeliveryCall{call, call, call}}
	for _, dispatch := range []*redeliveryCallCounter{first, second, first, second} {
		if err := dispatch.count(ctx, h.hook, report); err != nil {
			t.Fatalf("count the report: %v", err)
		}
	}
	if got := recorded.Load(); got != 3 {
		t.Fatalf("two Dispatch processes that each took the report twice recorded %d calls, want its 3 once", got)
	}
	if _, err := h.state.Get("counted.SENTAGAIN.1"); err != nil {
		t.Errorf("UNKNOWN: the bucket holds no key for the counted report: %v", err)
	}
}

// A Dispatch process that cannot record a report as counted, because the redelivery bucket cannot
// be opened or written, counts none of it and answers an error, so Dispatch answers the listener
// not OK and the listener sends the report again (fail-closed): the report then counts once, in
// the process that takes it again. Here process A's bucket cannot be opened: A must record none of
// the report's 3 calls and answer an error. The report sent again to process B must record its 3
// calls; sent again to A once A's bucket opens, it must record none. Fails with the control that
// counts a report whose batch could not be recorded
// (controls/round4/counter-fail-open.patch): A records the 3 calls, then B records them again.
func TestAReportDispatchCannotRecordCountsOnceWhenSentAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	var recorded atomic.Int64
	process := func(open func(context.Context) (bus.KeyValue, error)) *redeliveryCallCounter {
		counter := githubrate.NewCounter()
		counter.SetRecorder(func(call githubrate.Call) {
			if call.Caller == string(githubreads.WebhookRedelivery) {
				recorded.Add(1)
			}
		})
		return newRedeliveryCallCounter(counter, &auth.AppConfig{ClientID: handoffClientID}, open)
	}
	var reachable atomic.Bool
	a := process(func(context.Context) (bus.KeyValue, error) {
		if !reachable.Load() {
			return bus.KeyValue{}, errNATSNotConnected
		}
		return h.state, nil
	})
	b := process(func(context.Context) (bus.KeyValue, error) { return h.state, nil })
	call := bus.RedeliveryCall{Method: http.MethodPost, Path: "/app/hook/deliveries/{delivery_id}/attempts", Status: http.StatusAccepted}
	report := bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: h.hook, Batch: "UNRECORDED.1", Calls: []bus.RedeliveryCall{call, call, call}}
	if err := a.count(ctx, h.hook, report); err == nil || recorded.Load() != 0 {
		t.Fatalf("process A, whose bucket cannot be opened, recorded %d of the report's 3 calls and answered %v, want none and an error, so the listener sends the report again",
			recorded.Load(), err)
	}
	if err := b.count(ctx, h.hook, report); err != nil || recorded.Load() != 3 {
		t.Fatalf("process B, which took the report sent again, recorded %d of its 3 calls (%v), want all 3", recorded.Load(), err)
	}
	reachable.Store(true)
	if err := a.count(ctx, h.hook, report); err != nil || recorded.Load() != 3 {
		t.Errorf("process A, once its bucket opens, recorded %d more calls of the report B counted (%v), want none", recorded.Load()-3, err)
	}
}

// errLostClaimReply is the error a create answers whose write committed but whose reply never
// reached Dispatch, as a NATS request that times out after the server stored the message.
var errLostClaimReply = errors.New("nats: timeout")

// lostCreateReply is a redelivery bucket whose creates commit but whose replies are lost: each
// create writes its key, then answers errLostClaimReply.
type lostCreateReply struct {
	bus.KeyValue
	lost atomic.Int64
}

func (kv *lostCreateReply) CreateWithin(ctx context.Context, key string, value []byte) (uint64, error) {
	if _, err := kv.KeyValue.CreateWithin(ctx, key, value); err != nil {
		return 0, err
	}
	kv.lost.Add(1)
	return 0, errLostClaimReply
}

// A claim whose create JetStream committed but whose reply Dispatch never got is the claiming
// attempt's own: the attempt reads the batch's key back, finds its own token, counts the report
// and marks the key counted, so the report counts once, as main counted it, with no crash and no
// lost count. Here process A's creates lose their replies: A must record the report's 3 calls,
// answer OK, and leave the key marked counted; the report sent again to process B, then to A, must
// record none. Fails with the control that answers a failed create without reading the key back
// (controls/round4/counter-no-claim-read-back.patch): A records none and answers the error, and the
// claim it left, its own, holds B and A off for a minute.
func TestAReportWhoseClaimReplyIsLostCountsOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	var recorded atomic.Int64
	process := func() *redeliveryCallCounter {
		counter := githubrate.NewCounter()
		counter.SetRecorder(func(call githubrate.Call) {
			if call.Caller == string(githubreads.WebhookRedelivery) {
				recorded.Add(1)
			}
		})
		return newRedeliveryCallCounter(counter, &auth.AppConfig{ClientID: handoffClientID}, func(context.Context) (bus.KeyValue, error) { return h.state, nil })
	}
	lossy := &lostCreateReply{KeyValue: h.state}
	a, b := process(), process()
	a.claims = func(context.Context) (redeliveryClaims, error) { return lossy, nil }
	call := bus.RedeliveryCall{Method: http.MethodPost, Path: "/app/hook/deliveries/{delivery_id}/attempts", Status: http.StatusAccepted}
	report := bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: h.hook, Batch: "LOSTREPLY.1", Calls: []bus.RedeliveryCall{call, call, call}}
	key := "counted." + report.Batch
	if h.hook != "" {
		key = h.hook + "." + key
	}
	if err := a.count(ctx, h.hook, report); err != nil || recorded.Load() != 3 {
		t.Fatalf("process A, whose claim's create committed with its reply lost, recorded %d of the report's 3 calls and answered %v, want all 3 and OK: the key it reads back holds its own claim",
			recorded.Load(), err)
	}
	if lost := lossy.lost.Load(); lost != 1 {
		t.Fatalf("UNKNOWN: A's creates lost %d replies, want 1: the test injected no lost reply", lost)
	}
	if entry, err := h.state.Get(key); err != nil || string(entry.Value()) != redeliveryCounted {
		t.Errorf("after A's count the batch's key reads %v (%v), want %q", entry, err, redeliveryCounted)
	}
	for _, sent := range []struct {
		name     string
		dispatch *redeliveryCallCounter
	}{{"B", b}, {"A", a}} {
		if err := sent.dispatch.count(ctx, h.hook, report); err != nil || recorded.Load() != 3 {
			t.Errorf("process %s, which took the report sent again, recorded %d more calls (%v), want none and OK", sent.name, recorded.Load()-3, err)
		}
	}
}

// A claim no attempt marked counted, because its attempt died or stalled between its claim and its
// count, is taken over once it is older than redeliveryClaimTimeout: the attempt that finds it
// claims the key over its revision and counts, so a crash mid-request loses no count. A younger
// claim is left alone: its attempt may be counting now, so the attempt counts nothing and answers
// an error, and the listener sends the report again. Here one batch's key holds a claim made
// redeliveryClaimTimeout and a second ago, and another's a claim made now: the first report must
// record its 3 calls and leave its key marked counted; the second must record none, answer
// errRedeliveryClaimPending and leave the claim as it was. Fails with the control that never takes
// a claim over (controls/round4/counter-no-claim-takeover.patch): the first report records none.
func TestAnUnconfirmedClaimIsTakenOverOnceOlderThanTheClaimTimeout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	var recorded atomic.Int64
	counter := githubrate.NewCounter()
	counter.SetRecorder(func(call githubrate.Call) {
		if call.Caller == string(githubreads.WebhookRedelivery) {
			recorded.Add(1)
		}
	})
	dispatch := newRedeliveryCallCounter(counter, &auth.AppConfig{ClientID: handoffClientID}, func(context.Context) (bus.KeyValue, error) { return h.state, nil })
	keyOf := func(batch string) string {
		if h.hook != "" {
			return h.hook + ".counted." + batch
		}
		return "counted." + batch
	}
	live := redeliveryClaimValue("LIVEATTEMPT", time.Now())
	for batch, claim := range map[string][]byte{
		"STALE.1": redeliveryClaimValue("DEADATTEMPT", time.Now().Add(-redeliveryClaimTimeout-time.Second)),
		"FRESH.1": live,
	} {
		if _, err := h.state.PutWithin(ctx, keyOf(batch), claim); err != nil {
			t.Fatalf("write the claim of %s: %v", batch, err)
		}
	}
	call := bus.RedeliveryCall{Method: http.MethodPost, Path: "/app/hook/deliveries/{delivery_id}/attempts", Status: http.StatusAccepted}
	report := func(batch string) bus.DispatchRedeliveryRequest {
		return bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: h.hook, Batch: batch, Calls: []bus.RedeliveryCall{call, call, call}}
	}
	if err := dispatch.count(ctx, h.hook, report("STALE.1")); err != nil || recorded.Load() != 3 {
		t.Errorf("the report whose claim is %s old recorded %d of its 3 calls and answered %v, want all 3 and OK: its claim is taken over",
			redeliveryClaimTimeout+time.Second, recorded.Load(), err)
	}
	if entry, err := h.state.Get(keyOf("STALE.1")); err != nil || string(entry.Value()) != redeliveryCounted {
		t.Errorf("after the takeover the key reads %v (%v), want %q", entry, err, redeliveryCounted)
	}
	counted := recorded.Load()
	if err := dispatch.count(ctx, h.hook, report("FRESH.1")); !errors.Is(err, errRedeliveryClaimPending) || recorded.Load() != counted {
		t.Errorf("the report claimed just now by another attempt recorded %d calls and answered %v, want none and %v", recorded.Load()-counted, err, errRedeliveryClaimPending)
	}
	if entry, err := h.state.Get(keyOf("FRESH.1")); err != nil || string(entry.Value()) != string(live) {
		t.Errorf("the live claim's key reads %v (%v), want the claim %q left as it was", entry, err, live)
	}
}

// lossyClaims is a redelivery bucket that loses what the test sets: each create's reply, the write
// landing (loseCreateReply); each mark's reply, the write of "counted" landing (loseUpdateReply);
// or each mark itself, nothing written (dropUpdates). Other updates, a claim's check or takeover,
// go through. It counts each loss.
type lossyClaims struct {
	bus.KeyValue
	loseCreateReply, loseUpdateReply, dropUpdates bool
	lost                                          atomic.Int64
}

func (kv *lossyClaims) CreateWithin(ctx context.Context, key string, value []byte) (uint64, error) {
	revision, err := kv.KeyValue.CreateWithin(ctx, key, value)
	if err != nil || !kv.loseCreateReply {
		return revision, err
	}
	kv.lost.Add(1)
	return 0, errLostClaimReply
}

func (kv *lossyClaims) UpdateWithin(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	mark := string(value) == redeliveryCounted
	if kv.dropUpdates && mark {
		kv.lost.Add(1)
		return 0, errLostClaimReply
	}
	revision, err := kv.KeyValue.UpdateWithin(ctx, key, value, last)
	if err != nil || !kv.loseUpdateReply || !mark {
		return revision, err
	}
	kv.lost.Add(1)
	return 0, errLostClaimReply
}

// A report's count is exact except after two NATS failures in a row, and then the report is
// counted twice, never lost (redeliveryCallCounter's named limit). Where the create's reply and
// then the mark's reply are lost, both writes landing, process A must record the report's 3 calls,
// answer OK and leave the key marked counted, and the report sent again to process B must record
// none. Where A's mark does not land and A's answer does not reach the listener, which sends the
// report again: B, sent it at once, must record none and answer errRedeliveryClaimPending; B, sent
// it once A's claim is redeliveryClaimTimeout and a second old, must take the claim over, record
// the 3 calls again, 6 in all, and leave the key marked counted. Fails with the control that
// answers a failed create without reading the key back
// (controls/round4/counter-no-claim-read-back.patch): A records none in the first case; and with
// the control that never takes a claim over (controls/round4/counter-no-claim-takeover.patch): B
// records none in the second, so the report is lost.
func TestAReportCountsTwiceOnlyWhenItsMarkAndItsAnswerAreBothLost(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	var recorded atomic.Int64
	process := func(claims redeliveryClaims) *redeliveryCallCounter {
		counter := githubrate.NewCounter()
		counter.SetRecorder(func(call githubrate.Call) {
			if call.Caller == string(githubreads.WebhookRedelivery) {
				recorded.Add(1)
			}
		})
		dispatch := newRedeliveryCallCounter(counter, &auth.AppConfig{ClientID: handoffClientID}, func(context.Context) (bus.KeyValue, error) { return h.state, nil })
		dispatch.claims = func(context.Context) (redeliveryClaims, error) { return claims, nil }
		return dispatch
	}
	keyOf := func(batch string) string {
		if h.hook != "" {
			return h.hook + ".counted." + batch
		}
		return "counted." + batch
	}
	call := bus.RedeliveryCall{Method: http.MethodPost, Path: "/app/hook/deliveries/{delivery_id}/attempts", Status: http.StatusAccepted}
	report := func(batch string) bus.DispatchRedeliveryRequest {
		return bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: h.hook, Batch: batch, Calls: []bus.RedeliveryCall{call, call, call}}
	}
	marked := func(batch string) {
		t.Helper()
		if entry, err := h.state.Get(keyOf(batch)); err != nil || string(entry.Value()) != redeliveryCounted {
			t.Errorf("the key of %s reads %v (%v), want %q", batch, entry, err, redeliveryCounted)
		}
	}

	replies := &lossyClaims{KeyValue: h.state, loseCreateReply: true, loseUpdateReply: true}
	if err := process(replies).count(ctx, h.hook, report("REPLIES.1")); err != nil || recorded.Load() != 3 {
		t.Fatalf("process A, whose create's reply and mark's reply were lost, recorded %d of the report's 3 calls and answered %v, want all 3 and OK",
			recorded.Load(), err)
	}
	if lost := replies.lost.Load(); lost != 2 {
		t.Fatalf("UNKNOWN: A's bucket lost %d replies, want 2, its create's and its mark's: the test injected fewer failures", lost)
	}
	marked("REPLIES.1")
	if err := process(h.state).count(ctx, h.hook, report("REPLIES.1")); err != nil || recorded.Load() != 3 {
		t.Errorf("process B, sent the report again, recorded %d more calls (%v), want none and OK", recorded.Load()-3, err)
	}

	recorded.Store(0)
	dropped := &lossyClaims{KeyValue: h.state, dropUpdates: true}
	if err := process(dropped).count(ctx, h.hook, report("MARKLOST.1")); err != nil || recorded.Load() != 3 {
		t.Fatalf("process A, whose mark did not land, recorded %d of the report's 3 calls and answered %v, want all 3 and OK", recorded.Load(), err)
	}
	if lost := dropped.lost.Load(); lost != 1 {
		t.Fatalf("UNKNOWN: A's bucket dropped %d updates, want 1, its mark: the test injected no lost mark", lost)
	}
	b := process(h.state)
	if err := b.count(ctx, h.hook, report("MARKLOST.1")); !errors.Is(err, errRedeliveryClaimPending) || recorded.Load() != 3 {
		t.Fatalf("process B, sent the report again at once, recorded %d more calls and answered %v, want none and %v", recorded.Load()-3, err, errRedeliveryClaimPending)
	}
	b.now = func() time.Time { return time.Now().Add(redeliveryClaimTimeout + time.Second) }
	if err := b.count(ctx, h.hook, report("MARKLOST.1")); err != nil || recorded.Load() != 6 {
		t.Fatalf("process B, sent the report again once A's claim was %v old, recorded %d of the report's calls in all and answered %v, want 6 and OK: the report counted twice, never lost",
			redeliveryClaimTimeout+time.Second, recorded.Load(), err)
	}
	marked("MARKLOST.1")
}

// stalledClaims is a redelivery bucket whose first update stalls, as a Dispatch process stalls at
// that step: before the update is made (before), or after it is made and before its answer returns.
// It says on stalled that it stalled, then waits until resume is closed.
type stalledClaims struct {
	bus.KeyValue
	before  bool
	updates atomic.Int64
	stalled chan struct{}
	resume  chan struct{}
}

func (kv *stalledClaims) UpdateWithin(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if kv.updates.Add(1) != 1 {
		return kv.KeyValue.UpdateWithin(ctx, key, value, last)
	}
	if kv.before {
		kv.stalled <- struct{}{}
		<-kv.resume
	}
	revision, err := kv.KeyValue.UpdateWithin(ctx, key, value, last)
	if !kv.before {
		kv.stalled <- struct{}{}
		<-kv.resume
	}
	return revision, err
}

// A Dispatch process that stalls past redeliveryClaimTimeout, so that another takes its claim over
// and counts the report, counts nothing once it resumes where it stalled before its claim check
// (holdClaim), the write of its claim again right before its count; where it stalled between that
// check and its count, it counts the report once more, never losing it (redeliveryCallCounter's
// named limit). Here process A takes the report and its first update stalls; the listener's
// request to A ends, and the listener sends the report again to process B once A's claim, or its
// check, is redeliveryClaimTimeout and a second old: B must take the claim over, record the
// report's 3 calls, answer OK and mark the key counted; then A resumes and must answer OK. Where A
// stalled before its check, A must record none: 3 in all. Where A stalled after its check, A must
// record the 3 calls again: 6 in all, counted twice, never lost. Fails with the control that counts
// with no check (controls/round5/counter-no-claim-check.patch): A's first update is then its mark,
// after its count, so B records the 3 calls again in the first case, 6, and in the second finds
// the key marked and records none, 3.
func TestAStalledClaimOwnerCountsOnceMoreOnlyAfterItsCheck(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before bool
		want   int64
	}{
		{name: "stalled between its claim and its check", before: true, want: 3},
		{name: "stalled between its check and its count", before: false, want: 6},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h := newHandoff(t, "")
			var recorded atomic.Int64
			process := func(claims redeliveryClaims) *redeliveryCallCounter {
				counter := githubrate.NewCounter()
				counter.SetRecorder(func(call githubrate.Call) {
					if call.Caller == string(githubreads.WebhookRedelivery) {
						recorded.Add(1)
					}
				})
				dispatch := newRedeliveryCallCounter(counter, &auth.AppConfig{ClientID: handoffClientID}, func(context.Context) (bus.KeyValue, error) { return h.state, nil })
				dispatch.claims = func(context.Context) (redeliveryClaims, error) { return claims, nil }
				return dispatch
			}
			stall := &stalledClaims{KeyValue: h.state, before: row.before, stalled: make(chan struct{}, 1), resume: make(chan struct{})}
			resume := sync.OnceFunc(func() { close(stall.resume) })
			t.Cleanup(resume)
			a, b := process(stall), process(h.state)
			b.now = func() time.Time { return time.Now().Add(redeliveryClaimTimeout + time.Second) }
			call := bus.RedeliveryCall{Method: http.MethodPost, Path: "/app/hook/deliveries/{delivery_id}/attempts", Status: http.StatusAccepted}
			report := bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: h.hook, Batch: "STALLED.1", Calls: []bus.RedeliveryCall{call, call, call}}
			key := "counted." + report.Batch
			if h.hook != "" {
				key = h.hook + "." + key
			}

			answered := make(chan error, 1)
			go func() { answered <- a.count(ctx, h.hook, report) }()
			select {
			case <-stall.stalled:
			case <-time.After(30 * time.Second):
				t.Fatalf("UNKNOWN: process A made no update in 30 s, so the test stalled nothing")
			}
			if err := b.count(ctx, h.hook, report); err != nil {
				t.Fatalf("process B, sent the report again once A's claim was %v old, answered %v, want OK: it takes the claim over",
					redeliveryClaimTimeout+time.Second, err)
			}
			byB := recorded.Load()
			resume()
			var err error
			select {
			case err = <-answered:
			case <-time.After(30 * time.Second):
				t.Fatalf("UNKNOWN: process A did not answer in 30 s after it resumed")
			}
			if got := recorded.Load(); err != nil || got != row.want {
				t.Errorf("A, resumed after B took its claim over, answered %v, and the report's 3 calls were recorded %d times in all (%d before A resumed), want OK and %d",
					err, got, byB, row.want)
			}
			if entry, err := h.state.Get(key); err != nil || string(entry.Value()) != redeliveryCounted {
				t.Errorf("the batch's key reads %v (%v), want %q", entry, err, redeliveryCounted)
			}
			if updates := stall.updates.Load(); updates < 1 {
				t.Errorf("UNKNOWN: A made %d updates, want at least its stalled one", updates)
			}
		})
	}
}

// Finding 1 of astra's review of fc6: the listener's request to a Dispatch process ends at 3 s,
// and the report it sends again can reach the same process while an attempt there still counts
// it. That attempt finishes on a context of its own, and the process answers the report sent again
// not OK until the attempt has counted, so the listener keeps the report and no report is answered
// OK uncounted. Here process A takes the report on a request context the test cancels, as the
// service's 3 s bound ends it, while A's check of its claim stalls before it is made
// (stalledClaims). The report sent again to A meanwhile must record none and answer an error that
// wraps errRedeliveryClaimPending; A, resumed, must record the report's 3 calls and answer OK; the
// report sent to A once more must record none and answer OK: 3 calls recorded in all, and the
// batch's key reads "counted". Fails with the control that remembers the batch before its claim,
// as fc6 did (controls/round6/counter-remember-before-claim.patch): the report sent again answers
// OK with none recorded, and the listener drops it; and with the control that runs the claim, the
// check, the count and the mark on the request's context
// (controls/round6/counter-on-the-request-context.patch): A, resumed with its request ended,
// cannot write or read its claim and records none.
func TestAReportSentAgainToAProcessStillCountingItWaitsForThatCount(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	var recorded atomic.Int64
	counter := githubrate.NewCounter()
	counter.SetRecorder(func(call githubrate.Call) {
		if call.Caller == string(githubreads.WebhookRedelivery) {
			recorded.Add(1)
		}
	})
	a := newRedeliveryCallCounter(counter, &auth.AppConfig{ClientID: handoffClientID}, func(context.Context) (bus.KeyValue, error) { return h.state, nil })
	stall := &stalledClaims{KeyValue: h.state, before: true, stalled: make(chan struct{}, 1), resume: make(chan struct{})}
	resume := sync.OnceFunc(func() { close(stall.resume) })
	t.Cleanup(resume)
	a.claims = func(context.Context) (redeliveryClaims, error) { return stall, nil }
	call := bus.RedeliveryCall{Method: http.MethodPost, Path: "/app/hook/deliveries/{delivery_id}/attempts", Status: http.StatusAccepted}
	report := bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: h.hook, Batch: "RETRIED.1", Calls: []bus.RedeliveryCall{call, call, call}}
	key := "counted." + report.Batch
	if h.hook != "" {
		key = h.hook + "." + key
	}

	request, end := context.WithCancel(t.Context())
	defer end()
	answered := make(chan error, 1)
	go func() { answered <- a.count(request, h.hook, report) }()
	select {
	case <-stall.stalled:
	case <-time.After(30 * time.Second):
		t.Fatalf("UNKNOWN: process A made no update in 30 s, so the test stalled nothing")
	}
	end()
	if err := a.count(t.Context(), h.hook, report); !errors.Is(err, errRedeliveryClaimPending) || recorded.Load() != 0 {
		t.Fatalf("the report sent again to A while A counted it recorded %d calls and answered %v, want none and %v",
			recorded.Load(), err, errRedeliveryClaimPending)
	}
	resume()
	var err error
	select {
	case err = <-answered:
	case <-time.After(30 * time.Second):
		t.Fatalf("UNKNOWN: process A did not answer in 30 s after it resumed")
	}
	if got := recorded.Load(); err != nil || got != 3 {
		t.Fatalf("A, resumed after its request ended, recorded %d of the report's 3 calls and answered %v, want all 3 and OK", got, err)
	}
	if err := a.count(t.Context(), h.hook, report); err != nil || recorded.Load() != 3 {
		t.Errorf("the report sent to A once more recorded %d more calls and answered %v, want none and OK", recorded.Load()-3, err)
	}
	if entry, err := h.state.Get(key); err != nil || string(entry.Value()) != redeliveryCounted {
		t.Errorf("the batch's key reads %v (%v), want %q", entry, err, redeliveryCounted)
	}
}

// failedFirstUpdate is a redelivery bucket whose first update fails with nothing written, as a
// write that never reached JetStream; it hands every other call to the bucket it wraps.
type failedFirstUpdate struct {
	redeliveryClaims
	updates atomic.Int64
}

// errClaimNotWritten is the error of a claim's write that failed with nothing written.
var errClaimNotWritten = errors.New("nats: no responders available for request")

func (kv *failedFirstUpdate) UpdateWithin(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if kv.updates.Add(1) == 1 {
		return 0, errClaimNotWritten
	}
	return kv.redeliveryClaims.UpdateWithin(ctx, key, value, last)
}

// Item 9 of astra's review of fc6: an attempt whose check of its claim fails, and whose read after
// it finds its own claim, holds a claim whose time is that of the write before where the check did
// not land. It writes the claim's time again over the revision it read, and counts only once that
// write lands, so the claim's minute runs from right before the count, as redeliveryCallCounter's
// named limit states. Here process A's clock reads its create 45 s before its check, standing for
// a stall of 45 s between its claim and its check; A's check fails with nothing written
// (failedFirstUpdate), and A's next update stalls (stalledClaims), before it is made or after.
// Process B, whose clock runs 30 s ahead, takes the report sent again while A stalls: 75 s after
// A's create, 30 s after A's check. Where A stalled before its next update was made, B must take
// the claim over, record the report's 3 calls and answer OK, and A, resumed, must record none and
// answer an error, so the listener sends the report again: 3 in all. Where A stalled after it, B
// must record none and answer errRedeliveryClaimPending, and A, resumed, must record the 3 calls
// and answer OK: 3 in all. The batch's key must read "counted" in both. Fails with the control
// that counts after that read with no write
// (controls/round6/counter-no-renew-after-read-back.patch): A's next update is then its mark, made
// after its count, so where it stalls before the mark B takes over the claim of A's create and
// records the 3 calls again, 6 in all, and where it stalls after, A's mark has landed and B
// answers OK.
func TestAClaimReadBackAfterAFailedCheckIsWrittenAgainBeforeTheCount(t *testing.T) {
	t.Parallel()
	const stalled, ahead = 45 * time.Second, 30 * time.Second
	for _, row := range []struct {
		name     string
		before   bool
		bPending bool
		afterB   int64
		aFails   bool
	}{
		{name: "stalled before its claim's time is written again", before: true, afterB: 3, aFails: true},
		{name: "stalled after its claim's time is written again", before: false, bPending: true, afterB: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h := newHandoff(t, "")
			var recorded atomic.Int64
			process := func(claims redeliveryClaims) *redeliveryCallCounter {
				counter := githubrate.NewCounter()
				counter.SetRecorder(func(call githubrate.Call) {
					if call.Caller == string(githubreads.WebhookRedelivery) {
						recorded.Add(1)
					}
				})
				dispatch := newRedeliveryCallCounter(counter, &auth.AppConfig{ClientID: handoffClientID}, func(context.Context) (bus.KeyValue, error) { return h.state, nil })
				dispatch.claims = func(context.Context) (redeliveryClaims, error) { return claims, nil }
				return dispatch
			}
			stall := &stalledClaims{KeyValue: h.state, before: row.before, stalled: make(chan struct{}, 1), resume: make(chan struct{})}
			resume := sync.OnceFunc(func() { close(stall.resume) })
			t.Cleanup(resume)
			failed := &failedFirstUpdate{redeliveryClaims: stall}
			a, b := process(failed), process(h.state)
			var reads atomic.Int64
			a.now = func() time.Time {
				if reads.Add(1) == 1 {
					return time.Now().Add(-stalled)
				}
				return time.Now()
			}
			b.now = func() time.Time { return time.Now().Add(ahead) }
			call := bus.RedeliveryCall{Method: http.MethodPost, Path: "/app/hook/deliveries/{delivery_id}/attempts", Status: http.StatusAccepted}
			report := bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: h.hook, Batch: "RENEWED.1", Calls: []bus.RedeliveryCall{call, call, call}}
			key := "counted." + report.Batch
			if h.hook != "" {
				key = h.hook + "." + key
			}

			answered := make(chan error, 1)
			go func() { answered <- a.count(ctx, h.hook, report) }()
			select {
			case <-stall.stalled:
			case <-time.After(30 * time.Second):
				t.Fatalf("UNKNOWN: process A made no second update in 30 s, so the test stalled nothing")
			}
			errB := b.count(ctx, h.hook, report)
			rightB, wantB := errB == nil, "OK"
			if row.bPending {
				rightB, wantB = errors.Is(errB, errRedeliveryClaimPending), errRedeliveryClaimPending.Error()
			}
			if byB := recorded.Load(); !rightB || byB != row.afterB {
				t.Errorf("B, sent the report %v after A's create and %v after A's check while A stalled, answered %v with %d calls recorded in all, want %s and %d",
					stalled+ahead, ahead, errB, byB, wantB, row.afterB)
			}
			resume()
			var errA error
			select {
			case errA = <-answered:
			case <-time.After(30 * time.Second):
				t.Fatalf("UNKNOWN: process A did not answer in 30 s after it resumed")
			}
			wantA := "OK"
			if row.aFails {
				wantA = "an error"
			}
			if got := recorded.Load(); (errA != nil) != row.aFails || got != 3 {
				t.Errorf("A, resumed, answered %v with %d calls recorded in all, want %s and the report's 3 calls once", errA, got, wantA)
			}
			if entry, err := h.state.Get(key); err != nil || string(entry.Value()) != redeliveryCounted {
				t.Errorf("the batch's key reads %v (%v), want %q", entry, err, redeliveryCounted)
			}
			if updates := failed.updates.Load(); updates < 2 {
				t.Errorf("UNKNOWN: A made %d updates, want at least its failed check and its stalled update", updates)
			}
		})
	}
}

// Finding 4 of astra's review of fc6: main's Dispatch counted a trip of the sweep's App client to
// another origin, a redirect's target, with no App credential. Main's client added the App to a
// trip's context only at GitHub's API origin with the App's bearer, and stripped the bearer off
// another origin (main's githubapp/rest.go:192-205), so its counter counted no App JWT charge for
// that trip and recorded it under no installation (githubrate.go:431-451), and its native receipt
// named the credential none (native.go:210-239). Here Dispatch counts the report of a listing
// GitHub redirected to another origin: the 307, a call of the App's, then the other origin's 200,
// with OtherOrigin and NoAppBearer (as TestTheSweepReportsATripToAnotherOriginWithNoAppBearer
// reports it). Dispatch's counter must count exactly 1 App JWT call under webhook_redelivery;
// record, in order, the 307 under the App and the 200 under none, both under webhook_redelivery;
// and write 2 attempt receipts under webhook_redelivery, 1 of credential app and 1 of credential
// none. Fails with the control that replays every call as the App's
// (controls/round6/counter-every-call-as-the-apps.patch): 2 App JWT calls, both recorded under
// the App, and 2 receipts of credential app.
func TestATripToAnotherOriginCountsWithNoAppCredential(t *testing.T) {
	t.Parallel()
	counter := githubrate.NewCounter()
	var mu sync.Mutex
	var recorded []string
	counter.SetRecorder(func(call githubrate.Call) {
		mu.Lock()
		defer mu.Unlock()
		recorded = append(recorded, call.Caller+" "+strconv.Itoa(call.Status)+" "+call.Installation)
	})
	var receipts sweepCallReceipts
	counter.SetReceiptStream(githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "dispatch"}, slog.New(&receipts), nil))
	dispatch := newRedeliveryCallCounter(counter, &auth.AppConfig{ClientID: handoffClientID}, nil)
	report := bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Batch: "ELSEWHERE.1", Calls: []bus.RedeliveryCall{
		{Method: http.MethodGet, Path: "/{other}", Status: http.StatusTemporaryRedirect},
		{Method: http.MethodGet, Path: "/{other}", Status: http.StatusOK, OtherOrigin: true, NoAppBearer: true},
	}}
	if err := dispatch.count(t.Context(), "", report); err != nil {
		t.Fatalf("count the report: %v", err)
	}
	caller := string(githubreads.WebhookRedelivery)
	if got := counter.AppJWT()[caller]; got != 1 {
		t.Errorf("Dispatch's counter counted %d App JWT calls under %s, want 1, the 307's", got, caller)
	}
	mu.Lock()
	got := slices.Clone(recorded)
	mu.Unlock()
	want := []string{caller + " 307 " + githubrate.AppKey(handoffClientID), caller + " 200 " + githubrate.None}
	if !slices.Equal(got, want) {
		t.Errorf("Dispatch's counter recorded %q, want %q", got, want)
	}
	if receipts.attempts.Load() != 2 || receipts.app.Load() != 1 || receipts.none.Load() != 1 {
		t.Errorf("Dispatch's native receipts hold %d attempts under %s, %d of credential app and %d of credential none, want 2, 1 and 1",
			receipts.attempts.Load(), caller, receipts.app.Load(), receipts.none.Load())
	}
}

// countedSweep is one sweep of the listener's over 281 failed deliveries, which reports its calls
// to a Dispatch webhook redelivery service that counts them on its own GitHub rate counter.
type countedSweep struct {
	h        *handoff
	faults   *sweepCallFaults
	counter  *githubrate.Counter
	receipts sweepCallReceipts
	// recorded counts the calls Dispatch's counter recorded under webhook_redelivery; requests the
	// report requests of calls Dispatch counted, carried their calls, unnamed those of them with no
	// batch, and repeated those that named a batch counted already.
	recorded, requests, carried, unnamed, repeated atomic.Int64
	stop                                           func()
	cancel                                         context.CancelFunc
	done                                           chan struct{}
	// reports holds, behind a channel of one, the report requests of calls Dispatch counted, in
	// order, and the batches they named.
	reports chan countedReports
}

type countedReports struct {
	seen    map[string]bool
	counted []countedReport
}

// countedReport is a report request Dispatch counted: its number in the sweep's batches, its count
// of calls, and the X-RateLimit-Used each call carries, 0 where it carries none.
type countedReport struct {
	seq, calls int
	used       []int64
}

func (s *countedSweep) countedReports() []countedReport {
	held := <-s.reports
	defer func() { s.reports <- held }()
	return slices.Clone(held.counted)
}

// startCountedSweep starts the sweep. fail names the POSTs to fail, counted from 1; with holdAfter
// above 0, the first POST the sweep sends once Dispatch has counted holdAfter report requests of
// calls is held until the listener stops.
func startCountedSweep(t *testing.T, fail map[int64]error, holdAfter int64) *countedSweep {
	t.Helper()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.webhook.SetRateBudget(5000)
	for i := range 280 {
		h.webhook.Record(githubtest.Attempt{GUID: "guid-batch-" + strconv.Itoa(i), Event: "check_run", Payload: []byte(`{}`)}, "completed", 7,
			http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	}
	sweep := &countedSweep{h: h, counter: githubrate.NewCounter(), done: make(chan struct{}),
		faults: &sweepCallFaults{base: http.DefaultTransport, fail: fail, held: make(chan struct{})}}
	sweep.faults.holdWhen = func() bool { return holdAfter > 0 && sweep.requests.Load() >= holdAfter }
	listener, err := githubapp.New(&auth.AppConfig{ClientID: handoffClientID, PEM: h.pem}, h.webhook.URL(),
		githubapp.WithHTTPClient(&http.Client{Transport: sweep.faults}), githubapptest.WithRateLimitClock(clocktest.WithNow(clock.Real(), h.clock.Now)))
	if err != nil {
		t.Fatalf("the listener's App client: %v", err)
	}
	h.listener.GitHub = listener
	counter := sweep.counter
	counter.SetAccumulator(githubrate.NewAccumulator(dispatchGitHubCallers...), false)
	counter.SetRecorder(func(call githubrate.Call) {
		if call.Caller == string(githubreads.WebhookRedelivery) {
			sweep.recorded.Add(1)
		}
	})
	counter.SetReceiptStream(githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "dispatch"}, slog.New(&sweep.receipts), nil))
	authority := redeliveryAuthority{hook: h.hook, limits: h.limits, attempts: githubreads.NewAttempts(h.pool),
		calls: newRedeliveryCallCounter(counter, &auth.AppConfig{ClientID: handoffClientID}, func(context.Context) (bus.KeyValue, error) { return h.state, nil })}
	sweep.reports = make(chan countedReports, 1)
	sweep.reports <- countedReports{seen: map[string]bool{}}
	stop, err := bus.ServeDispatchRedelivery(ctx, connectSettingsBus(t, h.natsURL),
		func(ctx context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
			answer, err := authority.handle(ctx, request)
			if err == nil && request.Operation == bus.RedeliveryCalls {
				held := <-sweep.reports
				if len(request.Calls) > 0 {
					switch {
					case request.Batch == "":
						sweep.unnamed.Add(1)
					case held.seen[request.Batch]:
						sweep.repeated.Add(1)
					}
					sweep.requests.Add(1)
					sweep.carried.Add(int64(len(request.Calls)))
				}
				if !held.seen[request.Batch] {
					report := countedReport{seq: -1, calls: len(request.Calls)}
					if at := strings.LastIndex(request.Batch, "."); at >= 0 {
						if seq, err := strconv.Atoi(request.Batch[at+1:]); err == nil {
							report.seq = seq
						}
					}
					for _, call := range request.Calls {
						var n int64
						if call.Used != nil {
							n = *call.Used
						}
						report.used = append(report.used, n)
					}
					held.counted = append(held.counted, report)
				}
				held.seen[request.Batch] = true
				sweep.reports <- held
			}
			return answer, err
		})
	if err != nil {
		t.Fatal(err)
	}
	sweep.stop = stop
	t.Cleanup(stop)
	h.listener.Dispatch = connectSettingsBus(t, h.natsURL)
	runCtx, cancel := context.WithCancel(ctx)
	sweep.cancel = cancel
	go func() {
		defer close(sweep.done)
		h.listener.Run(runCtx, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-sweep.done
	})
	return sweep
}

// sweepCallFaults carries the listener's requests to GitHub's stand-in, fails the POSTs whose
// number it names, counted from 1, and holds the first POST sent once holdWhen answers true. sent counts the requests it carried, and answered those
// the stand-in answered, the free /rate_limit aside.
type sweepCallFaults struct {
	base                  http.RoundTripper
	fail                  map[int64]error
	holdWhen              func() bool
	holding               atomic.Bool
	held                  chan struct{}
	sent, answered, posts atomic.Int64
}

func (f *sweepCallFaults) RoundTrip(request *http.Request) (*http.Response, error) {
	counted := !strings.HasSuffix(request.URL.Path, "/rate_limit")
	if counted {
		f.sent.Add(1)
	}
	if request.Method == http.MethodPost {
		n := f.posts.Add(1)
		err, failed := f.fail[n]
		if f.holdWhen != nil && f.holdWhen() && f.holding.CompareAndSwap(false, true) {
			close(f.held)
			<-request.Context().Done()
			err, failed = request.Context().Err(), true
		}
		if failed {
			if request.Body != nil {
				_ = request.Body.Close()
			}
			return nil, err
		}
	}
	response, err := f.base.RoundTrip(request)
	if counted && err == nil {
		f.answered.Add(1)
	}
	return response, err
}

// sweepCallTimeout is a network timeout, as a net.Error reports one.
type sweepCallTimeout struct{}

func (sweepCallTimeout) Error() string   { return "the listener's connection to GitHub timed out" }
func (sweepCallTimeout) Timeout() bool   { return true }
func (sweepCallTimeout) Temporary() bool { return true }

// sweepCallReceipts tallies the native receipts of Dispatch's counter: each attempt under
// webhook_redelivery, and of those each of credential app and each of credential none; each
// answer; and each unanswered call by its outcome.
type sweepCallReceipts struct {
	attempts, app, none, answers, timeout, canceled, transport, other atomic.Int64
}

func (r *sweepCallReceipts) Enabled(context.Context, slog.Level) bool { return true }
func (r *sweepCallReceipts) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *sweepCallReceipts) WithGroup(string) slog.Handler            { return r }

func (r *sweepCallReceipts) Handle(_ context.Context, record slog.Record) error {
	fields := map[string]string{}
	record.Attrs(func(attr slog.Attr) bool {
		fields[attr.Key] = attr.Value.String()
		return true
	})
	switch fields["kind"] {
	case "attempt":
		if fields["caller"] == string(githubreads.WebhookRedelivery) {
			r.attempts.Add(1)
			switch fields["credential"] {
			case "app":
				r.app.Add(1)
			case "none":
				r.none.Add(1)
			}
		}
	case "answer":
		r.answers.Add(1)
	case "unanswered":
		switch fields["outcome"] {
		case "timeout":
			r.timeout.Add(1)
		case "canceled":
			r.canceled.Add(1)
		case "transport":
			r.transport.Add(1)
		default:
			r.other.Add(1)
		}
	}
	return nil
}

// D5a: main's envoy-dispatch redeliver-webhooks --since ran with the database and NATS while no
// Dispatch server did. Here no server answers the listener's requests to Dispatch, and the command
// must still sweep, list and decide the failed delivery. Fails at 7fd6caff, which has no such
// command, and with the control that sends the sweep's admission to a Dispatch server
// (controls/d5a.patch).
func TestRedeliverWebhooksSinceRunsWithNoDispatchServer(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	var stdout, stderr strings.Builder
	env := envGetter(map[string]string{
		"DATABASE_URL": h.pool.Config().ConnString(), "NATS_URLS": h.natsURL, "XDG_CONFIG_HOME": t.TempDir(),
		"DISPATCH_APP_CLIENT_ID": handoffClientID, "DISPATCH_APP_PEM_B64": h.pem, "DISPATCH_GITHUB_API_BASE": h.webhook.URL(),
	})
	code := redeliverWebhooks(t.Context(), []string{"--since", "1h"}, env, &stdout, &stderr, envoybustest.Logger(t))
	if code != 0 {
		t.Fatalf("redeliver-webhooks --since with no Dispatch server exited %d:\n%s\n%s", code, stdout.String(), stderr.String())
	}
	if h.webhook.Listings() == 0 || !strings.Contains(stdout.String(), "guid-held") {
		t.Fatalf("redeliver-webhooks listed %d times and reported:\n%s\nwant the failed delivery guid-held decided", h.webhook.Listings(), stdout.String())
	}
}

// Main's Dispatch ran the sweep, and the sweep's App client reported the App limit it recorded at
// GitHub's refusal in the App's github_rate message (githubapp's recordRESTLimit and reportHold).
// Here the listener's sweep forwards that limit, and Dispatch must record it and report it in the
// same message. Ported from main's TestTheSweepsOwnBackoffHoldsItsCallsAloneForItsOwnCause
// (internal/dispatch/redeliver/holds_test.go:246-333 at 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa):
// its setup of the App's counter and ledger (lines 248-254, 269-284), the App's row (line 311) and
// the assertions on that row (lines 314-331), unchanged but for the hold's id. Main's test ran a dry
// run first, whose message gave the App's hold its id (lines 324-326); here no dry run comes first,
// so the id is the one main's test computes for every other row (line 323). The sweep's own backoff
// (main's line 312) is the listener's, kept in its bucket, and reaches Dispatch's counter with the
// sweep's calls (TestTheListenersSweepCallsCountOnDispatchsGitHubCounter). Fails at a0e4c3ad, whose
// recordAppHold drops the limit it recorded, and with the control that drops it again
// (controls/fb10/fb10-26-forward-report.patch).
func TestAForwardedAppHoldIsInTheAppsGitHubRateMessage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const appID = 4242
	h := newHandoff(t, "")
	holds := githubrate.NewAccumulator()
	counter := githubrate.NewCounter()
	counter.SetAccumulator(holds, false)
	limits := ratelimit.New(h.pool)
	limits.SetBy = "dispatch-backoff/1"
	authority := redeliveryAuthority{hook: h.hook, appID: appID, limits: limits, attempts: githubreads.NewAttempts(h.pool),
		report: githubapp.AppLimitReport(&auth.AppConfig{ID: appID, ClientID: handoffClientID}, counter)}
	stop, err := bus.ServeDispatchRedelivery(ctx, connectSettingsBus(t, h.natsURL), authority.handle)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	h.listener.Dispatch = connectSettingsBus(t, h.natsURL)
	h.webhook.Limit(http.MethodGet, http.StatusForbidden, http.Header{"Retry-After": {"60"}})
	report, listings, _ := h.sweep()
	h.webhook.Limit(http.MethodGet, 0, nil)
	if report.RateLimitedUntil.IsZero() || listings != 1 {
		t.Fatalf("UNKNOWN: the sweep GitHub refused returned %+v after %d GETs, want one limited GET", report, listings)
	}
	appKey := githubrate.AppKey(strconv.Itoa(appID))
	_, got := holds.Take(appKey)
	held := map[string]githubrate.Hold{}
	for _, hold := range got {
		scope, _, _ := strings.Cut(hold.HoldID, "@")
		if _, twice := held[scope]; twice {
			t.Fatalf("the App's message carries two holds on %s: %+v", scope, got)
		}
		held[scope] = hold
	}
	want := struct {
		scope     string
		stops     githubrate.Stops
		stopsName string
		cause     githubrate.Cause
	}{githubapp.AppScope, githubrate.StopsAll, "", githubrate.CauseSecondaryLimit}
	var until, started time.Time
	var cause, setBy *string
	if err := h.pool.QueryRow(ctx, `select until, started_at, cause, set_by from github_rate_limits where scope = $1`, want.scope).
		Scan(&until, &started, &cause, &setBy); err != nil {
		t.Fatalf("read the row of %s: %v", want.scope, err)
	}
	if forwardedNullable(cause) != string(want.cause) || forwardedNullable(setBy) != "dispatch-backoff/1" {
		t.Errorf("the row of %s holds cause %s set by %s, want %s set by dispatch-backoff/1", want.scope, forwardedNullable(cause), forwardedNullable(setBy), want.cause)
	}
	hold, found := held[want.scope]
	if !found {
		t.Fatalf("the App's message carries no hold on %s: %+v", want.scope, held)
	}
	wantID := githubrate.HoldID(want.scope, started)
	if hold.HoldID != wantID || hold.Until.UnixMilli() != until.UnixMilli() || hold.ScopeKind != githubrate.ScopeApp ||
		hold.ScopeID != strconv.Itoa(appID) || hold.Stops != want.stops || hold.StopsName != want.stopsName || hold.Cause != want.cause || hold.Detail == "" {
		t.Errorf("the hold on %s is %+v; want id %s ending at the row's %v, scope app %d, stops %s %q, cause %s, and a line of detail",
			want.scope, hold, wantID, until, appID, want.stops, want.stopsName, want.cause)
	}
}

// forwardedNullable is *s, or null for a null column, as main's nullable
// (internal/dispatch/redeliver/holds_test.go:336-341 at 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa).
func forwardedNullable(s *string) string {
	if s == nil {
		return "null"
	}
	return *s
}
