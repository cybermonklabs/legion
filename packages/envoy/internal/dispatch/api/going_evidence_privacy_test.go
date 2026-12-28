package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func goingReplayReaderForTest(t *testing.T, q store.Queryer, who model.Actor) (context.Context, model.Actor) {
	t.Helper()
	viewer, err := access.Resolve(t.Context(), q, who)
	if err != nil {
		t.Fatal(err)
	}
	who.Viewer = &viewer
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: viewer.Person, Session: viewer.Session,
		Sees: viewer.Sees, Open: viewer.Open, HeldTo: viewer.HeldTo})
	return ctx, who
}

func TestGoingReplayMountedSurfacesKeepCompleteEvidenceAndCredentialRestrictions(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	seedMember(t, database, deps, "alice", "full", "")
	seedMember(t, database, deps, "bob", "full", "")
	issue := createInteractionIssue(t, handler, "EVID", "evidence issue", "evidence document")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "private evidence comment"}, "alice")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "private evidence message"}, "alice")
	const words = "complete saved answer"
	run := func(t *testing.T, arm, kind, id string) string {
		t.Helper()
		question, err := served.recordGoingRequest(store.WithSystemWork(t.Context()), model.BrowserActor("bob").Recorded(), "", "all inputs")
		if err != nil {
			t.Fatal(err)
		}
		switch arm {
		case "source":
			_, err = database.Pool.Exec(t.Context(), `insert into going_request_sources (request_id, kind, item_id) values ($1, $2, $3)`, question.ID, kind, id)
		case "item":
			_, err = appendGoingEvent(t.Context(), database.Pool, question.ID, going.Item(going.Hit{Kind: kind, ID: id, Title: "protected identity"}))
		case "post":
			_, err = database.Pool.Exec(t.Context(), `insert into going_request_posts (request_id, comment_id, message_id)
				values ($1, case when $2::text = 'comment' then $3::uuid end, case when $2::text = 'message' then $3::uuid end)`, question.ID, kind, id)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range []going.Event{going.Text(words), going.End(3, 0)} {
			if _, err := appendGoingEvent(t.Context(), database.Pool, question.ID, event); err != nil {
				t.Fatal(err)
			}
		}
		return question.ID
	}
	stream := func(id string) string { return "/api/v2/going-requests/" + id + "/stream" }
	graph := func(id string) []string {
		address := "references?from=" + url.QueryEscape("dispatch://interaction/"+id)
		return []string{"/api/v1/" + address, "/api/v2/" + address}
	}
	readAt := func(t *testing.T, want bool, targets ...string) {
		t.Helper()
		for _, target := range targets {
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
			if !want && response.Code == http.StatusNotFound {
				continue
			}
			wantStatus(t, "replay surface", response, http.StatusOK)
			body := response.Body.String()
			if strings.Contains(body, words) != want || strings.Contains(body, "ANSWER_WITHDRAWN") == want {
				t.Fatalf("%s readable=%t: %s", target, want, body)
			}
		}
	}
	read := func(t *testing.T, id string, want bool) {
		t.Helper()
		readAt(t, want, append(graph(id), stream(id))...)
	}
	for _, one := range []struct{ arm, kind, id string }{
		{"source", "issue", issue.Key}, {"source", "document", issue.PrimaryArtifactID},
		{"item", "issue", issue.Key}, {"post", "comment", comment.ID}, {"post", "message", message.ID},
	} {
		t.Run(one.arm+"/"+one.kind, func(t *testing.T) {
			t.Cleanup(func() {
				seedExec(t, database, "restore source after the arm", `update projects set visibility='public' where key='EVID'`)
			})
			id := run(t, one.arm, one.kind, one.id)
			read(t, id, true)
			seedExec(t, database, "deny only the retained source", `update projects set visibility='private', owner='alice' where key='EVID'`)
			read(t, id, false)
			seedExec(t, database, "restore source access", `update projects set visibility='public' where key='EVID'`)
			id = run(t, one.arm, one.kind, one.id)
			read(t, id, true)
		})
	}
	createTestProject(t, handler, "VAULT")
	keylesstest.DropConstraints(t, database.Pool)
	for _, one := range []struct{ kind, id string }{
		{"unknown", issue.Key}, {"document", "bad-uuid"}, {"issue", "EVID-404"},
	} {
		t.Run("denied/"+one.kind+"/"+one.id, func(t *testing.T) {
			t.Cleanup(func() {
				seedExec(t, database, "make every project public again", `update projects set visibility = 'public' where key = 'VAULT'`)
				seedMember(t, database, deps, "bob", "full", "")
			})
			id := run(t, "source", one.kind, one.id)
			readAt(t, false, stream(id))
			readAt(t, true, graph(id)...)
			seedMember(t, database, deps, "bob", "restricted", "EVID")
			read(t, id, false)
			seedMember(t, database, deps, "bob", "full", "")
			seedExec(t, database, "another project is private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
			read(t, id, false)
		})
	}
	t.Run("source free", func(t *testing.T) {
		read(t, run(t, "none", "", ""), true)
	})
	id := run(t, "source", "issue", issue.Key)
	for _, login := range []string{"alice", ""} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil, login)
		if response.Code == http.StatusOK || strings.Contains(response.Body.String(), words) {
			t.Fatalf("other credential %q read %d %s", login, response.Code, response.Body)
		}
	}
	requests := storetest.Request(t, database)
	ctx, reader := goingReplayReaderForTest(t, database.Pool, model.BrowserActor("bob"))
	ctx = store.WithOwnerRules(ctx, "missing owner declaration", []store.OwnerRule{store.OwnerReadsAccess})
	if visible, err := refs.ShortCardSourcesReadable(ctx, requests.Pool, reader, id); visible || !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared evidence operation visible=%t error=%v", visible, err)
	}
}

