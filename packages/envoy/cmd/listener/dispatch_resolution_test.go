package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	dispatchstoretest "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAParentSubscriptionRespectsTheChildsProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	database := migratedDispatchDatabase(t)
	dispatch, broker, background := dispatchMux(t, database, "", nil, nil, nil)
	call := func(t *testing.T, method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set(rigUserHeader, rigHuman)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		dispatch.ServeHTTP(response, request)
		requireStatus(t, response, status, method+" "+path)
		return response
	}
	for _, project := range []string{"ALPHA", "PRIV"} {
		call(t, http.MethodPost, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":%q}`, project, project), http.StatusCreated)
	}
	create := func(project, title, parent string) string {
		body := fmt.Sprintf(`{"project":%q,"title":%q,"parent":%q,"force":true}`, project, title, parent)
		response := call(t, http.MethodPost, "/api/v1/issues", body, http.StatusCreated)
		var issue struct {
			Key string `json:"key"`
		}
		if err := json.NewDecoder(response.Body).Decode(&issue); err != nil || issue.Key == "" {
			t.Fatalf("read key of %q: %q, %v", title, issue.Key, err)
		}
		return issue.Key
	}
	parent := create("ALPHA", "Parent issue", "")
	nextParent := create("ALPHA", "Another parent issue", "")
	for _, issue := range []string{parent, nextParent} {
		call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"labels_add":["legion"]}`, http.StatusOK)
	}
	child := create("PRIV", "Child issue", parent)
	if result, err := database.Pool.Exec(t.Context(), `update projects set owner = $1, visibility = 'private' where key = 'PRIV'`, rigHuman); err != nil || result.RowsAffected() != 1 {
		t.Fatalf("make the child's project private in Dispatch: %v (%v)", result, err)
	}
	rig.makePrivate(t, "PRIV")

	limited := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	allowed := startSessionStandIn(t, rig.url, privOwner, answerDone)
	markerSubject := contracts.DispatchIssueSubject("ALPHA", parent, "issue.marker")
	topics := []string{
		contracts.DispatchIssueSubject("ALPHA", parent, "child.>"),
		contracts.DispatchIssueSubject("ALPHA", nextParent, "child.>"),
		markerSubject,
	}
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "ALPHA"), privIntruder, topics...), http.StatusOK, "parent-only subscription")
	requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "ALPHA", "PRIV"), privOwner, topics...), http.StatusOK, "subscription with both projects")
	runOutboxThrough(t, rig.harness, database, broker, rig.harness.client, background.RelayIntent)

	for _, row := range []struct {
		name, write, status string
		want                map[string]string
	}{
		{"status", `{"status":"in_progress"}`, "in_progress", map[string]string{parent: "child.status"}},
		{"unlink", `{"parent":null}`, "", map[string]string{parent: "child.removed"}},
		{"link", fmt.Sprintf(`{"parent":%q}`, parent), "", map[string]string{parent: "child.added"}},
		{"move", fmt.Sprintf(`{"parent":%q}`, nextParent), "", map[string]string{parent: "child.removed", nextParent: "child.added"}},
		{"close", `{"status":"done"}`, "done", map[string]string{nextParent: "child.status"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			call(t, http.MethodPatch, "/api/v1/issues/"+child, row.write, http.StatusOK)
			seen := make(map[string]string, len(row.want))
			published := make(map[string]struct{}, len(row.want))
			for len(seen) < len(row.want) {
				frame := testwait.Receive(t, "an authorized child event", allowed.frames)
				var event struct {
					ID       int64  `json:"id"`
					IssueKey string `json:"issue_key"`
					Type     string `json:"type"`
					Payload  struct {
						ChildKey string `json:"child_key"`
						To       string `json:"to"`
					} `json:"payload"`
				}
				if err := json.Unmarshal([]byte(frame.item.Payload), &event); err != nil {
					t.Fatalf("decode parent event: %v", err)
				}
				if want := row.want[event.IssueKey]; want == "" || want != event.Type || event.ID == 0 ||
					event.Payload.ChildKey != child || event.Payload.To != row.status ||
					(seen[event.IssueKey] != "" && seen[event.IssueKey] != frame.item.EventID) {
					t.Fatalf("subscriber naming both projects received %s; want one %v naming %s with status %q",
						frame.item.Payload, row.want, child, row.status)
				}
				seen[event.IssueKey] = frame.item.EventID
				topic := "notifications.dispatch.issue.ALPHA." + event.IssueKey + "." + row.want[event.IssueKey]
				testwait.Until(t, fmt.Sprintf("outbox receipt of event %d on the subscribed subject", event.ID), func() (bool, bool) {
					var received, unsettled bool
					if err := database.Pool.QueryRow(t.Context(), `
						select $2 = any(published_destinations), published_at is null from events where id = $1
					`, event.ID, topic).Scan(&received, &unsettled); err != nil {
						t.Fatalf("read publication of event %d to %s: %v", event.ID, topic, err)
					}
					if received && !unsettled {
						t.Fatalf("event %d settled even though its Legion parent has no architect", event.ID)
					}
					return received, received
				})
				published[frame.item.EventID] = struct{}{}
			}
			marker, _ := rig.storeEvent(t, markerSubject)
			for {
				frame := testwait.Receive(t, "a parent-only frame up to the marker", limited.frames)
				if frame.item.EventID == marker.EventID {
					break
				}
				if _, wasPublished := published[frame.item.EventID]; wasPublished {
					t.Errorf("parent-only subscriber received child event %s: %s", frame.item.EventID, frame.item.Payload)
				}
				if strings.Contains(frame.item.Payload, child) || (row.status != "" && strings.Contains(frame.item.Payload, fmt.Sprintf("%q", row.status))) {
					t.Errorf("parent-only subscriber received private child data: %s", frame.item.Payload)
				}
			}
			for {
				frame := testwait.Receive(t, "an authorized frame up to the marker", allowed.frames)
				if frame.item.EventID == marker.EventID {
					break
				}
				if _, known := published[frame.item.EventID]; !known {
					t.Fatalf("unexpected frame before the marker: %+v", frame.item)
				}
			}
		})
	}
}

func TestAnIssueSubscriptionConcealsPrivateRelationships(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	database := migratedDispatchDatabase(t)
	dispatch, broker, background := dispatchMux(t, database, "", nil, nil, nil)
	post := func(path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(encoded))
		request.Header.Set(rigUserHeader, rigHuman)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		dispatch.ServeHTTP(response, request)
		requireStatus(t, response, http.StatusCreated, path)
		return response
	}
	for _, project := range []string{"ALPHA", "PRIV"} {
		post("/api/v1/projects", map[string]any{"key": project, "name": project})
	}
	create := func(project, title string, fields map[string]any) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		for name, value := range fields {
			body[name] = value
		}
		response := post("/api/v1/issues", body)
		var issue struct{ Key string }
		if err := json.NewDecoder(response.Body).Decode(&issue); err != nil || issue.Key == "" {
			t.Fatalf("read key of %q: %q, %v", title, issue.Key, err)
		}
		return issue.Key
	}
	parent := create("PRIV", "Private parent", nil)
	blocker := create("PRIV", "Private dependency", nil)
	cited := create("PRIV", "Private citation", nil)
	public := create("ALPHA", "Public dependency and citation", nil)
	if result, err := database.Pool.Exec(t.Context(), `update projects set owner = $1, visibility = 'private' where key = 'PRIV'`, rigHuman); err != nil || result.RowsAffected() != 1 {
		t.Fatalf("make the referenced project private in Dispatch: %v (%v)", result, err)
	}
	rig.makePrivate(t, "PRIV")
	limited := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	allowed := startSessionStandIn(t, rig.url, privOwner, answerDone)
	markerSubject := contracts.DispatchIssueSubject("ALPHA", public, "issue.marker")
	topics := []string{contracts.DispatchIssueSubject("ALPHA", "*", "issue.created"), markerSubject}
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "ALPHA"), privIntruder, topics...), http.StatusOK, "one-project subscription")
	requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "ALPHA", "PRIV"), privOwner, topics...), http.StatusOK, "subscription with both projects")
	runOutboxThrough(t, rig.harness, database, broker, rig.harness.client, background.RelayIntent)
	issue := create("ALPHA", "Visible issue with relationships", map[string]any{
		"parent": parent, "blocked_by": []string{blocker, public},
		"spec": fmt.Sprintf("See %s and %s.\n", cited, public),
	})
	check := func(raw string, authorized bool) (int64, bool) {
		t.Helper()
		var event struct {
			ID      int64                   `json:"id"`
			Type    string                  `json:"type"`
			Payload model.IssueEventPayload `json:"payload"`
		}
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			t.Fatalf("decode issue event: %v", err)
		}
		data := event.Payload
		if event.Type != "issue.created" || data.Key != issue {
			return 0, false
		}
		hasReference := func(key string) bool {
			return slices.ContainsFunc(data.ReferencesChanged, func(r model.ChangedReference) bool {
				return r.Kind == "issue" && r.ID == key
			})
		}
		for _, row := range []struct {
			field string
			found bool
		}{
			{"parent", data.Parent != nil && *data.Parent == parent},
			{"ancestors", slices.Contains(data.Ancestors, parent)},
			{"blocked_by", slices.Contains(data.BlockedBy, blocker)},
			{"needs", slices.Contains(data.Needs, blocker)},
			{"references_changed", hasReference(cited)},
		} {
			if row.found != authorized {
				t.Errorf("%s contains a private issue: %t, want %t", row.field, row.found, authorized)
			}
		}
		if !slices.Contains(data.BlockedBy, public) || !slices.Contains(data.Needs, public) || !hasReference(public) {
			t.Errorf("public relationships missing: %s", raw)
		}
		return event.ID, true
	}
	var published int64
	for published == 0 {
		frame := testwait.Receive(t, "issue.created delivered to the authorized subscriber", allowed.frames)
		published, _ = check(frame.item.Payload, true)
	}
	testwait.Until(t, "outbox publication of the visible issue on all subjects", func() (bool, bool) {
		done := publishedEventAt(t, database, published) != nil
		return done, done
	})
	marker, _ := rig.storeEvent(t, markerSubject)
	seen := false
	for {
		frame := testwait.Receive(t, "one-project frames through the marker", limited.frames)
		if frame.item.EventID == marker.EventID {
			break
		}
		_, found := check(frame.item.Payload, false)
		seen = seen || found
	}
	if !seen {
		t.Fatal("the one-project subscriber did not receive the visible issue's event")
	}
}

const architectSpec = "The plan holds one passage to remark on.\n"

type architectRig struct {
	listener  *privateRig
	database  *dispatchstore.Store
	dispatch  http.Handler
	documents *docs.Service
}

type architectIssue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

type architectSession struct {
	id      string
	standIn *sessionStandIn
}

type committedFact struct {
	id               int64
	issue, eventType string
	createdAt        time.Time
}

type deliveredFact struct {
	ID        int64           `json:"id"`
	Type      string          `json:"type"`
	CreatedAt time.Time       `json:"created_at"`
	Payload   json.RawMessage `json:"payload"`
	issuedAt  int64
}

type childFactPayload struct {
	ChildKey string `json:"child_key"`
	To       string `json:"to"`
}

func newArchitectRig(t *testing.T, projects ...string) *architectRig {
	t.Helper()
	rig := &architectRig{listener: newPrivateRig(t), database: migratedDispatchDatabase(t)}
	dispatch, broker, background := dispatchMux(t, rig.database, "", nil, nil, func(input *dispatchapi.DepsInput) {
		rig.documents = input.Docs.(*docs.Service)
	})
	rig.dispatch = dispatch
	for _, project := range projects {
		rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}, http.StatusCreated)
	}
	runOutboxThrough(t, rig.listener.harness, rig.database, broker, rig.listener.harness.client, background.RelayIntent)
	return rig
}

func (rig *architectRig) asPerson(t *testing.T, method, target string, body any, status int) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(recorder, dispatchRequest(t, method, target, body, rigUserHeader, rigHuman))
	requireStatus(t, recorder, status, method+" "+target)
	return recorder
}

func (rig *architectRig) newIssue(t *testing.T, project, title string, fields map[string]any) architectIssue {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	for name, value := range fields {
		body[name] = value
	}
	created := decodeRigBody[architectIssue](t, rig.asPerson(t, http.MethodPost, "/api/v1/issues", body, http.StatusCreated))
	if created.Key == "" {
		t.Fatalf("the creation of %q answered no issue key", title)
	}
	return created
}

func architectOf(session string) map[string]any {
	return map[string]any{"role": "architect", "session": session}
}

func (rig *architectRig) publishRoleHolders(t *testing.T, issue string, holders ...map[string]any) {
	t.Helper()
	project, _, _ := strings.Cut(issue, "-")
	recorder := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(recorder, dispatchRequest(t, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set", map[string]any{
		"holders": append([]map[string]any{}, holders...),
		"actor":   map[string]any{"kind": "session", "id": ciphertoken.LegionDaemonSessionPrefix + project},
	}, "Authorization", "Bearer "+rigAgentToken))
	requireStatus(t, recorder, http.StatusOK, "the Legion daemon's publication of the role holders of "+issue)
}

func (rig *architectRig) agentSession(t *testing.T, id, token string) architectSession {
	t.Helper()
	standIn := startSessionStandIn(t, rig.listener.url, id, answerDone)
	requireStatus(t, rig.listener.subscribe(t, token, id), http.StatusOK, "the registration of "+id+", which follows no topic")
	return architectSession{id: id, standIn: standIn}
}

func (rig *architectRig) personComments(t *testing.T, issue, body string) {
	t.Helper()
	rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": body, "anchor": map[string]any{"artifact": "spec", "quote": "one passage"},
	}, http.StatusCreated)
}

func (rig *architectRig) personEditsAndTheQuietEnds(t *testing.T, issue architectIssue) {
	t.Helper()
	if issue.PrimaryArtifactID == "" {
		t.Fatalf("the creation of %s answered no primary document", issue.Key)
	}
	rig.asPerson(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "replace", "find": "one passage", "with": "one reworded passage"}},
		"summary": "Reword the passage",
	}, http.StatusOK)
	tag, err := rig.database.Pool.Exec(t.Context(), `
		update document_edit_notices set due_at = now() - interval '1 second'
		where artifact_id = $1 and due_at is not null`, issue.PrimaryArtifactID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("end the quiet window of the person's edit of %s's document: %v (%d notices with a due time, want 1)",
			issue.Key, err, tag.RowsAffected())
	}
	leases := dispatchstoretest.Leases(t, rig.database.Pool)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		rig.documents.RunEditNotices(ctx, leases, nil, 0)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the edit notice sweep to stop", stopped)
	})
	testwait.Until(t, "the edit notice sweep to append the person's artifact.human_edited on "+issue.Key, func() (int, bool) {
		var sent int
		if err := rig.database.Pool.QueryRow(t.Context(),
			`select count(*) from events where issue_key = $1 and type = 'artifact.human_edited'`, issue.Key).Scan(&sent); err != nil {
			t.Fatalf("count the edit notices of %s: %v", issue.Key, err)
		}
		return sent, sent > 0
	})
}

func (rig *architectRig) lastEventID(t *testing.T) int64 {
	t.Helper()
	var last int64
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&last); err != nil {
		t.Fatalf("read the last event id: %v", err)
	}
	return last
}

func (rig *architectRig) committedFact(t *testing.T, issue, eventType, child string, after int64) committedFact {
	t.Helper()
	fact := committedFact{issue: issue, eventType: eventType}
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*), coalesce(min(id), 0) from events
		where id > $1 and issue_key = $2 and type = $3 and ($4::text = '' or payload->>'child_key' = $4::text)
	`, after, issue, eventType, child).Scan(&count, &fact.id); err != nil {
		t.Fatalf("read the %s events of %s after event %d: %v", eventType, issue, after, err)
	}
	if count != 1 {
		t.Fatalf("Dispatch committed %d %s events on %s after event %d naming child %q, want the one the write made", count, eventType, issue, after, child)
	}
	if err := rig.database.Pool.QueryRow(t.Context(), `select created_at from events where id = $1`, fact.id).Scan(&fact.createdAt); err != nil {
		t.Fatalf("read the time of event %d: %v", fact.id, err)
	}
	return fact
}

