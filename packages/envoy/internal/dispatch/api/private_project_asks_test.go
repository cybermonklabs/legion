// private_project_asks_test.go holds the asks of a private project to the one rule of who reads a
// project (access.Resolve) on the two routes that reach an ask by something other than its path: a
// Define that names it by ask_id, and the list of asks across projects. Each answers an ask of a
// project its caller does not read exactly as it answers when that ask does not exist: a Define
// refuses it as an ask_id no ask has, before any model call and with nothing stored, and the list
// leaves it out of every page and every count. The project's owner, a person its access list names
// and a broker token that lists the project read its asks; a personal token lists no project, so it
// reads none of them, though its person does.
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// seedConversationFileAsk stores an ask on a file of an agent's conversation, which no project
// owns, with the ask.opened event every read of an ask takes its identity from, and answers its id.
// No route opens such an ask (400 ARTIFACT_AGENT_OWNED) and the store still holds some, so it is
// stored by raw SQL.
func seedConversationFileAsk(t *testing.T, database *store.Store) string {
	t.Helper()
	var ask string
	if err := database.Pool.QueryRow(context.Background(), `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id
		), ask as (
			insert into asks (artifact_id, author, question)
			select id, '{"kind":"user","id":"alice"}', 'Which way is the spare key kept?' from file
			returning *
		), opened as (
			insert into events (artifact_id, seq, type, actor, payload, notify)
			select artifact_id, 1, 'ask.opened', author, to_jsonb(ask), false from ask
		)
		select id::text from ask`, conversationSession).Scan(&ask); err != nil {
		t.Fatalf("store an ask on a conversation's file: %v", err)
	}
	return ask
}