func TestGoingEvidenceRawRequestAndReadLoginCannotReadDeniedIdentities(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	seedMember(t, database, deps, "alice", "full", "")
	seedMember(t, database, deps, "bob", "full", "")
	issue := createInteractionIssue(t, handler, "RAW", "raw identity marker", "source")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "raw comment"}, "alice")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "raw message"}, "alice")
	question, err := served.recordGoingRequest(store.WithSystemWork(t.Context()), model.BrowserActor("bob").Recorded(), "", "retained")
	if err != nil {
		t.Fatal(err)
	}
	if err := served.recordGoingSources(store.WithSystemWork(t.Context()), question.ID,
		[]going.Hit{{Kind: "issue", ID: issue.Key}, {Kind: "comment", ID: comment.ID}, {Kind: "message", ID: message.ID}},
		nil, nil); err != nil {
		t.Fatal(err)
	}
	seedExec(t, database, "retained post arms", `insert into going_request_posts (request_id, comment_id, message_id)
		values ($1, $2, null), ($1, null, $3)`, question.ID, comment.ID, message.ID)
	if _, err := appendGoingEvent(t.Context(), database.Pool, question.ID, going.Item(going.Hit{Kind: "issue", ID: issue.Key})); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database)
	count := func(ctx context.Context, q store.Queryer, who string, want bool) {
		t.Helper()
		for _, table := range []string{"going_request_sources", "going_request_posts", "going_events"} {
			statement := `select count(*) from ` + table + ` where request_id=$1`
			var held, read int
			if err := database.Pool.QueryRow(t.Context(), statement, question.ID).Scan(&held); err != nil || held == 0 {
				t.Fatalf("%s holds %d rows of the answer (%v), want some", table, held, err)
			}
			if err := q.QueryRow(ctx, statement, question.ID).Scan(&read); err != nil || want && read != held || !want && read != 0 {
				t.Fatalf("%s reads %d of the %d rows of %s (%v), want every row=%t", who, read, held, table, err, want)
			}
		}
	}
	ctx, _ := goingReplayReaderForTest(t, database.Pool, model.BrowserActor("bob"))
	count(ctx, requests.Pool, "a request before the project is private", true)
	seedExec(t, database, "hide raw identities", `update projects set visibility='private', owner='alice' where key='RAW'`)
	ctx, _ = goingReplayReaderForTest(t, database.Pool, model.BrowserActor("bob"))
	count(ctx, requests.Pool, "a request", false)
	for _, member := range []struct {
		name, roles string
		reads       bool
	}{
		{"a limited reader", store.LimitedReaderRole, false},
		{"a dump login that is a limited reader too", store.LimitedReaderRole + `, dispatch_dump_reader`, true},
	} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(t.Context()))
		login := "going_reader_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		for _, sql := range []string{
			`do $$ begin
				if to_regrole('dispatch_dump_reader') is null then create role dispatch_dump_reader nologin; end if; end $$`,
			`create role ` + login + ` nologin nosuperuser nobypassrls`,
			`grant ` + member.roles + ` to ` + login,
			`grant usage on schema public to ` + login,
			`grant select on going_request_sources, going_request_posts, going_events to ` + login,
			`grant ` + login + ` to current_user with set true, inherit false`,
			`set local role ` + login,
		} {
			if _, err := tx.Exec(t.Context(), sql); err != nil {
				_ = tx.Rollback(context.WithoutCancel(t.Context()))
				t.Fatal(err)
			}
		}
		count(t.Context(), tx, member.name, member.reads)
		var executable bool
		if err := tx.QueryRow(t.Context(), `select has_function_privilege(current_user,
			'public.going_request_sources_row_security_stamp()', 'EXECUTE')`).Scan(&executable); err != nil || executable {
			t.Fatalf("read login can execute evidence stamper=%t (%v)", executable, err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var identities []byte
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_agg(jsonb_build_object('kind', kind, 'id', item_id))
		from going_request_sources where request_id=$1`, question.ID).Scan(&identities); err != nil || !json.Valid(identities) {
		t.Fatalf("retained owner evidence=%s (%v)", identities, err)
	}
}
