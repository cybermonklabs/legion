package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// hiddenIssueEventRow is one event of an issue rlsMember may read that names an issue of rlsHush,
// which he may not: the event, the issue whose feed holds it, and what he must be served of its
// stored payload, which rlsOwner reads as stored. want is that payload as it reads where the hidden
// issue does not exist, and nil for an event whose subject is the hidden issue, which he is served
// none of. names is the hidden key the stored payload names, the row's positive control, and empty
// for a row of an event that names none.
type hiddenIssueEventRow struct {
	kind  string
	event int64
	owner string
	names string
	want  func(stored map[string]any) map[string]any
}

// TestAReaderReadsAnEventNamingAHiddenIssueAsOneWhereNoSuchIssueExists: an event of an issue a
// reader may read whose payload names an issue he may not read reaches him, on every surface that
// serves the event log (GET /api/v1/events/log, GET /api/v2/events, the issue's event feed of both
// versions, the events view of /ws/live and its replay), as it reads where that issue does not
// exist: a child.* event of a hidden child and a result recorded on a hidden issue not at all, and
// each other field that names it - an issue's parent, ancestors, blockers and the issue its priority
// comes from, a forced create's near copies, a pull request's other issue and the nodes of a graph
// write - as a field that names no such issue, in the stored payload's order. One row for each kind
// of event that names an issue key; rlsOwner, who reads the hidden project, is served each as
// stored, which names the hidden key.
func TestAReaderReadsAnEventNamingAHiddenIssueAsOneWhereNoSuchIssueExists(t *testing.T) {
	t.Parallel()
	w := newSocketWorld(t, socketWorldOptions{})
	live := w.dial(t, rlsMember)
	since := subscribeEvents(t, live, "e", nil)

	file := func(project, title string) string {
		t.Helper()
		return createdIssue(t, "file "+title, w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": title, "force": true,
		})).Key
	}
	patch := func(key string, body map[string]any) {
		t.Helper()
		w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+key, body, http.StatusOK)
	}
	newest := func(key, eventType string) int64 {
		t.Helper()
		var id int64
		if err := w.database.Pool.QueryRow(context.Background(),
			`select id from events where issue_key = $1 and type = $2 order by id desc limit 1`, key, eventType).Scan(&id); err != nil {
			t.Fatalf("read the newest %s of %s: %v", eventType, key, err)
		}
		return id
	}
	appendOn := func(key, eventType string, payload map[string]any) int64 {
		t.Helper()
		return appendTestEvent(t, w.rlsServer, model.Event{
			IssueKey: &key, Type: eventType, Actor: model.Actor{Kind: "system", ID: "event-issue-sight-test"}, Payload: payload,
		}).ID
	}

	// The hidden issues: a parent that states a priority, a middle under a visible root that
	// states one, and a child of a visible parent.
	hiddenParent := file(rlsHush, "The hidden parent")
	patch(hiddenParent, map[string]any{"priority": 1})
	root := file(rlsOpen, "The visible root")
	patch(root, map[string]any{"priority": 2})
	hiddenMiddle := file(rlsHush, "The hidden middle")
	patch(hiddenMiddle, map[string]any{"parent": root})
	hiddenChild := file(rlsHush, "The hidden child")

	// An issue under the hidden parent, an issue under the hidden middle, and an issue under that
	// one: each takes its priority through a hidden issue.
	child := file(rlsOpen, "The child of the hidden parent")
	patch(child, map[string]any{"parent": hiddenParent})
	leaf := file(rlsOpen, "The child of the hidden middle")
	patch(leaf, map[string]any{"parent": hiddenMiddle})
	grandchild := file(rlsOpen, "The child of the child of the hidden middle")
	patch(grandchild, map[string]any{"parent": leaf})
	// An issue blocked by the hidden parent and by the visible root, whose write names both
	// blockers in references_changed (issueEdgeChanges).
	blocked := file(rlsOpen, "The issue the hidden parent blocks")
	patch(blocked, map[string]any{"blocked_by": []string{hiddenParent, root}})
	// The events of the hidden child on its visible parent: added, its status, removed; and a
	// visible child's, which rlsMember reads whole.
	parent := file(rlsOpen, "The parent of the hidden child")
	patch(hiddenChild, map[string]any{"parent": parent})
	added := newest(parent, "child.added")
	patch(hiddenChild, map[string]any{"status": "in_progress"})
	status := newest(parent, "child.status")
	patch(hiddenChild, map[string]any{"parent": nil})
	removed := newest(parent, "child.removed")
	visibleChild := file(rlsOpen, "The visible child")
	patch(visibleChild, map[string]any{"parent": parent})
	visibleAdded := newest(parent, "child.added")
	// A remark that cites the hidden parent: its comment.created names it in references_changed.
	createThreadComment(t, w.handler, blocked, map[string]any{"body": "The remark cites dispatch://" + hiddenParent + "."}, rlsOwner)

	// The nodes a graph write can name of an issue: the issue, an ask of its list, a block of its
	// spec and one of its documents; and a document of a project, which belongs to no issue.
	nodes := func(key string) []any {
		return []any{
			map[string]any{"kind": "issue", "id": key},
			map[string]any{"kind": "ask", "id": "0b7c2a52-0f4e-4d3b-9a43-3a3f1c1d2e01", "issue_key": key},
			map[string]any{"kind": "block", "id": key + "/spec#b-intro", "ref": "dispatch://" + key + "/spec#b-intro", "artifact_id": "0b7c2a52-0f4e-4d3b-9a43-3a3f1c1d2e02"},
			map[string]any{"kind": "artifact", "id": "0b7c2a52-0f4e-4d3b-9a43-3a3f1c1d2e03", "ref": "dispatch://" + key + "/artifact/notes-md"},
		}
	}
	rootNode := map[string]any{"kind": "issue", "id": root}
	projectDocument := map[string]any{"kind": "artifact", "id": "0b7c2a52-0f4e-4d3b-9a43-3a3f1c1d2e04", "ref": "dispatch://" + rlsOpen + "/artifact/guide"}
	result := func(issue string) map[string]any {
		return map[string]any{
			"result_id": "0b7c2a52-0f4e-4d3b-9a43-3a3f1c1d2e05", "issue": issue, "check_issue": blocked,
			"check_artifact_id": "0b7c2a52-0f4e-4d3b-9a43-3a3f1c1d2e06", "check_block_id": "k1", "check_version": 1,
			"when": "before_merge", "verdict": "pass", "role": "tester", "commit_sha": "0123456789abcdef0123456789abcdef01234567",
		}
	}
	retracted := func(issue string) map[string]any {
		return map[string]any{
			"result_id": "0b7c2a52-0f4e-4d3b-9a43-3a3f1c1d2e05", "issue": issue, "check_issue": blocked, "check_block_id": "k1",
			"commit_sha": "0123456789abcdef0123456789abcdef01234567", "reason": "The run was another commit's.",
		}
	}
	attribution := func(from, to string) map[string]any {
		return map[string]any{"repo": "acme/widgets", "number": 7, "url": "https://github.com/acme/widgets/pull/7", "from": from, "to": to, "source": "branch"}
	}
	stored := func(payload map[string]any) map[string]any { return payload }

	rows := []hiddenIssueEventRow{
		{kind: "issue.updated under a hidden parent", event: newest(child, "issue.updated"), owner: child, names: hiddenParent,
			want: func(payload map[string]any) map[string]any {
				return payloadWith(payload, map[string]any{"parent": nil, "ancestors": []any{}, "priority_from": nil, "resolved_priority": nil})
			}},
		{kind: "issue.updated under a hidden parent under a visible root", event: newest(leaf, "issue.updated"), owner: leaf, names: hiddenMiddle,
			want: func(payload map[string]any) map[string]any {
				return payloadWith(payload, map[string]any{"parent": nil, "ancestors": []any{}, "priority_from": nil, "resolved_priority": nil})
			}},
		{kind: "issue.updated under a hidden ancestor", event: newest(grandchild, "issue.updated"), owner: grandchild, names: hiddenMiddle,
			want: func(payload map[string]any) map[string]any {
				return payloadWith(payload, map[string]any{"ancestors": []any{leaf}, "priority_from": nil, "resolved_priority": nil})
			}},
		{kind: "issue.updated blocked by a hidden issue", event: newest(blocked, "issue.updated"), owner: blocked, names: hiddenParent,
			want: func(payload map[string]any) map[string]any {
				return payloadWithoutNodesOf(payloadWith(payload, map[string]any{"blocked_by": []any{root}}), hiddenParent)
			}},
		{kind: "issue.created past a hidden near copy", owner: child, names: hiddenParent,
			event: appendOn(child, "issue.created", map[string]any{"key": child, "parent": nil, "forced": map[string]any{"past": []string{hiddenParent, root}}}),
			want: func(payload map[string]any) map[string]any {
				return payloadWith(payload, map[string]any{"forced": map[string]any{"past": []any{root}}})
			}},
		{kind: "child.added of a hidden child", event: added, owner: parent, names: hiddenChild},
		{kind: "child.status of a hidden child", event: status, owner: parent, names: hiddenChild},
		{kind: "child.removed of a hidden child", event: removed, owner: parent, names: hiddenChild},
		{kind: "child.added of a hidden child under a visible root", event: newest(root, "child.added"), owner: root, names: hiddenMiddle},
		{kind: "child.added of a visible child", event: visibleAdded, owner: parent, want: stored},
		{kind: "result.recorded on a hidden issue", event: appendOn(blocked, "result.recorded", result(hiddenParent)), owner: blocked, names: hiddenParent},
		{kind: "result.recorded on a visible issue", event: appendOn(blocked, "result.recorded", result(root)), owner: blocked, want: stored},
		{kind: "result.retracted on a hidden issue", event: appendOn(blocked, "result.retracted", retracted(hiddenParent)), owner: blocked, names: hiddenParent},
		{kind: "issue.pull_request_attribution_changed from a hidden issue", owner: blocked, names: hiddenParent,
			event: appendOn(blocked, delivery.AttributionEventType, attribution(hiddenParent, blocked)),
			want:  func(payload map[string]any) map[string]any { return payloadWith(payload, map[string]any{"from": nil}) }},
		{kind: "issue.pull_request_attribution_changed to a hidden issue", owner: blocked, names: hiddenParent,
			event: appendOn(blocked, delivery.AttributionEventType, attribution(blocked, hiddenParent)),
			want: func(payload map[string]any) map[string]any {
				return payloadWith(payload, map[string]any{"to": nil, "source": "none"})
			}},
		{kind: "comment.created citing a hidden issue", event: newest(blocked, "comment.created"), owner: blocked, names: hiddenParent,
			want: func(payload map[string]any) map[string]any { return payloadWithoutNodesOf(payload, hiddenParent) }},
		{kind: "artifact.version naming nodes of a hidden issue", owner: blocked, names: hiddenParent,
			event: appendOn(blocked, "artifact.version", map[string]any{
				model.ReferencesChangedKey: append(nodes(hiddenParent), rootNode, projectDocument),
			}),
			want: func(payload map[string]any) map[string]any {
				return payloadWith(payload, map[string]any{model.ReferencesChangedKey: []any{rootNode, projectDocument}})
			}},
		{kind: "artifact.version naming only nodes of a hidden issue", owner: blocked, names: hiddenParent,
			event: appendOn(blocked, "artifact.version", map[string]any{"version": 2, model.ReferencesChangedKey: nodes(hiddenParent)}),
			want:  func(payload map[string]any) map[string]any { return payloadWithoutNodesOf(payload, hiddenParent) }},
	}

	// The witness, after every row's event: the live feed and its replay are read up to it.
	marker := w.retitle(t, rlsOpen, "The witness after every row's event")
	read := feedUntil(t, live, "e", marker)
	requireMarker(t, "rlsMember's feed to the witness", read)
	replayer := w.dial(t, rlsMember)
	subscribeEventsStart(t, replayer, "r", &since)
	replayed := feedUntil(t, replayer, "r", marker)
	requireMarker(t, "rlsMember's replay to the witness", replayed)

	after := strconv.FormatInt(since, 10)
	storedPayloads := servedEventPayloads(t, w.rlsServer, rlsOwner, "/api/v1/events/log?after="+after, false)
	surfaces := map[string]map[int64]json.RawMessage{
		"GET /api/v1/events/log":          servedEventPayloads(t, w.rlsServer, rlsMember, "/api/v1/events/log?after="+after, false),
		"GET /api/v2/events":              servedEventPayloads(t, w.rlsServer, rlsMember, "/api/v2/events?after="+after, true),
		"GET /api/v1/issues/{key}/events": {},
		"GET /api/v2/issues/{key}/events": {},
		"/ws/live":                        socketFeedPayloads(read.events),
		"/ws/live, replayed":              socketFeedPayloads(replayed.events),
	}
	owners := map[string]bool{}
	for _, row := range rows {
		owners[row.owner] = true
	}
	for owner := range owners {
		maps.Copy(surfaces["GET /api/v1/issues/{key}/events"], servedEventPayloads(t, w.rlsServer, rlsMember, "/api/v1/issues/"+owner+"/events", false))
		maps.Copy(surfaces["GET /api/v2/issues/{key}/events"], servedEventPayloads(t, w.rlsServer, rlsMember, "/api/v2/issues/"+owner+"/events?limit=200", true))
	}

	for _, row := range rows {
		t.Run(row.kind, func(t *testing.T) {
			raw, ok := storedPayloads[row.event]
			if !ok {
				t.Fatalf("rlsOwner's GET /api/v1/events/log holds no event %d", row.event)
			}
			if row.names != "" && !strings.Contains(string(raw), `"`+row.names+`"`) {
				t.Fatalf("the stored payload of event %d names no %s, so the row proves nothing: %s", row.event, row.names, raw)
			}
			var want map[string]any
			if row.want != nil {
				want = row.want(decodedPayload(t, raw))
				if row.names != "" && reflect.DeepEqual(want, decodedPayload(t, raw)) {
					t.Fatalf("event %d reads masked as it is stored, so the row proves nothing: %s", row.event, raw)
				}
			}
			for _, surface := range slices.Sorted(maps.Keys(surfaces)) {
				served, ok := surfaces[surface][row.event]
				switch {
				case want == nil && ok:
					t.Errorf("%s serves rlsMember event %d, whose subject is %s, which he may not read: %s", surface, row.event, row.names, served)
				case want == nil:
				case !ok:
					t.Errorf("%s serves rlsMember no event %d, which he may read", surface, row.event)
				case !reflect.DeepEqual(decodedPayload(t, served), want):
					t.Errorf("%s serves rlsMember event %d as\n  %s\nwant\n  %s", surface, row.event, served, encodedForFailure(t, want))
				case !slices.Equal(payloadMemberKeys(t, served), keptMemberKeys(t, raw, want)):
					t.Errorf("%s lists the members of event %d as %v, want the stored order %v", surface, row.event, payloadMemberKeys(t, served), keptMemberKeys(t, raw, want))
				}
			}
		})
	}
}

