package oauth_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestHistoricalAccountSenderPagesRetriesAndResendsWithoutChangingOldRows(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	clk := clocktest.New(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	settings := h.settings(t)
	settings.Clock = clk
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = settings })
	principals := []string{f.config.Registry.PodPrincipal(account)}
	for i := range 500 {
		principals = append(principals, fmt.Sprintf("account:unlisted-%03d", i))
	}
	if _, err := f.store.RecordUse(t.Context(), oauthwire.NumberedUse{Kind: oauthwire.BeforeRecords, Session: "historical-paired", Principals: principals}); err != nil {
		t.Fatal(err)
	}
	var original string
	if err := f.pool.QueryRow(t.Context(), `select payload::text from oauth_token_facts where kind='before_records'`).Scan(&original); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.status = http.StatusServiceUnavailable
	h.mu.Unlock()
	if err := f.provider.SendSessionUses(t.Context()); err == nil {
		t.Fatal("failed mapping request was accepted")
	}
	h.mu.Lock()
	h.status = 0
	h.mu.Unlock()
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	batches := slices.Clone(h.batches)
	h.mu.Unlock()
	if len(batches) != 3 || len(batches[0].HistoricalAccounts) != 500 || len(batches[1].HistoricalAccounts) != 500 || len(batches[2].HistoricalAccounts) != 1 {
		t.Fatalf("mapping page sizes=%v", historicalPageSizes(batches))
	}
	for i := range batches[0].HistoricalAccounts {
		if batches[0].HistoricalAccounts[i].Principal != batches[1].HistoricalAccounts[i].Principal {
			t.Fatal("failed mapping page advanced its cursor")
		}
	}
	var got []string
	for _, batch := range batches[1:] {
		for _, mapping := range batch.HistoricalAccounts {
			got = append(got, mapping.Principal)
			_, projects, known := f.config.Registry.Policy().MappedProjects(mapping.Principal)
			if !known && mapping.Projects != nil || known && (mapping.Projects == nil || !slices.Equal(*mapping.Projects, projects)) {
				t.Fatalf("mapping state changed: %+v", mapping)
			}
		}
	}
	slices.Sort(got)
	slices.Sort(principals)
	if !slices.Equal(got, principals) {
		t.Fatal("mapping pass omitted retained principals")
	}
	read := len(batches)
	sizes := func() []int {
		all := h.messages()
		defer func() { read = len(all) }()
		return historicalPageSizes(all[read:])
	}
	f.sendsUses(t)
	if got := sizes(); !slices.Equal(got, []int{0}) {
		t.Fatalf("the message after the accounts carries %v of them, want none", got)
	}
	clk.Advance(5 * time.Minute)
	f.sendsUses(t)
	if got := sizes(); !slices.Equal(got, []int{500, 1}) {
		t.Fatalf("five minutes later the accounts went as %v, want all again", got)
	}
	h.mu.Lock()
	h.resets = 1
	h.mu.Unlock()
	f.sendsUses(t)
	if got := sizes(); !slices.Equal(got, []int{0, 500, 1}) {
		t.Fatalf("beside and after a reset the accounts went as %v, want all after it", got)
	}
	second := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
		c.Exchange = f.config
		copy := *settings
		copy.Metrics = metrics.New()
		c.Uses = &copy
	})
	if err := second.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := sizes(); !slices.Equal(got, []int{500, 1}) {
		t.Fatalf("a new process sent the accounts as %v, want all", got)
	}
	var after string
	if err := f.pool.QueryRow(t.Context(), `select payload::text from oauth_token_facts where kind='before_records'`).Scan(&after); err != nil || after != original {
		t.Fatalf("mapping changed immutable row: %v", err)
	}
}

func historicalPageSizes(batches []oauthwire.NumberedUses) []int {
	sizes := make([]int, len(batches))
	for i, batch := range batches {
		sizes[i] = len(batch.HistoricalAccounts)
	}
	return sizes
}
