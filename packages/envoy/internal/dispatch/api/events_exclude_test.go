package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var postWriteEventTypes = []string{
	"comment.created", "comment.edited", "comment.deleted", "comment.answered",
	"message.created", "message.edited", "message.deleted", "message.answered", "message.accepted",
	"message.withdrawn",
}

type pagedEvent struct {
	ID   int64  `json:"id"`
	Seq  int    `json:"seq"`
	Type string `json:"type"`
}

func appendFeedEvents(t *testing.T, database *store.Store, owner model.Event, types ...string) []model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	broker := events.NewBroker()
	appended := make([]model.Event, 0, len(types))
	for index, kind := range types {
		event := owner
		event.Type = kind
		event.Actor = model.Actor{Kind: "session", ID: "seed-session-0123456789"}
		event.Payload = map[string]any{"n": index}
		written, err := broker.Append(ctx, tx, event)
		if err != nil {
			t.Fatalf("append %s event %d: %v", kind, index, err)
		}
		appended = append(appended, written)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed transaction: %v", err)
	}
	return appended
}

func readFeed(t *testing.T, handler http.Handler, target string) []pagedEvent {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
	}
	return decodeBody[[]pagedEvent](t, response)
}

func withoutTypes(page []pagedEvent, types ...string) []pagedEvent {
	return slices.DeleteFunc(slices.Clone(page), func(event pagedEvent) bool {
		return slices.Contains(types, event.Type)
	})
}

func pagedEventsOf(appended ...model.Event) []pagedEvent {
	page := make([]pagedEvent, len(appended))
	for index, event := range appended {
		page[index] = pagedEvent{ID: event.ID, Seq: event.Seq, Type: event.Type}
	}
	return page
}

func TestTheEventFeedLeavesOutEachExcludedTypeAndKeepsTheRestInOrder(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "EXCL", "Excluded types", "A spec")
	var seeded []string
	for _, kind := range postWriteEventTypes {
		seeded = append(seeded, kind, "test.seeded")
	}
	appendFeedEvents(t, database, model.Event{IssueKey: new(issue.Key)}, seeded...)
	feed := "/api/v1/issues/" + issue.Key + "/events"

	whole := readFeed(t, handler, feed)
	for _, kind := range postWriteEventTypes {
		if !slices.ContainsFunc(whole, func(event pagedEvent) bool { return event.Type == kind }) {
			t.Fatalf("the whole feed holds no %s event; this case needs one of each: %+v", kind, whole)
		}
	}

	excludedSets := make([][]string, 0, len(postWriteEventTypes)+2)
	for _, kind := range postWriteEventTypes {
		excludedSets = append(excludedSets, []string{kind})
	}
	excludedSets = append(excludedSets, []string{"message.created", "comment.created"}, postWriteEventTypes)
	for _, excluded := range excludedSets {
		target := feed + "?exclude_types=" + strings.Join(excluded, ",")
		got := readFeed(t, handler, target)
		if want := withoutTypes(whole, excluded...); !slices.Equal(got, want) {
			t.Errorf("GET %s answers\n\t%+v\nwant the whole feed less %v:\n\t%+v", target, got, excluded, want)
		}
	}

	unfiltered := dispatchRequest(t, handler, http.MethodGet, feed, nil, "alice")
	if unfiltered.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s, want 200", feed, unfiltered.Code, unfiltered.Body.String())
	}
	for _, blank := range []string{"?exclude_types=", "?exclude_types=%20"} {
		response := dispatchRequest(t, handler, http.MethodGet, feed+blank, nil, "alice")
		if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), unfiltered.Body.Bytes()) {
			t.Errorf("GET %s%s: status=%d body=%s, want 200 and the whole feed's body %s",
				feed, blank, response.Code, response.Body.String(), unfiltered.Body.String())
		}
	}
}

