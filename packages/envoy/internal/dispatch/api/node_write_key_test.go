package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// writeKeyHeader is the request header Graph's node routes carry to mark the events they append.
const writeKeyHeader = "Dispatch-Write-Key"

// writeKeyTreeBlocks holds three list items and two statements in the issue's tree artifact so
// moving a statement into a list item writes a version of the tree document in the route's own
// transaction AND its drain writes a version of the spec query (moving the spec query's open
// approval request), and deleting a statement writes a version of the tree document AND its drain
// writes a version of the spec query.
const writeKeyTreeBlocks = "- First item of the write-key list.\n" +
	"- Second item of the write-key list.\n" +
	"- Third item of the write-key list.\n\n" +
	":::requirement{#ws1}\nA moved statement marks the document version, the query version and the approval move.\n:::\n\n" +
	":::requirement{#ws2}\nA deleted statement marks the document version and the query version.\n:::\n"

// TestNodeWritesMarkTheirEventsWithTheirKey holds PATCH and DELETE /api/v1/issues/{key}/nodes/{id}
// to R6 of Graph's instant-change spec: each change write carrying a UUID in Dispatch-Write-Key
// writes that key onto every event the route appends and drains, and every event read answers it
// as write_key; a write with no header, a non-UUID header, or a comment write carrying the header
// appends events with no write_key, and the header does not change a 412 refusal's body.
func TestNodeWritesMarkTheirEventsWithTheirKey(t *testing.T) {
	handler, database, deps, probe, _ := newDrainProbeServer(t)
	createReferenceAPIProject(t, handler, "WKEY")
	issue := createDigestIssue(t, handler, database, "WKEY", "Write keys on node events",
		":::criterion{#wk1}\nEvery node write marks its events with its write key.\n:::\n", false)
	key := issue.Key

	tree := readDecisionDocument(t, database, key, issueTreeName)
	succeeded(t, "alice writes list items and statements into the tree fragment",
		editDocument(t, handler, tree.id, insertAtEnd(writeKeyTreeBlocks)))
	criterion := tree.address("wk1")
	statement1 := tree.address("ws1")
	statement2 := tree.address("ws2")
	item1, _ := textBlockOf(t, database, tree.id, "list_item", "First item of the write-key list.")
	item2, _ := textBlockOf(t, database, tree.id, "list_item", "Second item of the write-key list.")
	item3, _ := textBlockOf(t, database, tree.id, "list_item", "Third item of the write-key list.")
	lens := moveDrainLens(t, handler, key)

	specQuery := queryArtifactOf(t, database, key, graphstore.QuerySpec)
	requestApproval(t, handler, specQuery)

	var drained []model.Event
	probe.after = func(_ string, appended []model.Event) {
		drained = append(drained, appended...)
	}
	t.Cleanup(func() { probe.after = nil })

	published, stop := deps.Events.Subscribe()
	defer stop()
	publishedSince(published)

	lastIssueSeq := highestIssueEventSeq(t, handler, key)
	lastLogID := highestEventLogID(t, handler)
	alice := personCaller(t, handler, "alice")

	// checkWriteEvents reads the route's published events, GET /api/v1/issues/{key}/events after
	// lastIssueSeq, and GET /api/v1/events/log after lastLogID; logs every event's type and
	// write_key; asserts every published event is returned by both HTTP reads; and asserts every
	// event in all three lists carries wantKey (or no write_key when wantKey is "").
	checkWriteEvents := func(label, wantKey string, minVersions int, wantDrain bool, wantTypes ...string) {
		t.Helper()
		drainedNow := drained
		drained = nil
		if wantDrain && len(drainedNow) == 0 {
			t.Errorf("%s: DrainOwedQueries appended no events, want drained query version events", label)
		}
		rawPublished := publishedSince(published)
		pubMaps := make([]map[string]any, len(rawPublished))
		for i, event := range rawPublished {
			pubMaps[i] = eventToJSONMap(t, event)
		}
		issueMaps := readJSONEventList(t, handler, fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=200", key, lastIssueSeq))
		logMaps := readJSONEventList(t, handler, fmt.Sprintf("/api/v1/events/log?after=%d&limit=1000", lastLogID))

		for _, event := range issueMaps {
			if seq := jsonInt64(t, event, "seq"); seq > lastIssueSeq {
				lastIssueSeq = seq
			}
		}
		for _, event := range logMaps {
			if id := jsonInt64(t, event, "id"); id > lastLogID {
				lastLogID = id
			}
		}

		for _, source := range []struct {
			name   string
			events []map[string]any
		}{
			{"published", pubMaps},
			{"issue_events", issueMaps},
			{"events_log", logMaps},
		} {
			for _, event := range source.events {
				id := jsonInt64(t, event, "id")
				typ, _ := event["type"].(string)
				gotKey, hasKey := event["write_key"]
				t.Logf("%s [%s]: id=%d type=%s write_key=%v (present=%t)", label, source.name, id, typ, gotKey, hasKey)
			}
		}

		if len(pubMaps) == 0 {
			t.Fatalf("%s: the route published no events", label)
		}
		var pubTypes []string
		pubIDs := make([]int64, 0, len(pubMaps))
		versionCount := 0
		for _, event := range pubMaps {
			typ, _ := event["type"].(string)
			if typ == "artifact.version" {
				versionCount++
			}
			pubTypes = append(pubTypes, typ)
			pubIDs = append(pubIDs, jsonInt64(t, event, "id"))
		}
		if versionCount < minVersions {
			t.Errorf("%s: published %d artifact.version events (%v), want at least %d (document write + drained query)", label, versionCount, pubTypes, minVersions)
		}
		for _, wantType := range wantTypes {
			if !slices.Contains(pubTypes, wantType) {
				t.Errorf("%s: published event types %v lack %q", label, pubTypes, wantType)
			}
		}

		assertContainsIDs := func(source string, events []map[string]any) {
			t.Helper()
			seen := make(map[int64]bool, len(events))
			for _, event := range events {
				seen[jsonInt64(t, event, "id")] = true
			}
			for _, id := range pubIDs {
				if !seen[id] {
					t.Errorf("%s: %s missed published event id=%d", label, source, id)
				}
			}
		}
		assertContainsIDs("GET /api/v1/issues/{key}/events", issueMaps)
		assertContainsIDs("GET /api/v1/events/log", logMaps)

		for _, source := range []struct {
			name   string
			events []map[string]any
		}{
			{"published", pubMaps},
			{"GET /api/v1/issues/{key}/events", issueMaps},
			{"GET /api/v1/events/log", logMaps},
		} {
			for _, event := range source.events {
				id := jsonInt64(t, event, "id")
				typ, _ := event["type"].(string)
				raw, hasKey := event["write_key"]
				if wantKey == "" {
					if hasKey {
						t.Errorf("%s [%s]: event id=%d type=%s carries write_key=%v, want none", label, source.name, id, typ, raw)
					}
					continue
				}
				got, ok := raw.(string)
				if !hasKey || !ok || got != wantKey {
					t.Errorf("%s [%s]: event id=%d type=%s carries write_key=%v (present=%t), want %q", label, source.name, id, typ, raw, hasKey, wantKey)
				}
			}
		}
	}

	patchWithKey := func(address, tag, writeKey string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		header := http.Header{}
		if tag != "" {
			header.Set("If-Match", tag)
		}
		if writeKey != "" {
			header.Set(writeKeyHeader, writeKey)
		}
		return alice(http.MethodPatch, "/api/v1/issues/"+key+"/nodes/"+url.PathEscape(address), body, header)
	}

	// Positive 1: move a statement into a list item with a UUID write key. This writes a version of
	// its document's text, and its drain writes a version of the spec query and moves the open
	// approval request on the spec query.
	_, staleTag := placementOf(t, database, "block", statement1)
	moveKey := uuid.NewString()
	moved := patchWithKey(statement1, staleTag, moveKey, map[string]any{"parent": item1})
	if moved.Code != http.StatusOK {
		t.Fatalf("move %s into %s with %s: status=%d body=%s", statement1, item1, writeKeyHeader, moved.Code, moved.Body.String())
	}
	checkWriteEvents("move statement into list item with UUID write key", moveKey, 2, false, "artifact.version", "ask.edited")

	// Positive 2: move a criterion under a lens with a UUID write key. Moving under a lens writes
	// no document text version, so moveNodeRoute itself runs DrainOwedQueries (not Ledger.Commit's
	// room drain), which writes a version of the spec query and moves its open approval request.
	_, criterionTag := placementOf(t, database, "block", criterion)
	lensMoveKey := uuid.NewString()
	movedUnderLens := patchWithKey(criterion, criterionTag, lensMoveKey, map[string]any{"parent": lens})
	if movedUnderLens.Code != http.StatusOK {
		t.Fatalf("move %s under %s with %s: status=%d body=%s", criterion, lens, writeKeyHeader, movedUnderLens.Code, movedUnderLens.Body.String())
	}
	checkWriteEvents("move criterion under lens (route drain) with UUID write key", lensMoveKey, 1, true, "artifact.version", "ask.edited")

	// Positive 3: delete a block with a UUID write key. This writes a version of its document, and
	// its drain writes a version of the spec query and moves the open approval request.
	deleteCount := deletedCount(t, "dry run delete "+statement2, deleteNodeAs(alice, key, statement2, true, -1, ""))
	_, deleteTag := placementOf(t, database, "block", statement2)
	deleteKey := uuid.NewString()
	deleteHeader := http.Header{
		"If-Match":     {deleteTag},
		writeKeyHeader: {deleteKey},
	}
	deleted := alice(http.MethodDelete, deleteNodePath(key, statement2, false, deleteCount), nil, deleteHeader)
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete %s with %s: status=%d body=%s", statement2, writeKeyHeader, deleted.Code, deleted.Body.String())
	}
	checkWriteEvents("delete with UUID write key", deleteKey, 2, false, "artifact.version", "ask.edited")

	// Negative 1: the same move with no Dispatch-Write-Key header appends events with no write_key.
	_, currentTag := placementOf(t, database, "block", statement1)
	movedNoHeader := patchWithKey(statement1, currentTag, "", map[string]any{"parent": item2})
	if movedNoHeader.Code != http.StatusOK {
		t.Fatalf("move %s into %s with no header: status=%d body=%s", statement1, item2, movedNoHeader.Code, movedNoHeader.Body.String())
	}
	checkWriteEvents("move with no write key", "", 2, false, "artifact.version", "ask.edited")

	// Negative 2: the same move with a non-UUID Dispatch-Write-Key appends events with no write_key.
	_, currentTag = placementOf(t, database, "block", statement1)
	movedBadHeader := patchWithKey(statement1, currentTag, "not-a-uuid", map[string]any{"parent": item3})
	if movedBadHeader.Code != http.StatusOK {
		t.Fatalf("move %s into %s with non-UUID header: status=%d body=%s", statement1, item3, movedBadHeader.Code, movedBadHeader.Body.String())
	}
	checkWriteEvents("move with non-UUID write key", "", 2, false, "artifact.version", "ask.edited")
	// Negative 3: a comment write carrying Dispatch-Write-Key appends comment.created with no write_key.
	commentHeader := http.Header{writeKeyHeader: {uuid.NewString()}}
	commented := alice(http.MethodPost, "/api/v1/issues/"+key+"/comments",
		map[string]any{"body": "A comment write carries no write key."}, commentHeader)
	if commented.Code != http.StatusCreated {
		t.Fatalf("create comment with %s: status=%d body=%s", writeKeyHeader, commented.Code, commented.Body.String())
	}
	checkWriteEvents("comment with UUID write key", "", 0, false, "comment.created")

	// Negative 4: a move with Dispatch-Write-Key and a stale If-Match answers the exact same 412
	// body as one without the header.
	staleWithout := patchWithKey(statement1, staleTag, "", map[string]any{"parent": item1})
	staleWith := patchWithKey(statement1, staleTag, uuid.NewString(), map[string]any{"parent": item1})
	if staleWithout.Code != http.StatusPreconditionFailed || staleWith.Code != http.StatusPreconditionFailed {
		t.Fatalf("stale If-Match statuses: without=%d (%s), with=%d (%s); want both 412",
			staleWithout.Code, staleWithout.Body.String(), staleWith.Code, staleWith.Body.String())
	}
	if staleWith.Body.String() != staleWithout.Body.String() {
		t.Errorf("stale If-Match 412 body differs with %s:\nwith:    %s\nwithout: %s",
			writeKeyHeader, staleWith.Body.String(), staleWithout.Body.String())
	}
	if stray := publishedSince(published); len(stray) != 0 {
		t.Errorf("stale 412 moves published %d events, want none", len(stray))
	}
}

