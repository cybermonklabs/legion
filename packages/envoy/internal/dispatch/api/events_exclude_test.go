package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
		"/api/v2/issues/" + issue.Key + "/events",
		"/api/v2/artifacts/" + document.Artifact.ID + "/events",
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

func readFeedV2(t *testing.T, handler http.Handler, target string) page[pagedEvent] {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
	}
	return decodeBody[page[pagedEvent]](t, response)
}

func TestTheV2EventFeedsLeaveOutTheExcludedTypesAsV1Does(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "EXV2", "V2 excluded types", "A spec")
	createAdviceProject(t, handler, "EXV2D")
	document := uploadDocument(t, handler, "/api/v1/projects/EXV2D", "notes.md", "# Notes\n\nOne.\n")

	const exclude = "exclude_types=comment.created,message.created"
	for _, fixture := range []struct {
		name  string
		path  string
		owner model.Event
	}{
		{"issue", "/issues/" + issue.Key + "/events", model.Event{IssueKey: new(issue.Key)}},
		{"document", "/artifacts/" + document.Artifact.ID + "/events", model.Event{ArtifactID: new(document.Artifact.ID)}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			seeded := appendFeedEvents(t, database, fixture.owner,
				"test.seeded", "comment.created", "test.seeded", "comment.created", "message.created")
			v1Path, v2Path := "/api/v1"+fixture.path, "/api/v2"+fixture.path
			whole := readFeedV2(t, handler, v2Path+"?sort=-seq&limit=2")
			if want := pagedEventsOf(seeded[4], seeded[3]); !slices.Equal(whole.Items, want) {
				t.Fatalf("unfiltered newest page = %+v, want the two events the filter will exclude: %+v", whole.Items, want)
			}

			want := readFeed(t, handler, v1Path+"?"+exclude)
			got := readFeedV2(t, handler, v2Path+"?"+exclude)
			if !slices.Equal(got.Items, want) || got.Total != len(want) || whole.Total-got.Total != 3 {
				t.Errorf("filtered v2 page = %+v, want v1's %+v, total %d, and three excluded events", got, want, len(want))
			}
			got = readFeedV2(t, handler, v2Path+"?"+exclude+"&sort=-seq&limit=2")
			if wantPage := pagedEventsOf(seeded[2], seeded[0]); !slices.Equal(got.Items, wantPage) ||
				got.Total != len(want) || got.Limit != 2 || got.Offset != 0 {
				t.Errorf("filtered newest page = %+v, want %+v, total %d, limit 2 and offset 0", got, wantPage, len(want))
			}
			got = readFeedV2(t, handler, fmt.Sprintf("%s?%s&before=%d&limit=1", v2Path, exclude, seeded[2].Seq))
			if wantPage := pagedEventsOf(seeded[0]); !slices.Equal(got.Items, wantPage) || got.Total != len(want)-1 {
				t.Errorf("filtered older page = %+v, want %+v and total %d", got, wantPage, len(want)-1)
			}

			whole = readFeedV2(t, handler, v2Path)
			for _, blank := range []string{"", "%20"} {
				got := readFeedV2(t, handler, v2Path+"?exclude_types="+blank)
				if !slices.Equal(got.Items, whole.Items) || got.Total != whole.Total {
					t.Errorf("blank exclude_types=%q page = %+v, want whole page %+v", blank, got, whole)
				}
			}
		})
	}
}

