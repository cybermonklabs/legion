package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// c-hierarchy's tree (dispatch://INFRA-8202/verification#c-hierarchy), as the server's own writes
// make it: p, a root of AA with no epic label; its children c1 of AA, c2 of BB and c3 of CC; g1
// of BB under c1, labelled L; g2 of AA under c3, and h of AA under g2; k of AA under g1, with a
// priority of its own; hierarchyUnderC2 issues of AA and BB under c2; and q, a root of AA. CC is
// made private once the tree stands, so bob (R) sees AA and BB and alice (M), who owns every
// project, sees all three.
type hierarchyTree struct {
	p, c1, c2, c3, g1, g2, h, k, q string
	underC2                        []string
}

// hierarchyUnderC2 is how many issues stand under c2: enough that the subtree of p spans three
// pages of hierarchyPageLimit.
const (
	hierarchyUnderC2   = 5
	hierarchyPageLimit = 3
)

const (
	hierarchyOutside = "bob"
	hierarchyMember  = "alice"
)

func seedHierarchyTree(t *testing.T, handler http.Handler, database *store.Store) hierarchyTree {
	t.Helper()
	seedPeople(t, database, hierarchyMember, hierarchyOutside)
	createTestProject(t, handler, "AA", "BB", "CC")
	issue := func(project, title, parent string, extra map[string]any) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		maps.Copy(body, extra)
		return createdIssue(t, title, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, hierarchyMember)).Key
	}
	var tree hierarchyTree
	tree.p = issue("AA", "p", "", nil)
	tree.c1 = issue("AA", "c1", tree.p, nil)
	tree.c2 = issue("BB", "c2", tree.p, nil)
	tree.c3 = issue("CC", "c3", tree.p, nil)
	tree.g1 = issue("BB", "g1", tree.c1, map[string]any{"labels": []string{"L"}})
	tree.g2 = issue("AA", "g2", tree.c3, nil)
	tree.h = issue("AA", "h", tree.g2, nil)
	tree.k = issue("AA", "k", tree.g1, map[string]any{"priority": 2})
	for index := range hierarchyUnderC2 {
		project := "AA"
		if index%2 == 1 {
			project = "BB"
		}
		tree.underC2 = append(tree.underC2, issue(project, fmt.Sprintf("under c2 %d", index), tree.c2, nil))
	}
	tree.q = issue("AA", "q", "", nil)
	setHierarchyVisibility(t, handler, "private")
	return tree
}

// setHierarchyVisibility makes CC visibility through the test hook, as its owner.
func setHierarchyVisibility(t *testing.T, handler http.Handler, visibility string) {
	t.Helper()
	if changed := dispatchRequest(t, handler, http.MethodPost, "/api/v2/_test/projects/CC/visibility",
		map[string]string{"visibility": visibility}, hierarchyMember); changed.Code != http.StatusOK {
		t.Fatalf("make CC %s: status=%d body=%s", visibility, changed.Code, changed.Body.String())
	}
}

// hierarchyRows is every row a list answers over its pages of hierarchyPageLimit, by key, as raw
// JSON members so an absent member stays apart from null. It fails the test unless every page
// answers the same total, the pages hold that many rows, and no key comes twice.
func hierarchyRows(t *testing.T, handler http.Handler, target, login string) map[string]map[string]json.RawMessage {
	t.Helper()
	rows := map[string]map[string]json.RawMessage{}
	total := -1
	for offset := 0; total < 0 || offset < total; offset += hierarchyPageLimit {
		response := dispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("%s&limit=%d&offset=%d", target, hierarchyPageLimit, offset), nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s at %d: %d %s", target, login, offset, response.Code, response.Body.String())
		}
		page := decodeBody[struct {
			Items []map[string]json.RawMessage `json:"items"`
			Total int                          `json:"total"`
		}](t, response)
		if total >= 0 && page.Total != total {
			t.Fatalf("GET %s as %s: total %d at offset %d, %d before", target, login, page.Total, offset, total)
		}
		total = page.Total
		for _, row := range page.Items {
			var key string
			if err := json.Unmarshal(row["key"], &key); err != nil {
				t.Fatalf("GET %s: a row's key: %v", target, err)
			}
			if _, twice := rows[key]; twice {
				t.Fatalf("GET %s as %s answers %s twice over its pages", target, login, key)
			}
			rows[key] = row
		}
		if len(page.Items) == 0 {
			break
		}
	}
	if len(rows) != max(total, 0) {
		t.Fatalf("GET %s as %s: its pages hold %d rows, its total says %d", target, login, len(rows), total)
	}
	return rows
}

