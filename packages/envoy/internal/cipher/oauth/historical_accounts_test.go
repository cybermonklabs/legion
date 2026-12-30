package oauth_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestHistoricalAccountSenderPagesRetriesAndResendsWithoutChangingOldRows(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	settings := h.settings(t)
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
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	repeated := slices.Clone(h.batches[3:])
	h.mu.Unlock()
	if len(repeated) != 2 || len(repeated[0].HistoricalAccounts) != 500 || len(repeated[1].HistoricalAccounts) != 1 {
		t.Fatalf("next pass did not restart: %v", historicalPageSizes(repeated))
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
	h.mu.Lock()
	restarted := slices.Clone(h.batches[5:])
	h.mu.Unlock()
	if len(restarted) != 2 || len(restarted[0].HistoricalAccounts) != 500 || len(restarted[1].HistoricalAccounts) != 1 {
		t.Fatalf("new process did not resend: %v", historicalPageSizes(restarted))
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