func (rig *architectRig) awaitPublished(t *testing.T, fact committedFact) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("Dispatch's outbox to publish %s event %d on %s", fact.eventType, fact.id, fact.issue), func() (bool, bool) {
		done := publishedEventAt(t, rig.database, fact.id) != nil
		return done, done
	})
}

func (rig *architectRig) framesBeforeMarker(t *testing.T, session architectSession) []relayedFrame {
	t.Helper()
	marker, _ := rig.listener.storeEvent(t, contracts.LegacyAgentSubject(session.id))
	var frames []relayedFrame
	for {
		frame := testwait.Receive(t, "the marker stored on "+session.id+"'s own subject to reach its stand-in", session.standIn.frames)
		if frame.item.EventID == marker.EventID {
			return frames
		}
		frames = append(frames, frame)
	}
}

func factCopies(t *testing.T, frames []relayedFrame, fact committedFact) []deliveredFact {
	t.Helper()
	var copies []deliveredFact
	for _, frame := range frames {
		if frame.item.Source != "dispatch" {
			continue
		}
		var delivered deliveredFact
		if json.Unmarshal([]byte(frame.item.Payload), &delivered) != nil {
			continue
		}
		if delivered.ID == fact.id {
			delivered.issuedAt = frame.item.IssuedAt
			copies = append(copies, delivered)
		}
	}
	return copies
}

