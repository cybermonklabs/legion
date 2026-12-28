package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	namedPersonProject       = "NAMED"
	namedPersonAuthor        = "alice.harper@example.com"
	namedPersonSilent        = "nolan.pierce@example.com"
	namedPersonUnlisted      = "fiona.bennett@example.com"
	namedPersonInvited       = "grace.morgan@example.com"
	namedPersonUnknown       = "oliver.wright@example.com"
	namedPersonOwnerListed   = "listed-control@example.com"
	namedPersonOwnerUnlisted = "unlisted-control@example.com"
)

type namedPersonFixture struct {
	accessFixture
	issue                 string
	nextComparisonProject int
}

func newNamedPersonFixture(t *testing.T) namedPersonFixture {
	t.Helper()
	f := namedPersonFixture{accessFixture: newAccessFixture(t, testServerOptions{})}
	f.issue = f.project(t, namedPersonProject)
	for _, login := range []string{namedPersonAuthor, namedPersonSilent, namedPersonUnlisted, namedPersonOwnerListed, namedPersonOwnerUnlisted} {
		seedMember(t, f.database, f.deps, login, "full", "")
	}
	for _, login := range []string{accessRestricted, namedPersonAuthor, namedPersonSilent, namedPersonInvited, namedPersonOwnerListed} {
		namedPersonStatus(t, "list "+login, f.send(t, http.MethodPut,
			"/api/v2/projects/"+namedPersonProject+"/access/persons/"+login, nil, accessOwner), http.StatusOK)
	}
	f.makePrivate(t, namedPersonProject)
	namedPersonStatus(t, "silent invitee marks the issue read", f.send(t, http.MethodPut,
		"/api/v1/me/issues/"+f.issue+"/state", map[string]int{"last_read_seq": 1}, namedPersonSilent), http.StatusOK)
	namedPersonStatus(t, "seed the author's comment", f.send(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
		map[string]string{"body": "The notes are ready."}, namedPersonAuthor), http.StatusCreated)
	return f
}

func namedPersonStatus(t *testing.T, what string, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("%s: status %d, want %d; body = %s", what, response.Code, want, response.Body.String())
	}
}

func (f namedPersonFixture) openAsk(t *testing.T, issue string) string {
	t.Helper()
	response := f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]string{"question": "Where are the notes?", "asked_of": accessRestricted}, accessOwner)
	namedPersonStatus(t, "seed an open ask", response, http.StatusCreated)
	ask := decodeBody[model.Ask](t, response)
	if ask.ID == "" || ask.State != "open" {
		t.Fatalf("seeded ask: id = %q, state = %q; want an open ask", ask.ID, ask.State)
	}
	return ask.ID
}