// TestADefineOfAPrivateProjectsAskAnswersAsADefineOfAMissingAsk: at each version, a Define that
// names an ask of the private project by ask_id answers the unlisted person, and the owner's
// personal token, exactly as a Define of an ask_id no ask has, status, headers but Date, and body,
// once the missing id is read as the private one in the body; neither Define calls the model or
// writes a definition. So does one that names a version, which the public project's ask, no
// decision block, is refused 400 DEFINITION_INPUT, and one of the ask on the private project's
// deleted document, which its owner is refused 410 ARTIFACT_DELETED. The same credentials define
// the public project's ask and an ask of no project, on a file of an agent's conversation, and the
// owner and the person the list names define the private project's ask.
func TestADefineOfAPrivateProjectsAskAnswersAsADefineOfAMissingAsk(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t, modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{
		Text: `{"definitions":[{"words":"way","meaning":"The course the project takes.","links":[]}]}`,
	}})
	rig := newPrivateItemRig(t, testServerOptions{
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	fileAsk := seedConversationFileAsk(t, rig.database)
	onDocument := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.private.document+"/asks", map[string]any{
		"question": "Which way does the handbook take?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, brokerTestPerson)
	requireTaken(t, "the ask on the private project's document", onDocument, http.StatusCreated)
	deletedAsk := decodeBody[model.Ask](t, onDocument).ID
	removedDocument(t, rig.handler, rig.private.document)
	ownerToken := mintPersonalToken(t, rig.handler, brokerTestPerson, "owner", nil).Token
	define := func(ask string) map[string]any { return map[string]any{"ask_id": ask, "words": []string{"way"}} }
	atVersion := func(ask string) map[string]any {
		return map[string]any{"ask_id": ask, "version": 1, "words": []string{"way"}}
	}
	// defined is how many Define calls the stand-in has taken and how many definitions are stored.
	defined := func() (calls int, stored int64) {
		for _, request := range stand.Requests() {
			if strings.Contains(request.Text, defineMarker) {
				calls++
			}
		}
		return calls, countRows(t, rig.database, `select count(*) from definitions`)
	}
	for _, path := range []string{"/api/v1/definitions", "/api/v2/definitions"} {
		for _, refused := range []struct {
			who  string
			send func(body any) *httptest.ResponseRecorder
		}{
			{"the unlisted person", func(body any) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodPost, path, body, unlistedPerson)
			}},
			{"the owner's personal token", func(body any) *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodPost, path, body, ownerToken)
			}},
		} {
			for _, hiddenAsk := range []struct{ what, ask string }{
				{"the private project's ask", rig.private.ask}, {"the ask on the private project's deleted document", deletedAsk},
			} {
				replacer := strings.NewReplacer(missingAsk, hiddenAsk.ask)
				for _, body := range []struct {
					name string
					of   func(ask string) map[string]any
				}{{"Define", define}, {"Define at a version", atVersion}} {
					callsBefore, storedBefore := defined()
					hidden := refused.send(body.of(hiddenAsk.ask))
					missing := refused.send(body.of(missingAsk))
					if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != replacer.Replace(missing.Body.String()) {
						t.Errorf("POST %s: %s's %s of %s answers %d %s, and of a missing ask %d %s, want one 404",
							path, refused.who, body.name, hiddenAsk.what, hidden.Code, strings.TrimSpace(hidden.Body.String()),
							missing.Code, strings.TrimSpace(missing.Body.String()))
					} else if diff := headerDifference(hidden.Header(), missing.Header(), replacer); diff != "" {
						t.Errorf("POST %s: %s's %s of %s and of a missing ask answer different headers: %s", path, refused.who, body.name, hiddenAsk.what, diff)
					}
					if calls, stored := defined(); calls != callsBefore || stored != storedBefore {
						t.Errorf("POST %s: %s's refused %ss of %s made %d model calls and stored %d definitions, want none",
							path, refused.who, body.name, hiddenAsk.what, calls-callsBefore, stored-storedBefore)
					}
				}
			}
			if public := refused.send(atVersion(rig.public.ask)); public.Code != http.StatusBadRequest || !strings.Contains(public.Body.String(), `"code":"DEFINITION_INPUT"`) {
				t.Errorf("POST %s: %s's Define at a version of the public project's ask answers %d %s, want 400 DEFINITION_INPUT",
					path, refused.who, public.Code, strings.TrimSpace(public.Body.String()))
			}
			for _, shown := range []struct{ what, ask string }{{"the public project's ask", rig.public.ask}, {"the ask of no project", fileAsk}} {
				if created := refused.send(define(shown.ask)); created.Code != http.StatusCreated {
					t.Errorf("POST %s: %s's Define of %s answers %d %s, want 201",
						path, refused.who, shown.what, created.Code, strings.TrimSpace(created.Body.String()))
				}
			}
		}
		if deleted := dispatchRequest(t, rig.handler, http.MethodPost, path, define(deletedAsk), brokerTestPerson); deleted.Code != http.StatusGone ||
			!strings.Contains(deleted.Body.String(), `"code":"ARTIFACT_DELETED"`) {
			t.Errorf("POST %s: the owner's Define of the ask on the private project's deleted document answers %d %s, want 410 ARTIFACT_DELETED",
				path, deleted.Code, strings.TrimSpace(deleted.Body.String()))
		}
		for _, reader := range []struct{ who, login string }{
			{"the private project's owner", brokerTestPerson},
			{"the person its access list names", listedPerson},
		} {
			created := dispatchRequest(t, rig.handler, http.MethodPost, path, define(rig.private.ask), reader.login)
			if created.Code != http.StatusCreated {
				t.Errorf("POST %s: %s's Define of the private project's ask answers %d %s, want 201",
					path, reader.who, created.Code, strings.TrimSpace(created.Body.String()))
				continue
			}
			if definition := decodeBody[definitionRead](t, created); definition.AskID == nil || *definition.AskID != rig.private.ask || len(definition.Definitions) == 0 {
				t.Errorf("POST %s: %s's Define of the private project's ask answers %s, want the definition of ask %s",
					path, reader.who, strings.TrimSpace(created.Body.String()), rig.private.ask)
			}
		}
	}
}

// askListPage is what a test reads of a GET /api/v2/asks answer: each row's id, state and turn, and
// the counts beside the page.
type askListPage struct {
	Items []struct {
		ID              string `json:"id"`
		State           string `json:"state"`
		WaitingOn       string `json:"waiting_on"`
		WaitingOnPerson string `json:"waiting_on_person"`
	} `json:"items"`
	Total          int `json:"total"`
	Count          int `json:"count"`
	WaitingOnHuman int `json:"waiting_on_human"`
	WaitingOnAgent int `json:"waiting_on_agent"`
}