func (rig *architectRig) requireOneFactCopy(t *testing.T, session architectSession, fact committedFact) (deliveredFact, bool) {
	t.Helper()
	copies := factCopies(t, rig.framesBeforeMarker(t, session), fact)
	if len(copies) != 1 {
		t.Errorf("%s received %d copies of %s event %d on %s before a marker stored on its own subject after the outbox published the event, want exactly one",
			session.id, len(copies), fact.eventType, fact.id, fact.issue)
		return deliveredFact{}, false
	}
	delivered := copies[0]
	if delivered.Type != fact.eventType || !delivered.CreatedAt.Equal(fact.createdAt) || delivered.issuedAt != fact.createdAt.UnixMilli() {
		t.Errorf("%s received event %d as type %q created %s and issued at %d, want the committed %s created %s",
			session.id, fact.id, delivered.Type, delivered.CreatedAt, delivered.issuedAt, fact.eventType, fact.createdAt)
	}
	return delivered, true
}

func (rig *architectRig) requireNoFactCopy(t *testing.T, session architectSession, facts ...committedFact) {
	t.Helper()
	frames := rig.framesBeforeMarker(t, session)
	for _, fact := range facts {
		if copies := factCopies(t, frames, fact); len(copies) != 0 {
			t.Errorf("%s received %d copies of %s event %d on %s, want none", session.id, len(copies), fact.eventType, fact.id, fact.issue)
		}
	}
}

func requireChildFact(t *testing.T, delivered deliveredFact, child, to string) {
	t.Helper()
	var payload childFactPayload
	if err := json.Unmarshal(delivered.Payload, &payload); err != nil {
		t.Fatalf("decode the payload of event %d: %v", delivered.ID, err)
	}
	if payload.ChildKey != child || payload.To != to {
		t.Errorf("event %d names child %q with status %q, want %s with status %q", delivered.ID, payload.ChildKey, payload.To, child, to)
	}
}

func TestDispatchSendsAPersonsDocumentWorkToTheIssuesOwnArchitect(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, eventType string
		write           func(t *testing.T, rig *architectRig, issue architectIssue)
	}{
		{"a comment on the primary document", "comment.created", func(t *testing.T, rig *architectRig, issue architectIssue) {
			rig.personComments(t, issue.Key, "Why does the plan hold this passage?")
		}},
		{"an edit of the issue's document", "artifact.human_edited", func(t *testing.T, rig *architectRig, issue architectIssue) {
			rig.personEditsAndTheQuietEnds(t, issue)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newArchitectRig(t, "ALPHA")
			parent := rig.newIssue(t, "ALPHA", "Parent of the documented issue", nil)
			issue := rig.newIssue(t, "ALPHA", "Issue whose document a person works on", map[string]any{"parent": parent.Key, "spec": architectSpec})
			const issueArchitect, parentArchitect = "ses_issue_architect", "ses_parent_architect"
			rig.publishRoleHolders(t, parent.Key, architectOf(parentArchitect))
			rig.publishRoleHolders(t, issue.Key, architectOf(issueArchitect))
			own := rig.agentSession(t, issueArchitect, rig.listener.personToken(issueArchitect, "ALPHA"))
			above := rig.agentSession(t, parentArchitect, rig.listener.personToken(parentArchitect, "ALPHA"))

			from := rig.lastEventID(t)
			row.write(t, rig, issue)
			fact := rig.committedFact(t, issue.Key, row.eventType, "", from)
			rig.awaitPublished(t, fact)
			rig.requireOneFactCopy(t, own, fact)
			rig.requireNoFactCopy(t, above, fact)
		})
	}
}

func TestDispatchSendsAReplyOnASecondaryDocumentToItsIssuesArchitect(t *testing.T) {
	t.Parallel()
	rig := newArchitectRig(t, "ALPHA")
	issue := rig.newIssue(t, "ALPHA", "Issue with a secondary document", nil)
	if rows, err := rig.database.Pool.Exec(t.Context(), `
		update artifacts set is_primary = false where id = $1::uuid and issue_key = $2 and is_primary
	`, issue.PrimaryArtifactID, issue.Key); err != nil || rows.RowsAffected() != 1 {
		t.Fatalf("remove the primary designation on %s: %v (%d rows)", issue.Key, err, rows.RowsAffected())
	}
	upload := decodeRigBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "notes.md", "content": "# Notes\n\nPlease check one passage.\n",
	}, http.StatusCreated))
	if upload.Artifact.ID == "" || upload.Artifact.Primary || upload.Artifact.CreatedBy.Kind != "user" {
		t.Fatalf("wanted an issue with only a human-authored secondary document, got issue %+v and document %+v", issue, upload.Artifact)
	}
	const architect = "ses_issue_architect"
	rig.publishRoleHolders(t, issue.Key, architectOf(architect))
	recipient := rig.agentSession(t, architect, rig.listener.personToken(architect, "ALPHA"))
	endpoint := "/api/v1/issues/" + issue.Key + "/comments"
	thread := decodeRigBody[model.Comment](t, rig.asPerson(t, http.MethodPost, endpoint, map[string]any{
		"body":   "Can this passage change?",
		"anchor": map[string]any{"artifact": upload.Artifact.ID, "quote": "one passage"},
	}, http.StatusCreated))
	if thread.ID == "" {
		t.Fatal("the document comment returned no thread ID")
	}
	from := rig.lastEventID(t)
	rig.asPerson(t, http.MethodPost, endpoint, map[string]any{
		"body": "Please change that passage.", "reply_to": thread.ID,
	}, http.StatusCreated)
	fact := rig.committedFact(t, issue.Key, "comment.created", "", from)
	rig.awaitPublished(t, fact)
	rig.requireOneFactCopy(t, recipient, fact)

	unanchored := decodeRigBody[model.Comment](t, rig.asPerson(t, http.MethodPost, endpoint, map[string]any{
		"body": "Unrelated issue conversation.",
	}, http.StatusCreated))
	if unanchored.ID == "" {
		t.Fatal("the unanchored comment returned no thread ID")
	}
	from = rig.lastEventID(t)
	rig.asPerson(t, http.MethodPost, endpoint, map[string]any{
		"body": "An unanchored reply.", "reply_to": unanchored.ID,
	}, http.StatusCreated)
	unanchoredFact := rig.committedFact(t, issue.Key, "comment.created", "", from)
	rig.awaitPublished(t, unanchoredFact)
	rig.requireNoFactCopy(t, recipient, unanchoredFact)
}

func TestDispatchSendsAChildsFactToTheParentsArchitectNotTheChilds(t *testing.T) {
	t.Parallel()
	rig := newArchitectRig(t, "ALPHA")
	parent := rig.newIssue(t, "ALPHA", "Parent that owns the remedy", nil).Key
	child := rig.newIssue(t, "ALPHA", "Child whose state changes", map[string]any{"parent": parent}).Key
	const parentArchitect, childArchitect = "ses_parent_architect", "ses_child_architect"
	rig.publishRoleHolders(t, parent, architectOf(parentArchitect))
	rig.publishRoleHolders(t, child, architectOf(childArchitect))
	above := rig.agentSession(t, parentArchitect, rig.listener.personToken(parentArchitect, "ALPHA"))
	own := rig.agentSession(t, childArchitect, rig.listener.personToken(childArchitect, "ALPHA"))

	for _, row := range []struct {
		name, eventType, to string
		write               map[string]any
	}{
		{"status", "child.status", "in_progress", map[string]any{"status": "in_progress"}},
		{"unlink", "child.removed", "", map[string]any{"parent": nil}},
		{"link", "child.added", "", map[string]any{"parent": parent}},
	} {
		t.Run(row.name, func(t *testing.T) {
			from := rig.lastEventID(t)
			rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, row.write, http.StatusOK)
			fact := rig.committedFact(t, parent, row.eventType, child, from)
			rig.awaitPublished(t, fact)
			if delivered, ok := rig.requireOneFactCopy(t, above, fact); ok {
				requireChildFact(t, delivered, child, row.to)
			}
			rig.requireNoFactCopy(t, own, fact)
		})
	}
}

