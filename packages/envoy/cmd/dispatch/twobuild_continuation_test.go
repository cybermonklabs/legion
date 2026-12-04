//go:build twobuild

// The issue-list continuation half of the two-build suite: a continuation of GET /api/v2/issues
// and GET /api/v2/projects/{key}/issues across the previous build and this tree on the database
// both builds share (twobuild_harness_test.go holds the harness both builds start with).

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// TestAContinuationCrossesTheTwoBuildsAsThePreviousBuildDeclaresIt proves how /api/v2 issue-list
// continuations behave while a rolling release serves two builds over one database. A plain list
// answers the same items and total on both builds, and this build answers a first page with
// continuation=true and its Link rel="next". The previous build is then asked GET
// /api/v2/issues?continuation=true&limit=1, which must answer one of two shapes:
//
//   - 400 QUERY_KEY_UNKNOWN naming continuation (a build before continuations, as the previous
//     release in dispatch-two-builds): the previous build must then refuse this build's Link
//     target with 400 QUERY_KEY_UNKNOWN naming page_token and write no continuation row;
//   - 200 with Link rel="next" (a build that declares continuations, as dispatch-two-builds-same):
//     a continuation created by one build's first page must walk every later page on the other
//     build, answering each issue once in its order, in both directions on both routes.
//
// Base verdict: fails at the base commit (this build itself refuses continuation=true with 400
// QUERY_KEY_UNKNOWN and answers no Link rel="next").
func TestAContinuationCrossesTheTwoBuildsAsThePreviousBuildDeclaresIt(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)

	var versions []string
	if err := builds.database.Pool.QueryRow(context.Background(),
		"select coalesce(array_agg(version::text order by version), '{}') from schema_migrations").Scan(&versions); err != nil {
		t.Fatalf("read the migration versions the shared database holds: %v", err)
	}
	t.Logf("the database both builds share holds %d migration versions (schema_migrations): %v", len(versions), versions)

	project := uniqueProjectKey(t, "CONT")
	current.createProject(t, project, "Two-build continuations")
	const issueCount = 10
	for n := 1; n <= issueCount; n++ {
		current.createIssueIn(t, project, fmt.Sprintf("Two-build continuation issue %d", n), "Body.")
	}

	routes := []struct {
		name  string
		plain string
		cont  string
	}{
		{
			name:  "GET /api/v2/issues",
			plain: "/api/v2/issues?project=" + project + "&limit=25",
			cont:  "/api/v2/issues?project=" + project + "&limit=3&continuation=true",
		},
		{
			name:  "GET /api/v2/projects/{key}/issues",
			plain: "/api/v2/projects/" + project + "/issues?limit=25",
			cont:  "/api/v2/projects/" + project + "/issues?limit=3&continuation=true",
		},
	}

	wholeByRoute := map[string][]string{}
	for _, route := range routes {
		curPlain := decodeBuiltContinuationPage(t, builds.currentName()+" plain "+route.name,
			current.send(t, http.MethodGet, route.plain, "", asUser(dispatchTestLogin)))
		prevPlain := decodeBuiltContinuationPage(t, builds.previousName()+" plain "+route.name,
			previous.send(t, http.MethodGet, route.plain, "", asUser(dispatchTestLogin)))
		if curPlain.Total == nil || prevPlain.Total == nil || *curPlain.Total != issueCount || *prevPlain.Total != issueCount {
			t.Fatalf("plain %s totals: %s=%v %s=%v, want %d on both",
				route.name, builds.currentName(), curPlain.Total, builds.previousName(), prevPlain.Total, issueCount)
		}
		if !slices.Equal(curPlain.keys(), prevPlain.keys()) {
			t.Fatalf("plain %s items differ:\n%s: %v\n%s: %v",
				route.name, builds.currentName(), curPlain.keys(), builds.previousName(), prevPlain.keys())
		}
		wholeByRoute[route.name] = curPlain.keys()
	}

	curFirst := current.send(t, http.MethodGet, routes[0].cont, "", asUser(dispatchTestLogin))
	curFirstPage := decodeBuiltContinuationPage(t, builds.currentName()+" first page", curFirst)
	if len(curFirstPage.Items) != 3 || curFirstPage.Total == nil || *curFirstPage.Total != issueCount {
		t.Fatalf("the %s first page: %d items of %v, want 3 of %d", builds.currentName(), len(curFirstPage.Items), curFirstPage.Total, issueCount)
	}
	curNextTarget, _ := continuationNextTarget(t, builds.currentName()+" first page", curFirst)

	probe := previous.send(t, http.MethodGet, "/api/v2/issues?continuation=true&limit=1", "", asUser(dispatchTestLogin))
	switch probe.status {
	case http.StatusBadRequest:
		var refusal struct {
			Code string `json:"code"`
			Key  string `json:"key"`
		}
		_ = json.Unmarshal(probe.body, &refusal)
		if refusal.Code != apicode.QueryKeyUnknown.Name() || refusal.Key != "continuation" {
			t.Fatalf("the %s answered continuation=true with %s, want 400 %s naming continuation or 200 with rel=\"next\"",
				builds.previousName(), probe, apicode.QueryKeyUnknown.Name())
		}
		t.Logf("the %s declares no continuation (400 %s naming continuation); checking its refusal of this build's Link target",
			builds.previousName(), refusal.Code)

		before := continuationTablesDigest(t, builds.database)
		laterRefused := previous.send(t, http.MethodGet, curNextTarget, "", asUser(dispatchTestLogin))
		var laterBody struct {
			Code string `json:"code"`
			Key  string `json:"key"`
		}
		_ = json.Unmarshal(laterRefused.body, &laterBody)
		if laterRefused.status != http.StatusBadRequest || laterBody.Code != apicode.QueryKeyUnknown.Name() || laterBody.Key != "page_token" {
			t.Fatalf("the %s answered %s with %s, want 400 %s naming page_token",
				builds.previousName(), curNextTarget, laterRefused, apicode.QueryKeyUnknown.Name())
		}
		if after := continuationTablesDigest(t, builds.database); after != before {
			t.Fatalf("the %s wrote to the continuation tables while refusing %s", builds.previousName(), curNextTarget)
		}

	case http.StatusOK:
		if links := continuationNextLinks(probe.header); len(links) != 1 {
			t.Fatalf("the %s answered continuation=true 200 with Link rel=\"next\" %q, want exactly one", builds.previousName(), links)
		}
		t.Logf("the %s declares continuations (200 with rel=\"next\"); walking continuations across both builds in both directions", builds.previousName())

		walkAcross := func(t *testing.T, firstName string, firstProc *dispatchProcess, laterName string, laterProc *dispatchProcess, routeName, firstTarget string, want []string) {
			t.Helper()
			firstAns := firstProc.send(t, http.MethodGet, firstTarget, "", asUser(dispatchTestLogin))
			firstPage := decodeBuiltContinuationPage(t, firstName+" first page on "+routeName, firstAns)
			got := firstPage.keys()
			nextTarget, _ := continuationNextTarget(t, firstName+" first page on "+routeName, firstAns)
			pages := 1
			for {
				laterAns := laterProc.send(t, http.MethodGet, nextTarget, "", asUser(dispatchTestLogin))
				laterPage := decodeBuiltContinuationPage(t, fmt.Sprintf("%s page %d on %s", laterName, pages+1, routeName), laterAns)
				if laterPage.Total == nil || *laterPage.Total != len(want) {
					t.Fatalf("%s page %d on %s: total=%v, want %d", laterName, pages+1, routeName, laterPage.Total, len(want))
				}
				if laterPage.Offset != len(got) {
					t.Fatalf("%s page %d on %s: offset=%d, want %d", laterName, pages+1, routeName, laterPage.Offset, len(got))
				}
				got = append(got, laterPage.keys()...)
				pages++
				if len(continuationNextLinks(laterAns.header)) == 0 {
					break
				}
				nextTarget, _ = continuationNextTarget(t, fmt.Sprintf("%s page %d on %s", laterName, pages, routeName), laterAns)
			}
			if pages <= 3 {
				t.Fatalf("%s -> %s on %s read %d pages, want more than 3", firstName, laterName, routeName, pages)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("%s -> %s on %s answered %v, want %v", firstName, laterName, routeName, got, want)
			}
		}

		for _, route := range routes {
			walkAcross(t, builds.currentName(), current, builds.previousName(), previous, route.name, route.cont, wholeByRoute[route.name])
			walkAcross(t, builds.previousName(), previous, builds.currentName(), current, route.name, route.cont, wholeByRoute[route.name])
		}

	default:
		t.Fatalf("the %s answered continuation=true with %s, want 400 %s naming continuation or 200 with rel=\"next\"",
			builds.previousName(), probe, apicode.QueryKeyUnknown.Name())
	}
}
