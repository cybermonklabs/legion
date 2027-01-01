//go:build multiprocess && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func rosterEnv(listener *fakeListener) map[string]string {
	env := listener.processEnv()
	env["DISPATCH_TEST_ROUTE_ROSTER_TTL"] = stagedPastTheRun.String()
	return env
}

func (p *dispatchProcess) routeIssue(t *testing.T, project, title, route string) string {
	t.Helper()
	created := p.call(t, http.MethodPost, "/api/v1/issues",
		fmt.Sprintf(`{"project":%q,"title":%q,"force":true}`, project, title), http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("create issue: %v: %s", err, created)
	}
	p.call(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, fmt.Sprintf(`{"route":%q}`, route), http.StatusOK)
	return issue.Key
}

func (p *dispatchProcess) issueReach(t *testing.T, key string) string {
	t.Helper()
	var issue struct {
		RouteStatus *string `json:"route_status"`
		RouteHolder *string `json:"route_holder"`
	}
	answer := p.call(t, http.MethodGet, "/api/v1/issues/"+key, "", http.StatusOK)
	if err := json.Unmarshal(answer, &issue); err != nil {
		t.Fatalf("decode %s: %v: %s", key, err, answer)
	}
	orNull := func(value *string) string {
		if value == nil {
			return "null"
		}
		return *value
	}
	return orNull(issue.RouteStatus) + " " + orNull(issue.RouteHolder)
}

func (p *dispatchProcess) liveRoutesPage(t *testing.T, project string, limit, offset int) (keys []string, total int) {
	t.Helper()
	var page struct {
		Issues []struct {
			Key string `json:"key"`
		} `json:"issues"`
		Total int `json:"total"`
	}
	answer := p.call(t, http.MethodGet,
		fmt.Sprintf("/api/v1/issues?project=%s&route_status=live&limit=%d&offset=%d", project, limit, offset), "", http.StatusOK)
	if err := json.Unmarshal(answer, &page); err != nil {
		t.Fatalf("decode the page at offset %d: %v: %s", offset, err, answer)
	}
	for _, issue := range page.Issues {
		keys = append(keys, issue.Key)
	}
	return keys, page.Total
}

func (p *dispatchPair) awaitStoredRoster(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the listener's answer to be stored", func() bool {
		var stored bool
		if err := p.database.Pool.QueryRow(t.Context(), `select exists (select from route_roster where answered)`).Scan(&stored); err != nil {
			t.Fatalf("read the stored listener answer: %v", err)
		}
		return stored
	})
}

func TestBothProcessesJudgeARouteAgainstOneRoster(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	sre := listenerSession{SessionID: "sre-holder", Title: "sre", Roles: []string{"sre"}, Capabilities: []string{}}
	reviewer := listenerSession{SessionID: "reviewer-holder", Title: "reviewer", Roles: []string{"reviewer"}, Capabilities: []string{}}

	t.Run("an issue's route", func(t *testing.T) {
		listener := startFakeListener(t, sre)
		pair := startPair(t, rosterEnv(listener))
		project := uniqueProjectKey(t, "RST")
		pair.a.createProject(t, project, "One roster")
		key := pair.a.routeIssue(t, project, "Routed to sre", "role:sre")

		if got := pair.a.issueReach(t, key); got != "live sre-holder" {
			t.Fatalf("A reads %s while the listener lists the holder, want live sre-holder", got)
		}
		pair.awaitStoredRoster(t)
		listener.setSessions()
		for _, reader := range []*dispatchProcess{pair.b, pair.a} {
			if got := reader.issueReach(t, key); got != "live sre-holder" {
				t.Fatalf("%s reads %s after the listener stopped listing the holder, want the stored live sre-holder",
					pair.name(reader), got)
			}
		}
		if calls := listener.sessionListings(); calls != 1 {
			t.Fatalf("the listener answered %d live-list reads, want 1: both processes judge against one stored answer", calls)
		}
	})

	t.Run("a filtered page", func(t *testing.T) {
		listener := startFakeListener(t, sre)
		pair := startPair(t, rosterEnv(listener))
		project := uniqueProjectKey(t, "RSP")
		pair.a.createProject(t, project, "One roster, paged")
		routedToSRE := make([]string, 0, 6)
		for index := range 6 {
			routedToSRE = append(routedToSRE, pair.a.routeIssue(t, project, fmt.Sprintf("SRE work %d", index), "role:sre"))
			pair.a.routeIssue(t, project, fmt.Sprintf("Review work %d", index), "role:reviewer")
		}

		first, firstTotal := pair.a.liveRoutesPage(t, project, 3, 0)
		pair.awaitStoredRoster(t)
		listener.setSessions(reviewer)
		second, secondTotal := pair.b.liveRoutesPage(t, project, 3, 3)
		if firstTotal != 6 || secondTotal != 6 {
			t.Errorf("total reads %d on A and %d on B, want 6 on both", firstTotal, secondTotal)
		}
		paged := slices.Concat(first, second)
		slices.Sort(paged)
		want := slices.Clone(routedToSRE)
		slices.Sort(want)
		if !slices.Equal(paged, want) {
			t.Fatalf("page 1 on A holds %v and page 2 on B holds %v, want together exactly the issues routed to sre %v",
				first, second, routedToSRE)
		}
	})
}