func TestAnOrdinaryIssueCommentSettlesWithoutAnArchitect(t *testing.T) {
	t.Parallel()
	rig := newArchitectRig(t, "ALPHA", "OTHER")
	parent := rig.newIssue(t, "OTHER", "Legion issue in another project", map[string]any{"labels": []string{"legion"}}).Key
	issue := rig.newIssue(t, "ALPHA", "Issue not handed to Legion", map[string]any{"parent": parent, "spec": architectSpec}).Key
	from := rig.lastEventID(t)
	rig.personComments(t, issue, "Please check this wording.")
	comment := rig.committedFact(t, issue, "comment.created", "", from)
	rig.awaitPublished(t, comment)
}

func TestDispatchHoldsAVacantIssuesFactForItsNextArchitectNotANearbyOne(t *testing.T) {
	t.Parallel()
	rig := newArchitectRig(t, "ALPHA")
	parent := rig.newIssue(t, "ALPHA", "Legion parent with an architect", map[string]any{"labels": []string{"LeGiOn"}}).Key
	issue := rig.newIssue(t, "ALPHA", "Issue with no architect yet", map[string]any{
		"parent": parent, "spec": architectSpec,
	}).Key
	var labels []string
	var holders int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select i.labels, (select count(*) from issue_role_session_holders h where h.issue_key = i.key)
		from issues i where i.key = $1
	`, issue).Scan(&labels, &holders); err != nil || len(labels) != 0 || holders != 0 {
		t.Fatalf("want an unlabelled child with no published holder: labels=%v holders=%d: %v", labels, holders, err)
	}
	const parentArchitect, successor, observer = "ses_parent_architect", "ses_successor_architect", "ses_owner_topic_observer"
	rig.publishRoleHolders(t, parent, architectOf(parentArchitect))
	above := rig.agentSession(t, parentArchitect, rig.listener.personToken(parentArchitect, "ALPHA"))
	next := rig.agentSession(t, successor, rig.listener.personToken(successor, "ALPHA"))
	watching := startSessionStandIn(t, rig.listener.url, observer, answerDone)
	requireStatus(t, rig.listener.subscribe(t, rig.listener.personToken(observer, "ALPHA"), observer,
		contracts.DispatchIssueSubject("ALPHA", issue, "comment.created")), http.StatusOK, "the owner topic observer's registration")

	from := rig.lastEventID(t)
	rig.personComments(t, issue, "Who answers for this passage?")
	held := rig.committedFact(t, issue, "comment.created", "", from)
	for {
		frame := testwait.Receive(t, "the owner topic's copy of the comment made while the issue had no architect", watching.frames)
		if len(factCopies(t, []relayedFrame{frame}, held)) > 0 {
			break
		}
	}
	rig.requireNoFactCopy(t, next, held)

	rig.publishRoleHolders(t, issue, architectOf(successor))
	rig.awaitPublished(t, held)
	rig.requireOneFactCopy(t, next, held)

	rig.publishRoleHolders(t, issue, architectOf(successor), map[string]any{"role": "planner", "session": "ses_issue_planner"})
	from = rig.lastEventID(t)
	rig.personComments(t, issue, "And who answers for it now?")
	later := rig.committedFact(t, issue, "comment.created", "", from)
	rig.awaitPublished(t, later)
	frames := rig.framesBeforeMarker(t, next)
	if copies := factCopies(t, frames, held); len(copies) != 0 {
		t.Errorf("%s received the held comment event %d again after the next publication: %d copies", successor, held.id, len(copies))
	}
	if copies := factCopies(t, frames, later); len(copies) != 1 {
		t.Errorf("%s received %d copies of the later comment event %d, want one", successor, len(copies), later.id)
	}
	rig.requireNoFactCopy(t, above, held, later)
}

func TestDispatchSkipsAnUnprovenArchitectWhileTheProjectRequiresProof(t *testing.T) {
	t.Parallel()
	rig := newArchitectRig(t, "ALPHA")
	issue := rig.newIssue(t, "ALPHA", "Issue in a project that requires proof", map[string]any{"spec": architectSpec}).Key
	const unproven, proven = "ses_unproven_architect", "ses_proven_architect"
	rig.publishRoleHolders(t, issue, map[string]any{
		"role": "architect", "session": unproven, "claim": legionclaim.RoleToken("alpha", issue, "architect"), "works_step": true,
	})
	if tag, err := rig.database.Pool.Exec(t.Context(), `update projects set proven_sessions = true where key = 'ALPHA'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("require proven sessions in ALPHA: %v (%d rows)", err, tag.RowsAffected())
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into issue_role_session_holders (issue_key, role, session, daemon_proven)
		values ($1, 'architect', $2, true)
	`, issue, proven); err != nil {
		t.Fatalf("record the daemon's proven publication of %s: %v", proven, err)
	}
	skipped := rig.agentSession(t, unproven, rig.listener.personToken(unproven, "ALPHA"))
	eligible := rig.agentSession(t, proven, rig.listener.personToken(proven, "ALPHA"))

	from := rig.lastEventID(t)
	rig.personComments(t, issue, "Which architect answers for this passage?")
	fact := rig.committedFact(t, issue, "comment.created", "", from)
	rig.awaitPublished(t, fact)
	rig.requireOneFactCopy(t, eligible, fact)
	rig.requireNoFactCopy(t, skipped, fact)
}

func TestAParentArchitectHearsAPrivateChildOnlyWhenItsTokenNamesTheChildsProject(t *testing.T) {
	t.Parallel()
	rig := newArchitectRig(t, "ALPHA", "PRIV")
	limitedParent := rig.newIssue(t, "ALPHA", "Parent whose architect names one project", nil).Key
	allowedParent := rig.newIssue(t, "ALPHA", "Parent whose architect names both projects", nil).Key
	limitedChild := rig.newIssue(t, "PRIV", "Private child of the first parent", map[string]any{"parent": limitedParent}).Key
	allowedChild := rig.newIssue(t, "PRIV", "Private child of the second parent", map[string]any{"parent": allowedParent}).Key
	if result, err := rig.database.Pool.Exec(t.Context(), `update projects set owner = $1, visibility = 'private' where key = 'PRIV'`, rigHuman); err != nil || result.RowsAffected() != 1 {
		t.Fatalf("make the children's project private in Dispatch: %v (%v)", result, err)
	}
	rig.listener.makePrivate(t, "PRIV")
	rig.publishRoleHolders(t, limitedParent, architectOf(privIntruder))
	rig.publishRoleHolders(t, allowedParent, architectOf(privOwner))
	limited := rig.agentSession(t, privIntruder, rig.listener.namedToken(privIntruder, "ALPHA"))
	allowed := rig.agentSession(t, privOwner, rig.listener.personToken(privOwner, "ALPHA", "PRIV"))

	from := rig.lastEventID(t)
	rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+allowedChild, map[string]any{"status": "in_progress"}, http.StatusOK)
	shown := rig.committedFact(t, allowedParent, "child.status", allowedChild, from)
	rig.awaitPublished(t, shown)

	if delivered, ok := rig.requireOneFactCopy(t, allowed, shown); ok {
		requireChildFact(t, delivered, allowedChild, "in_progress")
		t.Logf("the authorized architect received the control private child event %d once", shown.id)
	}

	from = rig.lastEventID(t)
	rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+limitedChild, map[string]any{"status": "in_progress"}, http.StatusOK)
	hidden := rig.committedFact(t, limitedParent, "child.status", limitedChild, from)
	type publication struct {
		published    bool
		owed         []string
		destinations []string
		attempts     int
	}
	state := testwait.Until(t, "the outbox to settle the ordinary destinations of the private child fact", func() (publication, bool) {
		var row publication
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select published_at is not null, owed_keys, published_destinations, attempt_count from events where id = $1
		`, hidden.id).Scan(&row.published, &row.owed, &row.destinations, &row.attempts); err != nil {
			t.Fatalf("read publication of event %d: %v", hidden.id, err)
		}
		return row, row.published || slices.Equal(row.owed, []string{model.OwedIssueArchitect})
	})
	t.Logf("private child event %d before takeover: published=%t owed=%v destinations=%v", hidden.id, state.published, state.owed, state.destinations)
	wantTopics := []string{"notifications.dispatch.issue." + limitedParent + ".child.status",
		"notifications.dispatch.issue.ALPHA." + limitedParent + ".child.status"}
	if state.published || !slices.Equal(state.owed, []string{model.OwedIssueArchitect}) ||
		!slices.Equal(state.destinations, wantTopics) || state.attempts != 0 {
		t.Errorf("event %d must still owe the parent architect after publishing only to the ordinary destinations: %+v", hidden.id, state)
	}
	rig.requireNoFactCopy(t, allowed, hidden)
	for _, frame := range rig.framesBeforeMarker(t, limited) {
		if len(factCopies(t, []relayedFrame{frame}, hidden)) > 0 || strings.Contains(frame.item.Payload, limitedChild) {
			t.Errorf("the architect whose token names ALPHA alone received private child data: %s", frame.item.Payload)
		}
	}

	rig.publishRoleHolders(t, limitedParent, architectOf(privOwner))
	rig.awaitPublished(t, hidden)
	if delivered, ok := rig.requireOneFactCopy(t, allowed, hidden); ok {
		requireChildFact(t, delivered, limitedChild, "in_progress")
		t.Logf("the eligible successor received original private child event %d once, created %s", hidden.id, delivered.CreatedAt)
	}

	from = rig.lastEventID(t)
	rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+limitedChild, map[string]any{"parent": nil}, http.StatusOK)
	later := rig.committedFact(t, limitedParent, "child.removed", limitedChild, from)
	rig.awaitPublished(t, later)
	frames := rig.framesBeforeMarker(t, allowed)
	if copies := factCopies(t, frames, later); len(copies) != 1 {
		t.Errorf("the eligible successor received %d copies of later private child event %d, want one", len(copies), later.id)
	} else {
		t.Logf("the eligible successor received later private child event %d once", later.id)
	}
	if copies := factCopies(t, frames, hidden); len(copies) != 0 {
		t.Errorf("the eligible successor received %d repeat copies of original private child event %d, want none", len(copies), hidden.id)
	}
	rig.requireNoFactCopy(t, limited, hidden, later)
}

