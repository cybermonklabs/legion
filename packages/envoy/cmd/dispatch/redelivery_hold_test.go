package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	// The hook whose hold the carry keeps (holdCarry): the App hook unset, a hook redeliver.ValidHook
	// takes as given, and any other value refused, naming the setting.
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

// handoffClientID is the App both sweeps sign as here: the App whose webhook they sweep, which is
// Dispatch's own App where Dispatch's ledger holds the App's limits.
const handoffClientID = "Iv1.handoff"

// handoff is the two stores the webhook redelivery hold is carried between, the GitHub rate limits
// in Postgres and the listener's redelivery bucket, with this release's carry between them, and the
// two sweeps that read them: the listener's (redeliver.Sweeper, on a fake clock) and the read an
// earlier Dispatch's sweep made before each of its requests (earlierDispatchHeld). GitHub is a
// fake App webhook that holds one failed delivery, which a sweep clear of every hold asks for.
type handoff struct {
	t      *testing.T
	pool   *store.Pool
	limits *ratelimit.Store
	// state is the bucket as the listener's sweep opened it, which made it.
	state    bus.KeyValue
	carry    *holdCarry
	webhook  *githubtest.Webhook
	clock    *clocktest.Fake
	listener *redeliver.Sweeper
	// app is Dispatch's own App client, which records a limit GitHub answers it with in the ledger
	// under the App's scope (githubapp.AppScope), whatever call of the App's key met it.
	app  *githubapp.Client
	hook string
	// natsURL is the NATS server the bucket is on, for a subcommand's NATS_URLS.
	natsURL string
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
	listenerApp, err := githubapp.New(app, webhook.URL(), githubapp.WithRateLimitClock(clocktest.WithNow(clock.Real(), fake.Now)))
	if err != nil {
		t.Fatalf("the listener's App client: %v", err)
	}
	dispatchApp, err := githubapp.New(app, webhook.URL(), githubapp.WithLimits(limits))
	if err != nil {
		t.Fatalf("Dispatch's App client: %v", err)
	}
	h := &handoff{
		t: t, pool: database.Pool, limits: limits, state: state, webhook: webhook, clock: fake, app: dispatchApp, hook: hook, natsURL: url,
		carry: newHoldCarry(connectSettingsBus(t, url), limits, hook),
		listener: &redeliver.Sweeper{
			GitHub: listenerApp, Hook: hook, Clock: fake, Logger: slog.New(slog.NewTextHandler(t.Output(), nil)),
			Open: func(context.Context) (bus.KeyValue, error) { return state, nil },
		},
	}
	webhook.Record(githubtest.Attempt{GUID: "guid-held", Event: "check_run", Payload: []byte(`{}`)}, "completed", 7,
		http.StatusServiceUnavailable, fake.Now().Add(-time.Minute))
	return h
}

// carryOnce is one pass of this release's carry (holdCarry.carry), the handoff.
func (h *handoff) carryOnce() {
	h.t.Helper()
	if err := h.carry.carry(h.t.Context()); err != nil {
		h.t.Fatalf("carry the hold: %v", err)
	}
}

// sweep is one sweep of the listener's at the fake clock's now, and the listing and redelivery
// requests it sent GitHub.
func (h *handoff) sweep() (report redeliver.Report, listings, redeliveries int) {
	h.t.Helper()
	listed, requested := h.webhook.Listings(), len(h.webhook.Requests())
	report, err := h.listener.Sweep(context.Background())
	if err != nil {
		h.t.Fatalf("the listener's sweep at %s: %v", h.clock.Now().Format(time.RFC3339Nano), err)
	}
	return report, h.webhook.Listings() - listed, len(h.webhook.Requests()) - requested
}

// bucketHold is the hold the bucket keeps for the handoff's hook, read as the listener's sweep
// reads it: the key hold, or <hook>.hold for a named hook, whose value holds until, strikes,
// struck_at and owed. It is zero where the bucket keeps none.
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