func TestTheEventFeedExcludesTypesBeforeItCountsThePage(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	key := createPlainIssue(t, handler, "EXCLP")
	feed := "/api/v1/issues/" + key + "/events"
	opened := readFeed(t, handler, feed)
	if len(opened) != 1 || opened[0].Type != "issue.created" {
		t.Fatalf("a new issue's feed is %+v; this case needs its issue.created alone", opened)
	}

	seeded := appendFeedEvents(t, database, model.Event{IssueKey: new(key)},
		"test.seeded", "comment.created", "test.seeded", "comment.created", "test.seeded",
		"comment.created", "comment.created", "comment.created", "comment.created", "comment.created",
		"comment.created", "comment.created", "comment.created", "comment.created", "comment.created")
	first, second, third := seeded[0], seeded[2], seeded[4]
	newest := seeded[len(seeded)-1]

	for _, event := range readFeed(t, handler, feed+"?order=desc&limit=5") {
		if event.Type != "comment.created" {
			t.Fatalf("the newest five events hold %+v; this case needs five comments above the kept events", event)
		}
	}

	const both = "&exclude_types=comment.created,issue.created"
	for _, row := range []struct {
		query string
		want  []model.Event
	}{
		{"?order=desc&limit=5" + both, []model.Event{third, second, first}},
		{"?order=desc&limit=2" + both, []model.Event{third, second}},
		{fmt.Sprintf("?before=%d&limit=2", newest.Seq+1) + both, []model.Event{third, second}},
		{fmt.Sprintf("?before=%d&limit=1", third.Seq) + both, []model.Event{second}},
		{fmt.Sprintf("?before=%d&limit=2", second.Seq) + both, []model.Event{first}},
		{"?order=asc&limit=2" + both, []model.Event{first, second}},
		{fmt.Sprintf("?after=%d&limit=1", first.Seq) + both, []model.Event{second}},
		{fmt.Sprintf("?after=%d", second.Seq) + both, []model.Event{third}},
		{fmt.Sprintf("?after=%d", third.Seq) + both, []model.Event{}},
		{fmt.Sprintf("?ids=%d,%d,%d,%d", newest.ID, third.ID, seeded[1].ID, first.ID) + both, []model.Event{first, third}},
		{"?limit=4&exclude_types=comment.created", []model.Event{{ID: opened[0].ID, Seq: opened[0].Seq, Type: opened[0].Type}, first, second, third}},
	} {
		target := feed + row.query
		if got, want := readFeed(t, handler, target), pagedEventsOf(row.want...); !slices.Equal(got, want) {
			t.Errorf("GET %s answers\n\t%+v\nwant\n\t%+v", target, got, want)
		}
	}
}

func TestADocumentsEventFeedLeavesOutTheExcludedTypes(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createAdviceProject(t, handler, "EXCLA")
	document := uploadDocument(t, handler, "/api/v1/projects/EXCLA", "notes.md", "# Notes\n\nOne.\n")
	appendFeedEvents(t, database, model.Event{ArtifactID: new(document.Artifact.ID)},
		"comment.created", "test.seeded", "comment.edited", "comment.created", "test.seeded",
		"comment.created", "comment.created", "comment.created")
	feed := "/api/v1/artifacts/" + document.Artifact.ID + "/events"

	whole := readFeed(t, handler, feed)
	kept := withoutTypes(whole, "comment.created")
	if len(kept) == len(whole) || len(kept) < 3 {
		t.Fatalf("the document's feed is %+v; this case needs comments and at least three other events", whole)
	}
	target := feed + "?exclude_types=comment.created"
	if got := readFeed(t, handler, target); !slices.Equal(got, kept) {
		t.Errorf("GET %s answers\n\t%+v\nwant the whole feed less its comments:\n\t%+v", target, got, kept)
	}
	newestKept := slices.Clone(kept)
	slices.Reverse(newestKept)
	target = feed + "?order=desc&limit=2&exclude_types=comment.created"
	if got, want := readFeed(t, handler, target), newestKept[:2]; !slices.Equal(got, want) {
		t.Errorf("GET %s answers\n\t%+v\nwant the two newest events that are no comment:\n\t%+v", target, got, want)
	}
}

func TestBothEventFeedsRefuseABadExcludeTypes(t *testing.T) {
	t.Parallel()
	if !slices.IsSorted(contracts.DispatchEventTypes) {
		t.Fatalf("contracts.DispatchEventTypes is not sorted: %v", contracts.DispatchEventTypes)
	}
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "EXCLB", "Bad excluded types", "A spec")
	createAdviceProject(t, handler, "EXCLC")
	document := uploadDocument(t, handler, "/api/v1/projects/EXCLC", "notes.md", "# Notes\n\nOne.\n")
	repeated := func(count int) string {
		return strings.TrimSuffix(strings.Repeat("comment.created,", count), ",")
	}
	for _, feed := range []string{
		"/api/v1/issues/" + issue.Key + "/events",
		"/api/v1/artifacts/" + document.Artifact.ID + "/events",
	} {
		for _, value := range []string{
			"not.a.kind",
			"comment.created,not.a.kind",
			"COMMENT.CREATED",
			"comment.created,,comment.edited",
			",comment.created",
			"comment.created,",
			"comment.created,%20",
			repeated(51),
		} {
			target := feed + "?exclude_types=" + value
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusBadRequest || responseCode(t, response) != "INVALID_QUERY" {
				t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", target, response.Code, response.Body.String())
			}
		}
		target := feed + "?exclude_types=" + repeated(50)
		if response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK {
			t.Errorf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
		}
	}
}