const (
	rigMachineID         = "test-machine"
	rigHuman             = "alice"
	rigUserHeader        = identity.UserHeader
	rigAgentToken        = "agent-token"
	rigDeliveryMode      = "steer"
	dispatchRigAgentWait = 200 * time.Millisecond
	rigTakeoverWindow    = time.Millisecond
)

var rigClockSteps = []time.Duration{roleHolderReadTimeout}

type dispatchRig struct {
	warm         *listenerDeps
	cold         *listenerDeps
	dispatch     http.Handler
	database     *dispatchstore.Store
	deliveryLog  *cmdtest.LockedBuffer
	clock        *clocktest.Fake
	sessionClock *clocktest.Fake
}

type rigClock struct {
	fake *clocktest.Fake
	cold bool
}

func newDispatchRig(t *testing.T) *dispatchRig {
	t.Helper()
	return newDispatchRigOn(t, rigClock{})
}

func newDispatchRigOn(t *testing.T, clocked rigClock) *dispatchRig {
	t.Helper()
	warm, cold, sessionClock := stillRouteListeners(t)
	deliveryLog := startListenerDelivery(t, warm)
	var dispatchClock clock.Clock
	if clocked.fake != nil {
		dispatchClock = clocked.fake
		if clocked.cold {
			cold.clock = clocked.fake
		}
	}

	mux := http.NewServeMux()
	registerV1Routes(mux, cold, rigMachineID, listenerRigLogger(t, "cold listener"))
	routes, tokenFile := dispatchsListener(t, cold, mux)
	listener := httptest.NewServer(routes)
	t.Cleanup(listener.Close)

	rig := &dispatchRig{warm: warm, cold: cold, database: migratedDispatchDatabase(t), deliveryLog: deliveryLog, clock: clocked.fake, sessionClock: sessionClock}
	rig.dispatch = queueingDispatchMux(t, rig.database, listener.URL, warm.client, dispatchClock, func(input *dispatchapi.DepsInput) {
		presentAccountToken(input, tokenFile)
		if clocked.fake != nil {
			input.ListenerTakeoverWindow = rigTakeoverWindow
		}
	})
	return rig
}

func stillRouteListeners(t *testing.T) (warm, cold *listenerDeps, sessionClock *clocktest.Fake) {
	t.Helper()
	sessionClock = clocktest.New(time.Now())
	acknowledgements := clocktest.New(time.Now())
	warm, cold = trailingListenersOn(t, sessionClock, []bus.ConnectOption{bus.WithPublishAcknowledgementClock(acknowledgements)})
	onStillClock(warm, sessionClock)
	onStillClock(cold, sessionClock)
	return warm, cold, sessionClock
}

func listenerRigLogger(t *testing.T, name string) *logging.Logger {
	t.Helper()
	logger, _ := listenerRigLog(t, name)
	return logger
}

func listenerRigLog(t *testing.T, name string) (*logging.Logger, *cmdtest.LockedBuffer) {
	t.Helper()
	lines := &cmdtest.LockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s log:\n%s", name, lines.String())
		}
	})
	return logging.NewWithWriter("test", lines), lines
}

func startListenerDelivery(t *testing.T, d *listenerDeps, configureRelay ...func(*sessionRelays)) *cmdtest.LockedBuffer {
	t.Helper()
	dedupeCache := dedupe.New[bus.MsgKey](10 * time.Minute)
	attemptCache := dedupe.New[bus.MsgKey](5 * time.Minute)
	t.Cleanup(dedupeCache.Stop)
	t.Cleanup(attemptCache.Stop)
	met := metrics.New()
	logger, logs := listenerRigLog(t, "delivery listener")
	config := listenerDeliveryHandlerConfig{
		client:                 d.client,
		forwardRole:            startRoleForward(d.client, clock.Real()),
		registry:               d.registry,
		sessions:               d.sessions,
		machineID:              rigMachineID,
		dedupeCache:            dedupeCache,
		attemptCache:           attemptCache,
		logger:                 logger,
		messagesReceived:       met.NewCounter("rig_messages_received", "test"),
		messagesDelivered:      met.NewCounter("rig_messages_delivered", "test"),
		messagesNAKed:          met.NewCounter("rig_messages_naked", "test"),
		deliveryDuration:       met.NewHistogram("rig_delivery_duration", "test", metrics.DefaultBuckets),
		unplaceableRetryWindow: dispatchRigAgentWait,
		deferredUnplaceable:    newUnplaceableDeferrals(dispatchRigAgentWait),
		roleKeepDrains:         newRoleKeepGuards(),
		followedWakes:          &followedWakeMemo{},
		clock:                  d.delivery.clock,
		now:                    time.Now,
		publishDeadLetter:      d.client.PublishStoredAs,
		publishExpiryNotice:    d.client.PublishKeptCopyExpiry,
		keepPublish:            d.client.PublishStoredAckKeptFor,
		consumerGrant:          &consumerGrantAnswer{},
	}
	config = wireTestRoleForwarder(t, config)
	delivery, err := connectSessionDelivery([]string{testnats.URL(t)},
		inactiveThresholdFor(d.sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval), d.client, config.logger, heldClient(t)...)
	if err != nil {
		t.Fatalf("the session-consumer connection did not open: %v", err)
	}
	t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(t, delivery)
	delivery.clock = d.clock
	config.consumerGrant.set(delivery.holdsConsumerGrant)
	relays, err := startSessionRelays(delivery, config, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	for _, configure := range configureRelay {
		configure(relays)
	}
	relays.setOwned(true)
	d.consumers = delivery
	durable := "listener-dispatch-" + id.New()
	subscription, err := startListenerSubscription(t.Context(), d.client, durable, jetStreamDeliveryHandler(config), nil)
	if err != nil {
		t.Fatalf("bind the listener's durable consumer: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	d.consumer = durable
	return logs
}

func migratedDispatchDatabase(t *testing.T) *dispatchstore.Store {
	t.Helper()
	ctx := context.Background()
	database := dispatchstoretest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	if err := people.Record(ctx, rigHuman); err != nil {
		t.Fatalf("record %s as having signed in: %v", rigHuman, err)
	}
	return database
}

func queueingDispatchMux(
	t *testing.T, database *dispatchstore.Store, envoyURL string, publisher *bus.Client, clk clock.Clock, configure func(*dispatchapi.DepsInput),
) http.Handler {
	t.Helper()
	mux, broker, background := dispatchMux(t, database, envoyURL, publisher, clk, configure)
	relayIntentsBeside(t, database, broker, background)
	return mux
}

func dispatchMux(
	t *testing.T, database *dispatchstore.Store, envoyURL string, publisher *bus.Client, clk clock.Clock, configure func(*dispatchapi.DepsInput),
) (http.Handler, *events.Broker, dispatchapi.Background) {
	t.Helper()
	tokens, err := auth.ParseSharedAgentTokens(rigAgentToken)
	if err != nil {
		t.Fatalf("parse the shared agent token: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	broker := events.NewBroker()
	caller := identity.HeaderIdentity{People: people}
	documents := docs.New(docs.Deps{
		Store:    database,
		Events:   broker,
		Identity: caller,
		Origins:  text.NewOrigins("https://dispatch.example"),
		Settle:   20 * time.Millisecond,
	})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	input := dispatchapi.DepsInput{
		Store:       database,
		Identity:    caller,
		AgentTokens: tokens,
		ServerURL:   "https://dispatch.example",
		EnvoyURL:    envoyURL,
		Docs:        documents,
		Events:      broker,
		Clock:       clk,
	}
	if publisher != nil {
		input.AgentPublisher = publisher
	}
	if configure != nil {
		configure(&input)
	}
	deps, err := dispatchapi.NewDeps(input)
	if err != nil {
		t.Fatalf("new Dispatch API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	background := dispatchapi.Register(mux, t.Context(), deps)
	t.Cleanup(background.Wait)
	return mux, broker, background
}

func relayIntentsBeside(t *testing.T, database *dispatchstore.Store, broker *events.Broker, background dispatchapi.Background) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: database, Broker: broker, Listen: database.Pool.Listener,
			Intents: background.RelayIntent,
		}).Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "Dispatch's relay of delivery intents to stop", stopped)
	})
}

type relayTry struct {
	attempt   rigDelivery
	tries     int
	lastError *string
	claimed   bool
}

func (try relayTry) String() string {
	session, failure, last := "", "", ""
	if try.attempt.SessionID != nil {
		session = *try.attempt.SessionID
	}
	if try.attempt.Error != nil {
		failure = *try.attempt.Error
	}
	if try.lastError != nil {
		last = *try.lastError
	}
	return fmt.Sprintf("attempt %s to %q (error %q, claimed %t), %d tries backed off, the last failing %q",
		try.attempt.State, session, failure, try.claimed, try.tries, last)
}

var (
	messageTry = `
		select d.session_id, d.state, d.error, i.attempt_count, i.last_error, not ` + model.DeliveryClaimFreeRowSQL("d") + `
		from message_deliveries d
		join delivery_intents i on i.post_kind = 'message' and i.post_id = d.message_id and i.attempt = d.attempt
		where d.message_id = $1 and d.attempt = 1`
	mentionTry = `
		select d.session_id, d.state, d.error, i.attempt_count, i.last_error, not ` + model.DeliveryClaimFreeRowSQL("d") + `
		from comment_deliveries d
		join delivery_intents i on i.post_kind = 'comment' and i.post_id = d.comment_id and i.target = d.target and i.attempt = d.attempt
		where d.comment_id = $1 and d.target = $2 and d.attempt = 1`
)

func tried(try relayTry) bool { return try.attempt.State != "pending" || try.tries > 0 }

func settled(try relayTry) bool { return try.attempt.State != "pending" }

func (rig *dispatchRig) awaitTry(t *testing.T, what, query string, done func(relayTry) bool, args ...any) relayTry {
	t.Helper()
	var try relayTry
	testwait.Until(t, what, func() (string, bool) {
		try = relayTry{}
		if err := rig.database.Pool.QueryRow(t.Context(), query, args...).Scan(
			&try.attempt.SessionID, &try.attempt.State, &try.attempt.Error, &try.tries, &try.lastError, &try.claimed,
		); err != nil {
			t.Fatalf("read the first attempt of %v and its delivery intent: %v", args, err)
		}
		if done(try) {
			return try.String(), true
		}
		return try.String() + "; " + rig.step(), false
	})
	return try
}

func (rig *dispatchRig) step() string {
	if rig.clock == nil {
		return "the rig runs on the real clock"
	}
	armed, moved := rig.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return time.Time{}, false
		}
		return armed[0], slices.Contains(rigClockSteps, armed[0].Sub(now))
	})
	return fmt.Sprintf("the rig's clock armed %v, moved %t, now at %s", armed, moved, rig.clock.Now())
}

