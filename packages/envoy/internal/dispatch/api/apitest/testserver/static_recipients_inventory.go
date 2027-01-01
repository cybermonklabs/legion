//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/recipients/recipientstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type AtCommitCase struct {
	World     *AtCommitWorld
	Writes    []apitest.AtCommitWrite
	ByDesign  string
	AfterRows func(t *testing.T)
}

// No outbox runs unless a driver starts one; waits read the database without starting a relay.
type AtCommitWorld struct {
	Handler  http.Handler
	Database *store.Store
	Deps     core.Deps
	Served   *api.ServerForTest
}

func (w *AtCommitWorld) Send(t *testing.T, method, target string, body map[string]any, actor string) *httptest.ResponseRecorder {
	t.Helper()
	if strings.HasPrefix(actor, "session-") || actor == apitest.AtCommitDelivered || actor == apitest.AtCommitRefused {
		if body == nil {
			body = map[string]any{}
		}
		body["actor"] = apitest.AnswersActor(actor)
		return apitest.SessionRequest(t, w.Handler, method, target, body)
	}
	if body == nil {
		return apitest.DispatchRequest(t, w.Handler, method, target, nil, actor)
	}
	return apitest.DispatchRequest(t, w.Handler, method, target, body, actor)
}

func (w *AtCommitWorld) Must(t *testing.T, method, target string, body map[string]any, actor string) *httptest.ResponseRecorder {
	t.Helper()
	response := w.Send(t, method, target, body, actor)
	if response.Code < 200 || response.Code > 299 {
		t.Fatalf("%s %s as %s: status=%d body=%s", method, target, actor, response.Code, response.Body.String())
	}
	return response
}

func (w *AtCommitWorld) id(t *testing.T, method, target string, body map[string]any, actor string) string {
	t.Helper()
	id := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, w.Must(t, method, target, body, actor)).ID
	if id == "" {
		t.Fatalf("%s %s as %s answered no id", method, target, actor)
	}
	return id
}

func (w *AtCommitWorld) Issue(t *testing.T) (key, spec string) {
	t.Helper()
	created := apitest.DecodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, w.Must(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "INV", "title": "Where the copies go", "spec": "# Spec\n\nbefore\n",
	}, "alice"))
	if created.Key == "" || created.PrimaryArtifactID == "" {
		t.Fatalf("the issue answered no key or spec: %+v", created)
	}
	return created.Key, created.PrimaryArtifactID
}

func (w *AtCommitWorld) Route(t *testing.T, key, route string) {
	t.Helper()
	w.Must(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"route": route}, "alice")
}

func (w *AtCommitWorld) Claim(t *testing.T, key, session string) {
	t.Helper()
	w.Must(t, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{}, session)
}

func (w *AtCommitWorld) Credit(t *testing.T, key, session string) {
	t.Helper()
	w.Must(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts/spec/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A line " + session + " wrote."}},
		"summary": session + "'s line",
	}, session)
}

func (w *AtCommitWorld) ProjectDocument(t *testing.T, session string) string {
	t.Helper()
	created := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, w.Must(t, http.MethodPost, "/api/v1/projects/INV/artifacts", map[string]any{
		"name": "guide.md", "content": "# Guide\n\nbefore\n",
	}, session))
	if created.Artifact.ID == "" {
		t.Fatal("the project document answered no id")
	}
	return created.Artifact.ID
}

func (w *AtCommitWorld) Comment(t *testing.T, target string, body map[string]any, actor string) string {
	t.Helper()
	return w.id(t, http.MethodPost, target, body, actor)
}

func (w *AtCommitWorld) Ask(t *testing.T, key, actor string) string {
	t.Helper()
	return w.id(t, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": "Should we ship?",
		"options":  []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
	}, actor)
}

func (w *AtCommitWorld) Message(t *testing.T, key string, body map[string]any, actor string) string {
	t.Helper()
	return w.id(t, http.MethodPost, "/api/v1/issues/"+key+"/messages", body, actor)
}

func (w *AtCommitWorld) Leave(t *testing.T, comment, session string) {
	t.Helper()
	w.Must(t, http.MethodDelete, "/api/v1/comments/"+comment+"/followers/"+session, nil, session)
}

func (w *AtCommitWorld) RequestApproval(t *testing.T, spec, requester string) string {
	t.Helper()
	opened := apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, w.Must(t, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{
		"summary": "Approve the spec.",
	}, requester))
	if opened.Ask.ID == "" {
		t.Fatal("the approval request answered no ask")
	}
	return opened.Ask.ID
}

func (w *AtCommitWorld) HandBack(t *testing.T, key, spec, requester string) int64 {
	t.Helper()
	w.Credit(t, key, apitest.AtCommitEditor)
	since := w.Since(t)
	w.Must(t, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{}, requester)
	return w.Written(t, "ask.handed_back", since)
}

func (w *AtCommitWorld) Since(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := w.Database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return id
}

