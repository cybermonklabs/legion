//go:build testhooks

package apitest

import (
	"cmp"
	"net/url"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/filltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func FillTextVersions(t testing.TB, database *store.Store) {
	t.Helper()
	if err := filltest.ToHorizon(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
		t.Fatalf("fill the keyword table: %v", err)
	}
}

const AsOfReachMargin = 50 * time.Millisecond

func FillTextVersionsPast(t testing.TB, database *store.Store, cut asof.Cut) {
	t.Helper()
	FillTextVersionsPastWith(t, database, cut, func() { FillTextVersions(t, database) })
}

func FillTextVersionsPastWith(t testing.TB, database *store.Store, cut asof.Cut, fill func()) {
	t.Helper()
	AwaitDatabasePast(t, database, cut.Time().Add(cmp.Or(database.TextVersionsReachMargin, time.Second)))
	testwait.Until(t, "the keyword table's fill to store a reach at or past the cut "+cut.String()+" (the reach it stored)", func() (string, bool) {
		fill()
		var stored *time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			select (select reach from public.search_text_versions_fill where id = 1 and rules >= $1)
		`, store.TextVersionsRules).Scan(&stored); err != nil {
			t.Fatalf("read the keyword table's stored reach: %v", err)
		}
		if stored == nil {
			return "none", false
		}
		return stored.Format(time.RFC3339Nano), !stored.Before(cut.Time())
	})
}

func Keywords(q string) url.Values { return url.Values{"q": {q}, "keywords_only": {"true"}} }
