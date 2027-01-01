//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type namedPersonFixture struct {
	AccessFixture
	Issue                 string
	nextComparisonProject int
}

func NewNamedPersonFixture(t *testing.T) namedPersonFixture {
	t.Helper()
	return NewNamedPersonFixtureOn(t, TestServerOptions{})
}

func NewNamedPersonFixtureOn(t *testing.T, options TestServerOptions) namedPersonFixture {
	t.Helper()
	f := namedPersonFixture{AccessFixture: NewAccessFixture(t, options)}
	f.Issue = f.Project(t, apitest.NamedPersonProject)
	for _, login := range []string{apitest.NamedPersonAuthor, apitest.NamedPersonSilent, apitest.NamedPersonUnlisted, apitest.NamedPersonOwnerListed, apitest.NamedPersonOwnerUnlisted} {
		SeedMember(t, f.Database, f.Deps, login, "full", "")
	}
	for _, login := range []string{apitest.AccessRestricted, apitest.NamedPersonAuthor, apitest.NamedPersonSilent, apitest.NamedPersonInvited, apitest.NamedPersonOwnerListed} {
		apitest.NamedPersonStatus(t, "list "+login, f.Send(t, http.MethodPut,
			"/api/v2/projects/"+apitest.NamedPersonProject+"/access/persons/"+login, nil, apitest.AccessOwner), http.StatusOK)
	}
	f.MakePrivate(t, apitest.NamedPersonProject)
	apitest.NamedPersonStatus(t, "silent invitee marks the issue read", f.Send(t, http.MethodPut,
		"/api/v1/me/issues/"+f.Issue+"/state", map[string]int{"last_read_seq": 1}, apitest.NamedPersonSilent), http.StatusOK)
	apitest.NamedPersonStatus(t, "seed the author's comment", f.Send(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments",
		map[string]string{"body": "The notes are ready."}, apitest.NamedPersonAuthor), http.StatusCreated)
	return f
}

func (f namedPersonFixture) OpenAsk(t *testing.T, issue string) string {
	t.Helper()
	response := f.Send(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]string{"question": "Where are the notes?", "asked_of": apitest.AccessRestricted}, apitest.AccessOwner)
	apitest.NamedPersonStatus(t, "seed an open ask", response, http.StatusCreated)
	ask := apitest.DecodeBody[model.Ask](t, response)
	if ask.ID == "" || ask.State != "open" {
		t.Fatalf("seeded ask: id = %q, state = %q; want an open ask", ask.ID, ask.State)
	}
	return ask.ID
}

func (f namedPersonFixture) writtenRows(t *testing.T) map[string]string {
	t.Helper()
	var issues, artifacts, asks, comments, messages, threads, events string
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select
			coalesce((select jsonb_agg(to_jsonb(i) order by i.key)::text from issues i), '[]'),
			coalesce((select jsonb_agg(to_jsonb(a) order by a.id)::text from artifacts a), '[]'),
			coalesce((select jsonb_agg(to_jsonb(a) order by a.id)::text from asks a), '[]'),
			coalesce((select jsonb_agg(to_jsonb(c) order by c.id)::text from comments c), '[]'),
			coalesce((select jsonb_agg(to_jsonb(m) order by m.id)::text from messages m), '[]'),
			coalesce((select jsonb_agg(to_jsonb(u) order by u.login, u.thread_id)::text from user_threads u), '[]'),
			coalesce((select jsonb_agg(to_jsonb(e) - array['published_at', 'published_destinations', 'refused_destinations',
				'attempt_count', 'next_attempt_at', 'publish_error', 'owed_keys', 'owed_seq'] order by e.id)::text from events e), '[]')
	`).Scan(&issues, &artifacts, &asks, &comments, &messages, &threads, &events); err != nil {
		t.Fatalf("read named-person writes: %v", err)
	}
	if issues == "[]" || artifacts == "[]" || comments == "[]" || events == "[]" {
		t.Fatal("the named-person fixture's seed rows are missing from the write check")
	}
	return map[string]string{
		"issues": issues, "artifacts": artifacts, "asks": asks, "comments": comments,
		"messages": messages, "user_threads": threads, "events": events,
	}
}

func (f namedPersonFixture) lastEvent(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&id); err != nil {
		t.Fatalf("read last event: %v", err)
	}
	return id
}

func (f namedPersonFixture) checkMention(t *testing.T, response *httptest.ResponseRecorder, since int64, event, login string, reached bool) {
	t.Helper()
	if reached {
		apitest.RequireMentionPeople(t, response, login)
	} else {
		apitest.RequireMentionPeople(t, response)
	}
	id := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
	if id == "" {
		t.Fatalf("%s: the successful mention write returned no id: %s", event, response.Body.String())
	}
	var inbox, notified bool
	var written int
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select exists (select from user_threads where thread_id = $1::uuid and login = $2),
		       count(*), coalesce(bool_or((payload->'thread_logins') ? $2), false)
		from events where id > $3 and type = $4
	`, id, login, since, event).Scan(&inbox, &written, &notified); err != nil {
		t.Fatalf("read %s mention effects for %s: %v", event, login, err)
	}
	if written != 1 || inbox != reached || notified != reached {
		t.Errorf("%s naming %s: events=%d, inbox row=%t, event notifies=%t; want one event, inbox row and notification both %t",
			event, login, written, inbox, notified, reached)
	}
}

