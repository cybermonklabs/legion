package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The inbox view's tests run a real server on a fake clock standing still (newInboxViewRig): the
// server's clock, which the list hub and the roster refresher run on. A view reads once as it is
// made, and again only once something marks it and the test moves the clock past its due time
// (passQuiet), so a read the test did not ask for is a read the hub was asked for. The hub tells
// the test of each mark it took, once every view the mark moved is marked or moved ("mark"), so
// a write's marks are proved taken, or not, by the order of events and never by a wait. Each read
// is counted under its reader (envoy_dispatch_list_view_reader_reads_total), which a test reads
// from the server's own /metrics registry.

// The readers of the tests: a person on an access list is named by an email.
const (
	inboxReader = "rhea@example.com"
	inboxOther  = "otto@example.com"
	inboxMember = "mona@example.com"
	inboxThird  = "tess@example.com"
)

// inboxView is an inbox view as a page names it: its kind and nothing else.
func inboxView() LiveView {
	return LiveView{DeliveryLiveView: DeliveryLiveView{Kind: inboxLiveView}}
}

// inboxPerson is a browser of login, as its socket's upgrade resolves it.
func inboxPerson(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true}
}

// inboxViewRig is that server, with the notes its list hub and its roster refresher send.
type inboxViewRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	registry *metrics.Registry
	clock    *clocktest.Fake
	// marks are the hub's "mark" notes, taken its "marks taken" notes, and refreshes the roster
	// refresher's reads.
	marks, taken chan listHubNote
	refreshes    chan rosterRefresherNote
}

// newInboxViewRig starts the rig on options, with the test hooks on and every reader's reads
// counted.
func newInboxViewRig(t *testing.T, options testServerOptions) *inboxViewRig {
	t.Helper()
	fake := clocktest.New(time.Now())
	registry := metrics.New()
	options.clock, options.metrics, options.testHooks = fake, registry, true
	handler, database, _, served := newRegisteredTestServer(t, options)
	rig := &inboxViewRig{
		handler: handler, database: database, served: served, registry: registry, clock: fake,
		marks: make(chan listHubNote, 4096), taken: make(chan listHubNote, 64), refreshes: make(chan rosterRefresherNote, 256),
	}
	served.listHub.observe = func(note listHubNote) {
		switch note.what {
		case "mark":
			offerNote(rig.marks, note)
		case "marks taken":
			offerNote(rig.taken, note)
		}
	}
	served.rosterRefresher.observe = func(note rosterRefresherNote) { offerNote(rig.refreshes, note) }
	return rig
}

// offerNote hands note to notes without waiting: a test drains only the notes it reads.
func offerNote[T any](notes chan T, note T) {
	select {
	case notes <- note:
	default:
	}
}

// subscribe subscribes conn's sub to an inbox view for actor on the server's own hub, as the socket
// of a page that actor's credential opened does, and answers its snapshot.
func (rig *inboxViewRig) subscribe(t *testing.T, conn *fakeLiveConn, actor model.Actor, sub string) DeliveryLiveSnapshot {
	t.Helper()
	if !rig.served.listHub.Subscribe(t.Context(), conn, actor, liveSubscribe(sub, inboxView(), "")) {
		t.Fatalf("subscribe %s to an inbox view: refused", sub)
	}
	return listSnapshot(t, conn, sub)
}

// settle waits for the mark intake's feed, which marks every view as it is taken, then, while no
// view reads and each marked view's read is due ahead of the clock, moves the clock to the earliest
// of those due moments, until no view is marked or reading: the reads the views' own start asked
// for are over, and the next is one a write of the test asks for. The clock moves there only once
// the hub's worker has armed its timer there, since that timer counts from the clock's present as
// it arms (hubClock.At). A view due at the clock's moment starts its read on its own; the clock is
// never moved under a read, whose listener read runs on it.
func (rig *inboxViewRig) settle(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the mark intake's feed", rig.taken)
	hub := rig.served.listHub
	testwait.Until(t, "every inbox view to have read what marked it (views marked, views reading)", func() (string, bool) {
		hub.mu.Lock()
		marked, reading := 0, 0
		var next time.Time
		for _, view := range hub.views {
			if view.marked {
				marked++
				if at, due := view.dueAt(hub.kinds[view.kind].floor); due && (next.IsZero() || at.Before(next)) {
					next = at
				}
			}
			if view.reading {
				reading++
			}
		}
		hub.mu.Unlock()
		if marked > 0 && reading == 0 {
			// The check and the move take one hold of the fake's lock, so no timer is armed or
			// stopped between them.
			rig.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				return next, next.After(now) && slices.ContainsFunc(armed, next.Equal)
			})
		}
		return fmt.Sprintf("%d, %d", marked, reading), marked == 0 && reading == 0
	})
}

// passQuiet moves the clock past the hub's quiet once a view marked at the clock's moment has armed
// its read there: the test moved the clock past the view's floor before the write that marked it.
func (rig *inboxViewRig) passQuiet(t *testing.T) {
	t.Helper()
	at := rig.clock.Now().Add(viewQuiet)
	rig.clock.AwaitArmedAt(t, "the marked view's read", at)
	rig.clock.Set(at)
}

// readsOf is how many reads of an inbox view the server counted for login.
func (rig *inboxViewRig) readsOf(t *testing.T, login string) int64 {
	t.Helper()
	return counterWith(t, rig.registry, listViewReaderReadsMetric, `kind="inbox"`, `source="database"`, `reader="person:`+login+`"`)
}

// awaitReads waits until the server counted want reads of login's inbox views.
func (rig *inboxViewRig) awaitReads(t *testing.T, what, login string, want int64) {
	t.Helper()
	testwait.Until(t, what+" (reads of "+login+"'s view)", func() (int64, bool) {
		got := rig.readsOf(t, login)
		return got, got >= want
	})
}

// counterWith is the value /metrics gives the series of the counter name whose labels hold every
// one of labels, 0 before it counted anything.
func counterWith(t *testing.T, registry *metrics.Registry, name string, labels ...string) int64 {
	t.Helper()
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		series, value, found := strings.Cut(line, "} ")
		if !found || !strings.HasPrefix(series, name+"{") {
			continue
		}
		held := true
		for _, label := range labels {
			held = held && strings.Contains(series, label)
		}
		if !held {
			continue
		}
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("read %s from %q: %v", name, line, err)
		}
		return count
	}
	return 0
}

// marksOf runs write, then waits until the hub took the mark of every event the write committed,
// and answers how many views those marks marked and how many subscriptions they moved.
func (rig *inboxViewRig) marksOf(t *testing.T, what string, write func()) (marked, moved int) {
	t.Helper()
	before := newestCommittedEvent(t, rig.database)
	write()
	rows, err := rig.database.Pool.Query(t.Context(), `select id from events where id > $1`, before)
	if err != nil {
		t.Fatalf("read the events of %s: %v", what, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the events of %s: %v", what, err)
	}
	waiting := map[int64]bool{}
	for _, id := range ids {
		waiting[id] = true
	}
	for len(waiting) > 0 {
		note := testwait.Receive(t, "the marks of "+what, rig.marks)
		if waiting[note.event] {
			delete(waiting, note.event)
			marked += note.marked
			moved += note.moved
		}
	}
	return marked, moved
}

// newestCommittedEvent is the id of the newest committed event, 0 for none.
func newestCommittedEvent(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return id
}

// requireStatus fails unless response answered want.
func requireStatus(t *testing.T, what string, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), want)
	}
}

// createInboxProject creates project key as login, which defaults its unowned work to login.
func createInboxProject(t *testing.T, handler http.Handler, key, login string) {
	t.Helper()
	requireStatus(t, "create project "+key, dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": key, "name": key + " project"}, login), http.StatusCreated)
}

// createInboxIssue creates an issue as login with body, past the near-copy check, and answers its
// key.
func createInboxIssue(t *testing.T, handler http.Handler, login string, body map[string]any) string {
	t.Helper()
	body["force"] = true
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, login)
	requireStatus(t, fmt.Sprintf("create issue %v", body["title"]), response, http.StatusCreated)
	return decodeBody[model.Issue](t, response).Key
}

// openDocumentAsk opens an ask on the project document documentID as a session, and answers its id.
func openDocumentAsk(t *testing.T, handler http.Handler, documentID, question string) string {
	t.Helper()
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+documentID+"/asks", map[string]any{
		"question": question, "actor": sessionActor(),
	})
	requireStatus(t, "open a document ask", response, http.StatusCreated)
	return decodeBody[model.Ask](t, response).ID
}