func (w *AtCommitWorld) Written(t *testing.T, eventType string, since int64) int64 {
	t.Helper()
	rows, err := w.Database.Pool.Query(context.Background(),
		`select id from events where id > $1 and type = $2 order by id`, since, eventType)
	if err != nil {
		t.Fatalf("read the %s events after event %d: %v", eventType, since, err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read a %s event: %v", eventType, err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events after event %d: %v", eventType, since, err)
	}
	if len(ids) != 1 {
		t.Fatalf("the write appended %s events %v, want one", eventType, ids)
	}
	return ids[0]
}

func (w *AtCommitWorld) BrokerAppend(t *testing.T, event model.Event) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := w.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the append of a %s: %v", event.Type, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	appended, err := w.Deps.Events.Append(ctx, tx, event)
	if err != nil {
		t.Fatalf("append a %s: %v", event.Type, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the append of a %s: %v", event.Type, err)
	}
	return appended.ID
}

func (w *AtCommitWorld) ActOnComment(t *testing.T, eventType string, create func() string) int64 {
	t.Helper()
	if eventType == "comment.created" {
		since := w.Since(t)
		create()
		return w.Written(t, eventType, since)
	}
	id := create()
	if eventType == "comment.reopened" {
		w.Must(t, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}, "alice")
	}
	since := w.Since(t)
	switch eventType {
	case "comment.edited":
		w.Must(t, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": "Edited."}, "alice")
	case "comment.deleted":
		w.Must(t, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice")
	case "comment.resolved":
		w.Must(t, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}, "alice")
	case "comment.reopened":
		w.Must(t, http.MethodPost, "/api/v1/comments/"+id+"/reopen", map[string]any{}, "alice")
	default:
		t.Fatalf("no act on a comment writes %s", eventType)
	}
	return w.Written(t, eventType, since)
}

func (w *AtCommitWorld) Mention(t *testing.T, target string, body map[string]any, mentioned string, edit bool) int64 {
	t.Helper()
	body["body"] = "Can you look at this?"
	if !edit {
		body["mentions"] = []map[string]any{{"target": mentioned}}
		since := w.Since(t)
		w.Comment(t, target, body, "alice")
		return w.Written(t, "comment.created", since)
	}
	id := w.Comment(t, target, body, "alice")
	since := w.Since(t)
	w.Must(t, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{
		"body": "Can you look at this, " + apitest.MentionLink(mentioned) + "?",
	}, "alice")
	return w.Written(t, "comment.edited", since)
}

func (w *AtCommitWorld) MentionSettled(t *testing.T, comment, target, state string) {
	t.Helper()
	var got string
	if err := w.Database.Pool.QueryRow(context.Background(), `
		select state from comment_deliveries where comment_id = $1::uuid and target = $2
		order by attempt desc limit 1
	`, comment, target).Scan(&got); err != nil {
		t.Fatalf("read the attempt of comment %s's mention of %s: %v", comment, target, err)
	}
	if got != state {
		t.Fatalf("comment %s's mention of %s is %s, want %s", comment, target, got, state)
	}
}

func (w *AtCommitWorld) SendEditNotice(t *testing.T, document string) {
	t.Helper()
	ctx := context.Background()
	tag, err := w.Database.Pool.Exec(ctx,
		`update document_edit_notices set due_at = now() - interval '1 second' where artifact_id = $1`, document)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the edit notice of %s due: %v (rows %d, want 1)", document, err, tag.RowsAffected())
	}
	service, ok := w.Deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the server's document service is a %T, which runs no edit notice sweep", w.Deps.Docs)
	}
	leases := storetest.Leases(t, w.Database.Pool)
	sweep, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.RunEditNotices(sweep, leases, nil, 0)
	}()
	defer func() {
		stop()
		<-done
	}()
	testwait.Until(t, "the edit notice sweep to append artifact.human_edited of "+document, func() (int, bool) {
		var sent int
		if err := w.Database.Pool.QueryRow(ctx, `
			select count(*) from events where type = 'artifact.human_edited' and payload->>'artifact_id' = $1
		`, document).Scan(&sent); err != nil {
			t.Fatalf("count the artifact.human_edited events of %s: %v", document, err)
		}
		return sent, sent > 0
	})
}

func (w *AtCommitWorld) Single(t *testing.T, eventType string, since int64, want map[apitest.AtCommitAddressee]string) AtCommitCase {
	t.Helper()
	return AtCommitCase{World: w, Writes: []apitest.AtCommitWrite{{Event: w.Written(t, eventType, since), Want: want}}}
}

func (w *AtCommitWorld) Of(event int64, want map[apitest.AtCommitAddressee]string) AtCommitCase {
	return AtCommitCase{World: w, Writes: []apitest.AtCommitWrite{{Event: event, Want: want}}}
}

func (w *AtCommitWorld) Describe(t *testing.T, event int64) (string, string) {
	t.Helper()
	var eventType, kind, id string
	if err := w.Database.Pool.QueryRow(context.Background(), `
		select type, actor->>'kind', actor->>'id' from events where id = $1
	`, event).Scan(&eventType, &kind, &id); err != nil {
		t.Fatalf("read event %d: %v", event, err)
	}
	return eventType, fmt.Sprintf("%s by %s %s (event %d)", eventType, kind, id, event)
}