type rigSession struct {
	id      string
	title   string
	standIn *sessionStandIn
}

func (rig *dispatchRig) registerSession(t *testing.T, sessionID, title string) *rigSession {
	t.Helper()
	standIn := startSessionStandIn(t, testnats.URL(t), sessionID, answerDone)
	body, err := json.Marshal(map[string]any{
		"session_id":      sessionID,
		"self_subscribed": true,
		"topics":          []string{},
		"title":           title,
		"dir":             "/test/" + sessionID,
		"capabilities":    []string{"aside", "btw", "steer"},
		"delivery":        map[string]any{"consumer": true, "epoch": "rig-" + id.New()},
	})
	if err != nil {
		t.Fatalf("marshal %s's registration: %v", sessionID, err)
	}
	recorder := httptest.NewRecorder()
	subscribeHandler(rig.warm, rigMachineID, listenerRigLogger(t, "warm listener")).
		ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", bytes.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("register %s: status %d %s", sessionID, recorder.Code, recorder.Body.String())
	}
	var answer struct {
		Delivery *struct {
			Mode string `json:"mode"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %s's registration answer %s: %v", sessionID, recorder.Body.String(), err)
	}
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("%s registered on delivery %s, want the consumer's: nothing would reach its stand-in", sessionID, recorder.Body.String())
	}
	if _, err := rig.cold.sessions.Get(sessionID); err == nil {
		t.Fatalf("the listener Dispatch asks already holds %s, so its read-through is not under test",
			sessionID)
	}
	return &rigSession{id: sessionID, title: title, standIn: standIn}
}

func (rig *dispatchRig) endSession(t *testing.T, sessionID string) {
	t.Helper()
	if err := rig.warm.sessions.Delete(context.Background(), sessionID); err != nil {
		t.Fatalf("end %s: %v", sessionID, err)
	}
}

func (s *rigSession) awaitFrame(t *testing.T) string {
	t.Helper()
	frame := testwait.Receive(t, "a frame to reach "+s.id+"'s own consumer", s.standIn.frames)
	return string(frame.msg.Data)
}

func (rig *dispatchRig) stored(t *testing.T, subject string) []bus.StoredMessage {
	t.Helper()
	stored, err := readStored(testwait.Context(t), rig.warm.client, subject)
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	return stored
}

func (rig *dispatchRig) storedWith(t *testing.T, subject, text string) int {
	t.Helper()
	carrying := 0
	for _, message := range rig.stored(t, subject) {
		if bytes.Contains(message.Data, []byte(text)) {
			carrying++
		}
	}
	return carrying
}

func (rig *dispatchRig) nothingStoredFor(t *testing.T, s *rigSession) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(s.id)
	if stored := rig.stored(t, subject); len(stored) != 0 {
		t.Fatalf("the stream holds %d copies on %s, the first %s, want nothing: %s would be relayed it",
			len(stored), subject, stored[0].Data, s.id)
	}
}

func (rig *dispatchRig) nothingRelayedTo(t *testing.T, s *rigSession) {
	t.Helper()
	if frames := rig.relayedBeforeMarker(t, s, "relay-marker-"); len(frames) != 0 {
		frame := frames[0]
		t.Fatalf("%s's stand-in received %s (event %s, topic %s) before the marker stored after the answer, want nothing: %s was relayed a copy",
			s.id, frame.msg.Data, frame.item.EventID, frame.item.Topic, s.id)
	}
}

func (rig *dispatchRig) relayedBeforeMarker(t *testing.T, s *rigSession, prefix string) []relayedFrame {
	t.Helper()
	marker := rig.storeMarker(t, s, prefix)
	var frames []relayedFrame
	for {
		frame := testwait.Receive(t, fmt.Sprintf("the marker stored on %s to reach %s's stand-in", marker.Topic, s.id), s.standIn.frames)
		if frame.item.EventID == marker.EventID {
			return frames
		}
		frames = append(frames, frame)
	}
}

func (rig *dispatchRig) storeMarker(t *testing.T, s *rigSession, prefix string) contracts.Envelope {
	t.Helper()
	subject := contracts.LegacyAgentSubject(s.id)
	marker := listenerTestEnvelope(subject, prefix+id.New())
	if _, err := rig.warm.client.JS().Publish(subject, marshalListenerEnvelope(t, marker), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the marker on %s: %v", subject, err)
	}
	return marker
}

func (rig *dispatchRig) asHuman(
	t *testing.T, method, target string, body any,
) *httptest.ResponseRecorder {
	t.Helper()
	return rig.request(t, method, target, body, rigUserHeader, rigHuman)
}

func (rig *dispatchRig) asHumanMovingClock(
	t *testing.T, method, target string, body any,
) *httptest.ResponseRecorder {
	t.Helper()
	if rig.clock == nil {
		return rig.asHuman(t, method, target, body)
	}
	answered := serveOnItsOwn(rig.dispatch, dispatchRequest(t, method, target, body, rigUserHeader, rigHuman).WithContext(t.Context()))
	var recorder *httptest.ResponseRecorder
	testwait.Until(t, fmt.Sprintf("Dispatch's answer to %s %s, the rig's clock moved past each bound and pause it waits out", method, target),
		func() (string, bool) {
			select {
			case recorder = <-answered:
				return "Dispatch answered", true
			default:
			}
			return rig.step(), false
		})
	return recorder
}

func (rig *dispatchRig) asSession(
	t *testing.T, method, target string, body any,
) *httptest.ResponseRecorder {
	t.Helper()
	return rig.request(t, method, target, body, "Authorization", "Bearer "+rigAgentToken)
}

func (rig *dispatchRig) asSessionKeyed(t *testing.T, method, target, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := dispatchRequest(t, method, target, body, "Authorization", "Bearer "+rigAgentToken)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	recorder := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(recorder, request)
	return recorder
}

func (rig *dispatchRig) request(
	t *testing.T, method, target string, body any, header, value string,
) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(recorder, dispatchRequest(t, method, target, body, header, value))
	return recorder
}

func dispatchRequest(t *testing.T, method, target string, body any, header, value string) *http.Request {
	t.Helper()
	var data []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the %s %s body: %v", method, target, err)
		}
		data = encoded
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(header, value)
	return request
}

func (rig *dispatchRig) issueKey(t *testing.T, title string) string {
	t.Helper()
	project := rig.asHuman(t, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	})
	if project.Code != http.StatusCreated && project.Code != http.StatusConflict {
		t.Fatalf("create the project: status=%d body=%s", project.Code, project.Body.String())
	}
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": title,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return decodeRigBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

func (rig *dispatchRig) broadcastRows(t *testing.T) int {
	t.Helper()
	var rows int
	count := `select count(*) from broadcasts`
	if err := rig.database.Pool.QueryRow(context.Background(), count).Scan(&rows); err != nil {
		t.Fatalf("count the broadcasts: %v", err)
	}
	return rows
}

func decodeRigBody[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	return value
}

type rigDelivery struct {
	Target    string  `json:"target"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
	State     string  `json:"state"`
	Error     *string `json:"error"`
}

type rigComment struct {
	ID         string        `json:"id"`
	Deliveries []rigDelivery `json:"deliveries"`
}

type rigBroadcast struct {
	ID         string `json:"id"`
	Recipients []struct {
		SessionID string `json:"session_id"`
		Message   struct {
			Deliveries []rigDelivery `json:"deliveries"`
		} `json:"message"`
	} `json:"recipients"`
	Excluded []struct {
		SessionID string `json:"session_id"`
		Reason    string `json:"reason"`
	} `json:"excluded"`
}

func (rig *dispatchRig) awaitBroadcastDeliveries(t *testing.T, broadcastID string) {
	t.Helper()
	testwait.Until(t, "every recipient of broadcast "+broadcastID+" to have a settled attempt", func() (string, bool) {
		read := rig.asHuman(t, http.MethodGet, "/api/v1/broadcasts/"+broadcastID, nil)
		if read.Code != http.StatusOK {
			t.Fatalf("read the broadcast: status=%d body=%s", read.Code, read.Body.String())
		}
		stored := decodeRigBody[rigBroadcast](t, read)
		settled := len(stored.Recipients) > 0
		for _, recipient := range stored.Recipients {
			if len(recipient.Message.Deliveries) == 0 ||
				recipient.Message.Deliveries[0].State == "pending" {
				settled = false
			}
		}
		return fmt.Sprintf("recipients %#v", stored.Recipients), settled
	})
}

type rigFailure struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func (rig *dispatchRig) mention(t *testing.T, issueKey, sessionID, body string, done func(relayTry) bool) relayTry {
	t.Helper()
	created := rig.asHumanMovingClock(t, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":     body,
		"delivery": rigDeliveryMode,
		"mentions": []map[string]any{{"target": "session:" + sessionID}},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("comment mentioning %s: status=%d body=%s",
			sessionID, created.Code, created.Body.String())
	}
	comment := decodeRigBody[rigComment](t, created)
	return rig.awaitTry(t, "the relay's try of the mention of "+sessionID, mentionTry, done, comment.ID, "session:"+sessionID)
}

func TestDispatchMentionResolvesASessionTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	planner := rig.registerSession(t, "ses_planner", "Planner")
	key := rig.issueKey(t, "A mention while the cache refills")

	attempt := rig.mention(t, key, planner.id, "Please take this one.", settled).attempt
	if attempt.State != "sent" || attempt.Error != nil ||
		attempt.SessionID == nil || *attempt.SessionID != planner.id {
		t.Fatalf("the mention's attempt = %#v, want it sent to %s with no failure", attempt, planner.id)
	}
	if frame := planner.awaitFrame(t); !strings.Contains(frame, "Please take this one.") {
		t.Fatalf("the frame %s received = %q, want the comment's body", planner.id, frame)
	}
}

func TestDispatchBroadcastResolvesSessionsTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	planner := rig.registerSession(t, "ses_planner", "Planner")
	tester := rig.registerSession(t, "ses_tester", "Tester")

	response := rig.asHuman(t, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body":        "Stand down and report status.",
		"delivery":    rigDeliveryMode,
		"session_ids": []string{planner.id, tester.id},
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("broadcast to two sessions the cache has not refilled: status=%d body=%s",
			response.Code, response.Body.String())
	}
	created := decodeRigBody[rigBroadcast](t, response)
	if len(created.Recipients) != 2 || len(created.Excluded) != 0 {
		t.Fatalf("the broadcast = %#v, want both sessions as recipients and nothing excluded", created)
	}
	recipients := map[string]bool{}
	for _, recipient := range created.Recipients {
		recipients[recipient.SessionID] = true
	}
	if !recipients[planner.id] || !recipients[tester.id] {
		t.Fatalf("recipients = %#v, want %s and %s", created.Recipients, planner.id, tester.id)
	}
	for _, live := range []*rigSession{planner, tester} {
		if frame := live.awaitFrame(t); !strings.Contains(frame, "Stand down and report status.") {
			t.Fatalf("the frame %s received = %q, want the broadcast's body", live.id, frame)
		}
	}
	rig.awaitBroadcastDeliveries(t, created.ID)
}

func TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	rig := newDispatchRigOn(t, rigClock{fake: clocktest.New(time.Now()), cold: true})
	planner := rig.registerSession(t, "ses_planner", "Planner")
	tester := rig.registerSession(t, "ses_tester", "Tester")
	key := rig.issueKey(t, "A mention while the bucket cannot be read")
	stallSessionReads(t, rig.cold.consumers, rig.cold.sessions)

	response := rig.asHumanMovingClock(t, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body":        "Stand down and report status.",
		"delivery":    rigDeliveryMode,
		"session_ids": []string{planner.id, tester.id},
	})
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("broadcast while the session bucket cannot be read: status=%d body=%s, want 503",
			response.Code, response.Body.String())
	}
	if failure := decodeRigBody[rigFailure](t, response); failure.Code != "ENVOY_UNAVAILABLE" {
		t.Fatalf("the refusal = %#v, want ENVOY_UNAVAILABLE", failure)
	}
	if rows := rig.broadcastRows(t); rows != 0 {
		t.Fatalf("%d broadcasts were written, want none: a send whose reads did not answer commits nothing",
			rows)
	}
	rig.nothingStoredFor(t, planner)
	rig.nothingStoredFor(t, tester)
	rig.nothingRelayedTo(t, planner)
	rig.nothingRelayedTo(t, tester)

	try := rig.mention(t, key, planner.id, "Please take this one.", tried)
	if try.attempt.State != "pending" || try.attempt.Error != nil || try.tries < 1 || try.lastError == nil {
		t.Fatalf("the mention's first try: %s; want its attempt pending, no error on it, and the try backed off with a recorded cause", try)
	}
	if strings.HasPrefix(*try.lastError, contracts.NoLiveSession+" ") {
		t.Fatalf("the mention's try recorded %q, which Dispatch and the dashboard read as a session that has ended",
			*try.lastError)
	}
}