func (f namedPersonFixture) writtenRows(t *testing.T) map[string]string {
	t.Helper()
	var issues, artifacts, asks, comments, messages, threads, events string
	if err := f.database.Pool.QueryRow(t.Context(), `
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
	if err := f.database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&id); err != nil {
		t.Fatalf("read last event: %v", err)
	}
	return id
}

func (f namedPersonFixture) checkMention(t *testing.T, response *httptest.ResponseRecorder, since int64, event, login string, reached bool) {
	t.Helper()
	if reached {
		requireMentionPeople(t, response, login)
	} else {
		requireMentionPeople(t, response)
	}
	id := decodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
	if id == "" {
		t.Fatalf("%s: the successful mention write returned no id: %s", event, response.Body.String())
	}
	var inbox, notified bool
	var written int
	if err := f.database.Pool.QueryRow(t.Context(), `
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

var generatedMentionValue = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?(?:Z|[+-][0-9]{2}:[0-9]{2})`)

func normalizedMentionResponse(t *testing.T, response *httptest.ResponseRecorder, project, login string) string {
	t.Helper()
	body := decodeBody[map[string]any](t, response)
	if _, ok := body["opened_event_id"]; ok {
		body["opened_event_id"] = "<event id>"
	}
	if recipients, ok := body["write_recipients"].(map[string]any); ok {
		if ids, ok := recipients["event_ids"].([]any); ok {
			for i := range ids {
				ids[i] = "<event id>"
			}
		}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("normalize successful mention response: %v", err)
	}
	normalized := strings.NewReplacer(project, "<test project>", "dispatch://person/"+login, "dispatch://person/<submitted email>").Replace(string(encoded))
	return generatedMentionValue.ReplaceAllString(normalized, "<generated value>")
}

func (f *namedPersonFixture) markdownMentionResponse(t *testing.T, version string, route namedPersonRoute, login string) string {
	t.Helper()
	project := fmt.Sprintf("CMP%d", f.nextComparisonProject)
	f.nextComparisonProject++
	id := f.project(t, project)
	for _, member := range []string{accessRestricted, namedPersonSilent, namedPersonInvited} {
		namedPersonStatus(t, "list comparison project member", f.send(t, http.MethodPut,
			"/api/v2/projects/"+project+"/access/persons/"+member, nil, accessOwner), http.StatusOK)
	}
	f.makePrivate(t, project)
	switch {
	case strings.HasPrefix(route.path, "/artifacts/"):
		document := f.send(t, http.MethodPost, "/api/v1/projects/"+project+"/artifacts",
			map[string]string{"name": "notes.md", "content": "# Notes\n\nA project document."}, accessOwner)
		namedPersonStatus(t, "seed mention target document", document, http.StatusCreated)
		id = decodeBody[artifactUploadResponse](t, document).Artifact.ID
	case strings.HasPrefix(route.path, "/asks/"):
		id = f.openAsk(t, id)
	}
	response := f.send(t, route.method, version+strings.Replace(route.path, "{id}", id, 1),
		route.input(login), accessRestricted)
	namedPersonStatus(t, "submit Markdown mention", response, route.ok)
	return normalizedMentionResponse(t, response, project, login)
}

type namedPersonRefusedTarget struct {
	name, id, code string
	status         int
	beforeName     bool
}

type namedPersonRoute struct {
	name, method, path, id string
	input                  func(string) map[string]any
	ok                     int
	refused                []namedPersonRefusedTarget
	mentionEvent           string
	explicitMention        bool
}

func (r namedPersonRoute) markdownMention() bool {
	return r.mentionEvent != "" && !r.explicitMention
}

type namedPersonTargets struct {
	issue, document, linkedDocument, closedIssue, closedAsk, answeredAsk string
}

func (f namedPersonFixture) seedTargets(t *testing.T) namedPersonTargets {
	t.Helper()
	closed := createdIssue(t, "seed an issue to close", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": namedPersonProject, "title": "Finished work", "spec": "# Finished work"}, accessOwner))
	closedAsk := f.openAsk(t, closed.Key)
	namedPersonStatus(t, "close issue", f.send(t, http.MethodPatch, "/api/v1/issues/"+closed.Key,
		map[string]string{"status": "done"}, accessOwner), http.StatusOK)
	answered := f.openAsk(t, f.issue)
	namedPersonStatus(t, "answer ask", f.send(t, http.MethodPost, "/api/v1/asks/"+answered+"/answer",
		map[string]any{"text": "The notes are ready.", "expected_edited_at": nil}, accessRestricted), http.StatusOK)

	document := f.send(t, http.MethodPost, "/api/v1/projects/"+namedPersonProject+"/artifacts",
		map[string]string{"name": "notes.md", "content": "# Notes\n\nA project document."}, accessOwner)
	namedPersonStatus(t, "create project document", document, http.StatusCreated)
	docID := decodeBody[artifactUploadResponse](t, document).Artifact.ID
	var linkedID string
	if err := f.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, f.issue).Scan(&linkedID); err != nil {
		t.Fatalf("read the issue's linked document: %v", err)
	}
	if docID == "" {
		t.Fatal("open project document has no id")
	}

	return namedPersonTargets{f.issue, docID, linkedID, closed.Key, closedAsk, answered}
}

func namedPersonRoutes(version string, targets namedPersonTargets) []namedPersonRoute {
	linked := namedPersonRefusedTarget{"linked document", targets.linkedDocument, "ARTIFACT_LINKED", http.StatusBadRequest, true}
	closedIssue := namedPersonRefusedTarget{"closed issue", targets.closedIssue, "ISSUE_CLOSED", http.StatusConflict, false}
	closedIssueMention := closedIssue
	closedIssueMention.beforeName = true
	closedIssueAsk := namedPersonRefusedTarget{"ask on closed issue", targets.closedAsk, "ISSUE_CLOSED", http.StatusConflict, false}
	closedIssueAnswer := closedIssueAsk
	closedIssueAnswer.beforeName = true
	answeredHandoff := namedPersonRefusedTarget{"answered ask", targets.answeredAsk, "ASK_NOT_OPEN", http.StatusConflict, false}
	answeredAnswer := namedPersonRefusedTarget{"answered ask", targets.answeredAsk, "ASK_CLOSED", http.StatusConflict, true}

	assignee := func(login string) map[string]any { return map[string]any{"assignee": login} }
	askedOf := func(login string) map[string]any { return map[string]any{"asked_of": login} }
	createAskedOf := func(login string) map[string]any {
		return map[string]any{"question": "Can you review the notes?", "asked_of": login}
	}
	link := func(login string) string { return "For [@Reader](dispatch://person/" + login + ")." }
	mentionBody := func(login string) map[string]any { return map[string]any{"body": link(login)} }
	mentionQuestion := func(login string) map[string]any {
		return map[string]any{"question": "Can you review the notes? " + link(login)}
	}
	mentionExplicit := func(login string) map[string]any {
		return map[string]any{"body": "The notes are ready.", "mentions": []map[string]string{{"target": "person:" + login}}}
	}

	handoff := namedPersonRoute{name: "hand off ask", method: http.MethodPut, path: "/asks/{id}/asked-of", input: askedOf,
		ok: http.StatusOK, refused: []namedPersonRefusedTarget{answeredHandoff, closedIssueAsk}}
	answer := namedPersonRoute{name: "mention in answer", method: http.MethodPost, path: "/asks/{id}/answer",
		ok: http.StatusOK, refused: []namedPersonRefusedTarget{answeredAnswer, closedIssueAnswer}, mentionEvent: "ask.answered"}
	if version == "/api/v2" {
		handoff.method, handoff.path = http.MethodPatch, "/asks/{id}"
		answer.method, answer.path = http.MethodPut, "/asks/{id}/state"
		answer.refused[0].code = "ASK_ANSWERED"
	}
	answer.input = func(login string) map[string]any {
		input := map[string]any{"text": link(login), "expected_edited_at": nil}
		if version == "/api/v2" {
			input["state"] = "answered"
		}
		return input
	}
	return []namedPersonRoute{
		handoff,
		{name: "assign issue", method: http.MethodPatch, path: "/issues/{id}", id: targets.issue, input: assignee,
			ok: http.StatusOK, refused: []namedPersonRefusedTarget{closedIssue}},
		{name: "ask on issue", method: http.MethodPost, path: "/issues/{id}/asks", id: targets.issue, input: createAskedOf,
			ok: http.StatusCreated, refused: []namedPersonRefusedTarget{closedIssue}},
		{name: "ask on document", method: http.MethodPost, path: "/artifacts/{id}/asks", id: targets.document, input: createAskedOf,
			ok: http.StatusCreated, refused: []namedPersonRefusedTarget{linked}},
		{name: "mention in issue ask", method: http.MethodPost, path: "/issues/{id}/asks", id: targets.issue, input: mentionQuestion,
			ok: http.StatusCreated, refused: []namedPersonRefusedTarget{closedIssueMention}, mentionEvent: "ask.opened"},
		{name: "mention in document ask", method: http.MethodPost, path: "/artifacts/{id}/asks", id: targets.document, input: mentionQuestion,
			ok: http.StatusCreated, refused: []namedPersonRefusedTarget{linked}, mentionEvent: "ask.opened"},
		answer,
		{name: "mention in issue comment", method: http.MethodPost, path: "/issues/{id}/comments", id: targets.issue, input: mentionBody,
			ok: http.StatusCreated, mentionEvent: "comment.created"},
		{name: "explicit mention in issue comment", method: http.MethodPost, path: "/issues/{id}/comments", id: targets.issue, input: mentionExplicit,
			ok: http.StatusCreated, mentionEvent: "comment.created", explicitMention: true},
		{name: "mention in document comment", method: http.MethodPost, path: "/artifacts/{id}/comments", id: targets.document, input: mentionBody,
			ok: http.StatusCreated, refused: []namedPersonRefusedTarget{linked}, mentionEvent: "comment.created"},
		{name: "explicit mention in document comment", method: http.MethodPost, path: "/artifacts/{id}/comments", id: targets.document, input: mentionExplicit,
			ok: http.StatusCreated, refused: []namedPersonRefusedTarget{linked}, mentionEvent: "comment.created", explicitMention: true},
		{name: "mention in issue message", method: http.MethodPost, path: "/issues/{id}/messages", id: targets.issue, input: mentionBody,
			ok: http.StatusCreated, mentionEvent: "message.created"},
	}
}

func TestARestrictedMemberNamesOnlyPeopleItSeesOnV1(t *testing.T) {
	t.Parallel()
	checkNamedPersonRoutes(t, "/api/v1")
}

func TestARestrictedMemberNamesOnlyPeopleItSeesOnV2(t *testing.T) {
	t.Parallel()
	checkNamedPersonRoutes(t, "/api/v2")
}

func checkNamedPersonRoutes(t *testing.T, version string) {
	t.Helper()
	f := newNamedPersonFixture(t)
	for _, route := range namedPersonRoutes(version, f.seedTargets(t)) {
		t.Run(route.name, func(t *testing.T) { f.checkNamedPersonRoute(t, version, route) })
	}
}

func TestAMarkdownMentionHidesWhetherAPersonExistsOnV1(t *testing.T) {
	t.Parallel()
	compareMarkdownMentions(t, "/api/v1")
}

func TestAMarkdownMentionHidesWhetherAPersonExistsOnV2(t *testing.T) {
	t.Parallel()
	compareMarkdownMentions(t, "/api/v2")
}

func compareMarkdownMentions(t *testing.T, version string) {
	t.Helper()
	f := newNamedPersonFixture(t)
	compared := 0
	for _, route := range namedPersonRoutes(version, namedPersonTargets{}) {
		if !route.markdownMention() {
			continue
		}
		compared++
		t.Run(route.name, func(t *testing.T) {
			unknown := f.markdownMentionResponse(t, version, route, namedPersonUnknown)
			for _, named := range []string{namedPersonUnlisted, namedPersonInvited, namedPersonSilent} {
				if known := f.markdownMentionResponse(t, version, route, named); known != unknown {
					t.Errorf("Markdown write naming %s changed the response relative to an unknown person:\ngot  %s\nwant %s", named, known, unknown)
				}
			}
		})
	}
	if compared == 0 {
		t.Fatal("no route takes a Markdown mention, so nothing was compared")
	}
}

func (f namedPersonFixture) checkNamedPersonRoute(t *testing.T, version string, route namedPersonRoute) {
	t.Helper()
	send := func(id, by, named string) *httptest.ResponseRecorder {
		return f.send(t, route.method, version+strings.Replace(route.path, "{id}", id, 1), route.input(named), by)
	}
	openID := func() string {
		if route.id != "" {
			return route.id
		}
		return f.openAsk(t, f.issue)
	}
	accept := func(by, named string, reached bool) {
		t.Helper()
		id := openID()
		last := f.lastEvent(t)
		response := send(id, by, named)
		namedPersonStatus(t, by+" names "+named, response, route.ok)
		if route.mentionEvent != "" {
			if !route.explicitMention && !strings.Contains(response.Body.String(), named) {
				t.Errorf("the accepted Markdown write lost its submitted link to %s: %s", named, response.Body.String())
			}
			f.checkMention(t, response, last, route.mentionEvent, named, reached)
			item := decodeBody[struct {
				ID string `json:"id"`
			}](t, response)
			var recorded bool
			wantRecord := reached || !route.explicitMention && by == accessOwner && named == namedPersonOwnerUnlisted
			if err := f.database.Pool.QueryRow(t.Context(), `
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
		switch route.path {
		case "/issues/{id}":
			err = f.database.Pool.QueryRow(t.Context(), `select assignee from issues where key = $1`, id).Scan(&assigned)
		case "/asks/{id}/asked-of", "/asks/{id}":
			err = f.database.Pool.QueryRow(t.Context(), `
				select coalesce(a.asked_of, i.assignee) from asks a join issues i on i.key = a.issue_key where a.id = $1::uuid
			`, id).Scan(&assigned)
		default:
			created := decodeBody[model.Ask](t, response)
			err = f.database.Pool.QueryRow(t.Context(), `select asked_of from asks where id = $1::uuid`, created.ID).Scan(&assigned)
		}
		if err != nil || assigned != named {
			t.Errorf("%s names %s: stored recipient = %q (%v)", by, named, assigned, err)
		}
	}

	outside := []string{namedPersonUnknown, namedPersonUnlisted, namedPersonInvited, namedPersonSilent}
	t.Run("open target", func(t *testing.T) {
		accept(accessRestricted, namedPersonAuthor, true)
		accept(accessRestricted, accessOwner, true)
		accept(accessOwner, namedPersonOwnerListed, true)
		if route.mentionEvent == "" && route.path != "/issues/{id}" {
			f.checkNamedPersonRefusals(t, []string{namedPersonOwnerUnlisted}, http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED", false, openID, func(id, named string) *httptest.ResponseRecorder {
				return send(id, accessOwner, named)
			})
		} else {
			accept(accessOwner, namedPersonOwnerUnlisted, false)
		}

		if route.markdownMention() {
			for _, named := range outside {
				accept(accessRestricted, named, false)
			}
			return
		}
		code := "ASSIGNEE_NOT_ALLOWED"
		if route.explicitMention {
			code = "MENTION_INPUT"
		}
		f.checkNamedPersonRefusals(t, outside, http.StatusBadRequest, code, true, openID, func(id, named string) *httptest.ResponseRecorder {
			return send(id, accessRestricted, named)
		})
		accept(accessRestricted, namedPersonAuthor, true)
	})

	for _, target := range route.refused {
		t.Run(target.name, func(t *testing.T) {
			for _, named := range []string{namedPersonAuthor, accessOwner} {
				before := f.writtenRows(t)
				response := send(target.id, accessRestricted, named)
				namedPersonError(t, named, response, target.status, target.code)
				assertUnchanged(t, named, before, f.writtenRows(t))
			}
			status, code := target.status, target.code
			if !target.beforeName {
				status, code = http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED"
			}
			f.checkNamedPersonRefusals(t, outside, status, code, !target.beforeName, func() string { return target.id },
				func(id, named string) *httptest.ResponseRecorder { return send(id, accessRestricted, named) })
		})
	}
}

