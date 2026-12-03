package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The server reads at a cut through the cut decorator that main composes over the pool it serves
// from (asof.WithCutDecorator): a Dispatch process booted by main answers an issue read at a cut
// with the issue as it stood then, and the same read with no cut with the issue as it stands. The
// store itself binds nothing (asof's TestTheCutDecoratorBindsEveryPath), so a process whose
// serving pool went without the decorator answers the read at the cut with the present title.
func TestServerComposesCutDecoratorAtBoot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	project := uniqueProjectKey(t, "CUT")
	process.createProject(t, project, "Reads at a cut")
	const before, after = "The title at the cut", "The title after the cut"
	key, _ := process.createIssueIn(t, project, before, "A spec.")

	// The cut is the database's clock once the issue is written, and the rename is written once
	// that clock has passed it, so the rename's event stands after the cut.
	var now time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	cut := asof.CutAt(now)
	testwait.Until(t, "the database's clock to pass the cut "+cut.String(), func() (time.Time, bool) {
		var clock time.Time
		var past bool
		if err := database.Pool.QueryRow(t.Context(), `select clock, clock > $1 from clock_timestamp() as database_clock(clock)`, cut.Time()).Scan(&clock, &past); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return clock, past
	})
	process.call(t, http.MethodPatch, "/api/v1/issues/"+key, `{"title":"`+after+`"}`, http.StatusOK)

	read := func(target string) (title, asOf string) {
		t.Helper()
		answer := process.send(t, http.MethodGet, target, "", asUser(dispatchTestLogin))
		if answer.status != http.StatusOK {
			t.Fatalf("GET %s: status %d, want 200: %s", target, answer.status, answer.body)
		}
		var issue struct {
			Title string `json:"title"`
		}
		if err := json.Unmarshal(answer.body, &issue); err != nil {
			t.Fatalf("decode GET %s: %v: %s", target, err, answer.body)
		}
		return issue.Title, answer.header.Get(contracts.DispatchAsOfHeader)
	}
	if title, asOf := read("/api/v1/issues/" + key); title != after || asOf != "" {
		t.Errorf("the present read of %s answers the title %q as of %q, want %q and no cut", key, title, asOf, after)
	}
	atCut := "/api/v1/issues/" + key + "?" + url.Values{"as_of": {cut.String()}}.Encode()
	if title, asOf := read(atCut); title != before || asOf != cut.String() {
		t.Errorf("the read of %s at the cut %s answers the title %q as of %q, want %q as of the cut: the serving pool reads at a cut through the cut decorator", key, cut, title, asOf, before)
	}
}