func TestTheV2EventFeedsETagCoversItsExcludedTypes(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issueKey, _, _ := listTargets(t, handler, "EXEV2", 3)
	feed := "/api/v2/issues/" + issueKey + "/events"
	etagOf := func(query string) string {
		t.Helper()
		return listETagOf(t, listRead(t, handler, feed+query, listReadOptions{trees: true}), "GET "+feed+query)
	}

	whole := etagOf("")
	set := etagOf("?exclude_types=comment.created,issue.created")
	if set == whole || set == etagOf("?exclude_types=comment.created") {
		t.Fatal("different exclusion sets shared the same ETag")
	}
	for _, query := range []string{
		"?exclude_types=issue.created,comment.created",
		"?exclude_types=comment.created,comment.created,issue.created",
		"?exclude_types=%20issue.created%20,comment.created",
	} {
		target := feed + query
		requireNotModified(t, listRead(t, handler, target, listReadOptions{trees: true, etag: set}), set, "GET "+target)
	}
	if blank := etagOf("?exclude_types="); blank != whole {
		t.Errorf("blank exclude_types ETag = %q, want the unfiltered ETag %q", blank, whole)
	}
	target := feed + "?exclude_types=comment.created"
	filtered := listRead(t, handler, target, listReadOptions{trees: true, etag: whole})
	if filtered.Code != http.StatusOK {
		t.Fatalf("GET %s holding the unfiltered ETag: status=%d, want 200", target, filtered.Code)
	}
	for _, event := range decodeBody[page[pagedEvent]](t, filtered).Items {
		if event.Type == "comment.created" {
			t.Errorf("GET %s answered an excluded event: %+v", target, event)
		}
	}

	createAdviceProject(t, handler, "EXEV2D")
	document := uploadDocument(t, handler, "/api/v1/projects/EXEV2D", "notes.md", "# Notes\n\nOne.\n")
	appendFeedEvents(t, database, model.Event{ArtifactID: new(document.Artifact.ID)}, "comment.created", "test.seeded")
	v1 := "/api/v1/artifacts/" + document.Artifact.ID + "/events"
	v2 := "/api/v2/artifacts/" + document.Artifact.ID + "/events"
	var tags []string
	for _, query := range []string{"", "?exclude_types=comment.created"} {
		first := dispatchRequest(t, handler, http.MethodGet, v1+query, nil, "alice")
		second := dispatchRequest(t, handler, http.MethodGet, v2+query, nil, "alice")
		if first.Code != http.StatusOK || second.Code != http.StatusOK {
			t.Fatalf("document events %q: v1 = %d %s, v2 = %d %s", query, first.Code, first.Body, second.Code, second.Body)
		}
		if tag := first.Header().Get("ETag"); tag != "" {
			t.Errorf("v1 document events ETag = %q, want none", tag)
		}
		tag := second.Header().Get("ETag")
		if want := bodyETag(second.Body.Bytes()); tag != want {
			t.Errorf("v2 document events ETag = %q, want the tag of the response bytes %q", tag, want)
		}
		tags = append(tags, tag)
	}
	if tags[0] == tags[1] {
		t.Errorf("excluding the seeded comment did not change the document log's body tag %q", tags[0])
	}
}

func TestTheV2EventFeedsKeepTheirCutRefusalsWithExcludeTypes(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	key := createPlainIssue(t, rig.handler, "EXV2C")
	createAdviceProject(t, rig.handler, "EXV2A")
	document := uploadDocument(t, rig.handler, "/api/v1/projects/EXV2A", "notes.md", "# Notes\n\nOne.\n")
	cut := asof.CutAt(databaseClock(t, rig.database))
	caller := newBrokerCaller(t)
	const token = "event-exclude-token-with-a-cut"
	sayCutToken(t, rig, caller, token, cut)
	for _, fixture := range []struct {
		target  string
		pattern string
	}{
		{"/api/v2/issues/" + key + "/events", "GET /api/v2/issues/{key}/events"},
		{"/api/v2/artifacts/" + document.Artifact.ID + "/events", "GET /api/v2/artifacts/{id}/events"},
	} {
		target := fixture.target + "?exclude_types=comment.created"
		response := dispatchRequest(t, rig.handler, http.MethodGet, withAsOf(t, target, cut), nil, "alice")
		refusal := decodeBody[queryKeyUnknownBody](t, response)
		if response.Code != http.StatusBadRequest || refusal.Code != apicode.QueryKeyUnknown.Name() || refusal.Key != "as_of" {
			t.Errorf("%s with as_of: %d %s, want 400 QUERY_KEY_UNKNOWN for as_of", target, response.Code, response.Body)
		}
		response = httptest.NewRecorder()
		rig.handler.ServeHTTP(response, caller.presenting(t, http.MethodGet, target, token, nil))
		if problem := cutTokenRefusalDifference(response, cut, fixture.pattern); problem != "" {
			t.Errorf("%s with a cut credential: %s", target, problem)
		}
	}
}