func TestBothEventFeedsExcludeAnAccessGroupChange(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "EXCLG", "Excluded group changes", "A spec")
	createAdviceProject(t, handler, "EXCLH")
	document := uploadDocument(t, handler, "/api/v1/projects/EXCLH", "notes.md", "# Notes\n\nOne.\n")
	for _, feed := range []string{
		"/api/v1/issues/" + issue.Key + "/events",
		"/api/v1/artifacts/" + document.Artifact.ID + "/events",
	} {
		target := feed + "?exclude_types=access_group.changed"
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
			continue
		}
		if got, whole := decodeBody[[]pagedEvent](t, response), readFeed(t, handler, feed); !slices.Equal(got, whole) {
			t.Errorf("GET %s answers\n\t%+v\nwant the whole feed:\n\t%+v", target, got, whole)
		}
	}
}

func TestTheEventFeedsETagCoversItsExcludedTypes(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	_, _, feed := listTargets(t, handler, "EXCLE", 3)
	etagOf := func(query string) string {
		t.Helper()
		return listETagOf(t, listRead(t, handler, feed+query, listReadOptions{trees: true}), "GET "+feed+query)
	}

	distinct := map[string]string{}
	for _, query := range []string{
		"",
		"?exclude_types=comment.created",
		"?exclude_types=issue.created",
		"?exclude_types=comment.created,issue.created",
	} {
		etag := etagOf(query)
		for earlier, held := range distinct {
			if held == etag {
				t.Errorf("GET %s%s answers the ETag of GET %s%s (%s): exclude_types is not in the validator",
					feed, query, feed, earlier, etag)
			}
		}
		distinct[query] = etag
	}

	set := distinct["?exclude_types=comment.created,issue.created"]
	for _, query := range []string{
		"?exclude_types=issue.created,comment.created",
		"?exclude_types=comment.created,comment.created,issue.created",
		"?exclude_types=%20issue.created%20,comment.created",
	} {
		if etag := etagOf(query); etag != set {
			t.Errorf("GET %s%s answers the ETag %s, want %s, the ETag of the same set spelled comment.created,issue.created",
				feed, query, etag, set)
		}
		target := feed + query
		requireNotModified(t, listRead(t, handler, target, listReadOptions{trees: true, etag: set}), set,
			"GET "+target+" holding the ETag of the same set")
	}
	if etag := etagOf("?exclude_types="); etag != distinct[""] {
		t.Errorf("GET %s?exclude_types= answers the ETag %s, want the whole feed's %s", feed, etag, distinct[""])
	}

	target := feed + "?exclude_types=comment.created"
	crossed := listRead(t, handler, target, listReadOptions{trees: true, etag: distinct[""]})
	if crossed.Code != http.StatusOK {
		t.Fatalf("GET %s holding the whole feed's ETag: status=%d, want 200", target, crossed.Code)
	}
	for _, event := range decodeBody[[]pagedEvent](t, crossed) {
		if event.Type == "comment.created" {
			t.Errorf("GET %s holding the whole feed's ETag answers a comment.created event: %+v", target, event)
		}
	}
}

type diffedEvent struct {
	ID      int64                      `json:"id"`
	Type    string                     `json:"type"`
	Payload map[string]json.RawMessage `json:"payload"`
}

// appendDiffedEvents appends to owner's log an artifact.version and an artifact.human_edited
// holding a diff, as Dispatch writes them, and an event of another type whose payload names a
// diff too, which omit_diffs leaves as it is.
func appendDiffedEvents(t *testing.T, database *store.Store, owner model.Event) []model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	broker := events.NewBroker()
	var appended []model.Event
	for _, seeded := range []struct {
		kind    string
		payload map[string]any
	}{
		{"artifact.version", map[string]any{"artifact_id": "doc-1", "name": "spec.md",
			"version": map[string]any{"number": 2, "named": true, "summary": "Second"}, "diff": "@@ -1 +1 @@\n-Old text.\n+New text.\n"}},
		{"artifact.human_edited", map[string]any{"artifact_id": "doc-1", "name": "spec.md", "from_version": 2, "to_version": 3,
			"editors": []string{"alice"}, "diff": "@@ -1 +1 @@\n-New text.\n+Newer text.\n", "diff_truncated": false}},
		{"test.seeded", map[string]any{"diff": "not a document's text"}},
	} {
		event := owner
		event.Type, event.Payload = seeded.kind, seeded.payload
		event.Actor = model.Actor{Kind: "session", ID: "seed-session-0123456789"}
		written, err := broker.Append(ctx, tx, event)
		if err != nil {
			t.Fatalf("append %s: %v", seeded.kind, err)
		}
		appended = append(appended, written)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed transaction: %v", err)
	}
	return appended
}

