package api

// rls_event_record_test.go holds the rows of plan.md v86's rd-event-record
// (dispatch://INFRA-6168/artifact/plan-md@v86): the stored payload of an issue.created,
// issue.updated or issue.closed is what the owner reads, whoever wrote it, since the event log is
// the record that every event feed and the Legion daemon read. The world is rd-hidden-parent's
// (rls_hidden_parent_test.go) with what the tester's prioprobe.sh adds for this block
// (dispatch://INFRA-6168/comment/826e178d-8f17-4021-b03d-0227269a334c), filed by alice while every
// project is public:
//
//   - PRIV-3 and PUBA-7, each with no parent and no blocker;
//   - PUBA-2, PRIV-1's child, blocked by both: a blocker that waits on PUBA-2's parent is refused
//     409 DEPENDENCY_CYCLE, and neither of these does;
//   - PUBA-3, PUBA-1's child, blocked by PRIV-3, so an issue that a priority move reaches holds a
//     blocker bob does not see.
//
// Then PRIV turns private, and bob sees PUBA alone.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// newEventRecordWorld is the world above, with PRIV private where private is set.
func newEventRecordWorld(t *testing.T, private bool) hiddenParentWorld {
	t.Helper()
	return newHiddenParentWorldThen(t, private, func(w hiddenParentWorld) { w.fileRecordBlockers(t) })
}

// fileRecordBlockers files, as alice, what this block's rows add to rd-hidden-parent's world.
func (w hiddenParentWorld) fileRecordBlockers(t *testing.T) {
	t.Helper()
	if key := w.fileIssue(t, "PRIV", "The secret blocker", nil); key != "PRIV-3" {
		t.Fatalf("filed %s, want PRIV-3", key)
	}
	if key := w.fileIssue(t, "PUBA", "The public blocker", nil); key != "PUBA-7" {
		t.Fatalf("filed %s, want PUBA-7", key)
	}
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{"blocked_by": []string{"PRIV-3", "PUBA-7"}}, http.StatusOK)
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-3", map[string]any{"blocked_by": []string{"PRIV-3"}}, http.StatusOK)
}

// eventRecord is what a row reads of an issue event's payload.
type eventRecord struct {
	Parent           *string  `json:"parent"`
	Ancestors        []string `json:"ancestors"`
	PriorityFrom     *string  `json:"priority_from"`
	ResolvedPriority *int     `json:"resolved_priority"`
	BlockedBy        []string `json:"blocked_by"`
	Changed          []string `json:"changed"`
	References       []struct {
		ID string `json:"id"`
	} `json:"references_changed"`
}

// referenceIDs is the id of each target the record names as moved, in its order.
func (r eventRecord) referenceIDs() []string {
	ids := make([]string, len(r.References))
	for index, reference := range r.References {
		ids[index] = reference.ID
	}
	return ids
}

// String is the record as a failure names it.
func (r eventRecord) String() string {
	return fmt.Sprintf("parent %q, ancestors %v, priority %q from %q, blocked_by %v, changed %v, references_changed %v",
		keyOf(r.Parent), r.Ancestors, priorityOf(r.ResolvedPriority), keyOf(r.PriorityFrom), r.BlockedBy, r.Changed, r.referenceIDs())
}

// recordOf is payload as an eventRecord, failing t for a payload it cannot decode.
func recordOf(t *testing.T, what string, payload []byte) eventRecord {
	t.Helper()
	var record eventRecord
	if err := json.Unmarshal(payload, &record); err != nil {
		t.Fatalf("decode %s: %v: %s", what, err, payload)
	}
	return record
}

// recordWant is what a row requires of an eventRecord: the parent and the issue its priority
// comes from by key, the priority as P<n> (keyOf and priorityOf: "" for null), the ancestors and
// the blockers, and changed and references_changed where they are not nil.
type recordWant struct {
	parent, priorityFrom, priority string
	ancestors, blockedBy           []string
	changed, references            []string
}