func hierarchyKeys(rows map[string]map[string]json.RawMessage) []string {
	keys := slices.Collect(maps.Keys(rows))
	slices.Sort(keys)
	return keys
}

// hierarchyJSON is value as the server encodes it, for a comparison with a raw member.
func hierarchyJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// requireHierarchyMember fails the test unless object's member holds want, "absent" for none.
func requireHierarchyMember(t *testing.T, what string, object map[string]json.RawMessage, member, want string) {
	t.Helper()
	got := "absent"
	if raw, held := object[member]; held {
		got = string(raw)
	}
	if got != want {
		t.Errorf("%s: %s = %s, want %s", what, member, got, want)
	}
}

// Roots only, Direct children and Whole subtree list, on both /api/v2 lists, in the rank order and
// in another, exactly the issues R7 gives each reader (dispatch://INFRA-8202/spec): for bob, who
// may not read c3, g2 is a root, c3 has no children, p's subtree holds neither g2 nor h, and c3's
// subtree is empty; for alice they are all where the tree puts them. Each page of a subtree
// answers the same total and the pages together hold it, each issue once; a subtree with a label
// excluded drops g1 and keeps k below it. Every row of every one of those pages, and of the lists
// with no hierarchy filter, answers its parent only where its reader may read it and its ancestors
// ending before the first issue its reader may not read: [] for the roots p and, to bob, g2, whose
// parent he may not read; [g2] for bob's h, whose stored chain runs on through c3; the whole chain
// where the reader may read it all; and absent where the stored chain is unknown, for q, a root,
// as for an issue under c2. Any two of the three filters are refused.
//
// Negative controls, each one line of the code reverted: the roots arm of issueListFiltersV2 ($24)
// fails "roots" for bob (g2 missing); the readable-parent arm ($3) fails "parent=c3" for bob (g2
// listed); the ProjectClause on the walk's step (issueSubtreeTermV2) fails "ancestor=p" for bob
// (g2 and h listed); listingRowsV2's parent cut back to "i.parent_key" fails bob's g2 row on the
// roots page (parent "CC-1"); listingRowsV2's ancestors back to false, the cut column on
// Whole-subtree pages alone, fails bob's g2 row on the roots page (ancestors absent, want []); a
// scan that answers [] for an unknown chain fails q's row on the roots page (ancestors [], want
// absent); the cut in issueListAncestorsCutV2 back to stored_chain.ancestors fails bob's h row
// (ancestors [g2, c3, p]); and hierarchyFiltersNamed's refusal removed fails the refusals.
func TestTheHierarchyFiltersListWhatEachReaderMayRead(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	tree := seedHierarchyTree(t, handler, database)
	unknown := tree.underC2[0]
	for _, issue := range []string{unknown, tree.q} {
		left, err := database.Pool.Exec(t.Context(), `update issue_resolved set ancestors = null where issue_key = $1`, issue)
		if err != nil {
			t.Fatalf("leave %s's stored chain unknown: %v", issue, err)
		}
		if left.RowsAffected() != 1 {
			t.Fatalf("leave %s's stored chain unknown: %d stored rows, want 1", issue, left.RowsAffected())
		}
	}
	subtreeOfP := append([]string{tree.c1, tree.c2, tree.g1, tree.k}, tree.underC2...)
	everyIssue := append([]string{tree.p, tree.q, tree.c3, tree.g2, tree.h}, subtreeOfP...)
	inProject := func(project string, keys []string) []string {
		kept := []string{}
		for _, key := range keys {
			if project == "" || strings.HasPrefix(key, project+"-") {
				kept = append(kept, key)
			}
		}
		slices.Sort(kept)
		return kept
	}
	rows := []struct {
		name, query, login string
		want               []string
	}{
		{"every issue for bob", "", hierarchyOutside,
			slices.DeleteFunc(slices.Clone(everyIssue), func(key string) bool { return key == tree.c3 })},
		{"every issue for alice", "", hierarchyMember, everyIssue},
		{"roots for bob", "roots=true", hierarchyOutside, []string{tree.p, tree.q, tree.g2}},
		{"roots for alice", "roots=true", hierarchyMember, []string{tree.p, tree.q}},
		{"parent=p for bob", "parent=" + tree.p, hierarchyOutside, []string{tree.c1, tree.c2}},
		{"parent=p for alice", "parent=" + tree.p, hierarchyMember, []string{tree.c1, tree.c2, tree.c3}},
		{"parent=c3 for bob", "parent=" + tree.c3, hierarchyOutside, []string{}},
		{"parent=c3 for alice", "parent=" + tree.c3, hierarchyMember, []string{tree.g2}},
		{"parent=g2 for bob", "parent=" + tree.g2, hierarchyOutside, []string{tree.h}},
		{"ancestor=p for bob", "ancestor=" + tree.p, hierarchyOutside, subtreeOfP},
		{"ancestor=p for alice", "ancestor=" + tree.p, hierarchyMember, append(slices.Clone(subtreeOfP), tree.c3, tree.g2, tree.h)},
		{"ancestor=p without L for bob", "ancestor=" + tree.p + "&without_label=L", hierarchyOutside,
			slices.DeleteFunc(slices.Clone(subtreeOfP), func(key string) bool { return key == tree.g1 })},
		{"ancestor=c3 for bob", "ancestor=" + tree.c3, hierarchyOutside, []string{}},
		{"ancestor=c3 for alice", "ancestor=" + tree.c3, hierarchyMember, []string{tree.g2, tree.h}},
		{"ancestor=g2 for bob", "ancestor=" + tree.g2, hierarchyOutside, []string{tree.h}},
	}

	// cut is the parent and the ancestors a row answers its reader, raw, "absent" for none, on
	// every page that lists the row.
	type cut struct{ parent, ancestors string }
	chain := func(keys ...string) string { return hierarchyJSON(t, keys) }
	key := func(value string) string { return hierarchyJSON(t, value) }
	aliceReads := map[string]cut{
		tree.p:  {"null", "[]"},
		tree.q:  {"null", "absent"},
		tree.c1: {key(tree.p), chain(tree.p)},
		tree.c2: {key(tree.p), chain(tree.p)},
		tree.c3: {key(tree.p), chain(tree.p)},
		tree.g1: {key(tree.c1), chain(tree.c1, tree.p)},
		tree.g2: {key(tree.c3), chain(tree.c3, tree.p)},
		tree.h:  {key(tree.g2), chain(tree.g2, tree.c3, tree.p)},
		tree.k:  {key(tree.g1), chain(tree.g1, tree.c1, tree.p)},
	}
	for _, below := range tree.underC2 {
		aliceReads[below] = cut{key(tree.c2), chain(tree.c2, tree.p)}
	}
	aliceReads[unknown] = cut{key(tree.c2), "absent"}
	bobReads := maps.Clone(aliceReads)
	delete(bobReads, tree.c3)
	bobReads[tree.g2] = cut{"null", "[]"}
	bobReads[tree.h] = cut{key(tree.g2), chain(tree.g2)}
	reads := map[string]map[string]cut{hierarchyMember: aliceReads, hierarchyOutside: bobReads}

	for _, route := range []struct{ base, project string }{{"/api/v2/issues?", ""}, {"/api/v2/projects/AA/issues?", "AA"}} {
		for _, order := range []string{"sort=rank", "sort=-updated&group=project"} {
			for _, row := range rows {
				t.Run(route.base+order+"/"+row.name, func(t *testing.T) {
					target := route.base + order
					if row.query != "" {
						target += "&" + row.query
					}
					listed := hierarchyRows(t, handler, target, row.login)
					if got, want := hierarchyKeys(listed), inProject(route.project, row.want); !slices.Equal(got, want) {
						t.Errorf("%s as %s lists %v, want %v", target, row.login, got, want)
					}
					for _, issue := range hierarchyKeys(listed) {
						want := reads[row.login][issue]
						what := fmt.Sprintf("%s as %s, %s", target, row.login, issue)
						requireHierarchyMember(t, what, listed[issue], "parent", want.parent)
						requireHierarchyMember(t, what, listed[issue], "ancestors", want.ancestors)
					}
				})
			}
		}
		for _, pair := range []string{"roots=true&parent=" + tree.p, "roots=true&ancestor=" + tree.p, "parent=" + tree.p + "&ancestor=" + tree.p} {
			refused := dispatchRequest(t, handler, http.MethodGet, route.base+pair, nil, hierarchyMember)
			if code, text := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
				t.Errorf("%s%s: %d %s %s, want 400 INVALID_QUERY naming both", route.base, pair, refused.Code, code, text)
			}
		}
	}
}