// row is scope's row of the ledger, and whether it has one.
func (h *handoff) row(scope string) (limitstate.Limit, bool) {
	h.t.Helper()
	limit, found, err := h.limits.Get(h.t.Context(), scope)
	if err != nil {
		h.t.Fatalf("read the GitHub rate limit of %s: %v", scope, err)
	}
	return limit, found
}

// strike is the strike an earlier Dispatch's sweep wrote under its backoff's scope at a limited
// answer that asked for wait (ratelimit.Store.Strike, which that build's sweep called).
func (h *handoff) strike(scope string, wait time.Duration) {
	h.t.Helper()
	if _, err := h.limits.Strike(h.t.Context(), scope, wait); err != nil {
		h.t.Fatalf("strike %s: %v", scope, err)
	}
}

// limitApp has Dispatch's App client meet a limit for which GitHub asks wait: its client records
// it under the App's scope, as every call the App's key signs does.
func (h *handoff) limitApp(wait time.Duration) {
	h.t.Helper()
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {strconv.Itoa(int(wait.Seconds()))}})
	defer h.webhook.Limit(http.MethodGet, 0, nil)
	if _, err := h.app.DeliveryPage(h.t.Context(), githubapp.Failures, ""); err == nil {
		h.t.Fatal("Dispatch's App client met no limit")
	} else if _, limited := githubapp.AsRateLimit(err); !limited {
		h.t.Fatalf("Dispatch's App client: %v, want GitHub's limit", err)
	}
}

// age moves scope's row back by d, its until, struck_at and updated_at alike, as d passing on the
// database's clock leaves it: how these tests reach a deadline the database's clock judges without
// waiting for it.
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

// earlierDispatchHeld is the read a build of Dispatch that ran the sweep itself made before each
// request of its sweep, and whether it held the request: the limit in force, by the database's
// clock, that ends last of its backoff's scope, its App's scope and the primary App's, which are
// both githubapp.AppScope for the server's sweep (cybermonklabs/legion e8e1d26bdf2,
// packages/envoy/internal/dispatch/redeliver/sweep.go, Sweeper.limitHeld). That build's loop runs a
// sweep at most redeliver.Interval, two minutes, after the one before (Sweeper.Run there), so it
// asks GitHub again within two minutes of the moment this answers false.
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
		name string
		meet func(h *handoff)
		// scope is the ledger's scope whose limit the listener must wait out.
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

			strike, err := h.limits.Strike(t.Context(), scope, 0)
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
// sweep's backoff and an App limit that each ended a minute ago: the backoff's run of strikes still
// counts (ratelimit.StrikeReset, the hour the listener's hold.struck keeps a run for after its hold
// ends), so the carry gives the bucket that ended hold, its until and strikes as they were, which
// holds no sweep, and the App limit, which ended, adds nothing. A backoff that ended more than that
// hour ago carries nothing. The bucket holds a hold of the listener's that ended a minute ago,
// which no sweep has cleared yet, and the carry writes nothing of it into the ledger.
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
	if _, err := limits.Strike(t.Context(), ratelimit.RedeliveryScope(""), time.Minute); err != nil {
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
// the hour both sides' strike rules keep a run for (redeliver's hold.struck, the ledger's Strike),
// so a limit the listener meets soon after doubles the earlier sweep's run rather than starting at
// one minute. The hold it carries is the ended one, so it holds no sweep back: a hold whose until
// has passed stops no request (redeliver's limitHeld), and the carry never moves that until
// forward. Here the earlier Dispatch's sweep met three limits, so its last hold was four minutes,
// and that hold ended six minutes ago; after the carry the bucket's hold is that ended one with
// its three strikes, the ledger's row is not moved forward, a sweep sends its listing, and the
// limit GitHub answers it with, a wait of one second, makes the run's fourth strike, eight minutes.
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