func (f *namedPersonFixture) MarkdownMentionResponse(t *testing.T, version string, route apitest.NamedPersonRoute, login string) string {
	t.Helper()
	project := fmt.Sprintf("CMP%d", f.nextComparisonProject)
	f.nextComparisonProject++
	id := f.Project(t, project)
	for _, member := range []string{apitest.AccessRestricted, apitest.NamedPersonSilent, apitest.NamedPersonInvited} {
		apitest.NamedPersonStatus(t, "list comparison project member", f.Send(t, http.MethodPut,
			"/api/v2/projects/"+project+"/access/persons/"+member, nil, apitest.AccessOwner), http.StatusOK)
	}
	f.MakePrivate(t, project)
	switch {
	case strings.HasPrefix(route.Path, "/artifacts/"):
		document := f.Send(t, http.MethodPost, "/api/v1/projects/"+project+"/artifacts",
			map[string]string{"name": "notes.md", "content": "# Notes\n\nA project document."}, apitest.AccessOwner)
		apitest.NamedPersonStatus(t, "seed mention target document", document, http.StatusCreated)
		id = apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, document).Artifact.ID
	case strings.HasPrefix(route.Path, "/asks/"):
		id = f.OpenAsk(t, id)
	}
	response := f.Send(t, route.Method, version+strings.Replace(route.Path, "{id}", id, 1),
		route.Input(login), apitest.AccessRestricted)
	apitest.NamedPersonStatus(t, "submit Markdown mention", response, route.Ok)
	return apitest.NormalizedMentionResponse(t, response, project, login)
}

func (f namedPersonFixture) SeedTargets(t *testing.T) apitest.NamedPersonTargets {
	t.Helper()
	closed := apitest.CreatedIssue(t, "seed an issue to close", f.Send(t, http.MethodPost, "/api/v2/issues",
		map[string]string{"project": apitest.NamedPersonProject, "title": "Finished work", "spec": "# Finished work"}, apitest.AccessOwner))
	closedAsk := f.OpenAsk(t, closed.Key)
	apitest.NamedPersonStatus(t, "close issue", f.Send(t, http.MethodPatch, "/api/v2/issues/"+closed.Key,
		map[string]string{"status": "done"}, apitest.AccessOwner), http.StatusOK)
	answered := f.OpenAsk(t, f.Issue)
	apitest.NamedPersonStatus(t, "answer ask", f.Send(t, http.MethodPost, "/api/v1/asks/"+answered+"/answer",
		map[string]any{"text": "The notes are ready.", "expected_edited_at": nil}, apitest.AccessRestricted), http.StatusOK)

	document := f.Send(t, http.MethodPost, "/api/v1/projects/"+apitest.NamedPersonProject+"/artifacts",
		map[string]string{"name": "notes.md", "content": "# Notes\n\nA project document."}, apitest.AccessOwner)
	apitest.NamedPersonStatus(t, "create project document", document, http.StatusCreated)
	docID := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, document).Artifact.ID
	var linkedID string
	if err := f.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, f.Issue).Scan(&linkedID); err != nil {
		t.Fatalf("read the issue's linked document: %v", err)
	}
	if docID == "" {
		t.Fatal("open project document has no id")
	}

	return apitest.NamedPersonTargets{Issue: f.Issue, Document: docID, LinkedDocument: linkedID, ClosedIssue: closed.Key, ClosedAsk: closedAsk, AnsweredAsk: answered}
}