// hierarchyEventTree is the three issues of c-hierarchy an event's cut reads: p, a root of AA; c3
// of CC under p; and g2 of AA under c3.
type hierarchyEventTree struct{ p, c3, g2 string }

func seedHierarchyEventTree(t *testing.T, handler http.Handler, database *store.Store) hierarchyEventTree {
	t.Helper()
	seedPeople(t, database, hierarchyMember, hierarchyOutside)
	createTestProject(t, handler, "AA", "CC")
	issue := func(project, title, parent string) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		return createdIssue(t, title, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, hierarchyMember)).Key
	}
	var tree hierarchyEventTree
	tree.p = issue("AA", "p", "")
	tree.c3 = issue("CC", "c3", tree.p)
	tree.g2 = issue("AA", "g2", tree.c3)
	return tree
}

// requireCut fails the test unless event's issue_list, and its payload where it is an issue.*
// event, name parent and ancestors as wantParent and wantAncestors.
func requireCut(t *testing.T, what string, event rawLoggedEvent, wantParent, wantAncestors string) {
	t.Helper()
	id, kind := rawLoggedEventHead(t, event)
	what = fmt.Sprintf("%s, %s %d", what, kind, id)
	var list map[string]json.RawMessage
	if err := json.Unmarshal(event["issue_list"], &list); err != nil {
		t.Fatalf("%s: issue_list %s: %v", what, event["issue_list"], err)
	}
	requireHierarchyMember(t, what+" issue_list", list, "parent", wantParent)
	requireHierarchyMember(t, what+" issue_list", list, "ancestors", wantAncestors)
	if !strings.HasPrefix(kind, "issue.") {
		return
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(event["payload"], &payload); err != nil {
		t.Fatalf("%s: payload: %v", what, err)
	}
	requireHierarchyMember(t, what+" payload", payload, "parent", wantParent)
	requireHierarchyMember(t, what+" payload", payload, "ancestors", wantAncestors)
}

// eventsByID keeps, of events, those whose ids ids name.
func eventsByID(t *testing.T, events []rawLoggedEvent, ids ...int64) map[int64]rawLoggedEvent {
	t.Helper()
	kept := map[int64]rawLoggedEvent{}
	for _, event := range events {
		if id, _ := rawLoggedEventHead(t, event); slices.Contains(ids, id) {
			kept[id] = event
		}
	}
	return kept
}

// liveEventsNamed reads sub's event frames on client until it holds each of ids.
func liveEventsNamed(t *testing.T, client *socketClient, sub string, ids ...int64) map[int64]rawLoggedEvent {
	t.Helper()
	held := map[int64]rawLoggedEvent{}
	for len(held) < len(ids) {
		frame := eventFeedEvent(t, client, sub)
		var event rawLoggedEvent
		if err := json.Unmarshal(frame.Event, &event); err != nil {
			t.Fatalf("decode %s's event %s: %v", sub, frame.Event, err)
		}
		if id, _ := rawLoggedEventHead(t, event); slices.Contains(ids, id) {
			held[id] = event
		}
	}
	return held
}

// Every read that hands a stored event to a reader hands it the parent and ancestors that reader
// may read (model.Event.CutAncestryFor): a comment on g2 and a retitle of g2 read by bob, who may
// not read c3, with parent null and ancestors [] on issue_list and on the issue.updated payload,
// and by alice with parent c3 and ancestors [c3, p], on the v1 and v2 issue feeds, the v1 and v2
// global logs, a live /ws/live subscription and a resumed one's replay. The mention frame, whose
// session recipient resolves to no viewer, carries parent null and ancestors [] for a known chain
// and no ancestors for an unknown one. The stored event is unchanged: read as the server, it names
// c3 and [c3, p].
//
// Negative controls: the cutEvents call removed from listIssueEvents fails bob's row of the v1
// issue feed (parent "CC-1"); liveFrameFor answering liveEventFrame(sub, event) whatever the cut
// fails bob's live row; the cutEvents call in replayThrough removed fails bob's replay row; and
// the CutFor call removed from mentionFrameEvent fails the mention row.
func TestEveryEventReadCutsAHiddenParentForItsReader(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{testHooks: true}, nil)
	handler := rig.handler
	tree := seedHierarchyEventTree(t, handler, rig.database)
	setHierarchyVisibility(t, handler, "private")

	before := eventHead(t, rig.database)
	live := map[string]*socketClient{}
	for _, login := range []string{hierarchyOutside, hierarchyMember} {
		live[login] = rig.dial(t, asUser(login))
		subscribeEvents(t, live[login], "live", &before)
	}
	comment := createThreadComment(t, handler, tree.g2, map[string]any{"body": "A comment on g2."}, hierarchyMember)
	if renamed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+tree.g2, map[string]any{"title": "g2, renamed"}, hierarchyMember); renamed.Code != http.StatusOK {
		t.Fatalf("retitle g2: %d %s", renamed.Code, renamed.Body.String())
	}
	var commented, updated int64
	for _, event := range decodeBody[[]rawLoggedEvent](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+tree.g2+"/events", nil, hierarchyMember)) {
		switch id, kind := rawLoggedEventHead(t, event); kind {
		case "comment.created":
			commented = id
		case "issue.updated":
			updated = id
		}
	}
	if commented <= before || updated <= before {
		t.Fatalf("g2's feed holds comment.created %d and issue.updated %d, want both after %d", commented, updated, before)
	}

	wants := map[string][2]string{
		hierarchyOutside: {"null", "[]"},
		hierarchyMember:  {hierarchyJSON(t, tree.c3), hierarchyJSON(t, []string{tree.c3, tree.p})},
	}
	items := func(t *testing.T, response *httptest.ResponseRecorder) []rawLoggedEvent {
		t.Helper()
		return decodeBody[struct {
			Items []rawLoggedEvent `json:"items"`
		}](t, response).Items
	}
	for _, login := range []string{hierarchyOutside, hierarchyMember} {
		want := wants[login]
		surfaces := map[string]func(t *testing.T) []rawLoggedEvent{
			"GET /api/v1/issues/{key}/events": func(t *testing.T) []rawLoggedEvent {
				return decodeBody[[]rawLoggedEvent](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+tree.g2+"/events", nil, login))
			},
			"GET /api/v2/issues/{key}/events": func(t *testing.T) []rawLoggedEvent {
				return items(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+tree.g2+"/events", nil, login))
			},
			"GET /api/v1/events/log": func(t *testing.T) []rawLoggedEvent {
				return decodeBody[[]rawLoggedEvent](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil, login))
			},
			"GET /api/v2/events": func(t *testing.T) []rawLoggedEvent {
				return items(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/events", nil, login))
			},
			"GET /ws/live live delivery": func(t *testing.T) []rawLoggedEvent {
				return slices.Collect(maps.Values(liveEventsNamed(t, live[login], "live", commented, updated)))
			},
			"GET /ws/live resumed replay": func(t *testing.T) []rawLoggedEvent {
				client := rig.dial(t, asUser(login))
				subscribeEvents(t, client, "resumed", &before)
				return slices.Collect(maps.Values(liveEventsNamed(t, client, "resumed", commented, updated)))
			},
		}
		for name, read := range surfaces {
			t.Run(name+" as "+login, func(t *testing.T) {
				events := eventsByID(t, read(t), commented, updated)
				if len(events) != 2 {
					t.Fatalf("answers %d of g2's comment.created %d and issue.updated %d", len(events), commented, updated)
				}
				for _, event := range events {
					requireCut(t, name+" as "+login, event, want[0], want[1])
				}
			})
		}
	}

	t.Run("the mention frame", func(t *testing.T) {
		stored, err := rig.served.loadComment(t.Context(), rig.database.Pool, comment.ID)
		if err != nil {
			t.Fatal(err)
		}
		created, err := rig.served.loadCommentCreatedEvent(t.Context(), rig.database.Pool, stored)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(mentionFrameEvent(created, stored))
		if err != nil {
			t.Fatal(err)
		}
		var frame rawLoggedEvent
		if err := json.Unmarshal(encoded, &frame); err != nil {
			t.Fatal(err)
		}
		requireCut(t, "the mention frame", frame, "null", "[]")
		unknown := created
		unknown.IssueList = &model.EventIssueList{Status: "todo", Labels: []string{}, Parent: model.KnownParent(&tree.c3)}
		cut := mentionFrameEvent(unknown, stored)
		if string(cut.IssueList.Parent) != "null" || cut.IssueList.Ancestors != nil {
			t.Errorf("the mention frame of an unknown chain = parent %s ancestors %#v, want null and absent", cut.IssueList.Parent, cut.IssueList.Ancestors)
		}
		if string(unknown.IssueList.Parent) != hierarchyJSON(t, tree.c3) {
			t.Errorf("the frame wrote the event it was given: parent %s", unknown.IssueList.Parent)
		}
	})

	t.Run("the stored events", func(t *testing.T) {
		for _, id := range []int64{commented, updated} {
			var kind string
			var list, payload []byte
			if err := rig.database.Pool.QueryRow(t.Context(), `select type, issue_list, payload from events where id = $1`, id).Scan(&kind, &list, &payload); err != nil {
				t.Fatal(err)
			}
			// Postgres prints jsonb with a space after each comma, and the cut's comparison reads
			// the members as the server encodes them, so both columns are compacted first.
			requireCut(t, "the stored event", rawLoggedEvent{"id": json.RawMessage(fmt.Sprint(id)), "type": json.RawMessage(hierarchyJSON(t, kind)),
				"issue_list": compactedJSON(t, list), "payload": compactedJSON(t, payload)}, wants[hierarchyMember][0], wants[hierarchyMember][1])
		}
	})
}