func TestTheForgetHookReadsAgainOnBothProcessesAndKeepsTheirConnections(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := &dispatchPair{database: storetest.Open(t)}
	options := dispatchOptions{SigningKey: multiprocessSigningKey}
	pair.a = startDispatchProcessWith(t, pair.databaseURL(t), options)
	pair.b = startDispatchProcessWith(t, pair.databaseURL(t), options)
	pair.a.waitHealthy(t)
	pair.b.waitHealthy(t)
	ctx := context.Background()
	project := uniqueProjectKey(t, "FGT")
	pair.a.createProject(t, project, "Forget")
	key, _ := pair.a.createIssueIn(t, project, "Kept feed", "before")
	feed := "/api/v1/issues/" + key + "/events"
	kept := string(pair.b.call(t, http.MethodGet, feed, "", http.StatusOK))
	if again := string(pair.b.call(t, http.MethodGet, feed, "", http.StatusOK)); again != kept {
		t.Fatalf("B's feed of %s changed between two reads before any rewrite, so the kept answer cannot be told apart:\n%s\n%s", key, kept, again)
	}
	const rewritten = "2001-02-03T04:05:06"
	if moved, err := pair.database.Pool.Exec(ctx, `update events set created_at = $2::timestamptz where issue_key = $1`, key, rewritten+"Z"); err != nil || moved.RowsAffected() == 0 {
		t.Fatalf("rewrite the times of %s's events: %v (%d rows)", key, err, moved.RowsAffected())
	}
	if control := string(pair.b.call(t, http.MethodGet, feed, "", http.StatusOK)); control != kept {
		t.Fatalf("before the hook, B answered %s from the database, not from the bytes it kept, so the hook's effect cannot show:\n%s", feed, control)
	}
	reader, err := pair.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Release()
	backends := func(when string) string {
		t.Helper()
		var listed string
		if err := reader.QueryRow(ctx, `select coalesce(string_agg(pid::text || '@' || backend_start::text, ',' order by pid), '')
			from pg_stat_activity where datname = current_database() and backend_type = 'client backend' and pid <> pg_backend_pid()`).Scan(&listed); err != nil {
			t.Fatalf("list the backends %s: %v", when, err)
		}
		if listed == "" {
			t.Fatalf("no backend of either process is on the database %s, so a count of them shows nothing", when)
		}
		return listed
	}
	pair.a.call(t, http.MethodPost, "/api/v1/database/_test/forget", "", http.StatusOK)
	kept = string(pair.b.call(t, http.MethodGet, feed, "", http.StatusOK))
	if !strings.Contains(kept, rewritten) {
		t.Fatalf("after the forget hook was called on A, B still answered %s without the rewritten times %s:\n%s", feed, rewritten, kept)
	}
	before := backends("before the hook")
	pair.a.call(t, http.MethodPost, "/api/v1/database/_test/forget", "", http.StatusOK)
	if after := backends("after the hook"); after != before {
		t.Fatalf("the forget hook changed the processes' connections:\nbefore %s\nafter  %s", before, after)
	}
}
