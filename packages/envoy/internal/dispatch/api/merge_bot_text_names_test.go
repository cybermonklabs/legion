package api

import (
	"net/http"
	"slices"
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
	t.Run("lender", func(t *testing.T) {
		t.Parallel()
		holdMergeBotLender(t)
	})
}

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
		{"a failed test, whose label can name any pull request", mergebot.LeftOwnFailure, "//pkg:pr-#7007_test", nil, true},
		{"a test that failed alone, whose label can name any pull request", mergebot.LeftFailedAlone, "//pkg:pr-#7007_test", nil, true},
		{"a conflict in a path that can name any pull request", mergebot.LeftConflict, "docs/pr-#7007.md", nil, true},
		{"a cancelled job, whose name can name any pull request", mergebot.LeftCancelledThrice, "Retest PR #7007", nil, true},
	}
	stagings := make([]string, len(departures))
	for i, departure := range departures {
		id := stagingDayRow(t, database, "acme/widgets", day.Add(time.Duration(i)*time.Minute), []mergebot.Member{departed})
		stagings[i] = id.String()
		seedExec(t, database, departure.name, `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test, named_pull_requests)
			values ('acme/widgets', $1, 8, 'departed-head', '', $2, 41, $3, $4)`, id, departure.reason, departure.test, departure.named)
	}
	seedExec(t, database, "a target it retried", `update merge_bot_stagings set retried = array['//pkg:pr-#7007_test'] where id = $1::uuid`, stagings[0])
	seedExec(t, database, "a push of that retry", `insert into merge_bot_staging_pushes (repo, staging, n, ref, reason, retry, intended_at)
		values ('acme/widgets', $1::uuid, 1, 'automation/merge-bot/staging/1', 'retry', '[{"Target":"//pkg:pr-#7007_test","Key":"input-key","Members":[8]}]', $2)`, stagings[0], day)
	seedExec(t, database, "a job it saw cancelled", `insert into merge_bot_staging_cancels (repo, staging, n, run, work)
		values ('acme/widgets', $1::uuid, 1, 41, 'Retest PR #7007')`, stagings[0])
	seedExec(t, database, "a tree check on a branch whose name holds a number", `insert into merge_bot_tree_checks
		(repo, id, kind, head_sha, head_ref, base_sha, members, verdict, state, check_run, ci_run, ci_sends, intended_at, sending_at)
		values ('acme/widgets', $1::uuid, 'merge_group', 'departed-head', 'refs/heads/gh-readonly-queue/release-#7007/pr-8-base', 'base',
			'[{"number":8,"head":"departed-head","position":1}]', 'runs_ci', 'ci_running', 501, 601, 2, $2, $2)`, stagings[0], day)
	above := stagingDayRow(t, database, "acme/widgets", day.Add(time.Hour), []mergebot.Member{hidden, {Number: 8, Head: "departed-head", Rank: departed.Rank, Lower: 7007}})
	seedExec(t, database, "a layer above a hidden member", `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test, named_pull_requests)
		values ('acme/widgets', $1, 8, 'departed-head', '', 'layer_below_left', 41, '#7007', '{7007}')`, above)

	read := func(login string) (map[string]mergeBotStagingV2, string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/staging?repo=acme/widgets&day=2026-12-07", nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("the staging day as %s = %d %s", login, response.Code, response.Body)
		}
		raw := response.Body.String()
		rows := map[string]mergeBotStagingV2{}
		for _, staging := range decodeBody[mergeBotStagingsV2](t, response).Stagings {
			if len(staging.Left) != 1 {
				t.Fatalf("staging %s lists the departures %+v to %s, want one", staging.ID, staging.Left, login)
			}
			rows[staging.ID] = staging
		}
		return rows, raw
	}
	require := func(login string, cuts bool) {
		t.Helper()
		rows, raw := read(login)
		for i, departure := range departures {
			want := mergeBotStagingLeftV2{Number: 8, Head: "departed-head", Reason: departure.reason, Run: 41, Test: departure.test}
			if cuts && departure.cut {
				want.Test = ""
			}
			if got, shown := rows[stagings[i]]; !shown || got.Left[0] != want {
				t.Errorf("%s: %s reads %+v, want %+v", departure.name, login, got.Left, want)
			}
		}
		var retry []mergeBotRetryPairV2
		for _, push := range rows[stagings[0]].Pushes {
			retry = append(retry, push.Retry...)
		}
		wantRetried, wantCancels, wantRetry := []string{"//pkg:pr-#7007_test"}, []mergeBotStagingCancelV2{{Work: "Retest PR #7007", Count: 1}}, []mergeBotRetryPairV2{{Target: "//pkg:pr-#7007_test", Key: "input-key"}}
		if cuts {
			wantRetried, wantCancels, wantRetry = nil, nil, nil
		}
		if got := rows[stagings[0]]; !slices.Equal(got.Retried, wantRetried) || !slices.Equal(got.Cancels, wantCancels) || !slices.Equal(retry, wantRetry) {
			t.Errorf("%s reads the retried targets %q, the cancelled work %+v and the retries %+v, want %q, %+v and %+v",
				login, got.Retried, got.Cancels, retry, wantRetried, wantCancels, wantRetry)
		}
		if _, shown := rows[above.String()]; shown == cuts {
			t.Errorf("%s reads the staging of a hidden member: %t, want %t", login, shown, !cuts)
		}
		if names := strings.Contains(raw, "#7007") || strings.Contains(raw, ":7007") || strings.Contains(raw, "pkg/hidden.go"); names == cuts {
			t.Errorf("the page names the hidden pull request to %s: %t, want %t: %s", login, names, !cuts, raw)
		}
		checks := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/tree-checks?repo=acme/widgets&day=2026-12-07", nil, login)
		requireTaken(t, "read the tree checks as "+login, checks, http.StatusOK)
		if names := strings.Contains(checks.Body.String(), "#7007"); names == cuts {
			t.Errorf("the tree checks name the hidden pull request to %s: %t, want %t: %s", login, names, !cuts, checks.Body)
		}
	}
	require("alice", false)
	require("bob", true)

	seedExec(t, database, "the control: texts that name nobody", `update merge_bot_staging_left set named_pull_requests = '{}'`)
	if rows, _ := read("bob"); rows[stagings[0]].Left[0].Test != departures[0].test {
		t.Errorf("bob reads %q where the text names nobody, want the text %q", rows[stagings[0]].Left[0].Test, departures[0].test)
	}
	seedExec(t, database, "the names as an older build leaves them", `update merge_bot_staging_left set named_pull_requests = null`)
	seedExec(t, database, "every project public", `update projects set visibility = 'public' where key = 'PRIV'`)
	require("bob", false)
}