// holds reports whether got is what want requires.
func (want recordWant) holds(got eventRecord) bool {
	return keyOf(got.Parent) == want.parent && keyOf(got.PriorityFrom) == want.priorityFrom &&
		priorityOf(got.ResolvedPriority) == want.priority &&
		slices.Equal(got.Ancestors, want.ancestors) && slices.Equal(got.BlockedBy, want.blockedBy) &&
		(want.changed == nil || slices.Equal(got.Changed, want.changed)) &&
		(want.references == nil || slices.Equal(got.referenceIDs(), want.references))
}

// String is the want as a failure names it.
func (want recordWant) String() string {
	return fmt.Sprintf("parent %q, ancestors %v, priority %q from %q, blocked_by %v, changed %v, references_changed %v",
		want.parent, want.ancestors, want.priority, want.priorityFrom, want.blockedBy, want.changed, want.references)
}

// storedRecord is one event as the owner reads it stored: its id, the id of its actor, its
// payload, and what a row reads of that payload.
type storedRecord struct {
	id      int64
	actor   string
	payload []byte
	record  eventRecord
}

// newestRecord is the newest event of eventType on key, as the owner reads it.
func (w hiddenParentWorld) newestRecord(t *testing.T, key, eventType string) storedRecord {
	t.Helper()
	var stored storedRecord
	if err := w.database.Pool.QueryRow(context.Background(), `
		select id, coalesce(actor->>'id', ''), payload from events
		where issue_key = $1 and type = $2 order by id desc limit 1
	`, key, eventType).Scan(&stored.id, &stored.actor, &stored.payload); err != nil {
		t.Fatalf("read the newest %s of %s: %v", eventType, key, err)
	}
	stored.record = recordOf(t, eventType+" of "+key, stored.payload)
	return stored
}

// requireRecord fails t unless the newest eventType of key, as the owner reads it stored, is
// bob's and holds want, and answers it.
func (w hiddenParentWorld) requireRecord(t *testing.T, what, key, eventType string, want recordWant) storedRecord {
	t.Helper()
	stored := w.newestRecord(t, key, eventType)
	if stored.actor != "bob" || !want.holds(stored.record) {
		t.Errorf("%s stored %s %d by %q holding %s, want bob's holding %s, as the owner reads it",
			what, eventType, stored.id, stored.actor, stored.record, want)
	}
	return stored
}

// storedPayload is the payload of the event id, as the owner reads it.
func (w hiddenParentWorld) storedPayload(t *testing.T, id int64) []byte {
	t.Helper()
	var payload []byte
	if err := w.database.Pool.QueryRow(context.Background(), `select payload from events where id = $1`, id).Scan(&payload); err != nil {
		t.Fatalf("read event %d: %v", id, err)
	}
	return payload
}

// recordFeedEvent is one event of an event feed's answer.
type recordFeedEvent struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// feedTarget is the event feed of key on version, "v1" or "v2".
func feedTarget(version, key string) string {
	return "/api/" + version + "/issues/" + key + "/events"
}