func diffedRead(t *testing.T, handler http.Handler, target string, seeded []model.Event) map[int64]diffedEvent {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
	}
	read := map[int64]diffedEvent{}
	for _, event := range decodeBody[[]diffedEvent](t, response) {
		if slices.ContainsFunc(seeded, func(appended model.Event) bool { return appended.ID == event.ID }) {
			read[event.ID] = event
		}
	}
	if len(read) != len(seeded) {
		t.Fatalf("GET %s answers %d of the %d seeded events: %s", target, len(read), len(seeded), response.Body.String())
	}
	return read
}

func TestEachEventFeedLeavesOutADocumentsDiffWhenAskedAndKeepsItOtherwise(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "OMITD", "Diffs left out", "A spec")
	createAdviceProject(t, handler, "OMITE")
	document := uploadDocument(t, handler, "/api/v1/projects/OMITE", "notes.md", "# Notes\n\nOne.\n")
	ofIssue := appendDiffedEvents(t, database, model.Event{IssueKey: new(issue.Key)})
	ofDocument := appendDiffedEvents(t, database, model.Event{ArtifactID: new(document.Artifact.ID)})
	log := "/api/v1/events/log?after=" + strconv.FormatInt(ofIssue[0].ID-1, 10) + "&limit=1000"
	for _, feed := range []struct {
		target string
		seeded []model.Event
		joiner string
	}{
		{"/api/v1/issues/" + issue.Key + "/events", ofIssue, "?"},
		{"/api/v1/artifacts/" + document.Artifact.ID + "/events", ofDocument, "?"},
		{log, slices.Concat(ofIssue, ofDocument), "&"},
	} {
		whole := diffedRead(t, handler, feed.target, feed.seeded)
		omitted := diffedRead(t, handler, feed.target+feed.joiner+"omit_diffs=true", feed.seeded)
		again := diffedRead(t, handler, feed.target, feed.seeded)
		unasked := diffedRead(t, handler, feed.target+feed.joiner+"omit_diffs=false", feed.seeded)
		for _, seeded := range feed.seeded {
			kept, left := whole[seeded.ID], omitted[seeded.ID]
			if _, held := kept.Payload["diff"]; !held {
				t.Errorf("GET %s: the %s event %d holds no diff, want the diff it was written with: %v", feed.target, seeded.Type, seeded.ID, kept.Payload)
			}
			want := maps.Clone(kept.Payload)
			if seeded.Type != "test.seeded" {
				delete(want, "diff")
			}
			if !maps.EqualFunc(left.Payload, want, equalRawMembers) {
				t.Errorf("GET %s with omit_diffs=true: the %s event %d answers %s, want every member but a document's diff: %s",
					feed.target, seeded.Type, seeded.ID, mustJSON(t, left.Payload), mustJSON(t, want))
			}
			for name, read := range map[string]map[int64]diffedEvent{"read again without omit_diffs": again, "omit_diffs=false": unasked} {
				if !maps.EqualFunc(read[seeded.ID].Payload, kept.Payload, equalRawMembers) {
					t.Errorf("GET %s %s: the %s event %d answers %s, want the whole payload %s",
						feed.target, name, seeded.Type, seeded.ID, mustJSON(t, read[seeded.ID].Payload), mustJSON(t, kept.Payload))
				}
			}
		}
		for _, value := range []string{"yes", "", "TRUE", "true&omit_diffs=true"} {
			target := feed.target + feed.joiner + "omit_diffs=" + value
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusBadRequest || responseCode(t, response) != "INVALID_QUERY" {
				t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", target, response.Code, response.Body.String())
			}
		}
	}

	feed := "/api/v1/issues/" + issue.Key + "/events"
	whole := listETagOf(t, listRead(t, handler, feed, listReadOptions{trees: true}), "GET "+feed)
	target := feed + "?omit_diffs=true"
	crossed := listRead(t, handler, target, listReadOptions{trees: true, etag: whole})
	if crossed.Code != http.StatusOK {
		t.Fatalf("GET %s holding the whole feed's ETag: status=%d, want 200: omit_diffs is not in the validator", target, crossed.Code)
	}
}

func equalRawMembers(a, b json.RawMessage) bool { return bytes.Equal(a, b) }

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %v: %v", value, err)
	}
	return string(encoded)
}
