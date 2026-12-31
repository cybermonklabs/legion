package oauth_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func messagesOf(recorder *logtest.Recorder) []string {
	var messages []string
	for _, record := range recorder.Records() {
		messages = append(messages, record.Message)
	}
	return messages
}

func renameTable(t *testing.T, f *exchangeFixture, from, to string) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), `alter table `+from+` rename to `+to); err != nil {
		t.Fatal(err)
	}
}

func TestEachFailureOfTheSessionUseSenderIsLoggedOnceAtItsStartAndOnceAtItsEnd(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, table    string
		status         int
		started, ended string
		unanswered     int
	}{
		{name: "the uses cannot be read", table: "oauth_token_facts_delivery",
			started: "broker: reading the session uses to send failed",
			ended:   "broker: reading the session uses to send succeeds again"},
		{name: "the older accounts cannot be read", table: "oauth_historical_principals",
			started: "broker: reading the accounts of older sessions failed",
			ended:   "broker: reading the accounts of older sessions succeeds again"},
		{name: "the answer cannot be stored", table: "oauth_restore_closures",
			started: "broker: storing Dispatch's answer to the session uses failed",
			ended:   "broker: storing Dispatch's answer to the session uses succeeds again"},
		{name: "Dispatch is unavailable", status: http.StatusServiceUnavailable, unanswered: 2,
			started: "broker: Dispatch gave no valid answer to the session uses",
			ended:   "broker: Dispatch gives valid answers to the session uses again"},
	} {
		t.Run(c.name, func(t *testing.T) {
			recorder := &logtest.Recorder{}
			h := newUsesHTTP(t)
			settings := h.settings(t)
			settings.Log = slog.New(recorder)
			f := newExchangeFixture(t, func(config *oauth.Config) { config.Uses = settings })
			h.status = c.status
			if c.table != "" {
				renameTable(t, f, c.table, c.table+"_away")
			}
			for range 2 {
				if err := f.provider.SendSessionUses(t.Context()); err == nil {
					t.Fatal("the broken exchange succeeded, so the test proves nothing")
				}
			}
			h.mu.Lock()
			h.status = 0
			h.mu.Unlock()
			if c.table != "" {
				renameTable(t, f, c.table+"_away", c.table)
			}
			for range 2 {
				if err := f.provider.SendSessionUses(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if got, want := messagesOf(recorder), []string{c.started, c.ended}; !slices.Equal(got, want) {
				t.Errorf("two failures and two successes logged %q, want %q", got, want)
			}
			scrape := httptest.NewRecorder()
			settings.Metrics.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if want := fmt.Sprintf("broker_session_use_messages_without_answer_total %d\n", c.unanswered); !strings.Contains(scrape.Body.String(), want) {
				t.Errorf("the metrics hold no line %q", want)
			}
		})
	}
}

func TestAFailingCountRefusesNoCredentialAndDropsNoConfirmation(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("rules on %t", on), func(t *testing.T) {
			t.Parallel()
			recorder := &logtest.Recorder{}
			h := newUsesHTTP(t)
			h.on = on
			settings := h.settings(t)
			settings.Log = slog.New(recorder)
			f := newExchangeFixture(t, func(config *oauth.Config) { config.Uses = settings })
			f.sendsUses(t)
			renameTable(t, f, "oauth_use_costs", "oauth_use_costs_away")
			f.registers(t, account, "uncounted-pod", "uncounted-session")
			if status, body := f.podAsks(t, account, "uncounted-pod", "uncounted-session"); status != http.StatusOK {
				t.Fatalf("a credential whose cost cannot be written = %d %v", status, body)
			}
			f.sendsUses(t)
			var confirmed int
			if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_confirmed_uses`).Scan(&confirmed); err != nil || confirmed != 1 {
				t.Errorf("the record holds %d confirmed uses, %v; want the one that Dispatch confirmed", confirmed, err)
			}
			if got, want := messagesOf(recorder), []string{"broker: writing down a new use for the counts failed"}; !slices.Equal(got, want) {
				t.Errorf("the failing counts logged %q, want %q", got, want)
			}
		})
	}
}

func TestAFailingCountOfSealedUsesIsLoggedOnceWhileTheSenderRuns(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	recorder := &logtest.Recorder{}
	settings := newUsesHTTP(t).settings(t)
	settings.Clock, settings.Log = clk, slog.New(recorder)
	f := newExchangeFixture(t, func(config *oauth.Config) { config.Uses = settings })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); f.provider.RunSessionUses(ctx) }()
	clk.AwaitArmedAt(t, "the send after the first", clk.Now().Add(5*time.Second))
	countTwice := func() {
		t.Helper()
		for range 2 {
			clk.AwaitArmedAt(t, "the next count", clk.Now().Add(time.Second))
			clk.Advance(time.Second)
		}
		clk.AwaitArmedAt(t, "the count after both", clk.Now().Add(time.Second))
	}
	renameTable(t, f, "oauth_use_costs", "oauth_use_costs_away")
	countTwice()
	renameTable(t, f, "oauth_use_costs_away", "oauth_use_costs")
	countTwice()
	cancel()
	testwait.Receive(t, "the sender's end", done)
	want := []string{"broker: counting the new uses of sealed sessions failed", "broker: counting the new uses of sealed sessions succeeds again"}
	if got := messagesOf(recorder); !slices.Equal(got, want) {
		t.Errorf("two failed counts and two good ones logged %q, want %q", got, want)
	}
}