// feedEvents is the events login's GET of target answers, an event feed of /api/v1 (a list) or
// of /api/v2 (a page), by id, and the answer's whole body.
func (w hiddenParentWorld) feedEvents(t *testing.T, login, target string) (map[int64]recordFeedEvent, string) {
	t.Helper()
	response := w.ok(t, login, http.MethodGet, target, nil, http.StatusOK)
	var events []recordFeedEvent
	if strings.HasPrefix(target, "/api/v2/") {
		var page struct {
			Items []recordFeedEvent `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode %s's %s: %v", login, target, err)
		}
		events = page.Items
	} else if err := json.Unmarshal(response.Body.Bytes(), &events); err != nil {
		t.Fatalf("decode %s's %s: %v", login, target, err)
	}
	byID := make(map[int64]recordFeedEvent, len(events))
	for _, event := range events {
		byID[event.ID] = event
	}
	return byID, response.Body.String()
}

// requireFeedIsTheRecord fails t unless login's feed of key on version holds an event, and gives
// each event's payload as the owner reads it stored.
func (w hiddenParentWorld) requireFeedIsTheRecord(t *testing.T, login, version, key string) {
	t.Helper()
	target := feedTarget(version, key)
	events, body := w.feedEvents(t, login, target)
	if len(events) == 0 {
		t.Errorf("%s's %s holds no event, so it proves nothing: %s", login, target, cutBody(body))
	}
	for _, id := range slices.Sorted(maps.Keys(events)) {
		if stored := w.storedPayload(t, id); !sameJSON(events[id].Payload, stored) {
			t.Errorf("%s's %s gives event %d (%s) the payload %s, and the owner reads it stored as %s",
				login, target, id, events[id].Type, events[id].Payload, stored)
		}
	}
}

// sameJSON reports whether two JSON texts hold one value, whatever the order of their members.
func sameJSON(left, right []byte) bool {
	var leftValue, rightValue any
	return json.Unmarshal(left, &leftValue) == nil && json.Unmarshal(right, &rightValue) == nil &&
		reflect.DeepEqual(leftValue, rightValue)
}

// TestAWriteRecordsTheOwnersReadWhoeverWritesIt is proof (1) and (2) of rd-event-record, and the
// row of its write sites. PRIV is private, and bob does not see it. bob retitles PUBA-2, and the
// stored issue.updated, read as the owner, holds parent PRIV-1, ancestors [PRIV-1], the priority
// P1 from PRIV-1, blocked_by [PRIV-3 PUBA-7], changed [title] and references_changed [PRIV-1
// PRIV-3 PUBA-7], while his answer names no PRIV- key (his own read, (d)). alice's v1 and v2 feeds
// of PUBA-2 give that payload whole, and bob's give it as rd-hidden-parent masks it, with no PRIV-
// key in their whole body. Each other write site records the owner's read too, and answers bob no
// PRIV- key: his v2 PATCH of PUBA-2, his create of PUBA-8 under PUBA-6, his status change of
// PUBA-2, his status change of PUBA-5 with include_parent, which moves PUBA-6 into work, his write
// of PUBA-1's own priority, which appends an issue.updated on PUBA-3, and his close of PUBA-2.
//
// Without the owner reads, bob's retitle stores blocked_by [PUBA-7], null priority fields and
// references_changed [PUBA-7]. The tester observed this at cd617a3d:
// dispatch://INFRA-6168/comment/826e178d-8f17-4021-b03d-0227269a334c.
func TestAWriteRecordsTheOwnersReadWhoeverWritesIt(t *testing.T) {
	t.Parallel()
	w := newEventRecordWorld(t, true)
	noPrivateKey := func(what, body string) {
		t.Helper()
		if strings.Contains(body, "PRIV-") {
			t.Errorf("bob's %s names a PRIV- key: %s", what, cutBody(body))
		}
	}
	const retitled = "The child of the secret parent, retitled by bob"
	noPrivateKey("answer to his retitle of PUBA-2", w.ok(t, "bob", http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{"title": retitled}, http.StatusOK).Body.String())
	puba2 := recordWant{
		parent: "PRIV-1", ancestors: []string{"PRIV-1"}, priorityFrom: "PRIV-1", priority: "P1",
		blockedBy: []string{"PRIV-3", "PUBA-7"}, changed: []string{"title"}, references: []string{"PRIV-1", "PRIV-3", "PUBA-7"},
	}
	stored := w.requireRecord(t, "bob's retitle of PUBA-2", "PUBA-2", "issue.updated", puba2)
	masked := recordWant{ancestors: []string{}, blockedBy: []string{"PUBA-7"}, changed: []string{"title"}, references: []string{"PUBA-7"}}
	for _, version := range []string{"v1", "v2"} {
		target := feedTarget(version, "PUBA-2")
		alice, _ := w.feedEvents(t, "alice", target)
		if event, held := alice[stored.id]; !held || !sameJSON(event.Payload, stored.payload) {
			t.Errorf("alice's %s gives event %d (held %t) the payload %s, want it as stored: %s", target, stored.id, held, event.Payload, stored.payload)
		}
		bob, body := w.feedEvents(t, "bob", target)
		noPrivateKey(target, body)
		event, held := bob[stored.id]
		if !held {
			t.Errorf("bob's %s holds no event %d: %s", target, stored.id, cutBody(body))
			continue
		}
		if got := recordOf(t, "bob's "+target, event.Payload); !masked.holds(got) {
			t.Errorf("bob's %s gives event %d %s, want %s", target, stored.id, got, masked)
		}
	}

	for _, site := range []struct {
		what, method, target string
		body                 map[string]any
		status               int
		key, eventType       string
		want                 recordWant
	}{
		{"v2 PATCH of PUBA-2", http.MethodPatch, "/api/v2/issues/PUBA-2", map[string]any{"title": retitled + " again"}, http.StatusOK, "PUBA-2", "issue.updated", puba2},
		{"create of PUBA-8 under PUBA-6", http.MethodPost, "/api/v1/issues", map[string]any{"project": "PUBA", "title": "Filed by bob under the public child", "parent": "PUBA-6", "force": true}, http.StatusCreated,
			"PUBA-8", "issue.created", recordWant{parent: "PUBA-6", ancestors: []string{"PUBA-6", "PRIV-1"}, priorityFrom: "PRIV-1", priority: "P1", blockedBy: []string{}}},
		{"status change of PUBA-2", http.MethodPost, "/api/v1/issues/PUBA-2/status-change", map[string]any{"status": "todo"}, http.StatusOK,
			"PUBA-2", "issue.updated", recordWant{parent: "PRIV-1", ancestors: []string{"PRIV-1"}, priorityFrom: "PRIV-1", priority: "P1", blockedBy: []string{"PRIV-3", "PUBA-7"}, changed: []string{"status"}, references: []string{}}},
		{"status change of PUBA-5 with include_parent, PUBA-5's own step", http.MethodPost, "/api/v1/issues/PUBA-5/status-change", map[string]any{"status": "in_progress", "include_parent": true}, http.StatusOK,
			"PUBA-5", "issue.updated", recordWant{parent: "PUBA-6", ancestors: []string{"PUBA-6", "PRIV-1"}, priorityFrom: "PRIV-1", priority: "P1", blockedBy: []string{}, changed: []string{"status"}, references: []string{}}},
		{"write of PUBA-1's own priority", http.MethodPatch, "/api/v1/issues/PUBA-1", map[string]any{"priority": 3}, http.StatusOK,
			"PUBA-1", "issue.updated", recordWant{ancestors: []string{}, priority: "P3", blockedBy: []string{"PRIV-1"}, changed: []string{"priority", "resolved_priority"}, references: []string{}}},
		{"own priority equal to the hidden parent's priority", http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{"priority": 1}, http.StatusOK,
			"PUBA-2", "issue.updated", recordWant{parent: "PRIV-1", ancestors: []string{"PRIV-1"}, priority: "P1", blockedBy: []string{"PRIV-3", "PUBA-7"}, changed: []string{"priority", "priority_from"}, references: []string{}}},
		{"clear of that own priority", http.MethodPatch, "/api/v2/issues/PUBA-2", map[string]any{"priority": nil}, http.StatusOK,
			"PUBA-2", "issue.updated", recordWant{parent: "PRIV-1", ancestors: []string{"PRIV-1"}, priorityFrom: "PRIV-1", priority: "P1", blockedBy: []string{"PRIV-3", "PUBA-7"}, changed: []string{"priority", "priority_from"}, references: []string{}}},
		{"close of PUBA-2", http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{"status": "done"}, http.StatusOK,
			"PUBA-2", "issue.closed", recordWant{parent: "PRIV-1", ancestors: []string{"PRIV-1"}, priorityFrom: "PRIV-1", priority: "P1", blockedBy: []string{"PRIV-3", "PUBA-7"}, changed: []string{"status", "closed_at"}, references: []string{}}},
	} {
		noPrivateKey("answer to his "+site.what, w.ok(t, "bob", site.method, site.target, site.body, site.status).Body.String())
		recorded := w.requireRecord(t, "bob's "+site.what, site.key, site.eventType, site.want)
		if site.eventType == "issue.created" && (!slices.Contains(recorded.record.Changed, "priority_from") || !slices.Contains(recorded.record.Changed, "resolved_priority")) {
			t.Errorf("bob's %s stored changed %v, want priority_from and resolved_priority among them, as the owner reads the new issue", site.what, recorded.record.Changed)
		}
		switch site.key {
		case "PUBA-5":
			// The step of the same call that moved PUBA-6, whose parent bob does not see, into work.
			w.requireRecord(t, "bob's "+site.what+", PUBA-6's step", "PUBA-6", "issue.updated", recordWant{
				parent: "PRIV-1", ancestors: []string{"PRIV-1"}, priorityFrom: "PRIV-1", priority: "P1", blockedBy: []string{}, changed: []string{"status"}, references: []string{},
			})
		case "PUBA-1":
			// The issue.updated the priority move appends on PUBA-3, which takes its priority from
			// PUBA-1 and is blocked by PRIV-3.
			w.requireRecord(t, "bob's "+site.what+", PUBA-3's inherited event", "PUBA-3", "issue.updated", recordWant{
				parent: "PUBA-1", ancestors: []string{"PUBA-1"}, priorityFrom: "PUBA-1", priority: "P3", blockedBy: []string{"PRIV-3"}, changed: []string{"resolved_priority"}, references: []string{},
			})
		}
	}
}

// TestAnIssueRecordCountsItsSpecReferencesAsTheOwner covers a create's reference changes.
// The spec cites an existing hidden issue. The record keeps it, but bob's feed omits it.
func TestAnIssueRecordCountsItsSpecReferencesAsTheOwner(t *testing.T) {
	t.Parallel()
	w := newEventRecordWorld(t, true)
	response := w.ok(t, "bob", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "PUBA", "title": "A spec with a reference", "force": true,
		"spec": "See dispatch://PRIV-3 for the source.\n",
	}, http.StatusCreated)
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, response)
	stored := w.newestRecord(t, issue.Key, "issue.created")
	if !slices.Contains(stored.record.referenceIDs(), "PRIV-3") {
		t.Errorf("the created record names %v, want the spec's reference to PRIV-3", stored.record.referenceIDs())
	}
	for _, version := range []string{"v1", "v2"} {
		w.requireFeedIsTheRecord(t, "alice", version, issue.Key)
		events, body := w.feedEvents(t, "bob", feedTarget(version, issue.Key))
		event, held := events[stored.id]
		if !held {
			t.Fatalf("bob's %s feed omits event %d: %s", version, stored.id, cutBody(body))
		}
		if got := recordOf(t, "bob's created event", event.Payload); slices.Contains(got.referenceIDs(), "PRIV-3") {
			t.Errorf("bob's %s feed names PRIV-3 in references_changed: %s", version, event.Payload)
		}
	}
}

// TestAReadAtAPastTimeGivesEachReaderTheRecordAsItSeesIt is proof (6) of rd-event-record, the
// reviewer's condition (dispatch://INFRA-6168/comment/e6041354-32ea-4721-9bbf-175acd03a7a6) as the
// tester corrected it (dispatch://INFRA-6168/comment/ba8b469b-98ba-451a-b583-bfe14602b4ef): a read
// at a past time takes the issue from its stored payload (asof/shadows_issues.go), so once the
// payload holds every key that bob does not see, bob's /api/v1 reads at a cut after his retitle of
// PUBA-2 - of PUBA-2, of PUBA's listing and of PUBA-2's events - give parent, priority_from and
// resolved_priority null and blocked_by [PUBA-7], and hold no PRIV- key in any field, while alice's
// give parent PRIV-1, the priority P1 from PRIV-1 and blocked_by [PRIV-3 PUBA-7], and her events
// give bob's payload as stored. No /api/v2 route answers as_of.
//
// bob's half holds at 29643138 already (the tester's run).
// Without owner reads, alice's cut read loses PRIV-3 because bob's payload omits that blocker.
func TestAReadAtAPastTimeGivesEachReaderTheRecordAsItSeesIt(t *testing.T) {
	t.Parallel()
	w := newEventRecordWorld(t, true)
	w.ok(t, "bob", http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{"title": "The child of the secret parent, retitled by bob"}, http.StatusOK)
	stored := w.newestRecord(t, "PUBA-2", "issue.updated")
	awaitBackgroundWrites(t, w.served)
	cut := databaseCut(t, w.database)
	safeHorizon(t, w.served)
	awaitGoClockPast(t, "the read at the cut", cut.Time())

	type sight struct {
		parent, priorityFrom, priority string
		blockedBy                      []string
	}
	for _, reader := range []struct {
		login  string
		issue  sight
		event  recordWant
		masked bool
	}{
		{"bob", sight{blockedBy: []string{"PUBA-7"}},
			recordWant{ancestors: []string{}, blockedBy: []string{"PUBA-7"}, changed: []string{"title"}, references: []string{"PUBA-7"}}, true},
		{"alice", sight{parent: "PRIV-1", priorityFrom: "PRIV-1", priority: "P1", blockedBy: []string{"PRIV-3", "PUBA-7"}},
			recordWant{parent: "PRIV-1", ancestors: []string{"PRIV-1"}, priorityFrom: "PRIV-1", priority: "P1", blockedBy: []string{"PRIV-3", "PUBA-7"}, changed: []string{"title"}}, false},
	} {
		requireSight := func(target, body string, row hiddenParentRow, held bool) {
			t.Helper()
			if reader.masked && strings.Contains(body, "PRIV-") {
				t.Errorf("bob's %s names a PRIV- key: %s", target, cutBody(body))
			}
			want := reader.issue
			if !held || keyOf(row.Parent) != want.parent || keyOf(row.PriorityFrom) != want.priorityFrom ||
				priorityOf(row.ResolvedPriority) != want.priority || !slices.Equal(row.BlockedBy, want.blockedBy) {
				t.Errorf("%s's %s gives PUBA-2 (held %t) parent %q, priority %q from %q and blocked_by %v, want parent %q, priority %q from %q and blocked_by %v",
					reader.login, target, held, keyOf(row.Parent), priorityOf(row.ResolvedPriority), keyOf(row.PriorityFrom), row.BlockedBy,
					want.parent, want.priority, want.priorityFrom, want.blockedBy)
			}
		}
		single := withAsOf(t, "/api/v1/issues/PUBA-2", cut)
		response := w.ok(t, reader.login, http.MethodGet, single, nil, http.StatusOK)
		requireSight(single, response.Body.String(), decodeBody[hiddenParentRow](t, response), true)

		listing := withAsOf(t, "/api/v1/issues?project=PUBA", cut)
		response = w.ok(t, reader.login, http.MethodGet, listing, nil, http.StatusOK)
		rows := decodeBody[[]hiddenParentRow](t, response)
		index := slices.IndexFunc(rows, func(row hiddenParentRow) bool { return row.Key == "PUBA-2" })
		var row hiddenParentRow
		if index >= 0 {
			row = rows[index]
		}
		requireSight(listing, response.Body.String(), row, index >= 0)

		events := withAsOf(t, feedTarget("v1", "PUBA-2"), cut)
		byID, body := w.feedEvents(t, reader.login, events)
		if reader.masked && strings.Contains(body, "PRIV-") {
			t.Errorf("bob's %s names a PRIV- key: %s", events, cutBody(body))
		}
		event, held := byID[stored.id]
		if !held {
			t.Errorf("%s's %s holds no event %d, bob's retitle: %s", reader.login, events, stored.id, cutBody(body))
			continue
		}
		if got := recordOf(t, reader.login+"'s "+events, event.Payload); !reader.event.holds(got) {
			t.Errorf("%s's %s gives event %d %s, want %s", reader.login, events, stored.id, got, reader.event)
		}
		if !reader.masked && !sameJSON(event.Payload, stored.payload) {
			t.Errorf("alice's %s gives event %d the payload %s, want it as stored: %s", events, stored.id, event.Payload, stored.payload)
		}
	}
}

// stateEvent is an issue.created, issue.updated or issue.closed as the owner reads it stored: its
// issue, its type, and its payload with recordVolatile's members left out.
type stateEvent struct {
	issue, kind string
	payload     map[string]any
}

// recordVolatile lists values that separate databases assign independently: write times and
// the new spec's id. Every other field is compared without normalization.
var recordVolatile = []string{"created_at", "updated_at", "closed_at", "primary_artifact_id"}

// stateEventsAfter is every issue.created, issue.updated and issue.closed after the event id after,
// in id order, as the owner reads it stored.
func (w hiddenParentWorld) stateEventsAfter(t *testing.T, after int64) []stateEvent {
	t.Helper()
	rows, err := w.database.Pool.Query(context.Background(), `
		select issue_key, type, payload from events
		where id > $1 and type in ('issue.created', 'issue.updated', 'issue.closed') order by id
	`, after)
	if err != nil {
		t.Fatalf("read the issue events after %d: %v", after, err)
	}
	defer rows.Close()
	var events []stateEvent
	for rows.Next() {
		var event stateEvent
		var payload []byte
		if err := rows.Scan(&event.issue, &event.kind, &payload); err != nil {
			t.Fatalf("read an issue event after %d: %v", after, err)
		}
		if err := json.Unmarshal(payload, &event.payload); err != nil {
			t.Fatalf("decode the %s of %s: %v", event.kind, event.issue, err)
		}
		for _, member := range recordVolatile {
			delete(event.payload, member)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the issue events after %d: %v", after, err)
	}
	return events
}

// sentSince is every statement c recorded since mark, in the order they started.
func (c *statementCounter) sentSince(since int) []sentStatement {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sent[since:])
}

// TestWithEveryProjectPublicAWriteRecordsAndSendsWhatMainDoes is proof (4) of rd-event-record: with
// every project public an open viewer's reads are the owner's, so each write site stores the
// payload main stores and sends main's statements. The world is filed, and the same writes of
// bob's sent, on two servers over a database each: the baseline, whose request store meets no
// policy (storetest.RequestAsOwner, main's behaviour, as TestAllPublicDeploymentUnchanged builds
// it), and the server production builds. Each write's issue.created, issue.updated and
// issue.closed events carry one payload on both, but for the members that hold a time or a new id
// (recordVolatile). On the request store each write sends no switch to the owner
// (`set_config('role', 'none', true)`), and reads the row of the issue it writes as often as main
// does (issueRowStatement): once for a create, before and after the write for a PATCH and a close;
// a write that moves a priority reads the issues it reaches in one statement (issueRowsStatement).
//
// Its control: a build whose write also takes the owner's reads where the request's reads are the
// owner's reads the row twice more on each PATCH and once more on a create, and the row fails.
func TestWithEveryProjectPublicAWriteRecordsAndSendsWhatMainDoes(t *testing.T) {
	t.Parallel()
	type side struct {
		name    string
		server  *rlsServer
		world   hiddenParentWorld
		counter *statementCounter
	}
	build := func(name string, asOwner bool) side {
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		counter := &statementCounter{}
		server := newRLSServer(t, database, rlsServerConfig{asOwner: asOwner, requestTracer: counter})
		world := hiddenParentWorld{handler: server.handler, database: database, served: server.served}
		world.file(t)
		world.fileRecordBlockers(t)
		return side{name: name, server: server, world: world, counter: counter}
	}
	baseline, request := build("baseline", true), build("request store's server", false)
	for _, write := range []struct {
		what, method, target string
		body                 map[string]any
		// rowKey is the issue whose row the write reads, rowReads how often main reads it and
		// rowsReads how many reads of several issues main sends; an empty rowKey checks neither.
		rowKey              string
		rowReads, rowsReads int
	}{
		{"a create under PUBA-6", http.MethodPost, "/api/v1/issues", map[string]any{"project": "PUBA", "title": "Filed by bob under the public child", "parent": "PUBA-6", "force": true}, "PUBA-8", 1, 0},
		{"a v1 retitle of PUBA-2", http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{"title": "The child of the secret parent, retitled by bob"}, "PUBA-2", 2, 0},
		{"a v2 retitle of PUBA-2", http.MethodPatch, "/api/v2/issues/PUBA-2", map[string]any{"title": "The child of the secret parent, retitled by bob again"}, "PUBA-2", 2, 0},
		{"a status change of PUBA-5 with include_parent", http.MethodPost, "/api/v1/issues/PUBA-5/status-change", map[string]any{"status": "in_progress", "include_parent": true}, "", 0, 0},
		{"a write of PUBA-1's own priority", http.MethodPatch, "/api/v1/issues/PUBA-1", map[string]any{"priority": 3}, "PUBA-1", 2, 1},
		{"a close of PUBA-2", http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{"status": "done"}, "PUBA-2", 2, 0},
	} {
		var appended [2][]stateEvent
		for index, s := range []side{baseline, request} {
			s.server.awaitWork(t)
			after := s.world.lastEvent(t)
			mark := s.counter.mark()
			if response := s.world.send(t, "bob", write.method, write.target, write.body); response.Code/100 != 2 {
				t.Fatalf("%s on the %s: status=%d body=%s", write.what, s.name, response.Code, cutBody(response.Body.String()))
			}
			s.server.awaitWork(t)
			appended[index] = s.world.stateEventsAfter(t, after)
			if index == 0 {
				continue
			}
			var switches, rowReads, rowsReads int
			for _, statement := range s.counter.sentSince(mark) {
				switch {
				case strings.Contains(statement.sql, "set_config('role', 'none', true)"):
					switches++
				case statement.sql == issueRowStatement && len(statement.args) > 0 && fmt.Sprint(statement.args[0]) == write.rowKey:
					rowReads++
				case statement.sql == issueRowsStatement:
					rowsReads++
				}
			}
			t.Logf("%s: owner switches=%d, issue row reads=%d, batched issue reads=%d", write.what, switches, rowReads, rowsReads)
			if switches != 0 {
				t.Errorf("%s on the %s sent %d switches to the owner, want none: an open viewer's reads are the owner's while no project is private", write.what, s.name, switches)
			}
			if write.rowKey != "" && (rowReads != write.rowReads || rowsReads != write.rowsReads) {
				t.Errorf("%s on the %s read %s's row %d times and sent %d reads of several issues, want main's %d and %d",
					write.what, s.name, write.rowKey, rowReads, rowsReads, write.rowReads, write.rowsReads)
			}
		}
		if len(appended[1]) == 0 {
			t.Errorf("%s appended no issue event on the %s, so the comparison proves nothing", write.what, request.name)
		}
		if !reflect.DeepEqual(appended[1], appended[0]) {
			t.Errorf("%s stored on the %s\n%+v\nand on the %s\n%+v", write.what, request.name, appended[1], baseline.name, appended[0])
		}
	}
}