// ids are the page's rows' ids, in its order.
func (list askListPage) ids() []string {
	ids := make([]string, len(list.Items))
	for index, item := range list.Items {
		ids[index] = item.ID
	}
	return ids
}

// without is a whole list, every row of what its filters keep on one page, less the rows of the
// asks hidden names, and less what those rows add to each of its counts: the list as it answers
// when those asks do not exist.
func (list askListPage) without(hidden []string) askListPage {
	kept := list
	kept.Items = nil
	for _, item := range list.Items {
		if !slices.Contains(hidden, item.ID) {
			kept.Items = append(kept.Items, item)
			continue
		}
		kept.Total--
		kept.Count--
		if item.State == "open" {
			switch item.WaitingOn {
			case "human":
				kept.WaitingOnHuman--
			case "agent":
				kept.WaitingOnAgent--
			}
		}
	}
	return kept
}

// paged is the page at offset of at most limit rows of a whole list, whose counts are the list's.
func (list askListPage) paged(offset, limit int) askListPage {
	page := list
	page.Items = list.Items[min(offset, len(list.Items)):min(offset+limit, len(list.Items))]
	return page
}

// sameList answers how got differs from want in its rows, in order, or its counts, or "".
func sameList(got, want askListPage) string {
	if slices.Equal(got.ids(), want.ids()) && got.Total == want.Total && got.Count == want.Count &&
		got.WaitingOnHuman == want.WaitingOnHuman && got.WaitingOnAgent == want.WaitingOnAgent {
		return ""
	}
	describe := func(list askListPage) string {
		return fmt.Sprintf("rows %v, total %d, count %d, waiting on a person %d and on an agent %d",
			list.ids(), list.Total, list.Count, list.WaitingOnHuman, list.WaitingOnAgent)
	}
	return describe(got) + "; want " + describe(want)
}

