package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The pages these tests read as: an earlier page names its build and not the document-delete
// capability, and a current page names both. A request with neither is an agent's or the command
// line's.
const (
	earlierPageBuild = "/assets/index-earlier.js"
	currentPageBuild = "/assets/index-current.js"
)

// readAsEarlierPage reads target as a page of a build before the document-delete capability.
func readAsEarlierPage(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	return readAsPage(t, handler, target, earlierPageBuild, "")
}

// readAsCurrentPage reads target as a page that names the document-delete capability.
func readAsCurrentPage(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	return readAsPage(t, handler, target, currentPageBuild, contracts.WebCapabilityDocumentDelete)
}

// readAsPage reads target as alice's page of build, naming capabilities where it has any.
func readAsPage(t *testing.T, handler http.Handler, target, build, capabilities string) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
	request.Header.Set(contracts.DispatchWebBuildHeader, build)
	if capabilities != "" {
		request.Header.Set(contracts.DispatchWebCapabilitiesHeader, capabilities)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// issueLogEvent is one event of an issue's log as Postgres holds it.
type issueLogEvent struct {
	id   int64
	seq  int
	kind string
}

// issueEventLog is every event of the issue, oldest first.
func issueEventLog(t *testing.T, database *store.Store, issue string) []issueLogEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select id, seq, type from events where issue_key = $1 order by seq`, issue)
	if err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	defer rows.Close()
	var log []issueLogEvent
	for rows.Next() {
		var event issueLogEvent
		if err := rows.Scan(&event.id, &event.seq, &event.kind); err != nil {
			t.Fatalf("scan an event of %s: %v", issue, err)
		}
		log = append(log, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	return log
}

// appendTestIssueEvent appends one event of kind, naming document in its payload as a removal and a
// restore name theirs, through the events test hook: this release writes no delete mark, so it
// appends no artifact.restored and no marked removal of its own, and a test has no other way to put
// one in the log.
func appendTestIssueEvent(t *testing.T, handler http.Handler, issue, kind, document string) model.Event {
	t.Helper()
	return appendTestIssueEventPayload(t, handler, issue, kind, map[string]any{"artifact": map[string]any{"id": document}})
}

// appendMarkedRemoval appends, through the events test hook, the artifact.removed of document that a
// delete of a written document writes: its payload holds contracts.ArtifactRemovedMarkedField true.
func appendMarkedRemoval(t *testing.T, handler http.Handler, issue, document string) model.Event {
	t.Helper()
	return appendTestIssueEventPayload(t, handler, issue, artifactRemovedEventType, map[string]any{
		"artifact":                           map[string]any{"id": document},
		contracts.ArtifactRemovedMarkedField: true,
	})
}

// appendTestIssueEventPayload appends one event of kind with payload through the events test hook.
func appendTestIssueEventPayload(t *testing.T, handler http.Handler, issue, kind string, payload map[string]any) model.Event {
	t.Helper()
	answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/_test/events", map[string]any{
		"type":    kind,
		"payload": payload,
	}, "alice")
	if answer.Code != http.StatusCreated {
		t.Fatalf("append %s %v to %s: %d %s, want 201", kind, payload, issue, answer.Code, answer.Body.String())
	}
	return decodeBody[model.Event](t, answer)
}

// turnEventOmissionOff turns off, through the switches test hook, the omission of the events an
// earlier page cannot draw, so a test can show what the omission stops.
func turnEventOmissionOff(t *testing.T, handler http.Handler) {
	t.Helper()
	answer := dispatchRequest(t, handler, http.MethodPut, "/api/v1/artifacts/_test/safe-delete",
		map[string]any{"event_omission_off": true}, "alice")
	if answer.Code != http.StatusNoContent {
		t.Fatalf("turn the event omission off: %d %s, want 204", answer.Code, answer.Body.String())
	}
}

// eventSeqsOf is the seq of each event of a /api/v1 feed's page.
func eventSeqsOf(t *testing.T, response *httptest.ResponseRecorder) []int {
	t.Helper()
	return seqsOfEvents(t, read200[[]model.Event](t, response))
}

// eventSeqsOfV2 is the seq of each event of a /api/v2 feed's page.
func eventSeqsOfV2(t *testing.T, response *httptest.ResponseRecorder) []int {
	t.Helper()
	return seqsOfEvents(t, read200[page[model.Event]](t, response).Items)
}

func seqsOfEvents(t *testing.T, events []model.Event) []int {
	t.Helper()
	seqs := make([]int, len(events))
	for index, event := range events {
		seqs[index] = event.Seq
	}
	return seqs
}

// eventSeqsOfPages is the seq of each event of the one issue a /api/v2/events/pages read names.
func eventSeqsOfPages(t *testing.T, response *httptest.ResponseRecorder) []int {
	t.Helper()
	answer := readEventPagesTestAnswer(t, response)
	if len(answer.Pages) != 1 {
		t.Fatalf("the report holds %d pages, want the one issue's", len(answer.Pages))
	}
	seqs := make([]int, len(answer.Pages[0].Events))
	for index, event := range answer.Pages[0].Events {
		if err := json.Unmarshal(event["seq"], &seqs[index]); err != nil {
			t.Fatalf("read the seq of event %d: %v", index, err)
		}
	}
	return seqs
}

// read200 is the body of an answer that must be 200.
func read200[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read: %d %s, want 200", response.Code, response.Body.String())
	}
	return decodeBody[T](t, response)
}

// pagedSeqs pages a route to the issue's first event, newest first, as a v37 page's History and
// Activity page it: each page below the last seq of the one before, ending at the first page that
// holds fewer than limit events. It answers the seq of every event the pages gave, in their order;
// target builds the page below the seq it is given, and the first page is read below none.
func pagedSeqs(t *testing.T, read func(string) *httptest.ResponseRecorder, target func(below *int) string, seqs func(*testing.T, *httptest.ResponseRecorder) []int, limit int) []int {
	t.Helper()
	var paged []int
	var below *int
	for round := range 10 {
		got := seqs(t, read(target(below)))
		paged = append(paged, got...)
		if len(got) < limit {
			return paged
		}
		last := got[len(got)-1]
		below = &last
		if round == 9 {
			t.Fatalf("the route answered 10 pages and no end, the last below %d", last)
		}
	}
	return paged
}

// TestAnEarlierPageReadsNoRestoreEvent: an issue's events are answered to a page of a build before
// the document-delete capability without the restores it cannot draw, on each of the three reads
// such a page makes - GET /api/v1/issues/{key}/events, its /api/v2 successor and
// GET /api/v2/events/pages - and with every other event, in order and with no gap, however many
// pages it reads to the issue's first event. A current page and a caller that names no build read
// every event, each under an ETag and a kept answer of its own, and the test hook that turns the
// omission off answers an earlier page every event.
func TestAnEarlierPageReadsNoRestoreEvent(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	issue := createPlainIssue(t, handler, "TEST")
	document := createIssueDocument(t, handler, issue, "notes.md", "# Notes\n\nA line.\n")
	awaitSettled(t, database, document.ID)
	awaitBackgroundWrites(t, served)

	// The issue's log holds 450 events, 60 of them restores, spread evenly through it.
	const allEvents, restores = 450, 60
	held := len(issueEventLog(t, database, issue))
	filler := allEvents - restores - held
	if filler < restores {
		t.Fatalf("the issue's fixtures left %d events, too many to spread %d restores through %d", held, restores, allEvents)
	}
	for round := range restores {
		seeded := filler / restores
		if round < filler%restores {
			seeded++
		}
		seedEvents(t, database, issue, seeded, 0)
		appendTestIssueEvent(t, handler, issue, artifactRestoredEventType, document.ID)
	}

	log := issueEventLog(t, database, issue)
	var everySeq, keptSeqs []int
	var keptIDs []int64
	var restoreID int64
	for _, event := range log {
		everySeq = append(everySeq, event.seq)
		if event.kind != artifactRestoredEventType {
			keptSeqs = append(keptSeqs, event.seq)
			keptIDs = append(keptIDs, event.id)
			continue
		}
		if restoreID == 0 {
			restoreID = event.id
		}
	}
	if len(everySeq) != allEvents || len(keptSeqs) != allEvents-restores {
		t.Fatalf("the issue's log holds %d events, %d of them restores; want %d and %d", len(everySeq), len(everySeq)-len(keptSeqs), allEvents, restores)
	}
	slices.Reverse(everySeq)
	slices.Reverse(keptSeqs)

	feed := "/api/v1/issues/" + issue + "/events"
	feedV2 := "/api/v2/issues/" + issue + "/events"
	pages := "/api/v2/events/pages?issue=" + issue
	below := func(target string, parameter string) func(*int) string {
		return func(seq *int) string {
			if seq == nil {
				return target
			}
			return target + "&" + parameter + "=" + strconv.Itoa(*seq)
		}
	}
	for _, route := range []struct {
		name   string
		target func(below *int) string
		seqs   func(*testing.T, *httptest.ResponseRecorder) []int
	}{
		{"GET /api/v1/issues/{key}/events", below(feed+"?order=desc&limit=200", "before"), eventSeqsOf},
		{"GET /api/v2/issues/{key}/events", below(feedV2+"?sort=-seq&limit=200", "before"), eventSeqsOfV2},
		{"GET /api/v2/events/pages", func(seq *int) string {
			target := pages + "&events_limit=200"
			if seq != nil {
				target += "&issue_before=" + issue + ":" + strconv.Itoa(*seq)
			}
			return target
		}, eventSeqsOfPages},
	} {
		t.Run(route.name, func(t *testing.T) {
			earlier := pagedSeqs(t, func(target string) *httptest.ResponseRecorder {
				return readAsEarlierPage(t, handler, target)
			}, route.target, route.seqs, 200)
			if !slices.Equal(earlier, keptSeqs) {
				t.Errorf("an earlier page paged %d events of %s, want the %d that are no restore, in order with no gap (first difference at %s)",
					len(earlier), route.name, len(keptSeqs), firstSeqDifference(earlier, keptSeqs))
			}
			current := pagedSeqs(t, func(target string) *httptest.ResponseRecorder {
				return readAsCurrentPage(t, handler, target)
			}, route.target, route.seqs, 200)
			if !slices.Equal(current, everySeq) {
				t.Errorf("a current page paged %d events of %s, want every one of the %d (first difference at %s)",
					len(current), route.name, len(everySeq), firstSeqDifference(current, everySeq))
			}
		})
	}

	t.Run("the totals of the /api/v2 feed", func(t *testing.T) {
		earlier := read200[page[model.Event]](t, readAsEarlierPage(t, handler, feedV2+"?limit=1"))
		current := read200[page[model.Event]](t, readAsCurrentPage(t, handler, feedV2+"?limit=1"))
		if earlier.Total != allEvents-restores || current.Total != allEvents {
			t.Errorf("the /api/v2 feed counts %d events for an earlier page and %d for a current one, want %d and %d",
				earlier.Total, current.Total, allEvents-restores, allEvents)
		}
	})

	t.Run("ten alternating reads against one server", func(t *testing.T) {
		newest := feed + "?order=desc&limit=50"
		var earlierETag, currentETag string
		for round := range 5 {
			earlier := readAsEarlierPage(t, handler, newest)
			current := readAsCurrentPage(t, handler, newest)
			earlierRestores := countRestores(t, read200[[]model.Event](t, earlier))
			currentRestores := countRestores(t, read200[[]model.Event](t, current))
			if earlierRestores != 0 || currentRestores == 0 {
				t.Fatalf("round %d: the earlier page's page holds %d restores and the current page's %d, want none and some",
					round, earlierRestores, currentRestores)
			}
			if earlier.Header().Get("ETag") == current.Header().Get("ETag") {
				t.Fatalf("round %d: both pages were answered the ETag %s, want one of its own each", round, earlier.Header().Get("ETag"))
			}
			if round == 0 {
				earlierETag, currentETag = earlier.Header().Get("ETag"), current.Header().Get("ETag")
				continue
			}
			if earlier.Header().Get("ETag") != earlierETag || current.Header().Get("ETag") != currentETag {
				t.Fatalf("round %d: the ETags moved to %s and %s, want the %s and %s of the first read",
					round, earlier.Header().Get("ETag"), current.Header().Get("ETag"), earlierETag, currentETag)
			}
		}
		// A caller that names no build, an agent's or the command line's, reads the whole feed: the
		// current page's answer, under its validator.
		agent := dispatchRequest(t, handler, http.MethodGet, newest, nil, "alice")
		if restores := countRestores(t, read200[[]model.Event](t, agent)); restores == 0 || agent.Header().Get("ETag") != currentETag {
			t.Errorf("a caller that names no build read %d restores under the ETag %s, want the current page's some and %s",
				restores, agent.Header().Get("ETag"), currentETag)
		}
	})

	t.Run("a pinned-id read that names a restore", func(t *testing.T) {
		named := []int64{keptIDs[0], restoreID, keptIDs[len(keptIDs)-1]}
		ids := make([]string, len(named))
		for index, id := range named {
			ids[index] = strconv.FormatInt(id, 10)
		}
		target := feed + "?ids=" + strings.Join(ids, ",")
		earlier := read200[[]model.Event](t, readAsEarlierPage(t, handler, target))
		current := read200[[]model.Event](t, readAsCurrentPage(t, handler, target))
		if len(earlier) != 2 || countRestores(t, earlier) != 0 {
			t.Errorf("an earlier page's pinned read of %v answered %d events, %d of them restores; want the other 2", named, len(earlier), countRestores(t, earlier))
		}
		if len(current) != 3 {
			t.Errorf("a current page's pinned read of %v answered %d events, want all 3", named, len(current))
		}
	})

	t.Run("with the omission turned off", func(t *testing.T) {
		turnEventOmissionOff(t, handler)
		earlier := read200[[]model.Event](t, readAsEarlierPage(t, handler, feed+"?order=desc&limit=50"))
		if countRestores(t, earlier) == 0 {
			t.Error("with event_omission_off an earlier page's page holds no restore, want the restores the omission leaves out")
		}
	})
}

// countRestores is how many of events are a document's restore.
func countRestores(t *testing.T, events []model.Event) int {
	t.Helper()
	count := 0
	for _, event := range events {
		if event.Type == artifactRestoredEventType {
			count++
		}
	}
	return count
}

// firstSeqDifference is where two seq lists first differ, for a failure that names it.
func firstSeqDifference(got, want []int) string {
	for index := range min(len(got), len(want)) {
		if got[index] != want[index] {
			return fmt.Sprintf("%d: %d, want %d", index, got[index], want[index])
		}
	}
	if len(got) == len(want) {
		return "none"
	}
	return fmt.Sprintf("%d: the answers end there, %d events short", min(len(got), len(want)), len(want)-len(got))
}

// liveSocketOfCurrentPage is the rig's /ws/live address as a page that can draw a document's
// delete names it: its build, and the document-delete capability.
func liveSocketOfCurrentPage(rig *liveSocketRig, build string) string {
	return liveSocketOfBuild(rig, build) + "&" + contracts.WebCapabilitiesParam + "=" + contracts.WebCapabilityDocumentDelete
}

// TestAnEarlierPageLiveSocketGetsNoDeleteOrRestoreEvent: an events subscription of a socket an
// earlier page opened is sent no restore and no removal whose payload holds the mark
// (contracts.ArtifactRemovedMarkedField true, which a delete of a written document writes), live
// and in its replay, while it is sent a removal with no mark and every other event, in order. The
// socket is open before the events are stored. A current page's socket is sent all of them, and the
// test hook that turns the omission off sends an earlier page's open socket all of them too.
func TestAnEarlierPageLiveSocketGetsNoDeleteOrRestoreEvent(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{testHooks: true}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	written, untouched := uuid.NewString(), uuid.NewString()

	earlier := rig.dialBuild(t, earlierPageBuild, asUser("alice"))
	current := openLiveSocketAt(t, gws.DefaultDialer, liveSocketOfCurrentPage(rig, currentPageBuild), asUser("alice")).
		servedBy(rig.database).read()
	since := eventHead(t, rig.database)
	subscribeEvents(t, earlier, "feed", &since)
	subscribeEvents(t, current, "feed", &since)

	// The two events an earlier page is not sent, a written document's marked removal and its
	// restore, then an untouched document's removal, which holds no mark and which it is sent, and
	// a rename behind them, which both pages are sent.
	appendMarkedRemoval(t, rig.handler, issue, written)
	appendTestIssueEvent(t, rig.handler, issue, artifactRestoredEventType, written)
	untouchedRemoval := appendTestIssueEvent(t, rig.handler, issue, artifactRemovedEventType, untouched)
	renameIssue(t, rig.handler, issue, "Renamed behind the removals")

	requireEventTypes(t, current, "feed", "the current page's socket",
		artifactRemovedEventType, artifactRestoredEventType, artifactRemovedEventType, "issue.updated")
	// The relay sends in id order, so the marked removal and the restore would have arrived before
	// the untouched document's removal: reading it first proves the subscription left them out.
	requireEventID(t, earlier, "feed", "the earlier page's socket", untouchedRemoval.ID)
	requireEventTypes(t, earlier, "feed", "the earlier page's socket", "issue.updated")
	earlier.sentNothingUnread(t, "the earlier page's socket after the rename")

	t.Run("a socket that replays them", func(t *testing.T) {
		replaying := rig.dialBuild(t, earlierPageBuild, asUser("alice"))
		subscribeEvents(t, replaying, "replay", &since)
		requireEventID(t, replaying, "replay", "an earlier page's replay", untouchedRemoval.ID)
		requireEventTypes(t, replaying, "replay", "an earlier page's replay", "issue.updated")
		replaying.sentNothingUnread(t, "an earlier page's replay after the rename")
	})

	t.Run("with the omission turned off", func(t *testing.T) {
		turnEventOmissionOff(t, rig.handler)
		appendMarkedRemoval(t, rig.handler, issue, written)
		appendTestIssueEvent(t, rig.handler, issue, artifactRestoredEventType, written)
		requireEventTypes(t, earlier, "feed", "the earlier page's open socket with event_omission_off",
			artifactRemovedEventType, artifactRestoredEventType)
	})
}

// requireEventID reads sub's next event, which must be the one id names.
func requireEventID(t *testing.T, client *socketClient, sub, what string, id int64) {
	t.Helper()
	if _, event := nextEvent(t, client, sub); event.ID != id {
		t.Fatalf("%s was sent %s %d, want event %d", what, event.Type, event.ID, id)
	}
}

// requireEventTypes reads sub's next events, which must be of kinds, in that order.
func requireEventTypes(t *testing.T, client *socketClient, sub, what string, kinds ...string) {
	t.Helper()
	for index, kind := range kinds {
		_, event := nextEvent(t, client, sub)
		if event.Type != kind {
			t.Fatalf("%s was sent %s as event %d, want %s", what, event.Type, index, kind)
		}
	}
}
