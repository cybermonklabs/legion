package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// countOn registers both of the sweep's metrics, and the sweeps counter holds a series for each
// result from the listener's start: a reader of result="complete" can tell a sweep that has not
// finished one yet from a listener that never ran one, and an alert on that series fires from the
// first scrape rather than from the first sweep of that result. Fails if a series is missing or
// starts anywhere but 0, which is what a sweep failing every run would look like for as long as
// nobody noticed.
func TestTheListenerRegistersTheSweepsCounterAtZero(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	settings := &webhookRedelivery{}
	settings.countOn(met)
	if settings.requests == nil || settings.sweeps == nil {
		t.Fatalf("countOn left a counter nil: requests %v, sweeps %v", settings.requests, settings.sweeps)
	}
	text := string(met.Text(redeliver.SweepsMetric, redeliver.RequestsMetric))
	for _, result := range []string{"complete", "cut_short", "gated", "standby", "allowance_spent", "allowance_unread", "failed"} {
		want := redeliver.SweepsMetric + `{result="` + result + `"} 0`
		if !strings.Contains(text, want) {
			t.Errorf("the sweeps counter has no series %q; got:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "# TYPE "+redeliver.RequestsMetric+" counter") {
		t.Errorf("the requests counter is not registered; got:\n%s", text)
	}
}

// A sweeper the listener builds carries both counters, so no sweep of a deployed listener counts
// into nothing. Fails if a counter is dropped between the settings and the sweeper.
func TestTheListenersSweeperCarriesBothCounters(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, nil)))
	if err != nil {
		t.Fatalf("read the sweep's settings: %v", err)
	}
	settings.countOn(met)
	sweeper := newWebhookRedeliverySweeper(settings, nil, 1, nil)
	if sweeper.Requests != settings.requests || sweeper.Sweeps != settings.sweeps {
		t.Errorf("the sweeper carries requests %v and sweeps %v; want the registered %v and %v",
			sweeper.Requests, sweeper.Sweeps, settings.requests, settings.sweeps)
	}
}

func TestTheListenerCountsOnlyTheCauseOfTheReportedHold(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, nil)))
	if err != nil {
		t.Fatal(err)
	}
	settings.countOn(met)
	sweeper := newWebhookRedeliverySweeper(settings, nil, 1, nil)
	sweeper.ReportHold(limitstate.Limit{Cause: githubrate.CauseBudgetFloor}, 0)
	text := string(met.Text(webhookRedeliveryHoldsMetric))
	for _, want := range []string{
		webhookRedeliveryHoldsMetric + `{caller="webhook_redelivery",cause="budget_floor"} 1`,
		webhookRedeliveryHoldsMetric + `{caller="webhook_redelivery",cause="own_backoff"} 0`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the listener's metrics have no %q:\n%s", want, text)
		}
	}
}

// A sweeper the listener builds paces its listing requests so that two sweepers overlapping during
// a rollout send fewer than GitHub's 900 points a minute for the endpoint, a point a request.
func TestTheListenersSweeperPacesItsListing(t *testing.T) {
	t.Parallel()
	settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, nil)))
	if err != nil {
		t.Fatalf("read the sweep's settings: %v", err)
	}
	pace := newWebhookRedeliverySweeper(settings, nil, 1, nil).ListingPace
	if pace <= 0 || 2*int64(time.Minute/pace) >= 900 {
		t.Errorf("the sweeper's listing pace is %s: two sweepers send %d listing requests a minute, want fewer than 900", pace, 2*int64(time.Minute/max(pace, 1)))
	}
}

// A sweeper the listener builds leaves a redelivery to its event for two of its sweep intervals
// (redeliver.Sweeper.EventWait) before it reads GitHub's OK attempts for the answer: the settler
// closes the record as the listener accepts the redelivery, and the read is left for the record
// that is still open then. Fails if the listener's sweeper reads at the next sweep, as a sweeper
// with no wait does, which spends the read on every redelivery the event already settled.
func TestTheListenersSweeperWaitsTwoIntervalsForTheEvent(t *testing.T) {
	t.Parallel()
	settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, nil)))
	if err != nil {
		t.Fatalf("read the sweep's settings: %v", err)
	}
	if wait := newWebhookRedeliverySweeper(settings, nil, 1, nil).EventWait; wait != 2*listenerWebhookRedeliveryInterval {
		t.Errorf("the sweeper waits %s for a redelivery's event, want two sweep intervals, %s", wait, 2*listenerWebhookRedeliveryInterval)
	}
}