// eventToJSONMap encodes a published model.Event to JSON and decodes it back as a map so the test
// inspects wire fields (including write_key) without referencing struct fields that may not exist yet.
func eventToJSONMap(t *testing.T, event model.Event) map[string]any {
	t.Helper()
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encode published event %d (%s): %v", event.ID, event.Type, err)
	}
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("decode published event %d (%s): %v", event.ID, event.Type, err)
	}
	return out
}

// readJSONEventList calls GET path as alice and decodes the JSON array of event objects with exact
// numbers preserved.
func readJSONEventList(t *testing.T, handler http.Handler, path string) []map[string]any {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	var out []map[string]any
	dec := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("decode GET %s: %v", path, err)
	}
	return out
}

// highestIssueEventSeq returns the highest seq currently present on GET /api/v1/issues/{key}/events.
func highestIssueEventSeq(t *testing.T, handler http.Handler, key string) int64 {
	t.Helper()
	var highest int64
	for _, event := range readJSONEventList(t, handler, "/api/v1/issues/"+key+"/events?after=0&limit=200") {
		if seq := jsonInt64(t, event, "seq"); seq > highest {
			highest = seq
		}
	}
	return highest
}

// highestEventLogID returns the highest id currently present on GET /api/v1/events/log.
func highestEventLogID(t *testing.T, handler http.Handler) int64 {
	t.Helper()
	var highest int64
	for _, event := range readJSONEventList(t, handler, "/api/v1/events/log?after=0&limit=1000") {
		if id := jsonInt64(t, event, "id"); id > highest {
			highest = id
		}
	}
	return highest
}

// jsonInt64 extracts an integer JSON member from an event object decoded with UseNumber.
func jsonInt64(t *testing.T, object map[string]any, field string) int64 {
	t.Helper()
	raw, ok := object[field]
	if !ok {
		t.Fatalf("event object lacks %q: %v", field, object)
	}
	num, ok := raw.(json.Number)
	if !ok {
		t.Fatalf("event object field %q is %T (%v), want json.Number", field, raw, raw)
	}
	value, err := num.Int64()
	if err != nil {
		t.Fatalf("parse event object field %q=%q: %v", field, num, err)
	}
	return value
}