// compactedJSON is raw with its insignificant white space removed, as encoding/json writes it.
func compactedJSON(t *testing.T, raw []byte) json.RawMessage {
	t.Helper()
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, raw); err != nil {
		t.Fatal(err)
	}
	return compacted.Bytes()
}

// readHierarchyFeed is one read of target as login, with ifNoneMatch as its If-None-Match where it
// is not empty.
func readHierarchyFeed(t *testing.T, handler http.Handler, target, login, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, target, nil, login)
	if ifNoneMatch != "" {
		request.Header.Set("If-None-Match", ifNoneMatch)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// feedParent is the issue_list parent of the comment.created event a feed's body holds, raw.
func feedParent(t *testing.T, body []byte) string {
	t.Helper()
	var events []rawLoggedEvent
	if err := json.Unmarshal(body, &events); err != nil {
		var page struct {
			Items []rawLoggedEvent `json:"items"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("decode the feed %s: %v", body, err)
		}
		events = page.Items
	}
	for _, event := range events {
		if _, kind := rawLoggedEventHead(t, event); kind == "comment.created" {
			var list map[string]json.RawMessage
			if err := json.Unmarshal(event["issue_list"], &list); err != nil {
				t.Fatal(err)
			}
			return string(list["parent"])
		}
	}
	t.Fatalf("the feed %s holds no comment.created", body)
	return ""
}

// An issue's feed answers each reader its own bytes under its own validator: alice and bob read
// g2's feed on both versions, each sending the other's ETag, and neither is answered 304 or the
// other's kept bytes, while each is answered 304 to its own. Once CC is public again bob's
// validator moves, though no event of g2 was written, and his feed then names c3.
//
// Negative control: the writeSight line removed from eventFeedETag (or eventFeedV2ETag) gives both
// readers one ETag, and bob's read with alice's is answered 304, which fails "bob with alice's
// ETag".
func TestAFeedCutForOneReaderIsNeverAnotherReadersAnswer(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	tree := seedHierarchyEventTree(t, handler, database)
	createThreadComment(t, handler, tree.g2, map[string]any{"body": "A comment on g2."}, hierarchyMember)
	setHierarchyVisibility(t, handler, "private")
	hidden, shown := "null", hierarchyJSON(t, tree.c3)
	for _, target := range []string{"/api/v1/issues/" + tree.g2 + "/events", "/api/v2/issues/" + tree.g2 + "/events"} {
		t.Run(target, func(t *testing.T) {
			member := readHierarchyFeed(t, handler, target, hierarchyMember, "")
			memberTag := member.Header().Get("ETag")
			if member.Code != http.StatusOK || memberTag == "" || feedParent(t, member.Body.Bytes()) != shown {
				t.Fatalf("alice: %d etag %q body %s, want 200 naming %s", member.Code, memberTag, member.Body.String(), shown)
			}
			outside := readHierarchyFeed(t, handler, target, hierarchyOutside, memberTag)
			outsideTag := outside.Header().Get("ETag")
			if outside.Code != http.StatusOK || outsideTag == memberTag || feedParent(t, outside.Body.Bytes()) != hidden {
				t.Fatalf("bob with alice's ETag: %d etag %q body %s, want 200 under another ETag naming parent null", outside.Code, outsideTag, outside.Body.String())
			}
			if again := readHierarchyFeed(t, handler, target, hierarchyMember, outsideTag); again.Code != http.StatusOK || feedParent(t, again.Body.Bytes()) != shown {
				t.Errorf("alice with bob's ETag: %d body %s, want 200 naming %s", again.Code, again.Body.String(), shown)
			}
			if own := readHierarchyFeed(t, handler, target, hierarchyOutside, outsideTag); own.Code != http.StatusNotModified {
				t.Errorf("bob with his own ETag: %d, want 304", own.Code)
			}
		})
	}
	// CC stands private here; the change to public moves bob's validator, and the test puts it back.
	for _, target := range []string{"/api/v1/issues/" + tree.g2 + "/events", "/api/v2/issues/" + tree.g2 + "/events"} {
		t.Run(target+" once CC is public", func(t *testing.T) {
			hiddenTag := readHierarchyFeed(t, handler, target, hierarchyOutside, "").Header().Get("ETag")
			setHierarchyVisibility(t, handler, "public")
			defer setHierarchyVisibility(t, handler, "private")
			after := readHierarchyFeed(t, handler, target, hierarchyOutside, hiddenTag)
			if after.Code != http.StatusOK || after.Header().Get("ETag") == hiddenTag || feedParent(t, after.Body.Bytes()) != shown {
				t.Errorf("bob once CC is public: %d etag %q (was %q) body %s, want 200 under a new ETag naming %s",
					after.Code, after.Header().Get("ETag"), hiddenTag, after.Body.String(), shown)
			}
		})
	}
}

// A live events subscription whose reader loses sight of CC cuts every event after the change:
// bob's subscription, opened while CC is public, is sent a comment on g2 naming c3 and [c3, p],
// and once CC is made private (project.access_changed) the next comment on g2 with parent null and
// ancestors [].
//
// Negative control: the sightMovingEvents block of feedEvents removed, so the subscription keeps
// the viewer it started with, fails with `issue_list: parent = "CC-1", want null`.
func TestALiveSubscriptionThatLosesAProjectCutsTheNextEvent(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{testHooks: true}, nil)
	tree := seedHierarchyEventTree(t, rig.handler, rig.database)
	head := eventHead(t, rig.database)
	client := rig.dial(t, asUser(hierarchyOutside))
	subscribeEvents(t, client, "live", &head)
	commentEvent := func(body string) rawLoggedEvent {
		t.Helper()
		comment := createThreadComment(t, rig.handler, tree.g2, map[string]any{"body": body}, hierarchyMember)
		for {
			frame := eventFeedEvent(t, client, "live")
			var event rawLoggedEvent
			if err := json.Unmarshal(frame.Event, &event); err != nil {
				t.Fatalf("decode %s: %v", frame.Event, err)
			}
			var payload struct {
				ID string `json:"id"`
			}
			if _, kind := rawLoggedEventHead(t, event); kind == "comment.created" && json.Unmarshal(event["payload"], &payload) == nil && payload.ID == comment.ID {
				return event
			}
		}
	}
	requireCut(t, "while CC is public", commentEvent("Before."), hierarchyJSON(t, tree.c3), hierarchyJSON(t, []string{tree.c3, tree.p}))
	setHierarchyVisibility(t, rig.handler, "private")
	requireCut(t, "once CC is private", commentEvent("After."), "null", "[]")
}