// payloadWith is payload with each member of replaced in place of its own.
func payloadWith(payload map[string]any, replaced map[string]any) map[string]any {
	out := maps.Clone(payload)
	maps.Copy(out, replaced)
	return out
}

// payloadWithoutNodesOf is payload with each node of references_changed that belongs to key left
// out: an issue node of key, an ask node of key's ask list, and a document or block node whose
// address is key's; with no such member at all where no node is left.
func payloadWithoutNodesOf(payload map[string]any, key string) map[string]any {
	out := maps.Clone(payload)
	nodes, _ := payload[model.ReferencesChangedKey].([]any)
	kept := []any{}
	for _, node := range nodes {
		fields, _ := node.(map[string]any)
		ref, _ := fields["ref"].(string)
		if fields["id"] == key || fields["issue_key"] == key || strings.HasPrefix(ref, "dispatch://"+key+"/") {
			continue
		}
		kept = append(kept, node)
	}
	if len(kept) == 0 {
		delete(out, model.ReferencesChangedKey)
		return out
	}
	out[model.ReferencesChangedKey] = kept
	return out
}

// servedEventPayloads is the payload of each event login is answered by the GET of target, by id:
// a list of events, or a v2 page of them where page is set.
func servedEventPayloads(t *testing.T, server *rlsServer, login, target string, page bool) map[int64]json.RawMessage {
	t.Helper()
	type servedEvent struct {
		ID      int64           `json:"id"`
		Payload json.RawMessage `json:"payload"`
	}
	response := server.asOK(t, login, http.MethodGet, target, nil, http.StatusOK)
	var events []servedEvent
	if page {
		events = decodeBody[struct {
			Items []servedEvent `json:"items"`
		}](t, response).Items
	} else {
		events = decodeBody[[]servedEvent](t, response)
	}
	payloads := make(map[int64]json.RawMessage, len(events))
	for _, event := range events {
		payloads[event.ID] = event.Payload
	}
	return payloads
}