func (w *AtCommitWorld) RecipientRows(t *testing.T, event int64, named string) map[apitest.AtCommitAddressee]string {
	t.Helper()
	rows, err := w.Database.Pool.Query(context.Background(),
		`select addressee_kind, addressee, reason from event_recipients where event_id = $1`, event)
	if err != nil {
		t.Fatalf("read the event_recipients rows of %s: %v", named, err)
	}
	defer rows.Close()
	held := map[apitest.AtCommitAddressee]string{}
	for rows.Next() {
		var addressee apitest.AtCommitAddressee
		var reason string
		if err := rows.Scan(&addressee.Kind, &addressee.Id, &reason); err != nil {
			t.Fatalf("read an event_recipients row of %s: %v", named, err)
		}
		held[addressee] = reason
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the event_recipients rows of %s: %v", named, err)
	}
	return held
}

func (w *AtCommitWorld) Marked(t *testing.T, event int64, named string) bool {
	t.Helper()
	var marked bool
	if err := w.Database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from event_recipients_written where event_id = $1)`, event).Scan(&marked); err != nil {
		t.Fatalf("read the mark of %s: %v", named, err)
	}
	return marked
}

func (c AtCommitCase) Check(t *testing.T, row recipientstest.Row) {
	t.Helper()
	w := c.World
	if len(c.Writes) == 0 {
		t.Fatalf("the driver of %q wrote no event", row.Case)
	}
	if eventType, named := w.Describe(t, c.Writes[0].Event); eventType != row.Type {
		t.Fatalf("the driver of %q wrote %s, want a %s", row.Case, named, row.Type)
	}
	if row.Route != "" {
		var reasons []string
		for _, reason := range c.Writes[0].Want {
			reasons = append(reasons, reason)
		}
		if !slices.Contains(reasons, row.Reason) {
			t.Fatalf("the driver of %q names no addressee of reason %s, its arm's, among %v", row.Case, row.Reason, c.Writes[0].Want)
		}
	}
	held := make([]map[apitest.AtCommitAddressee]string, len(c.Writes))
	for index, write := range c.Writes {
		_, named := w.Describe(t, write.Event)
		held[index] = w.RecipientRows(t, write.Event, named)
		if !w.Marked(t, write.Event, named) {
			t.Errorf("%s has no row in event_recipients_written", named)
		}
		for addressee, reason := range held[index] {
			want, ok := write.Want[addressee]
			switch {
			case !ok:
				t.Errorf("%s: event_recipients holds %s with reason %s, an addressee the write must not record", named, addressee, reason)
			case reason != want:
				t.Errorf("%s: event_recipients holds %s with reason %s, want %s", named, addressee, reason, want)
			}
		}
		for addressee, reason := range write.Want {
			if _, ok := held[index][addressee]; !ok {
				t.Errorf("%s: event_recipients holds no %s, want it with reason %s", named, addressee, reason)
			}
		}
	}
	if c.AfterRows != nil {
		c.AfterRows(t)
	}
	if c.ByDesign != "" {
		t.Logf("not held to the lookup path: %s", c.ByDesign)
		return
	}
	ctx := context.Background()
	ids := make([]int64, len(c.Writes))
	for index, write := range c.Writes {
		ids[index] = write.Event
	}
	if _, err := w.Database.Pool.Exec(ctx, `delete from event_recipients_written where event_id = any($1)`, ids); err != nil {
		t.Fatalf("delete the marks of events %v: %v", ids, err)
	}
	if _, err := w.Database.Pool.Exec(ctx, `delete from event_recipients where event_id = any($1)`, ids); err != nil {
		t.Fatalf("delete the event_recipients rows of events %v: %v", ids, err)
	}
	chosen, err := outbox.SelectWriteDestinations(ctx, t.Context, outbox.Deps{
		Store: w.Database, RoleClaims: apitest.ClaimedRole{}, Sessions: apitest.ClaimedRole{},
	}, ids)
	if err != nil {
		t.Fatalf("the lookup path's choice for events %v: %v", ids, err)
	}
	if len(chosen) != len(ids) {
		t.Fatalf("the lookup path chose for %d of events %v", len(chosen), ids)
	}
	for _, destinations := range chosen {
		index := slices.Index(ids, destinations.Event.ID)
		if index < 0 {
			t.Fatalf("the lookup path chose for event %d, which the case did not write", destinations.Event.ID)
		}
		_, named := w.Describe(t, destinations.Event.ID)
		looked := map[apitest.AtCommitAddressee]bool{}
		for _, item := range destinations.Items {
			looked[apitest.AtCommitAddressee{Kind: item.Kind, Id: item.ID}] = true
		}
		for addressee := range looked {
			if _, ok := held[index][addressee]; !ok {
				t.Errorf("%s: the lookup path chooses %s, which event_recipients does not hold", named, addressee)
			}
		}
		for addressee := range held[index] {
			if !looked[addressee] {
				t.Errorf("%s: event_recipients holds %s, which the lookup path does not choose", named, addressee)
			}
		}
	}
}