func (f namedPersonFixture) CheckNamedPersonRoute(t *testing.T, version string, route apitest.NamedPersonRoute) {
	t.Helper()
	send := func(id, by, named string) *httptest.ResponseRecorder {
		return f.Send(t, route.Method, version+strings.Replace(route.Path, "{id}", id, 1), route.Input(named), by)
	}
	openID := func() string {
		if route.Id != "" {
			return route.Id
		}
		return f.OpenAsk(t, f.Issue)
	}
	accept := func(by, named string, reached bool) {
		t.Helper()
		id := openID()
		last := f.lastEvent(t)
		response := send(id, by, named)
		apitest.NamedPersonStatus(t, by+" names "+named, response, route.Ok)
		if route.MentionEvent != "" {
			if !route.ExplicitMention && !strings.Contains(response.Body.String(), named) {
				t.Errorf("the accepted Markdown write lost its submitted link to %s: %s", named, response.Body.String())
			}
			f.checkMention(t, response, last, route.MentionEvent, named, reached)
			item := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, response)
			var recorded bool
			wantRecord := reached || !route.ExplicitMention && by == apitest.AccessOwner && named == apitest.NamedPersonOwnerUnlisted
			if err := f.Database.Pool.QueryRow(t.Context(), `
				select exists (
					select from item_person_mentions
					where ($1::uuid in (comment_id, ask_id, message_id))
						and login = $2 and writer->>'id' = $3
				)`, item.ID, named, by).Scan(&recorded); err != nil || recorded != wantRecord {
				t.Errorf("mention provenance on %s by %s for %s: %t (%v), want %t", item.ID, by, named, recorded, err, wantRecord)
			}
			return
		}
		var assigned string
		var err error
		switch route.Path {
		case "/issues/{id}":
			err = f.Database.Pool.QueryRow(t.Context(), `select assignee from issues where key = $1`, id).Scan(&assigned)
		case "/asks/{id}/asked-of", "/asks/{id}":
			err = f.Database.Pool.QueryRow(t.Context(), `
				select coalesce(a.asked_of, i.assignee) from asks a join issues i on i.key = a.issue_key where a.id = $1::uuid
			`, id).Scan(&assigned)
		default:
			created := apitest.DecodeBody[model.Ask](t, response)
			err = f.Database.Pool.QueryRow(t.Context(), `select asked_of from asks where id = $1::uuid`, created.ID).Scan(&assigned)
		}
		if err != nil || assigned != named {
			t.Errorf("%s names %s: stored recipient = %q (%v)", by, named, assigned, err)
		}
	}

	outside := []string{apitest.NamedPersonUnknown, apitest.NamedPersonUnlisted, apitest.NamedPersonInvited, apitest.NamedPersonSilent}
	t.Run("open target", func(t *testing.T) {
		accept(apitest.AccessRestricted, apitest.NamedPersonAuthor, true)
		accept(apitest.AccessRestricted, apitest.AccessOwner, true)
		accept(apitest.AccessOwner, apitest.NamedPersonOwnerListed, true)
		if asks := route.MentionEvent == "" && route.Path != "/issues/{id}"; asks {
			id := openID()
			before := f.writtenRows(t)
			apitest.NamedPersonError(t, apitest.NamedPersonOwnerUnlisted, send(id, apitest.AccessOwner, apitest.NamedPersonOwnerUnlisted), http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED")
			apitest.AssertUnchanged(t, apitest.NamedPersonOwnerUnlisted, before, f.writtenRows(t))
		} else {
			accept(apitest.AccessOwner, apitest.NamedPersonOwnerUnlisted, false)
		}

		if route.MarkdownMention() {
			for _, named := range outside {
				accept(apitest.AccessRestricted, named, false)
			}
			return
		}
		code := "ASSIGNEE_NOT_ALLOWED"
		if route.ExplicitMention {
			code = "MENTION_INPUT"
		}
		f.checkNamedPersonRefusals(t, outside, http.StatusBadRequest, code, true, openID, func(id, named string) *httptest.ResponseRecorder {
			return send(id, apitest.AccessRestricted, named)
		})
		accept(apitest.AccessRestricted, apitest.NamedPersonAuthor, true)
	})

	for _, target := range route.Refused {
		t.Run(target.Name, func(t *testing.T) {
			for _, named := range []string{apitest.NamedPersonAuthor, apitest.AccessOwner} {
				before := f.writtenRows(t)
				response := send(target.Id, apitest.AccessRestricted, named)
				apitest.NamedPersonError(t, named, response, target.Status, target.Code)
				apitest.AssertUnchanged(t, named, before, f.writtenRows(t))
			}
			status, code := target.Status, target.Code
			if !target.BeforeName {
				status, code = http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED"
			}
			f.checkNamedPersonRefusals(t, outside, status, code, !target.BeforeName, func() string { return target.Id },
				func(id, named string) *httptest.ResponseRecorder { return send(id, apitest.AccessRestricted, named) })
		})
	}
}

func (f namedPersonFixture) checkNamedPersonRefusals(t *testing.T, names []string, status int, code string, privateError bool,
	target func() string, send func(string, string) *httptest.ResponseRecorder) {
	t.Helper()
	var unknownBody string
	for i, named := range names {
		id := target()
		before := f.writtenRows(t)
		response := send(id, named)
		apitest.NamedPersonError(t, named, response, status, code)
		body := response.Body.String()
		if privateError && strings.Contains(strings.ToLower(body), "signed in") {
			t.Errorf("refusal discloses sign-in: %s", body)
		}
		if code == "ASSIGNEE_NOT_ALLOWED" && !strings.Contains(body, named) {
			t.Errorf("assignee refusal does not name the submitted email: %s", body)
		}
		body = strings.ReplaceAll(body, named, "<submitted email>")
		if i == 0 {
			unknownBody = body
		} else if body != unknownBody {
			t.Errorf("naming %s: normalized body = %s; unknown person's body = %s", named, body, unknownBody)
		}
		apitest.AssertUnchanged(t, named, before, f.writtenRows(t))
	}
}