func namedPersonError(t *testing.T, named string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || gateRefusalOf(response).Code != code {
		t.Errorf("naming %s: status %d, want %d %s; body = %s", named, response.Code, status, code, response.Body.String())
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
		namedPersonError(t, named, response, status, code)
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
		assertUnchanged(t, named, before, f.writtenRows(t))
	}
}

func TestALimitedMemberFiltersByAHiddenPersonAsByNobody(t *testing.T) {
	t.Parallel()
	f := newNamedPersonFixture(t)
	hiddenIssue := f.project(t, "UNSEEN")
	namedPersonStatus(t, "list the hidden person on the unseen project", f.send(t, http.MethodPut,
		"/api/v2/projects/UNSEEN/access/persons/"+namedPersonSilent, nil, accessOwner), http.StatusOK)
	f.makePrivate(t, "UNSEEN")
	ask := func(issue, person string) string {
		t.Helper()
		opened := f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
			map[string]string{"question": "Where are the notes?", "asked_of": person}, accessOwner)
		namedPersonStatus(t, "ask "+person, opened, http.StatusCreated)
		return decodeBody[model.Ask](t, opened).ID
	}
	visibleAsk, hiddenAsk, ownAsk := ask(f.issue, namedPersonAuthor), ask(hiddenIssue, namedPersonSilent), ask(f.issue, accessRestricted)
	for _, filter := range []struct{ path, empty string }{
		{"/api/v1/inbox?assignee=", `[]`},
		{"/api/v2/me/inbox?waiting_on=", `{"items":[]`},
		{"/api/v2/asks?waiting_on=", `{"items":[],"total":0`},
	} {
		read := func(person, login string) *httptest.ResponseRecorder {
			return f.send(t, http.MethodGet, filter.path+url.QueryEscape(person), nil, login)
		}
		answer := func(person string) string {
			t.Helper()
			response := read(person, accessRestricted)
			namedPersonStatus(t, filter.path+person+" as a limited member", response, http.StatusOK)
			return generatedMentionValue.ReplaceAllString(strings.ReplaceAll(response.Body.String(), person, "<login>"), "<generated value>")
		}
		missing, hidden := answer(namedPersonUnknown), answer(namedPersonSilent)
		if missing != hidden || !strings.HasPrefix(missing, filter.empty) {
			t.Errorf("%s as a limited member: a login nobody has answers %s, and a hidden person %s; want one empty list",
				filter.path, missing, hidden)
		}
		for _, word := range []string{"ME", " Anyone "} {
			if got := answer(word); got != missing {
				t.Errorf("%s%q as a limited member answers %s, want the answer of a login nobody has, %s", filter.path, word, got, missing)
			}
			wantAccess(t, filter.path+word+", as a full member", read(word, accessOwner), http.StatusBadRequest, apicode.AssigneeNotAllowed)
		}
		own := read("me", accessRestricted)
		namedPersonStatus(t, filter.path+"me as a limited member", own, http.StatusOK)
		if body := own.Body.String(); !strings.Contains(body, ownAsk) || strings.Contains(body, visibleAsk) {
			t.Errorf("%sme as a limited member finds %s, want their own ask %s alone", filter.path, body, ownAsk)
		}
		visible := read(strings.ToUpper(namedPersonAuthor), accessRestricted)
		namedPersonStatus(t, filter.path+"a visible person", visible, http.StatusOK)
		if !strings.Contains(visible.Body.String(), visibleAsk) {
			t.Errorf("%s as a limited member: a person named on a visible ask finds %s, want ask %s", filter.path, visible.Body, visibleAsk)
		}
		wantAccess(t, filter.path+"a login nobody has, as a full member", read(namedPersonUnknown, accessOwner),
			http.StatusBadRequest, apicode.AssigneeNotAllowed)
		found := read(namedPersonSilent, accessOwner)
		namedPersonStatus(t, filter.path+"the hidden person, as a full member", found, http.StatusOK)
		if !strings.Contains(found.Body.String(), hiddenAsk) {
			t.Errorf("%s as a full member who sees the ask finds %s, want ask %s", filter.path, found.Body, hiddenAsk)
		}
	}
}
