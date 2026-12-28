package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// TestAMergeBotTextNamesNoHiddenPullRequest has readable pull requests leave a staging because of a hidden one, and
// holds what the merge bot then says to the issue and on the staging's page.
func TestAMergeBotTextNamesNoHiddenPullRequest(t *testing.T) {
	t.Parallel()
	t.Run("comment", func(t *testing.T) {
		t.Parallel()
		holdMergeBotComments(t)
	})
	t.Run("page", func(t *testing.T) {
		t.Parallel()
		holdMergeBotStagingPage(t)
	})
}

// holdMergeBotStagingPage reads the staging's page as alice, who owns the private project of #7007, and as bob, who does
// not see it. The control stores that no text names another pull request: bob then reads #7007 in it.
func holdMergeBotStagingPage(t *testing.T) {
	handler, database, _ := newTestServer(t, testServerOptions{mergeWindowRepos: []string{"acme/widgets"}})
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PRIV")
	createTestProject(t, handler, "OPEN")
	seedExec(t, database, "a visible project that holds the repository", `update projects set default_repo = 'acme/widgets' where key = 'OPEN'`)
	seedExec(t, database, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	seedRelationshipHead(t, database, "acme/widgets", 7007, "hidden-head", "PRIV-7007")
	seedReadPullRequest(t, database, "acme/widgets", 8, "departed-head")
	seedReadPullRequest(t, database, "acme/widgets", 9, "seen-head")
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	departed := mergebot.Member{Number: 8, Head: "departed-head", Rank: mergewindow.DeliveryRank{Known: true}}
	hidden := mergebot.Member{Number: 7007, Head: "hidden-head", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7007", Project: "PRIV"}}

	departures := []struct {
		name, reason, test string
		named              []int
		cut                bool
	}{
		{"a conflict with a hidden pull request that is no member", mergebot.LeftNotReady,
			"#8 (P2; approved at 8888888): #8 would add a conflict to #7007 (P0; queued) in `pkg/hidden.go`. #7007 merges first.", []int{7007}, true},
		{"a wait for a hidden layer", mergebot.LeftNotReady, "waits_for_layer: #7007", []int{7007}, true},
		{"a wait for a layer that Dispatch never saw", mergebot.LeftNotReady, "waits_for_layer: #4242", []int{4242}, true},
		{"a text whose names nobody stored, as an older build writes it", mergebot.LeftNotReady, "waits_for_layer: #7007", nil, true},
		{"a wait for a layer that the reader sees", mergebot.LeftNotReady, "waits_for_layer: #9", []int{9}, false},
		{"a cause that names no other pull request", mergebot.LeftNotReady, "design_gate_not_open", []int{}, false},
		{"a failed test, whose text names no pull request", mergebot.LeftOwnFailure, "//pkg:x_test", nil, false},
	}
	stagings := make([]string, len(departures))
	for i, departure := range departures {
		id := stagingDayRow(t, database, "acme/widgets", day.Add(time.Duration(i)*time.Minute), []mergebot.Member{departed})
		stagings[i] = id.String()
		seedExec(t, database, departure.name, `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test, named_pull_requests)
			values ('acme/widgets', $1, 8, 'departed-head', '', $2, 41, $3, $4)`, id, departure.reason, departure.test, departure.named)
	}
	above := stagingDayRow(t, database, "acme/widgets", day.Add(time.Hour), []mergebot.Member{hidden, {Number: 8, Head: "departed-head", Rank: departed.Rank, Lower: 7007}})
	seedExec(t, database, "a layer above a hidden member", `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test, named_pull_requests)
		values ('acme/widgets', $1, 8, 'departed-head', '', 'layer_below_left', 41, '#7007', '{7007}')`, above)

	read := func(login string) (map[string]mergeBotStagingLeftV2, string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/staging?repo=acme/widgets&day=2026-12-07", nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("the staging day as %s = %d %s", login, response.Code, response.Body)
		}
		raw := response.Body.String()
		left := map[string]mergeBotStagingLeftV2{}
		for _, staging := range decodeBody[mergeBotStagingsV2](t, response).Stagings {
			if len(staging.Left) != 1 {
				t.Fatalf("staging %s lists the departures %+v to %s, want one", staging.ID, staging.Left, login)
			}
			left[staging.ID] = staging.Left[0]
		}
		return left, raw
	}
	require := func(login string, cuts bool) {
		t.Helper()
		left, raw := read(login)
		for i, departure := range departures {
			want := mergeBotStagingLeftV2{Number: 8, Head: "departed-head", Reason: departure.reason, Run: 41, Test: departure.test}
			if cuts && departure.cut {
				want.Test = ""
			}
			if got, shown := left[stagings[i]]; !shown || got != want {
				t.Errorf("%s: %s reads %+v, want %+v", departure.name, login, got, want)
			}
		}
		if _, shown := left[above.String()]; shown == cuts {
			t.Errorf("%s reads the staging of a hidden member: %t, want %t", login, shown, !cuts)
		}
		if names := strings.Contains(raw, "#7007") || strings.Contains(raw, ":7007") || strings.Contains(raw, "pkg/hidden.go"); names == cuts {
			t.Errorf("the page names the hidden pull request to %s: %t, want %t: %s", login, names, !cuts, raw)
		}
	}
	require("alice", false)
	require("bob", true)

	seedExec(t, database, "the control: texts that name nobody", `update merge_bot_staging_left set named_pull_requests = '{}'`)
	if left, _ := read("bob"); left[stagings[0]].Test != departures[0].test {
		t.Errorf("bob reads %q where the text names nobody, want the text %q", left[stagings[0]].Test, departures[0].test)
	}
	seedExec(t, database, "the names as an older build leaves them", `update merge_bot_staging_left set named_pull_requests = null`)
	seedExec(t, database, "every project public", `update projects set visibility = 'public' where key = 'PRIV'`)
	require("bob", false)
}
