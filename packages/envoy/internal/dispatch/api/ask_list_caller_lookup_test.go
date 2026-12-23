package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each read of asks - the three lists, GET /api/v2/asks, GET /api/v2/issues/{key}/asks and GET
// /api/v2/artifacts/{id}/asks, and the read of one ask, GET /api/v2/asks/{id} - and each read that
// holds its rows or counts to its caller's projects beside them - both issue references reads and
// GET /api/v2/issues/{key} with both members that count backlinks - looks its caller up once a
// request (resolveCaller, completeAsksV2). The viewer is also resolved once, inside the
// repeatable-read transaction for the cross-project list and at the gate for the other reads.
// The browser sign-in reads the session on the pool the counter traces (shotSignIn). The
// round-trip tests of the issue read resolve their caller on the untraced pool instead
// (tracedIssueReadOptions). A lookup is the statement that holds actorReadText.
func TestEachAskReadLooksItsCallerUpOnceARequest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	cookies, cookie := shotSignIn(t, database, traced)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: traced, identity: cookies})
	asPerson := asShotPerson(t, handler, cookie)
	issue := createInteractionIssue(t, asPerson, "ASKLOOK", "The asked issue", "A spec.\n")
	opened := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which way first?", "actor": sessionActor(),
	})
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the issue's ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	ask := decodeBody[model.Ask](t, opened).ID
	// GET /api/v2/artifacts/{id}/asks lists a project document's asks alone: an issue's document
	// is refused 400 ARTIFACT_LINKED.
	document := createProjectDocument(t, asPerson, "ASKLOOK", "Runbook", "# Runbook\n")
	onDocument := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Which step first?", "actor": sessionActor(),
	})
	if onDocument.Code != http.StatusCreated {
		t.Fatalf("open the document's ask: status=%d body=%s", onDocument.Code, onDocument.Body.String())
	}

	// A list answers its total and no id, and the read of one ask its id and no total, so each
	// read's answer is held to both; a read that answers no ask is held to what holds instead.
	for _, read := range []struct {
		route, target string
		// total is how many asks the read lists, id the ask it reads, and which says what they are.
		total    int
		id       string
		which    string
		document string
		// holds are words the answer of a read that answers no ask holds.
		holds []string
	}{
		{route: "GET /api/v2/asks", target: "/api/v2/asks", total: 2, which: "both open asks, the issue's and the document's"},
		{route: "GET /api/v2/asks?source=artifact:<id>", target: "/api/v2/asks?source=artifact:" + document.ID,
			document: document.ID, which: "the document's map, which has no question blocks"},
		{route: "GET /api/v2/asks?source=artifact:<prefix>", target: "/api/v2/asks?source=artifact:" + document.ID[:13],
			document: document.ID, which: "the same empty question map, named by a prefix"},
		{route: "GET /api/v2/issues/{key}/asks", target: "/api/v2/issues/" + issue.Key + "/asks", total: 1, which: "the ask opened on " + issue.Key},
		{route: "GET /api/v2/artifacts/{id}/asks", target: "/api/v2/artifacts/" + document.ID + "/asks", total: 1, which: "the ask opened on the document"},
		{route: "GET /api/v2/asks/{id}", target: "/api/v2/asks/" + ask, id: ask, which: "the ask opened on " + issue.Key},
		{route: "GET /api/v1/issues/{key}/references", target: "/api/v1/issues/" + issue.Key + "/references", holds: []string{`"linked_from":`}},
		{route: "GET /api/v2/issues/{key}/references?relation=linked_from", target: "/api/v2/issues/" + issue.Key + "/references?relation=linked_from", holds: []string{`"total":`}},
		{route: "GET /api/v2/issues/{key}?include=referenced_by_count,open_asks", target: "/api/v2/issues/" + issue.Key + "?include=referenced_by_count,open_asks",
			holds: []string{`"referenced_by_count":`, `"` + ask + `"`}},
	} {
		t.Run(read.route, func(t *testing.T) {
			counter.takeBatched()
			response := countedGet(t, asPerson, read.target)
			// Work the read detached runs on a context of the request's, so its statements are
			// the read's own: they are counted once it has ended.
			served.detached.Wait()
			trips, batched := counter.takeBatched()
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", read.route, response.Code, response.Body.String())
			}
			path, _, _ := strings.Cut(read.target, "?")
			if path == "/api/v2/asks" {
				begin := slices.IndexFunc(trips, func(sql string) bool {
					return strings.HasPrefix(sql, "begin isolation level repeatable read read only")
				})
				viewer := slices.IndexFunc(trips, isViewerResolve)
				if begin < 0 || viewer <= begin {
					t.Errorf("%s did not resolve its viewer in its read snapshot:\n%s", read.route, strings.Join(roundTripLines(trips), "\n"))
				}
			}
			trips = withoutViewerResolve(t, trips)
			for _, held := range read.holds {
				if !strings.Contains(response.Body.String(), held) {
					t.Fatalf("%s answered no %s: %s", read.route, held, response.Body.String())
				}
			}
			if read.holds == nil {
				answer := decodeBody[struct {
					Total    int    `json:"total"`
					ID       string `json:"id"`
					Document string `json:"document"`
				}](t, response)
				if answer.Total != read.total || answer.ID != read.id || answer.Document != read.document {
					t.Fatalf("%s answered total %d, id %q and document %q, want %d, %q and %q, %s: %s",
						read.route, answer.Total, answer.ID, answer.Document, read.total, read.id, read.document, read.which, response.Body.String())
				}
			}
			// A batch is one round trip of the statements it holds (roundTrips), so the
			// statements are the round trips but each batch, and every statement a batch held.
			statements := len(batched)
			for _, trip := range trips {
				if !strings.HasPrefix(trip, "batch of ") {
					statements++
				}
			}
			lookups := countStatements(trips, actorReadText) + countStatements(batched, actorReadText)
			t.Logf("%s sent %d statements in %d round trips, %d of them a lookup of its caller's session",
				read.route, statements, len(trips), lookups)
			if lookups != 1 {
				t.Errorf("%s looked its caller's session up %d times, want once:\n%s",
					read.route, lookups, strings.Join(roundTripLines(trips), "\n"))
			}
		})
	}
}