// accessChange runs change through the access test hook as login.
func accessChange(t *testing.T, handler http.Handler, login string, change accessHookInput) accessHookAnswer {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/live/_test/access", change, login)
	requireStatus(t, fmt.Sprintf("the access hook's %+v", change), response, http.StatusOK)
	return decodeBody[accessHookAnswer](t, response)
}

// inboxRouteIDs is the ids of login's Inbox as GET /api/v1/inbox answers it, in its order.
func inboxRouteIDs(t *testing.T, handler http.Handler, login string) []string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, login)
	requireStatus(t, "read "+login+"'s Inbox", response, http.StatusOK)
	var ids []string
	for _, row := range decodeBody[[]struct {
		ID string `json:"id"`
	}](t, response) {
		ids = append(ids, row.ID)
	}
	return ids
}

// inboxBodyIDs is the ids of an inbox view's body, in its order, and its total.
func inboxBodyIDs(t *testing.T, raw json.RawMessage) ([]string, int) {
	t.Helper()
	var body struct {
		Asks []struct {
			ID string `json:"id"`
		} `json:"asks"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode an inbox view's body %s: %v", raw, err)
	}
	var ids []string
	for _, ask := range body.Asks {
		ids = append(ids, ask.ID)
	}
	return ids, body.Total
}

// upsertedIDs is the id of each row a delta's asks list upserts.
func upsertedIDs(t *testing.T, delta DeliveryLiveDelta) []string {
	t.Helper()
	var ids []string
	for _, raw := range delta.Items["asks"].Upsert {
		var row struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatalf("decode an upserted row %s: %v", raw, err)
		}
		ids = append(ids, row.ID)
	}
	return ids
}

// The view's body, display trees on, is GET /api/v1/inbox with Dispatch-Trees: 1 for the same
// reader, who sees no private project: the same rows in the same order, each the same bytes, its
// thread, its snooze and its resolved priority among them, and the total the route's length.
func TestAnInboxViewEqualsTheRouteForTheSameReader(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	handler := rig.handler
	createInboxProject(t, handler, "TEST", inboxReader)
	parent := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Parent work", "priority": 1})
	child := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Child work", "parent": parent})
	first := openAskAs(t, handler, child, "session-0123456789abcdef", "Which transport?")
	replyToAskAs(t, handler, child, first, "session-replier", "The reply stays **visible**.")
	requireStatus(t, "edit the first ask", sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+first, map[string]any{
		"question": "Which transport is ready?", "actor": sessionActor(),
	}), http.StatusOK)
	routed := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Routed work"})
	requireStatus(t, "route the issue", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+routed,
		map[string]any{"route": "role:sre"}, inboxReader), http.StatusOK)
	second := openAskAs(t, handler, routed, "session-two", "Which release?")
	requireStatus(t, "snooze the second ask", dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/asks/"+second+"/snooze",
		map[string]any{"snoozed_until": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)}, inboxReader), http.StatusOK)
	document := createProjectDocument(t, handler, "TEST", "Design notes", "# Design notes\n\nA passage.\n")
	openDocumentAsk(t, handler, document.ID, "Is the passage right?")

	client := rig.dialBuild(t, "dev", asUser(inboxReader))
	client.send(t, liveSubscribe("i", inboxView(), ""))
	snapshot := client.snapshot(t, "i")

	request := newDispatchRequest(t, http.MethodGet, "/api/v1/inbox", nil, inboxReader)
	request.Header.Set(displayTreesHeader, "1")
	route := httptest.NewRecorder()
	handler.ServeHTTP(route, request)
	requireStatus(t, "GET /api/v1/inbox with Dispatch-Trees: 1", route, http.StatusOK)

	var body struct {
		Asks  json.RawMessage `json:"asks"`
		Total int             `json:"total"`
	}
	if err := json.Unmarshal(snapshot.Body, &body); err != nil {
		t.Fatalf("decode the snapshot's body %s: %v", snapshot.Body, err)
	}
	var viewRows, routeRows []any
	if err := json.Unmarshal(body.Asks, &viewRows); err != nil {
		t.Fatalf("decode the view's asks %s: %v", body.Asks, err)
	}
	if err := json.Unmarshal(route.Body.Bytes(), &routeRows); err != nil {
		t.Fatalf("decode the route's answer %s: %v", route.Body.String(), err)
	}
	if len(routeRows) != 3 {
		t.Fatalf("the route lists %d asks, want the three the test opened: %s", len(routeRows), route.Body.String())
	}
	if !reflect.DeepEqual(viewRows, routeRows) {
		t.Errorf("the view's asks differ from the route's answer to the same reader\nview:  %s\nroute: %s", body.Asks, route.Body.String())
	}
	if body.Total != len(routeRows) {
		t.Errorf("the view's total = %d, want the route's %d rows", body.Total, len(routeRows))
	}
}

// Every event type Dispatch writes has exactly one rule of the inbox view's or is an access change
// (listAccessEvents), and a rule none says why no event of its type can move an Inbox row: a type
// added without a rule fails here, before a view can miss its marks. No rule names a type
// Dispatch does not write, and no access change does but access_group.changed, which the access
// package writes beside them.
func TestEveryEventTypeHasAnInboxMarkRule(t *testing.T) {
	t.Parallel()
	rules := []string{inboxRuleAsk, inboxRuleIssue, inboxRuleDocument, inboxRuleProject, inboxRuleOwnSnooze, inboxRuleEvery, inboxRuleNone}
	for _, eventType := range contracts.DispatchEventTypes {
		rule, ruled := inboxMarkRules[eventType]
		if access := slices.Contains(listAccessEvents, eventType); ruled == access {
			t.Errorf("%s has an inbox mark rule %t and is an access change %t, want exactly one", eventType, ruled, access)
			continue
		}
		if !ruled {
			continue
		}
		if !slices.Contains(rules, rule.rule) {
			t.Errorf("%s has the rule %q, want one of %v", eventType, rule.rule, rules)
		}
		if (rule.rule == inboxRuleNone) != (rule.why != "") {
			t.Errorf("%s: rule %s with the reason %q, want a reason for the rule none alone", eventType, rule.rule, rule.why)
		}
	}
	for eventType := range inboxMarkRules {
		if !slices.Contains(contracts.DispatchEventTypes, eventType) {
			t.Errorf("an inbox mark rule names %s, which Dispatch does not write", eventType)
		}
	}
	for _, eventType := range listAccessEvents {
		if !slices.Contains(contracts.DispatchEventTypes, eventType) && eventType != "access_group.changed" {
			t.Errorf("the access changes name %s, which Dispatch does not write", eventType)
		}
	}
}

// One reader's view reads again for an event that can move a row of it, by each rule and by a
// citation of a listed ask, and for no other event: each row's write is a real write of the API,
// and the reader's count of reads moves by 1 for a row that moves the view and by 0 for one that
// does not.
func TestAnInboxViewTakesAMarkOnlyForAnEventThatCanMoveItsRows(t *testing.T) {
	t.Parallel()
	rig := newInboxViewRig(t, testServerOptions{})
	handler := rig.handler
	seedPeople(t, rig.database, inboxReader, inboxOther)
	createInboxProject(t, handler, "TEST", inboxReader)
	parent := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Parent", "priority": 3})
	child := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Child", "parent": parent})
	listed := openAskAs(t, handler, child, "session-0123456789abcdef", "Ship it?")
	reopened := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Done work"})
	requireStatus(t, "close an issue", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+reopened,
		map[string]any{"status": "done"}, inboxReader), http.StatusOK)
	quiet := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "No asks"})
	opened := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Asks later"})
	document := createProjectDocument(t, handler, "TEST", "Design notes", "# Design notes\n")
	openDocumentAsk(t, handler, document.ID, "Is this right?")
	unasked := createProjectDocument(t, handler, "TEST", "Other notes", "# Other notes\n")
	// An issue with a spec of its own, which a review row below approves.
	createdReviewed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": "Reviewed work", "spec": "# Spec\n\nReviewed work.\n", "force": true,
	}, inboxReader)
	requireStatus(t, "create the reviewed issue", createdReviewed, http.StatusCreated)
	reviewed := decodeBody[model.Issue](t, createdReviewed)
	openAskAs(t, handler, reviewed.Key, "session-reviewed", "Is the spec ready?")
	unrelated := createIssueDocument(t, handler, reviewed.Key, "unrelated.md", "# Unrelated\n")
	anchor := createIssueDocument(t, handler, reviewed.Key, "anchored.md", "# Anchor\n\nA quoted passage.\n")
	openAnchoredAsk(t, handler, reviewed.Key, anchor.Slug, "A quoted passage.", "Keep this passage?")
	approvalDocument := createIssueDocument(t, handler, reviewed.Key, "approval.md", "# Approval\n\nOriginal text.\n")
	approval := requestApproval(t, handler, approvalDocument.ID)
	createdBundled := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": "Bundled approval", "spec": "# Bundle\n\nA spec.\n", "force": true,
	}, inboxReader)
	requireStatus(t, "create the bundled approval issue", createdBundled, http.StatusCreated)
	bundled := decodeBody[model.Issue](t, createdBundled)
	verification := createIssueDocument(t, handler, bundled.Key, "verification.md", "# Verification\n\nOriginal checks.\n")
	bundle := requestApprovalWithVerification(t, handler, bundled.PrimaryArtifactID)
	createInboxProject(t, handler, "PRIV", inboxOther)
	hidden := createInboxIssue(t, handler, inboxOther, map[string]any{"project": "PRIV", "title": "Hidden work"})
	createInboxProject(t, handler, "HID", inboxOther)
	for _, project := range []string{"PRIV", "HID"} {
		accessChange(t, handler, inboxOther, accessHookInput{Op: accessHookVisibility, Project: project, Visibility: model.ProjectPrivate})
	}
	publishGatedSteps(t, handler, "TEST", []string{model.GatedStepCriteria, model.GatedStepSpec})

	conn := newFakeLiveConn()
	rig.subscribe(t, conn, inboxPerson(inboxReader), "i")
	rig.settle(t)

	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	as := func(login, what, method, target string, body any, want int) func(t *testing.T) {
		return func(t *testing.T) {
			requireStatus(t, what, dispatchRequest(t, handler, method, target, body, login), want)
		}
	}
	for _, row := range []struct {
		name  string
		reads int64
		write func(t *testing.T)
	}{
		{"an edit of a listed ask", 1, func(t *testing.T) {
			requireStatus(t, "edit the ask", sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+listed, map[string]any{
				"question": "Ship it now?", "actor": sessionActor(),
			}), http.StatusOK)
		}},
		{"an ask opened in a project the reader sees", 1, func(t *testing.T) { openAskAs(t, handler, opened, "session-other", "Which release?") }},
		{"an ask opened in a project the reader does not see", 0, func(t *testing.T) { openAskAs(t, handler, hidden, "session-other", "Hidden question?") }},
		{"a reopen of an issue in a project the reader sees", 1,
			as(inboxReader, "reopen the issue", http.MethodPatch, "/api/v1/issues/"+reopened, map[string]any{"status": "todo"}, http.StatusOK)},
		{"a comment on a listed ask", 1, func(t *testing.T) { replyToAskAs(t, handler, child, listed, "session-replier", "A reply.") }},
		{"a comment on an issue with no open ask", 0, func(t *testing.T) {
			requireStatus(t, "comment on the issue", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+quiet+"/comments", map[string]any{
				"body": "A comment of its own.", "actor": sessionActor(),
			}), http.StatusCreated)
		}},
		// A citation moves the cited ask's backlink count, which its row shows, whatever the
		// citing event's own rule: neither write names the ask as its own ask_id.
		{"a comment on another issue that cites a listed ask", 1, func(t *testing.T) {
			requireStatus(t, "cite the ask in a comment", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+quiet+"/comments", map[string]any{
				"body": "Waiting on dispatch://" + child + "/ask/" + listed + ".", "actor": sessionActor(),
			}), http.StatusCreated)
		}},
		{"a message on another issue that cites a listed ask", 1,
			as(inboxReader, "cite the ask in a message", http.MethodPost, "/api/v1/issues/"+quiet+"/messages",
				map[string]any{"body": "See dispatch://" + child + "/ask/" + listed + "."}, http.StatusCreated)},
		{"a comment that cites a listed ask's issue and no ask", 0, func(t *testing.T) {
			requireStatus(t, "cite the issue in a comment", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+quiet+"/comments", map[string]any{
				"body": "Related to dispatch://" + child + ".", "actor": sessionActor(),
			}), http.StatusCreated)
		}},
		{"a title move of a listed ask's issue", 1,
			as(inboxReader, "retitle the issue", http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"title": "Child, renamed"}, http.StatusOK)},
		{"an assignee move of a listed ask's issue", 1,
			as(inboxReader, "assign the issue", http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"assignee": inboxOther}, http.StatusOK)},
		{"a labels-only move of a listed ask's issue", 0,
			as(inboxReader, "label the issue", http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"labels": []string{"inbox-rule"}}, http.StatusOK)},
		{"a repository-only move of a listed ask's issue", 0,
			as(inboxReader, "set the issue repository", http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"repo": "acme/widgets"}, http.StatusOK)},
		{"a due-date-only move of a listed ask's issue", 0,
			as(inboxReader, "date the issue", http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"due_date": "2030-01-02"}, http.StatusOK)},
		{"a non-closing status move of a listed ask's issue", 0,
			as(inboxReader, "start the issue", http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "in_progress"}, http.StatusOK)},
		{"a claim of a listed ask's issue", 1, func(t *testing.T) {
			requireStatus(t, "claim the issue", bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child+"/claim", map[string]any{
				"actor": claimActorBody("session-claimer", "Implementer"),
			}), http.StatusOK)
		}},
		{"a route move of a listed ask's issue", 1,
			as(inboxReader, "route the issue", http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"route": "role:sre"}, http.StatusOK)},
		// The parent's move appends a quiet issue.updated on the child, which takes its priority
		// from the parent: the issue set marks the view, with no set of the issues above a row's.
		{"a priority move of a listed ask's issue's parent", 1,
			as(inboxReader, "move the parent's priority", http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"priority": 1}, http.StatusOK)},
		{"a priority move of a listed ask's issue", 1,
			as(inboxReader, "move the issue's priority", http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"priority": 2}, http.StatusOK)},
		{"a rename of a listed ask's document", 1,
			as(inboxReader, "rename the document", http.MethodPatch, "/api/v1/artifacts/"+document.ID, map[string]any{"name": "Design notes, renamed"}, http.StatusOK)},
		{"a rename of a listed ask's anchor document", 1,
			as(inboxReader, "rename the anchor document", http.MethodPatch, "/api/v1/artifacts/"+anchor.ID, map[string]any{"name": "Anchored passage, renamed"}, http.StatusOK)},
		{"a move of the default assignee of a listed ask's project", 1,
			as(inboxReader, "move the default assignee", http.MethodPut, "/api/v1/projects/TEST/default-assignee", map[string]any{"assignee": inboxOther}, http.StatusOK)},
		{"the reader's own snooze of a listed ask", 1,
			as(inboxReader, "snooze the ask", http.MethodPut, "/api/v1/me/asks/"+listed+"/snooze", map[string]any{"snoozed_until": future}, http.StatusOK)},
		{"another reader's snooze of a listed ask", 0,
			as(inboxOther, "snooze the ask as another", http.MethodPut, "/api/v1/me/asks/"+listed+"/snooze", map[string]any{"snoozed_until": future}, http.StatusOK)},
		{"a follower added to a listed ask", 1, func(t *testing.T) {
			requireStatus(t, "follow the ask", followerRequest(t, handler, http.MethodPut, "/api/v1/asks/"+listed+"/followers/s9", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s9"},
			}), http.StatusNoContent)
		}},
		{"a message on a listed ask's issue", 0,
			as(inboxReader, "message the issue", http.MethodPost, "/api/v1/issues/"+child+"/messages", map[string]any{"body": "A note for the room."}, http.StatusCreated)},
		{"a version of a document no listed ask is on", 0, func(t *testing.T) {
			requireStatus(t, "upload a version", dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/TEST/artifacts", map[string]any{
				"name": "Other notes", "content": "# Other notes, again\n", "precondition": uploadBase(t, handler, unasked.ID),
			}, "alice"), http.StatusCreated)
		}},
		{"a version of an unrelated document on a listed ask's issue", 0, func(t *testing.T) {
			requireStatus(t, "version the unrelated document", dispatchRequest(t, handler, http.MethodPost,
				"/api/v1/issues/"+reviewed.Key+"/artifacts", map[string]any{
					"name": "unrelated.md", "content": "# Unrelated\n\nAnother passage.\n",
					"precondition": uploadBase(t, handler, unrelated.ID),
				}, "alice"), http.StatusCreated)
		}},
		{"a version of a listed issue's selected spec", 1, func(t *testing.T) {
			requireStatus(t, "version the selected spec", issueDocumentUpload(t, handler, reviewed.Key, "spec.md",
				"# Spec\n\nReviewed work, revised.\n"), http.StatusCreated)
		}},
		{"a version of a listed approval request's document", 1, func(t *testing.T) {
			requireStatus(t, "version the approval document", issueDocumentUpload(t, handler, reviewed.Key, "approval.md",
				"# Approval\n\nRevised text.\n"), http.StatusCreated)
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+approval.ID, nil, inboxReader)
			requireStatus(t, "read the moved approval", response, http.StatusOK)
			moved := decodeBody[struct {
				Ask model.Ask `json:"ask"`
			}](t, response).Ask
			if moved.Approval == nil || moved.WaitingOn != "agent" || moved.Approval.Version != 2 || moved.Approval.RequestedVersion != 1 {
				t.Fatalf("the moved approval is %+v, want version 2 waiting on its agent at requested version 1", moved)
			}
		}},
		{"a version of the second document of a listed approval request", 1, func(t *testing.T) {
			requireStatus(t, "version the bundled Verification document", dispatchRequest(t, handler, http.MethodPost,
				"/api/v1/issues/"+bundled.Key+"/artifacts", map[string]any{
					"name": "verification.md", "content": "# Verification\n\nRevised checks.\n",
					"precondition": uploadBase(t, handler, verification.ID),
				}, "alice"), http.StatusCreated)
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+bundle.ID, nil, inboxReader)
			requireStatus(t, "read the moved bundled approval", response, http.StatusOK)
			moved := decodeBody[struct {
				Ask model.Ask `json:"ask"`
			}](t, response).Ask
			if moved.Approval == nil || moved.WaitingOn != "agent" || len(moved.Approval.Documents) != 2 ||
				moved.Approval.Documents[1].Version != 2 || moved.Approval.Documents[1].RequestedVersion != 1 {
				t.Fatalf("the moved bundle is %+v, want its second document at version 2 waiting on its agent", moved)
			}
		}},
		{"a rename of the second document of a listed approval request", 0, func(t *testing.T) {
			before := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, inboxReader)
			requireStatus(t, "read the Inbox before the secondary rename", before, http.StatusOK)
			requireStatus(t, "rename the secondary approval document", dispatchRequest(t, handler, http.MethodPatch,
				"/api/v1/artifacts/"+verification.ID, map[string]any{"name": "Verification, renamed"}, inboxReader), http.StatusOK)
			after := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, inboxReader)
			requireStatus(t, "read the Inbox after the secondary rename", after, http.StatusOK)
			if !bytes.Equal(before.Body.Bytes(), after.Body.Bytes()) {
				t.Errorf("a secondary document's rename changed the Inbox: before=%s after=%s", before.Body, after.Body)
			}
		}},
		{"a rename of a listed approval request's lead document", 1,
			as(inboxReader, "rename the lead approval document", http.MethodPatch, "/api/v1/artifacts/"+approvalDocument.ID,
				map[string]any{"name": "Approval, renamed"}, http.StatusOK)},
		// A review names no listed ask, but moves the selected spec's approval on each issue row.
		{"a review of the spec of a listed ask's issue", 1, func(t *testing.T) {
			reviewDocument(t, handler, reviewed.PrimaryArtifactID, inboxReader, "approved", "")
		}},
		{"an ordinary document created on a listed ask's issue", 0, func(t *testing.T) {
			artifact := createIssueDocument(t, handler, reviewed.Key, "notes.md", "# Notes\n\nAn ordinary document.\n")
			if artifact.Primary || documentPlays(artifact, model.ArtifactRoleVerification) {
				t.Fatalf("the ordinary document has a gate role: %+v", artifact)
			}
		}},
		{"a project document created with the Verification slug", 0, func(t *testing.T) {
			artifact := createProjectDocument(t, handler, "TEST", "verification.md", "# Verification\n")
			if artifact.IssueKey != nil || documentPlays(artifact, model.ArtifactRoleVerification) {
				t.Fatalf("the project document has an issue's gate role: %+v", artifact)
			}
		}},
		{"a Verification document created on a listed ask's issue", 1, func(t *testing.T) {
			artifact := createIssueDocument(t, handler, reviewed.Key, "verification.md", "# Verification\n\nCheck the work.\n")
			if !documentPlays(artifact, model.ArtifactRoleVerification) {
				t.Fatalf("the Verification document has no gate role: %+v", artifact)
			}
		}},
		{"a Verification document created on a listed child with no criteria step", 0, func(t *testing.T) {
			artifact := createIssueDocument(t, handler, child, "verification.md", "# Verification\n\nChild checks.\n")
			if !documentPlays(artifact, model.ArtifactRoleVerification) {
				t.Fatalf("the child Verification document has no gate role: %+v", artifact)
			}
		}},
		{"a write of the default repository of a listed ask's project", 0, func(t *testing.T) {
			requireStatus(t, "set the default repository", dispatchRequest(t, handler, http.MethodPut,
				"/api/v1/projects/TEST/default-repository", map[string]any{"repo": "acme/project"}, inboxReader), http.StatusOK)
			requireProjectChanged(t, lastProjectUpdate(t, rig.database, "TEST"), "default_repo")
		}},
		{"a write of proven sessions of a listed ask's project", 0, func(t *testing.T) {
			requireStatus(t, "turn proven sessions on", dispatchRequest(t, handler, http.MethodPut,
				"/api/v1/projects/TEST/proven-sessions", nil, inboxReader), http.StatusOK)
			requireProjectChanged(t, lastProjectUpdate(t, rig.database, "TEST"), "proven_sessions")
		}},
		// A write of a project's gated steps appends project.updated, and moves the approval gate
		// of each of its rows.
		{"a write of the gated steps of a listed ask's project", 1, func(t *testing.T) {
			publishGatedSteps(t, handler, "TEST", []string{model.GatedStepSpec})
		}},
		{"an access change that moves another reader", 0, func(t *testing.T) {
			accessChange(t, handler, inboxOther, accessHookInput{Op: accessHookAdd, Project: "HID", Kind: "person", Principal: inboxOther})
		}},
		{"an access change that moves the reader", 1, func(t *testing.T) {
			accessChange(t, handler, inboxOther, accessHookInput{Op: accessHookAdd, Project: "HID", Kind: "person", Principal: inboxReader})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig.clock.Advance(listInboxFloor)
			before := rig.readsOf(t, inboxReader)
			marked, moved := rig.marksOf(t, row.name, func() { row.write(t) })
			if row.reads == 0 {
				if marked > 0 || moved > 0 {
					t.Errorf("%s marked %d views and moved %d subscriptions, want none", row.name, marked, moved)
				}
			} else {
				switch {
				case moved > 0:
					// The subscription moved to a view of the reader's new viewer, which reads at once.
				case marked > 0:
					rig.passQuiet(t)
				default:
					t.Fatalf("%s marked no view and moved no subscription, want the reader's view to read again", row.name)
				}
				rig.awaitReads(t, row.name, inboxReader, before+1)
			}
			if got := rig.readsOf(t, inboxReader); got != before+row.reads {
				t.Errorf("%s: the reader's view read %d times, want %d", row.name, got-before, row.reads)
			}
		})
	}
}

func TestAnInboxViewKeepsProjectUpdatesWithUnknownChangedFields(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, changed string
		takes         bool
	}{
		{"older writer", "", true},
		{"null", "null", true},
		{"empty list", "[]", true},
		{"not a list", `"gated_steps"`, true},
		{"mixed list", `["default_repo", 1]`, true},
		{"null entry", `["default_repo", null]`, true},
		{"unknown field", `["new_gate_setting"]`, true},
		{"gated steps", `["gated_steps"]`, true},
		{"default assignee", `["default_assignee"]`, true},
		{"default repository", `["default_repo"]`, false},
		{"proven sessions", `["proven_sessions"]`, false},
		{"unrelated fields", `["key", "name", "open_asks", "default_repo", "proven_sessions", "rank_order", "created_at"]`, false},
		{"gate and unrelated fields", `["default_repo", "gated_steps"]`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			view := &listView{
				reader: "person:" + inboxReader, reading: true,
				state: &inboxViewState{projects: map[string]struct{}{"TEST": {}}},
			}
			mark := listMark{Type: "project.updated", Project: "TEST", Changed: json.RawMessage(row.changed)}
			if got := inboxTakesMark(view, mark); got != row.takes {
				t.Errorf("changed %s takes a mark = %t, want %t", row.changed, got, row.takes)
			}
			if !row.takes && len(view.pendingMarks) != 0 {
				t.Errorf("unrelated fields queued %d marks during the read, want none", len(view.pendingMarks))
			}
		})
	}
}

func TestAnInboxViewSkipsOnlyKnownUnrelatedIssueChanges(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		changed string
		takes   bool
	}{
		{"", true},
		{"null", true},
		{`["repo", null]`, true},
		{`["repo", 7]`, true},
		{`["future_field"]`, true},
		{`[]`, false},
		{`["status", "rank", "labels", "repo", "due_date", "components", "advances", "blocked_by", "external_links"]`, false},
		{`["title", "repo"]`, true},
		{`["assignee"]`, true},
		{`["parent"]`, true},
		{`["route"]`, true},
		{`["resolved_priority", "priority_from"]`, true},
	} {
		view := &listView{state: &inboxViewState{issues: map[string]struct{}{"TEST-1": {}}}, reading: true}
		mark := listMark{Type: "issue.updated", Issue: "TEST-1", Changed: json.RawMessage(row.changed)}
		if got := inboxTakesMark(view, mark); got != row.takes {
			t.Errorf("changed %s takes a mark = %t, want %t", row.changed, got, row.takes)
		}
		if !row.takes && len(view.pendingMarks) != 0 {
			t.Errorf("changed %s queued %d marks during the read, want none", row.changed, len(view.pendingMarks))
		}
	}
	// closed_at reopens an issue the view does not list, in a project the reader sees, wherever it
	// stands in a list that decodes whole, and never from a list that does not.
	for _, row := range []struct {
		changed string
		takes   bool
	}{
		{`["closed_at"]`, true},
		{`["future_field", "closed_at"]`, true},
		{`["status", "closed_at"]`, true},
		{`["closed_at", 42]`, false},
	} {
		view := &listView{state: &inboxViewState{issues: map[string]struct{}{"TEST-1": {}}, sees: map[string]struct{}{"TEST": {}}}}
		mark := listMark{Type: "issue.updated", Issue: "TEST-2", Project: "TEST", Changed: json.RawMessage(row.changed)}
		if got := inboxTakesMark(view, mark); got != row.takes {
			t.Errorf("changed %s of an unlisted issue takes a mark = %t, want %t", row.changed, got, row.takes)
		}
	}
}

// A references.published names no ask, yet a mention it publishes can move any listed ask's
// backlink count, so it marks a view whatever the view lists.
func TestAnInboxViewTakesEveryReferencesPublication(t *testing.T) {
	t.Parallel()
	view := &listView{state: &inboxViewState{
		asks:     map[string]struct{}{"5d0c4b1e-2f7a-4c69-9e3b-8a1f6d2c7b40": {}},
		issues:   map[string]struct{}{"TEST-1": {}},
		projects: map[string]struct{}{"TEST": {}},
	}}
	// The event has no owner, so the relay's mark of it names no issue, document, project or ask
	// (listMarkOf).
	mark := listMark{Type: "references.published"}
	if !inboxTakesMark(view, mark) {
		t.Error("a references.published that names nothing the view lists takes a mark = false, want true")
	}
}

// Past its bound the view holds the first rows and the count of every row, and a row past the
// bound takes its marks as a row within it does: a priority move of the seventh ask's parent
// brings that ask into the first page, the row it pushes out leaves the view, and the total stays.
func TestAnInboxViewPastItsBoundTakesTheMarksOfTheRowsPastIt(t *testing.T) {
	t.Parallel()
	rig := newInboxViewRig(t, testServerOptions{})
	handler := rig.handler
	requireStatus(t, "set the inbox bound", dispatchRequest(t, handler, http.MethodPut, "/api/v1/live/_test/list-settings",
		map[string]any{"inbox_bound": 5}, inboxReader), http.StatusOK)
	createInboxProject(t, handler, "TEST", inboxReader)
	for index := 1; index <= 6; index++ {
		issue := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": fmt.Sprintf("Work %d", index), "priority": 2})
		openAskAs(t, handler, issue, fmt.Sprintf("session-%d", index), fmt.Sprintf("Question %d?", index))
	}
	parent := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Parent", "priority": 3})
	late := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Late child", "parent": parent, "spec": "# Late spec\n"})
	lateAsk := openAskAs(t, handler, late, "session-late", "Late question?")
	before := inboxRouteIDs(t, handler, inboxReader)
	if len(before) != 7 || before[6] != lateAsk {
		t.Fatalf("the route lists %v, want seven asks with the late child's last", before)
	}

	conn := newFakeLiveConn()
	ids, total := inboxBodyIDs(t, rig.subscribe(t, conn, inboxPerson(inboxReader), "i").Body)
	if !slices.Equal(ids, before[:5]) || total != 7 {
		t.Fatalf("the snapshot holds %v of %d, want the route's first five %v of 7", ids, total, before[:5])
	}
	rig.settle(t)

	rig.clock.Advance(listInboxFloor)
	reads := rig.readsOf(t, inboxReader)
	if marked, _ := rig.marksOf(t, "the selected spec of the issue past the bound", func() {
		requireStatus(t, "version the late child's spec", issueDocumentUpload(t, handler, late, "spec.md",
			"# Late spec\n\nRevised beyond the bound.\n"), http.StatusCreated)
	}); marked != 1 {
		t.Fatalf("the late child's spec version marked %d views, want the view retaining its seventh row's gate", marked)
	}
	rig.passQuiet(t)
	rig.awaitReads(t, "the gate dependency past the bound", inboxReader, reads+1)
	if got := rig.readsOf(t, inboxReader); got != reads+1 {
		t.Fatalf("the gate dependency past the bound read the view %d times, want once", got-reads)
	}
	testwait.Until(t, "the past-bound gate read to end", func() (bool, bool) {
		rig.served.listHub.mu.Lock()
		defer rig.served.listHub.mu.Unlock()
		view := rig.inboxViewOf(inboxReader)
		return view.reading, !view.reading
	})

	rig.clock.Advance(listInboxFloor)
	marked, _ := rig.marksOf(t, "the parent's priority move", func() {
		requireStatus(t, "move the parent's priority", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+parent,
			map[string]any{"priority": 1}, inboxReader), http.StatusOK)
	})
	if marked == 0 {
		t.Fatalf("the parent's priority move marked no view, want the view whose seventh row is under it")
	}
	rig.passQuiet(t)
	delta := listDelta(t, conn, "i")
	after := inboxRouteIDs(t, handler, inboxReader)
	if after[0] != lateAsk {
		t.Fatalf("after the move the route lists %v, want the late child's ask first", after)
	}
	if upserted := upsertedIDs(t, delta); !slices.Contains(upserted, lateAsk) {
		t.Errorf("the delta upserts %v, want the late child's ask %s, which came into the first page", upserted, lateAsk)
	}
	if removed := delta.Items["asks"].Remove; !slices.Equal(removed, []string{before[4]}) {
		t.Errorf("the delta removes %v, want %s, the row the late child's ask pushed out", removed, before[4])
	}
	if sent, moved := delta.Set["total"]; moved {
		t.Errorf("the delta sets total %s, want it to stay 7", sent)
	}
}

// 501 asks: the view holds the first 500 in the route's order, a revision for each of them alone,
// and the total 501.
func TestAnInboxViewPastItsBoundHoldsTheFirstRowsAndTheTotal(t *testing.T) {
	t.Parallel()
	rig := newInboxViewRig(t, testServerOptions{})
	handler := rig.handler
	createInboxProject(t, handler, "TEST", inboxReader)
	issue := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Many questions"})
	seedExec(t, rig.database, "501 open asks with their opened events", `
		with seeded as (
			insert into asks (issue_key, author, question, state)
			select $1, $2::jsonb, 'Question ' || n, 'open' from generate_series(1, 501) n
			returning id
		), numbered as (
			select id, row_number() over (order by id) as n from seeded
		), bumped as (
			update issues set last_seq = last_seq + 501 where key = $1 returning last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, bumped.last_seq - 501 + numbered.n, 'ask.opened', $2::jsonb, jsonb_build_object('id', numbered.id::text), false
		from numbered, bumped
	`, issue, `{"kind":"session","id":"planner"}`)
	route := inboxRouteIDs(t, handler, inboxReader)
	if len(route) != 501 {
		t.Fatalf("the route lists %d asks, want 501", len(route))
	}

	snapshot := rig.subscribe(t, newFakeLiveConn(), inboxPerson(inboxReader), "i")
	ids, total := inboxBodyIDs(t, snapshot.Body)
	if total != 501 {
		t.Errorf("the view's total = %d, want 501", total)
	}
	if !slices.Equal(ids, route[:500]) {
		t.Errorf("the view holds %d rows, want the route's first 500 in its order", len(ids))
	}
	if got := len(snapshot.Revs.Items["asks"]); got != 500 {
		t.Errorf("the snapshot revises %d rows, want the 500 it holds", got)
	}
}

// A reader the access rule keeps out of a private project gets no row of it, and the total counts
// only the rows it may read; a reader the project's list names gets them.
func TestAnInboxViewWithholdsTheAsksOfAProjectTheReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newInboxViewRig(t, testServerOptions{})
	handler := rig.handler
	seedPeople(t, rig.database, inboxReader, inboxMember, inboxOther)
	createInboxProject(t, handler, "TEST", inboxReader)
	// PRIV's maker is its default assignee, who sees it: another person makes it.
	createInboxProject(t, handler, "PRIV", inboxOther)
	public := openAskAs(t, handler, createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Public work"}), "session-a", "Public question?")
	private := openAskAs(t, handler, createInboxIssue(t, handler, inboxOther, map[string]any{"project": "PRIV", "title": "Private work"}), "session-b", "Private question?")
	accessChange(t, handler, inboxReader, accessHookInput{Op: accessHookAdd, Project: "PRIV", Kind: "person", Principal: inboxMember})
	accessChange(t, handler, inboxReader, accessHookInput{Op: accessHookVisibility, Project: "PRIV", Visibility: model.ProjectPrivate})

	ids, total := inboxBodyIDs(t, rig.subscribe(t, newFakeLiveConn(), inboxPerson(inboxReader), "r").Body)
	if !slices.Equal(ids, []string{public}) || total != 1 {
		t.Errorf("the reader the rule keeps out of PRIV holds %v of %d, want the public ask %s alone, of 1", ids, total, public)
	}
	ids, total = inboxBodyIDs(t, rig.subscribe(t, newFakeLiveConn(), inboxPerson(inboxMember), "m").Body)
	slices.Sort(ids)
	want := []string{public, private}
	slices.Sort(want)
	if !slices.Equal(ids, want) || total != 2 {
		t.Errorf("the reader PRIV's list names holds %v of %d, want both asks %v, of 2", ids, total, want)
	}
}

// A change of who may see a private project moves the rows of exactly the readers it moves: an
// add, a remove, a group's change and a visibility change each move one reader's view to its new
// viewer, which reads at once and sends the private project's ask or its removal, and the other
// reader's view does not read. A second private project keeps the deployment holding one
// throughout, so no change moves every viewer at once.
func TestAnAccessChangeMovesTheInboxRowsOfTheReadersItMoves(t *testing.T) {
	t.Parallel()
	rig := newInboxViewRig(t, testServerOptions{})
	handler := rig.handler
	seedPeople(t, rig.database, inboxReader, inboxThird, inboxOther)
	createInboxProject(t, handler, "TEST", inboxOther)
	createInboxProject(t, handler, "PRIV", inboxOther)
	createInboxProject(t, handler, "HID", inboxOther)
	openAskAs(t, handler, createInboxIssue(t, handler, inboxOther, map[string]any{"project": "TEST", "title": "Public work"}), "session-a", "Public question?")
	private := openAskAs(t, handler, createInboxIssue(t, handler, inboxOther, map[string]any{"project": "PRIV", "title": "Private work"}), "session-b", "Private question?")
	for _, project := range []string{"PRIV", "HID"} {
		accessChange(t, handler, inboxOther, accessHookInput{Op: accessHookVisibility, Project: project, Visibility: model.ProjectPrivate})
	}

	conns := map[string]*fakeLiveConn{inboxReader: newFakeLiveConn(), inboxThird: newFakeLiveConn()}
	for login, conn := range conns {
		rig.subscribe(t, conn, inboxPerson(login), "i")
	}
	rig.settle(t)

	for _, step := range []struct {
		name   string
		change accessHookInput
		// moves is the reader whose view the change moves, empty for none; upserts says whether
		// its delta brings the private ask, or else removes it.
		moves   string
		upserts bool
	}{
		{"an add of the reader to the list", accessHookInput{Op: accessHookAdd, Project: "PRIV", Kind: "person", Principal: inboxReader}, inboxReader, true},
		{"a remove of the reader from the list", accessHookInput{Op: accessHookRemove, Project: "PRIV", Kind: "person", Principal: inboxReader}, inboxReader, false},
		{"a group made with no member", accessHookInput{Op: accessHookGroupPut, Group: "crew"}, "", false},
		{"an add of the empty group to the list", accessHookInput{Op: accessHookAdd, Project: "PRIV", Kind: "group", Principal: "crew"}, "", false},
		{"a group's change that gives it the third reader", accessHookInput{Op: accessHookGroupPut, Group: "crew", Members: []string{inboxThird}}, inboxThird, true},
		{"a visibility change to public", accessHookInput{Op: accessHookVisibility, Project: "PRIV", Visibility: model.ProjectPublic}, inboxReader, true},
	} {
		before := map[string]int64{}
		for login := range conns {
			before[login] = rig.readsOf(t, login)
		}
		_, moved := rig.marksOf(t, step.name, func() { accessChange(t, handler, inboxOther, step.change) })
		if want := map[bool]int{true: 1, false: 0}[step.moves != ""]; moved != want {
			t.Fatalf("%s moved %d subscriptions, want %d", step.name, moved, want)
		}
		if step.moves != "" {
			rig.awaitReads(t, step.name, step.moves, before[step.moves]+1)
			delta := listDelta(t, conns[step.moves], "i")
			if step.upserts && !slices.Contains(upsertedIDs(t, delta), private) {
				t.Errorf("after %s %s's delta upserts %v, want the private ask %s", step.name, step.moves, upsertedIDs(t, delta), private)
			}
			if !step.upserts && !slices.Equal(delta.Items["asks"].Remove, []string{private}) {
				t.Errorf("after %s %s's delta removes %v, want the private ask %s", step.name, step.moves, delta.Items["asks"].Remove, private)
			}
		}
		for login := range conns {
			want := before[login]
			if login == step.moves {
				want++
			}
			if got := rig.readsOf(t, login); got != want {
				t.Errorf("after %s %s's view read %d times, want %d", step.name, login, got-before[login], want-before[login])
			}
		}
	}
}

// rosterListener is a listener whose GET /v1/sessions answers roster's sessions, each live, and
// answers its URL.
func rosterListener(t *testing.T, roster *fakeRoster) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		roster.lookups.Add(1)
		roster.mu.Lock()
		rows := make([]map[string]any, 0, len(roster.sessions))
		for id, roles := range roster.sessions {
			rows = append(rows, map[string]any{"session_id": id, "title": "worker " + id, "roles": roles})
		}
		roster.mu.Unlock()
		_ = json.NewEncoder(w).Encode(rows)
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

// refresherIdle answers the roster refresher's latest read once no read of it is due: the clock
// moves only as the test moves it, so a read whose next is still ahead of the clock is the last
// until the test moves the clock there.
func (rig *inboxViewRig) refresherIdle(t *testing.T, last rosterRefresherNote) rosterRefresherNote {
	t.Helper()
	for {
		select {
		case note := <-rig.refreshes:
			last = note
			continue
		default:
		}
		if last.next.After(rig.clock.Now()) {
			return last
		}
		last = testwait.Receive(t, "the roster refresher's read that came due", rig.refreshes)
	}
}

// A change of the listener's answer that moves a route's reach marks each inbox view whose rows
// name that route, and that view reads and sends the route's new reach; a change to a route no
// view names marks none. The member sees a private project's routed ask, the reader does not.
func TestARouteStateChangeMarksTheInboxViewsThatNameTheRoute(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	rig := newInboxViewRig(t, testServerOptions{envoyURL: rosterListener(t, roster)})
	// Every read asks the listener, so a view's read and the refresher's read see the same answer.
	rig.served.rosters.ttl, rig.served.rosters.silenceTTL = 0, 0
	handler := rig.handler
	seedPeople(t, rig.database, inboxReader, inboxMember, inboxOther)
	createInboxProject(t, handler, "TEST", inboxOther)
	// PRIV's maker is its default assignee, who sees it: neither reader makes it.
	createInboxProject(t, handler, "PRIV", inboxOther)
	routedAsk := func(project, route string) string {
		issue := createInboxIssue(t, handler, inboxOther, map[string]any{"project": project, "title": "Routed to " + route})
		requireStatus(t, "route the issue", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
			map[string]any{"route": route}, inboxOther), http.StatusOK)
		return openAskAs(t, handler, issue, "session-asker", "Who has "+route+"?")
	}
	sre := routedAsk("TEST", "role:sre")
	ops := routedAsk("PRIV", "role:ops")
	accessChange(t, handler, inboxReader, accessHookInput{Op: accessHookAdd, Project: "PRIV", Kind: "person", Principal: inboxMember})
	accessChange(t, handler, inboxReader, accessHookInput{Op: accessHookVisibility, Project: "PRIV", Visibility: model.ProjectPrivate})

	conns := map[string]*fakeLiveConn{inboxReader: newFakeLiveConn(), inboxMember: newFakeLiveConn()}
	for login, conn := range conns {
		rig.subscribe(t, conn, inboxPerson(login), "i")
	}
	// The refresher's read as the first view starts it ends before the clock moves, so no move
	// ends its listener read.
	idle := rig.refresherIdle(t, rosterRefresherNote{})
	rig.settle(t)
	idle = rig.refresherIdle(t, idle)

	for _, step := range []struct {
		name, session, role string
		// marks are the readers whose views name the route, and ask the row that names it.
		marks []string
		ask   string
	}{
		{"a holder for the route only the member's view names", "ses-ops", "ops", []string{inboxMember}, ops},
		{"a holder for the route both views name", "ses-sre", "sre", []string{inboxReader, inboxMember}, sre},
		{"a holder for a route no view names", "ses-other", "nobody", nil, ""},
	} {
		before := map[string]int64{}
		for login := range conns {
			before[login] = rig.readsOf(t, login)
		}
		roster.set(step.session, step.role)
		rig.clock.Set(idle.next)
		read := testwait.Receive(t, "the refresher's read after "+step.name, rig.refreshes)
		if read.marked != len(step.marks) {
			t.Fatalf("the refresher's read after %s marked %d views, want %d", step.name, read.marked, len(step.marks))
		}
		if len(step.marks) > 0 {
			// The refresher reads every routeRosterTTL, longer than listInboxFloor, so each marked
			// view is due viewQuiet after the mark.
			rig.passQuiet(t)
		}
		for _, login := range step.marks {
			rig.awaitReads(t, step.name, login, before[login]+1)
			type routedRow struct {
				ID     string `json:"id"`
				Thread struct {
					RouteStatus *string `json:"route_status"`
					RouteHolder *string `json:"route_holder"`
				} `json:"thread"`
			}
			var sent *routedRow
			for _, raw := range listDelta(t, conns[login], "i").Items["asks"].Upsert {
				var row routedRow
				if err := json.Unmarshal(raw, &row); err != nil {
					t.Fatalf("decode an upserted row %s: %v", raw, err)
				}
				if row.ID == step.ask {
					sent = &row
				}
			}
			if sent == nil || reachText(sent.Thread.RouteStatus, sent.Thread.RouteHolder) != "live "+step.session {
				t.Errorf("after %s %s's delta sends %+v for ask %s, want it live with %s", step.name, login, sent, step.ask, step.session)
			}
		}
		for login := range conns {
			want := before[login]
			if slices.Contains(step.marks, login) {
				want++
			}
			if got := rig.readsOf(t, login); got != want {
				t.Errorf("after %s %s's view read %d times, want %d", step.name, login, got-before[login], want-before[login])
			}
		}
		idle = rig.refresherIdle(t, read)
	}
}

// ageStoredRoster makes the stored listener answer by older, as though every process that built
// or stored it had done so by earlier: its sent_at, expires_at and reason_sent_at move back by by,
// and so does each process's built answer, so a process reads the aged row as the answer it built.
func ageStoredRoster(t *testing.T, database *store.Store, by time.Duration, processes ...*server) {
	t.Helper()
	seedExec(t, database, "the stored listener answer, aged", `
		update route_roster set sent_at = sent_at - make_interval(secs => $1), expires_at = expires_at - make_interval(secs => $1),
			reason_sent_at = reason_sent_at - make_interval(secs => $1)
	`, by.Seconds())
	for _, process := range processes {
		process.rosters.mu.Lock()
		if !process.rosters.builtSent.IsZero() {
			process.rosters.builtSent = process.rosters.builtSent.Add(-by)
		}
		process.rosters.mu.Unlock()
	}
}

// Two processes on one database, a refresher on each, read the stored listener answer each time it
// is 5 s old by its own sent_at, whichever of them fetched it: the second process's view starts 2 s
// into the answer's life, and its refresher's next read is armed for the moment the answer is 5 s
// old, not 5 s after its start. Every read but each start's finds the answer due (at least 4.5 s
// old) or fresh (under 1 s, the other process having just fetched it), and none between. The
// answer is aged on the database's clock as the test moves the processes' shared clock.
func TestTheRosterRefresherReadsWhenTheStoredAnswerIsFiveSecondsOld(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	rig := newInboxViewRig(t, testServerOptions{envoyURL: rosterListener(t, roster)})
	deps := rig.served.deps
	deps.Store = storetest.SecondProcess(t, rig.database)
	secondRegistry := metrics.New()
	deps.Metrics = secondRegistry
	second := register(http.NewServeMux(), rig.served.lifetime, deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, second) })
	secondReads := make(chan rosterRefresherNote, 64)
	second.rosterRefresher.observe = func(note rosterRefresherNote) { offerNote(secondReads, note) }
	both := func(what string) (rosterRefresherNote, rosterRefresherNote) {
		t.Helper()
		return testwait.Receive(t, "the first process's "+what, rig.refreshes), testwait.Receive(t, "the second process's "+what, secondReads)
	}
	t0 := rig.clock.Now()

	rig.subscribe(t, newFakeLiveConn(), inboxPerson(inboxReader), "a")
	first := testwait.Receive(t, "the first process's refresher's read as its view starts", rig.refreshes)
	if first.age != listRosterSnapshot || !first.next.Equal(t0.Add(routeRosterTTL)) {
		t.Fatalf("the first process's first read = %+v, want a snapshot whose next read is %s, when the answer it fetched is 5 s old", first, t0.Add(routeRosterTTL))
	}
	ageStoredRoster(t, rig.database, 2*time.Second, rig.served, second)
	rig.clock.Set(t0.Add(2 * time.Second))
	if !second.listHub.Subscribe(t.Context(), newFakeLiveConn(), inboxPerson(inboxReader), liveSubscribe("b", inboxView(), "")) {
		t.Fatal("subscribe an inbox view on the second process: refused")
	}
	started := testwait.Receive(t, "the second process's refresher's read as its view starts", secondReads)
	if started.age != listRosterSnapshot || started.next.After(t0.Add(routeRosterTTL)) || !started.next.After(t0.Add(routeRosterTTL-time.Second)) {
		t.Fatalf("the second process's first read, 2 s into the answer's life = %+v, want a snapshot whose next read is armed by %s, when the answer is 5 s old",
			started, t0.Add(routeRosterTTL))
	}

	ageStoredRoster(t, rig.database, 3*time.Second, rig.served, second)
	rig.clock.Set(first.next)
	a, b := both("read when the answer is 5 s old")
	ageStoredRoster(t, rig.database, routeRosterTTL, rig.served, second)
	later := a.next
	if b.next.After(later) {
		later = b.next
	}
	rig.clock.Set(later)
	a2, b2 := both("read when the next answer is 5 s old")
	for _, read := range []rosterRefresherNote{a, b, a2, b2} {
		if read.age != listRosterDue && read.age != listRosterFresh {
			t.Errorf("a refresher's read found an answer %s, want due or fresh", read.age)
		}
	}
	for _, read := range []rosterRefresherNote{a, b} {
		if read.next.After(t0.Add(2*routeRosterTTL)) || !read.next.After(t0.Add(2*routeRosterTTL-time.Second)) {
			t.Errorf("a refresher's read at 5 s armed its next for %s, want it by %s, when the answer it found is 5 s old", read.next, t0.Add(2*routeRosterTTL))
		}
	}
	for name, registry := range map[string]*metrics.Registry{"the first process": rig.registry, "the second process": secondRegistry} {
		counts := map[string]int64{}
		for _, age := range []string{listRosterFresh, listRosterDue, listRosterBetween, listRosterSnapshot, listRosterNone} {
			counts[age] = counterWith(t, registry, listRosterReadsMetric, `age="`+age+`"`)
		}
		if counts[listRosterBetween] != 0 || counts[listRosterSnapshot] != 1 || counts[listRosterFresh]+counts[listRosterDue] != 2 {
			t.Errorf("%s counted its refresher's reads %v, want one snapshot, two due or fresh, and none between", name, counts)
		}
		if counts[listRosterNone] != 0 {
			t.Errorf("%s counted %d refresher reads that found no stored answer, want none", name, counts[listRosterNone])
		}
	}
}

// A credential that does not act as its person, the deployment's shared token and a personal token
// without the person scope, is refused an inbox view with the route's code, starts no view, and
// its socket goes on.
func TestAnInboxViewRefusesACredentialWithoutThePersonScope(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "no-person", "scopes": []string{}}, "alice")
	requireStatus(t, "mint a token without the person scope", minted, http.StatusCreated)
	token := decodeBody[agentTokenResponse](t, minted)
	if slices.Contains(token.Scopes, model.ScopePerson) {
		t.Fatalf("the token minted with no scopes holds %v", token.Scopes)
	}
	if route := agentRequest(t, rig.handler, http.MethodGet, "/api/v1/inbox", nil, token.Token); route.Code != http.StatusForbidden ||
		!strings.Contains(route.Body.String(), `"OAUTH_SCOPE_REQUIRED"`) {
		t.Fatalf("GET /api/v1/inbox with the token: status=%d body=%s, want the route's own refusal", route.Code, route.Body.String())
	}
	for name, header := range map[string]http.Header{
		"the shared token":                          withBearer("agent-token"),
		"a personal token without the person scope": withBearer(token.Token),
	} {
		t.Run(name, func(t *testing.T) {
			client := rig.dial(t, header)
			client.send(t, liveSubscribe("i", inboxView(), ""))
			client.refusal(t, "i", "OAUTH_SCOPE_REQUIRED")
			client.send(t, deliverySubscribe("d", presetView(deliveryLiveTimeline, 7, "")))
			client.refusal(t, "d", "DELIVERY_NOT_CONFIGURED")
		})
	}
	if got := listViewCount(rig.served.listHub); got != 0 {
		t.Errorf("the hub holds %d views, want none: a refused view starts nothing", got)
	}
}

// Each op of the access hook, sent twice, writes once: the first answers written and appends its
// event. The second send to the same handler finds the change made, answers not written and
// appends nothing. The two session ops write their row once and append no event.
func TestTheAccessHookWritesEachChangeOnceAndAppendsItsEvent(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	seedPeople(t, database, inboxOther, inboxMember)
	createInboxProject(t, handler, "PRIV", inboxOther)
	countOf := func(query string, args ...any) int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", query, err)
		}
		return count
	}
	for _, op := range []struct {
		name   string
		change accessHookInput
		// events are the events of each type the op's first write appends; rows counts what a
		// session op writes, which appends none.
		events map[string]int
		rows   string
	}{
		{"visibility", accessHookInput{Op: accessHookVisibility, Project: "PRIV", Visibility: model.ProjectPrivate},
			map[string]int{"project.access_changed": 1}, ""},
		{"add a person", accessHookInput{Op: accessHookAdd, Project: "PRIV", Kind: "person", Principal: inboxMember},
			map[string]int{"project.access_changed": 1}, ""},
		{"remove a person", accessHookInput{Op: accessHookRemove, Project: "PRIV", Kind: "person", Principal: inboxMember},
			map[string]int{"project.access_changed": 1}, ""},
		{"group_put", accessHookInput{Op: accessHookGroupPut, Group: "crew", Members: []string{inboxMember}},
			map[string]int{"access_group.changed": 1}, ""},
		{"add a group", accessHookInput{Op: accessHookAdd, Project: "PRIV", Kind: "group", Principal: "crew"},
			map[string]int{"project.access_changed": 1}, ""},
		{"group_delete", accessHookInput{Op: accessHookGroupDelete, Group: "crew"},
			map[string]int{"project.access_changed": 1, "access_group.changed": 1}, ""},
		{"session_project", accessHookInput{Op: accessHookSessionProj, Session: "ses-1", Project: "PRIV"},
			nil, `select count(*) from session_projects where session_id = 'ses-1' and project_key = 'PRIV'`},
		{"session_projects_filled", accessHookInput{Op: accessHookSessionFilled},
			nil, `select count(*) from session_projects_filled`},
	} {
		before := newestCommittedEvent(t, database)
		if answer := accessChange(t, handler, inboxOther, op.change); !answer.Written {
			t.Errorf("%s's first send answered not written, want written", op.name)
		}
		appended := countOf(`select count(*) from events where id > $1`, before)
		for eventType, want := range op.events {
			if got := countOf(`select count(*) from events where id > $1 and type = $2`, before, eventType); got != want {
				t.Errorf("%s's first send appended %d %s events, want %d", op.name, got, eventType, want)
			}
		}
		want := 0
		for _, count := range op.events {
			want += count
		}
		if appended != want {
			t.Errorf("%s's first send appended %d events, want %d", op.name, appended, want)
		}
		if op.rows != "" {
			if got := countOf(op.rows); got != 1 {
				t.Errorf("%s's first send left %d rows, want 1", op.name, got)
			}
		}
		again := newestCommittedEvent(t, database)
		if answer := accessChange(t, handler, inboxOther, op.change); answer.Written {
			t.Errorf("%s's second send answered written, want not written: the store held the change", op.name)
		}
		if got := countOf(`select count(*) from events where id > $1`, again); got != 0 {
			t.Errorf("%s's second send appended %d events, want none", op.name, got)
		}
		if op.rows != "" {
			if got := countOf(op.rows); got != 1 {
				t.Errorf("%s's second send left %d rows, want still 1", op.name, got)
			}
		}
	}
}

// A document first retained by a running read can change before that read's answer is kept.
// Its mark must survive the old dependency set, including before the first state exists.
func TestDocumentMarksDuringAnInboxReadKeepNewDependencies(t *testing.T) {
	t.Parallel()
	rig := newInboxViewRig(t, testServerOptions{})
	gate := rig.gateReads()
	handler := rig.handler
	seedPeople(t, rig.database, inboxReader, inboxMember)
	createInboxProject(t, handler, "TEST", inboxReader)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": "New gate dependencies", "spec": "# Spec\n\nOriginal text.\n", "force": true,
	}, inboxReader)
	requireStatus(t, "create the issue with gate dependencies", created, http.StatusCreated)
	issue := decodeBody[model.Issue](t, created)
	ask := openAskAs(t, handler, issue.Key, "session-a", "Ready to release?")
	replyToAskAs(t, handler, issue.Key, ask, "session-replier", "A reply before the reads.")
	publishGatedSteps(t, handler, "TEST", []string{model.GatedStepSpec, model.GatedStepCriteria})
	accessChange(t, handler, inboxReader, accessHookInput{Op: accessHookVisibility, Project: "TEST", Visibility: model.ProjectPrivate})
	rig.subscribe(t, newFakeLiveConn(), inboxPerson(inboxMember), "m")
	rig.settle(t)

	conn := newFakeLiveConn()
	held := rig.subscribeHeld(t, gate, conn, inboxReader, "i")
	rig.marksOf(t, "the spec version during the first read", func() {
		requireStatus(t, "version the spec during the first read", issueDocumentUpload(t, handler, issue.Key, "spec.md",
			"# Spec\n\nRevised text.\n"), http.StatusCreated)
	})
	gate.release(t, held)
	listSnapshot(t, conn, "i")
	if !rig.readsAgain(t, inboxReader) {
		t.Fatal("the first read lost the spec's version mark before it kept its dependencies")
	}
	gate.hold("")
	requireRouteRow(t, "after the first read's spec version", handler, inboxReader, rig.readAgain(t, inboxReader, conn, "i"), ask)
	if got := rig.readsOf(t, inboxReader); got != 2 {
		t.Fatalf("the first spec version read the view %d times, want the initial read and one more", got)
	}

	rig.clock.Advance(listInboxFloor)
	before := rig.readsOf(t, inboxReader)
	gate.hold(inboxReader)
	var verification model.Artifact
	if marked, _ := rig.marksOf(t, "the selected Verification document's creation", func() {
		verification = createIssueDocument(t, handler, issue.Key, "verification.md", "# Verification\n\nOriginal checks.\n")
	}); marked != 1 {
		t.Fatalf("the Verification create marked %d views, want the reader's", marked)
	}
	rig.passQuiet(t)
	held = gate.next(t, "the read retaining the new Verification document")
	rig.marksOf(t, "the new dependency's version during the read", func() {
		requireStatus(t, "version Verification during its first read", dispatchRequest(t, handler, http.MethodPost,
			"/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "verification.md", "content": "# Verification\n\nRevised checks.\n",
				"precondition": uploadBase(t, handler, verification.ID),
			}, "alice"), http.StatusCreated)
	})
	gate.release(t, held)
	listDelta(t, conn, "i")
	if !rig.readsAgain(t, inboxReader) {
		t.Fatal("the read lost the version mark of its newly retained Verification document")
	}
	gate.hold("")
	requireRouteRow(t, "after the new dependency's version", handler, inboxReader, rig.readAgain(t, inboxReader, conn, "i"), ask)
	if got := rig.readsOf(t, inboxReader); got != before+2 {
		t.Errorf("the Verification create and in-flight version read the view %d times, want two", got-before)
	}
}