// TestTheAskListListsNoAskOfAProjectItsCallerDoesNotRead: GET /api/v2/asks, with no filter and with
// each filter that picks asks across projects (state, sort, project, waiting_on as a login and as
// me, author_session, from and to), answers each credential that does not read the private project
// exactly what it answers the owner less the private project's asks, in its rows and in each of its
// counts: the unlisted person, the owner's personal token and a broker token that lists another
// project. A page of the list is that page of the list less those asks, so a page is cut after
// they are left out. The person the list names and a broker token that lists the private project
// are answered what the owner is. An ask of no project, on a file of an agent's conversation, is
// listed to the owner and so to each of them. Each filter keeps at least one ask of the private
// project for the owner, so no row compares two empty lists.
func TestTheAskListListsNoAskOfAProjectItsCallerDoesNotRead(t *testing.T) {
	t.Parallel()
	from := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	rig := newPrivateItemRig(t, testServerOptions{})
	sessionAsk := func(token, issue string) string {
		t.Helper()
		asked := rig.send(t, token, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Which session way for " + issue + "?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		})
		requireTaken(t, "the session's ask on "+issue, asked, http.StatusCreated)
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, asked).ID
	}
	// Each project's own document declares a question block, which is an ask of that document
	// (privateDocumentRig.place), so each project holds one more ask than the rig opens on its issue.
	documentAsk := func(document string) string {
		t.Helper()
		var id string
		if err := rig.database.Pool.QueryRow(context.Background(), `select id::text from asks where artifact_id = $1::uuid`, document).Scan(&id); err != nil {
			t.Fatalf("read the ask of document %s: %v", document, err)
		}
		return id
	}
	hidden := []string{rig.private.ask, sessionAsk(namingToken, rig.private.issue), documentAsk(rig.private.document)}
	shown := []string{rig.public.ask, sessionAsk(scopedToken, rig.public.issue), seedConversationFileAsk(t, rig.database), documentAsk(rig.public.document)}
	to := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	ownerToken := mintPersonalToken(t, rig.handler, brokerTestPerson, "owner", nil).Token
	read := func(who string, response *httptest.ResponseRecorder) askListPage {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s, want 200", who, response.Code, strings.TrimSpace(response.Body.String()))
		}
		return decodeBody[askListPage](t, response)
	}
	owner := func(path string) askListPage {
		t.Helper()
		return read("the owner's GET "+path, dispatchRequest(t, rig.handler, http.MethodGet, path, nil, brokerTestPerson))
	}

	every := owner("/api/v2/asks?state=all")
	if got, want := slices.Sorted(slices.Values(every.ids())), slices.Sorted(slices.Values(append(slices.Clone(hidden), shown...))); !slices.Equal(got, want) || every.Total != len(want) {
		t.Fatalf("the owner lists asks %v of %d, want the rig's %v", got, every.Total, want)
	}
	waiter := ""
	for _, item := range every.Items {
		if item.ID == rig.private.ask {
			waiter = item.WaitingOnPerson
		}
	}
	if waiter == "" {
		t.Fatalf("the private project's ask waits on nobody in %+v", every.Items)
	}

	type credential struct {
		name         string
		send         func(path string) *httptest.ResponseRecorder
		readsPrivate bool
		// owner is whether the credential acts for the owner with the person scope, so that
		// waiting_on=me names the person it names for the owner.
		owner bool
	}
	credentials := []credential{
		{"the person the access list names", func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, listedPerson)
		}, true, false},
		{"a broker token listing the private project", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, namingToken, http.MethodGet, path, nil)
		}, true, false},
		{"the unlisted person", func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, unlistedPerson)
		}, false, false},
		{"the owner's personal token", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, ownerToken)
		}, false, true},
		{"a broker token listing another project", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, scopedToken, http.MethodGet, path, nil)
		}, false, false},
	}
	forms := []struct {
		query string
		// me is whether the query names the caller's own person, which only the owner's own
		// credentials share with the owner.
		me bool
	}{
		{query: ""},
		{query: "?state=all"},
		{query: "?state=open&sort=-created_at"},
		{query: "?project=" + brokerTestProject + "&project=" + privateTestProject},
		{query: "?project=" + privateTestProject},
		{query: "?waiting_on=" + url.QueryEscape(waiter)},
		{query: "?waiting_on=me", me: true},
		{query: "?author_session=" + brokerTestSession},
		{query: "?state=all&from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to)},
	}
	for _, form := range forms {
		path := "/api/v2/asks" + form.query
		whole := owner(path)
		if whole.Total != len(whole.Items) {
			t.Fatalf("the owner's GET %s lists %d rows of %d, want the whole list on one page", path, len(whole.Items), whole.Total)
		}
		if len(whole.without(hidden).Items) == len(whole.Items) {
			t.Errorf("the owner's GET %s lists no ask of the private project: %v", path, whole.ids())
			continue
		}
		for _, credential := range credentials {
			if form.me && !credential.owner {
				continue
			}
			want := whole
			if !credential.readsPrivate {
				want = whole.without(hidden)
			}
			if diff := sameList(read(credential.name+"'s GET "+path, credential.send(path)), want); diff != "" {
				t.Errorf("GET %s: %s is answered %s", path, credential.name, diff)
			}
		}
	}

	// The rig writes the public project's document first and the private project's next, so of the
	// list by age the owner's second row is the private document's question, and a page that starts
	// there is cut after the private asks are left out.
	byAge := owner("/api/v2/asks?state=all&sort=created_at")
	if len(byAge.ids()) < 2 || !slices.Contains(hidden, byAge.ids()[1]) {
		t.Fatalf("the owner's asks by age are %v, want the second one of the private project's %v", byAge.ids(), hidden)
	}
	for _, page := range []struct{ offset, limit int }{{0, 1}, {1, 1}, {1, 2}, {3, 2}} {
		path := "/api/v2/asks?state=all&sort=created_at&offset=" + strconv.Itoa(page.offset) + "&limit=" + strconv.Itoa(page.limit)
		if diff := sameList(owner(path), byAge.paged(page.offset, page.limit)); diff != "" {
			t.Errorf("GET %s: the owner is answered %s", path, diff)
		}
		for _, credential := range credentials {
			want := byAge.paged(page.offset, page.limit)
			if !credential.readsPrivate {
				want = byAge.without(hidden).paged(page.offset, page.limit)
			}
			if diff := sameList(read(credential.name+"'s GET "+path, credential.send(path)), want); diff != "" {
				t.Errorf("GET %s: %s is answered %s", path, credential.name, diff)
			}
		}
	}
}