// socketFeedPayloads is the payload of each event a feed read, by id.
func socketFeedPayloads(events []socketEvent) map[int64]json.RawMessage {
	payloads := make(map[int64]json.RawMessage, len(events))
	for _, event := range events {
		payloads[event.ID] = event.Payload
	}
	return payloads
}

// decodedPayload is raw, one event's payload, decoded.
func decodedPayload(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode the payload %s: %v", raw, err)
	}
	return payload
}

// payloadMemberKeys is each top-level member of raw, one JSON object, in the order it lists them.
func payloadMemberKeys(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	members, err := objectMembers(raw)
	if err != nil {
		t.Fatalf("read the members of %s: %v", raw, err)
	}
	keys := make([]string, len(members))
	for index, member := range members {
		keys[index] = member.key
	}
	return keys
}

// keptMemberKeys is each top-level member of stored, in its order, that want still holds.
func keptMemberKeys(t *testing.T, stored json.RawMessage, want map[string]any) []string {
	t.Helper()
	var kept []string
	for _, key := range payloadMemberKeys(t, stored) {
		if _, ok := want[key]; ok {
			kept = append(kept, key)
		}
	}
	return kept
}

// encodedForFailure is value encoded, for a failure's message.
func encodedForFailure(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %v: %v", value, err)
	}
	return string(encoded)
}

// appendTestEvent commits event through the server's broker in one transaction of its own, as a
// route's write appends one, and answers the event the broker wrote.
func appendTestEvent(t *testing.T, server *rlsServer, event model.Event) model.Event {
	t.Helper()
	ctx := store.WithTransactionTracking(context.Background())
	tx, err := server.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	var appended model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		return server.deps.Events.QueueAppend(b, event, func(written model.Event) { appended = written })
	}); err != nil {
		t.Fatalf("append the %s event: %v", event.Type, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the %s event: %v", event.Type, err)
	}
	return appended
}