func holdMergeBotLender(t *testing.T) {
	inherits := func(rank string) string {
		return "#2 (HIDDEN-1 at board rank U, " + rank + " waits on it through blocked_by; approved at 2222222): " +
			"#2 would add a conflict to #41 (HIDDEN-2 at board rank a; queued) in `pkg/x.go`. #41 merges first."
	}
	named := inherits("inheriting the rank of OTHER-5 at board rank 0A, which")
	unnamed := inherits("inheriting a higher rank from an unfinished issue that")
	ownNamed := inherits("inheriting the rank of HIDDEN-5 at board rank 0A, which")
	moved := strings.Replace(ownNamed, "HIDDEN-1 at board rank U", "OTHER-5 at board rank 0A", 1)
	for _, tc := range []struct {
		name, other string
		limited     bool
		text, want  string
	}{
		{"an issue that a limited member who reads the comment may not see", "public", true, named, unnamed},
		{"an issue of a private project", "private", false, named, unnamed},
		{"an issue of the comment's own project", "public", true, ownNamed, ownNamed},
		{"an issue with everything public and nobody limited", "public", false, named, named},
		{"an issue that a limited member may not see and that #2 had before", "public", true, moved, ""},
		{"an issue that #2 had before, with everything public and nobody limited", "public", false, moved, moved},
	} {
		t.Run("comment on "+tc.name, func(t *testing.T) {
			t.Parallel()
			teller, database, left := newTellerCase(t, mergebot.ModeLand)
			seedExec(t, database, "the told project public", `update projects set visibility = 'public' where key = 'HIDDEN'`)
			seedExec(t, database, "the lender's project", `insert into projects(key,name,default_assignee,visibility,owner) values('OTHER','Other','alice',$1,'alice')`, tc.other)
			if tc.limited {
				seedExec(t, database, "a limited member", `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`)
			}
			seedLowerLayer(t, database, true, "HIDDEN-2")
			left.Reason, left.Test, left.Named = mergebot.LeftNotReady, tc.text, []int{41}
			if told, err := teller.Tell(t.Context(), left); !told || err != nil {
				t.Fatalf("Tell = %t %v", told, err)
			}
			var body string
			if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
				t.Fatal(err)
			}
			want := "\nNot ready:\n```\n" + strings.ReplaceAll(tc.want, ", ", "\n") + "\n```"
			if tc.want == "" {
				if strings.Contains(body, "OTHER-") || strings.Contains(body, "board rank") || strings.Contains(body, "Not ready:") {
					t.Errorf("the comment reads\n%q\nwant its cause left out", body)
				}
			} else if !strings.Contains(body, want) {
				t.Errorf("the comment reads\n%q\nwant in it\n%q", body, want)
			}
		})
	}
	t.Run("page", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := newTestServer(t, testServerOptions{mergeWindowRepos: []string{"acme/widgets"}})
		seedPeople(t, database, "alice", "bob")
		createTestProject(t, handler, "OTHER")
		createTestProject(t, handler, "HIDDEN")
		seedExec(t, database, "a visible project that holds the repository", `update projects set default_repo = 'acme/widgets' where key = 'HIDDEN'`)
		seedExec(t, database, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = 'OTHER'`)
		seedReadPullRequest(t, database, "acme/widgets", 2, "departed-head")
		seedReadPullRequest(t, database, "acme/widgets", 41, "seen-head")
		departed := mergebot.Member{Number: 2, Head: "departed-head", Rank: mergewindow.DeliveryRank{Known: true}}
		lines := []string{named, moved}
		for i, line := range lines {
			at := time.Date(2026, 12, 7, 0, i, 0, 0, time.UTC)
			id := stagingDayRow(t, database, "acme/widgets", at, []mergebot.Member{departed})
			seedExec(t, database, "a departure whose text names an issue of OTHER", `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test, named_pull_requests)
				values ('acme/widgets', $1, 2, 'departed-head', '', $2, 41, $3, '{41}')`, id, mergebot.LeftNotReady, line)
		}
		require := func(login string, want ...string) {
			t.Helper()
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/staging?repo=acme/widgets&day=2026-12-07", nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("the staging day as %s = %d %s", login, response.Code, response.Body)
			}
			var texts []string
			for _, staging := range decodeBody[mergeBotStagingsV2](t, response).Stagings {
				for _, left := range staging.Left {
					if left.Reason != mergebot.LeftNotReady {
						t.Errorf("%s reads the reason %q, want %q", login, left.Reason, mergebot.LeftNotReady)
					}
					texts = append(texts, left.Test)
				}
			}
			if !slices.Equal(texts, want) {
				t.Errorf("%s reads the texts %q, want %q", login, texts, want)
			}
		}
		require("alice", lines...)
		require("bob", "", "")
		seedExec(t, database, "every project public", `update projects set visibility = 'public' where key = 'OTHER'`)
		require("bob", lines...)
	})
}