func TestDispatchRefusesAClaimTakeoverWhileTheCacheRefills(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	holder := rig.registerSession(t, "ses_holder", "Implementer")
	contender := rig.registerSession(t, "ses_contender", "Second agent")
	working := rig.issueKey(t, "Work a refilling cache must not hand over")

	if claimed := rig.claim(t, working, holder); claimed.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status=%d body=%s",
			holder.id, working, claimed.Code, claimed.Body.String())
	}

	contested := rig.claim(t, working, contender)
	if contested.Code != http.StatusConflict {
		t.Fatalf("a takeover from a holder the cache has not refilled: status=%d body=%s, want 409",
			contested.Code, contested.Body.String())
	}
	refusal := decodeRigBody[rigFailure](t, contested)
	if refusal.Code != "ISSUE_CLAIMED" ||
		!strings.Contains(refusal.Error, holder.id) || !strings.Contains(refusal.Error, holder.title) {
		t.Fatalf("the refusal = %#v, want ISSUE_CLAIMED naming %s and the title its record carries",
			refusal, holder.id)
	}

	ended := rig.registerSession(t, "ses_ended", "Agent that stopped")
	abandoned := rig.issueKey(t, "Work a session that stopped leaves behind")
	if claimed := rig.claim(t, abandoned, ended); claimed.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status=%d body=%s",
			ended.id, abandoned, claimed.Code, claimed.Body.String())
	}
	rig.endSession(t, ended.id)

	takeover := rig.claim(t, abandoned, contender)
	if takeover.Code != http.StatusOK {
		t.Fatalf("a takeover from a holder the bucket has lost: status=%d body=%s, want it granted",
			takeover.Code, takeover.Body.String())
	}
	took := decodeRigBody[struct {
		Claim *struct {
			Actor struct {
				ID string `json:"id"`
			} `json:"actor"`
		} `json:"claim"`
	}](t, takeover)
	if took.Claim == nil || took.Claim.Actor.ID != contender.id {
		t.Fatalf("%s now holds %s: %#v", contender.id, abandoned, took.Claim)
	}
}

func (rig *dispatchRig) claim(
	t *testing.T, key string, live *rigSession,
) *httptest.ResponseRecorder {
	t.Helper()
	return rig.asSession(t, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": map[string]any{
			"kind":   "session",
			"id":     live.id,
			"origin": map[string]any{"session_title": live.title},
		},
	})
}

func recordsFor(records []deliveryRecord, sessionID string) []deliveryRecord {
	var found []deliveryRecord
	for _, record := range records {
		if record.SessionID == sessionID {
			found = append(found, record)
		}
	}
	return found
}

func (rig *dispatchRig) agentWakesStored(t *testing.T, sessionID string) []bus.StoredMessage {
	t.Helper()
	var reports []bus.StoredMessage
	for _, message := range rig.stored(t, bus.LegionWakeTopic) {
		if wakeNamed(wakeReportIn(t, &natsgo.Msg{Data: message.Data}), wakeKindAgent, sessionID) {
			reports = append(reports, message)
		}
	}
	return reports
}

func TestDispatchQueuesATargetedMessageForASessionNoStoreHolds(t *testing.T) {
	t.Parallel()
	rig := newDispatchRigOn(t, rigClock{fake: clocktest.New(time.Now())})

	for _, tc := range []struct {
		session string
		row     bool
	}{
		{session: "ses_unknown", row: false},
		{session: "ses_released", row: true},
	} {
		subject := contracts.LegacyAgentSubject(tc.session)
		if tc.row {
			if _, err := rig.warm.registry.Upsert(store.Interest{SessionID: tc.session, MachineID: rigMachineID}, []string{subject}); err != nil {
				t.Fatalf("register %s's interest naming this listener: %v", tc.session, err)
			}
		}

		response := rig.asHumanMovingClock(t, http.MethodPost, "/api/v1/agents/"+tc.session+"/messages", map[string]any{
			"body": "Pick the release back up.", "delivery": rigDeliveryMode,
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("message %s: status=%d body=%s", tc.session, response.Code, response.Body.String())
		}
		message := decodeRigBody[struct {
			ID string `json:"id"`
		}](t, response)
		attempt := rig.awaitTry(t, "the relay to settle the message to "+tc.session, messageTry, settled, message.ID)
		if got := attempt.attempt; got.State != "queued" || got.Error != nil || got.SessionID == nil || *got.SessionID != tc.session {
			t.Fatalf("the message's attempt: %s; want it queued for %s with no failure", attempt, tc.session)
		}

		stored, err := rig.warm.client.JS().GetLastMsg(bus.Stream, subject)
		if err != nil {
			t.Fatalf("read the copy stored on %s: %v", subject, err)
		}
		var queued contracts.Envelope
		if err := json.Unmarshal(stored.Data, &queued); err != nil {
			t.Fatalf("decode the stored copy %s: %v", stored.Data, err)
		}
		if queued.Topic != subject || queued.Source != "dispatch" ||
			queued.DedupeKey != contracts.AgentSendDedupeKey(tc.session, message.ID+":"+rigDeliveryMode) ||
			queued.PayloadSummary != "Pick the release back up." || !strings.Contains(queued.Payload, message.ID) {
			t.Fatalf("the stored copy = %#v, want message %s from dispatch under its send's key, its frame as payload", queued, message.ID)
		}

		testwait.Eventually(t, "the listener to report the wake of "+tc.session, func() bool {
			return len(recordsFor(deliveryRecords(t, rig.deliveryLog.String(), "listener agent wake reported"), tc.session)) > 0
		})
		ctx := testwait.Context(t)
		testwait.Until(t, "the listener's durable to acknowledge the copy queued for "+tc.session, func() (string, bool) {
			info, err := rig.warm.client.JS().ConsumerInfo(bus.Stream, rig.warm.consumer, natsgo.Context(ctx))
			if err != nil {
				return "consumer info: " + err.Error(), false
			}
			return fmt.Sprintf("ack floor %d, the copy at %d", info.AckFloor.Stream, stored.Sequence), info.AckFloor.Stream >= stored.Sequence
		})
		logs := rig.deliveryLog.String()
		if reports := recordsFor(deliveryRecords(t, logs, "listener agent wake reported"), tc.session); len(reports) != 1 ||
			reports[0].Level != "INFO" || reports[0].EventID != queued.EventID || reports[0].Topic != subject {
			t.Fatalf("want one INFO wake line for the queued copy %s on %s, got %#v:\n%s", queued.EventID, subject, reports, logs)
		}
		requireEventLines(t, "the listener's delivery log", logs, queued.EventID, aloneEventLines...)
		wakes := rig.agentWakesStored(t, tc.session)
		if len(wakes) != 1 {
			t.Fatalf("%d agent wake reports for %s, want one:\n%s", len(wakes), tc.session, logs)
		}
		if waited := wakes[0].Time.Sub(stored.Time); waited < dispatchRigAgentWait {
			t.Errorf("the wake of %s was stored %s after the copy was, want at least the agent wait of %s: the copy waits once first",
				tc.session, waited, dispatchRigAgentWait)
		}

		returned := rig.registerSession(t, tc.session, "Released planner")
		var handed contracts.Envelope
		if frame := returned.awaitFrame(t); json.Unmarshal([]byte(frame), &handed) != nil || handed.EventID != queued.EventID {
			t.Fatalf("the session %s that came back was handed %q, want the queued copy %s", tc.session, frame, queued.EventID)
		}
	}
}

func TestSharedListenerProjectsAnUnprovenLegacyReply(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	limited := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	allowed := startSessionStandIn(t, rig.url, privOwner, answerDone)
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "comment.created")
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "ALPHA"), privIntruder, subject), http.StatusOK, "one-project subscription")
	requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "ALPHA", "PRIV"), privOwner, subject), http.StatusOK, "subscription with both projects")
	const commentBody = "This reply stays visible."
	const oldQuote = "triage"
	event := issueEvent("ALPHA", "comment.created", model.CommentEventPayload{Comment: model.Comment{
		ID: commentID, Author: payloadPerson, Body: commentBody,
		ReplyBlock: &model.ReplyBlock{
			Node: "comment/00000000-0000-4000-8000-000000000001#b2", BlockID: "b2",
			Text: "- PRIV-2 moved from `triage` to `done` (`include_children`)", Quote: new(oldQuote),
		},
	}})
	if _, err := rig.harness.client.JS().Publish(subject, routed(t, event, subject, "")); err != nil {
		t.Fatal(err)
	}
	check := func(frame relayedFrame, authorized bool) {
		t.Helper()
		var read struct{ Payload model.CommentEventPayload }
		if err := json.Unmarshal([]byte(frame.item.Payload), &read); err != nil {
			t.Fatal(err)
		}
		got := read.Payload
		if got.Body != commentBody || got.ReplyBlock == nil ||
			strings.Contains(got.ReplyBlock.Text, "PRIV-2") != authorized ||
			(got.ReplyBlock.Quote != nil && *got.ReplyBlock.Quote == oldQuote) != authorized {
			t.Errorf("both-projects reader %t: %s", authorized, frame.item.Payload)
		}
	}
	check(testwait.Receive(t, "legacy quote for the authorized session", allowed.frames), true)
	check(testwait.Receive(t, "legacy frame for the one-project session", limited.frames), false)
}
