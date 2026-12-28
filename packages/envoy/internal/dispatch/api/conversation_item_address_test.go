package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const escapedConversationSession = "s1;é"

func storeConversationFileAsk(t *testing.T, database *store.Store, session string) string {
	t.Helper()
	var ask string
	if err := database.Pool.QueryRow(context.Background(), `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'cover-png', 'cover.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id
		), asked as (
			insert into asks (artifact_id, author, question)
			select id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which photo goes on the cover?' from file
			returning *
		), opened as (
			insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
			select artifact_id, 1, 'ask.opened', author, to_jsonb(asked), true, now() from asked
		)
		select id::text from asked`, session).Scan(&ask); err != nil {
		t.Fatalf("store an ask on a file of conversation %q, opened before such an ask was refused: %v", session, err)
	}
	return ask
}

type addressedAskV2 struct {
	ID       string          `json:"id"`
	Ref      string          `json:"ref"`
	Issue    *map[string]any `json:"issue"`
	Document *map[string]any `json:"document"`
}

func readAddressedAskV2(t *testing.T, handler http.Handler, path string) []addressedAskV2 {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	body := decodeBody[struct {
		addressedAskV2
		Items *[]addressedAskV2 `json:"items"`
	}](t, response)
	if body.Items != nil {
		return *body.Items
	}
	return []addressedAskV2{body.addressedAskV2}
}

// An ask on a file an agent's conversation holds, opened before such an ask was refused, is on no
// issue and in no project document. GET /api/v2/asks/{id} and the open asks of its author's session
// give it its address under that conversation, `dispatch://agent/<session id>/ask/<id>`, with the
// session id as written, `;` and `é` included, and name no issue and no document. An issue's ask and
// a project document's ask keep the address each had.
func TestTheV2AskReadsAddressAnAskOnAConversationsFile(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "CORE", "Cover")
	issueAsk := openAskAs(t, handler, issue, "session-issue-asker", "Which cover ships?")
	document := createProjectDocument(t, handler, "CORE", "Cover brief", "# Cover brief\n")
	documentAskResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Approve the brief?",
	}, "alice")
	if documentAskResponse.Code != http.StatusCreated {
		t.Fatalf("open the document's ask: status=%d body=%s", documentAskResponse.Code, documentAskResponse.Body.String())
	}
	documentAsk := decodeBody[struct {
		ID string `json:"id"`
	}](t, documentAskResponse).ID
	addresses := map[string]string{
		issueAsk:    "dispatch://" + issue + "/ask/" + issueAsk,
		documentAsk: "dispatch://CORE/artifact/" + document.Slug + "/ask/" + documentAsk,
	}
	sessions := map[string]string{}
	for _, session := range []string{conversationSession, escapedConversationSession} {
		ask := storeConversationFileAsk(t, database, session)
		addresses[ask] = "dispatch://agent/" + session + "/ask/" + ask
		sessions[ask] = session
	}
	for ask, address := range addresses {
		reads := map[string][]addressedAskV2{"GET /api/v2/asks/" + ask: readAddressedAskV2(t, handler, "/api/v2/asks/"+ask)}
		if session, conversational := sessions[ask]; conversational {
			list := "/api/v2/asks?state=open&author_session=" + url.QueryEscape(session)
			reads["GET "+list] = readAddressedAskV2(t, handler, list)
		}
		for read, rows := range reads {
			if len(rows) != 1 || rows[0].ID != ask || rows[0].Ref != address {
				t.Errorf("%s = %+v, want ask %s alone with ref %q", read, rows, ask, address)
				continue
			}
			if _, conversational := sessions[ask]; conversational && (rows[0].Issue != nil || rows[0].Document != nil) {
				t.Errorf("%s names issue %v and document %v, want neither for an ask on a conversation's file", read, rows[0].Issue, rows[0].Document)
			}
		}
	}
}

// The answers a session reads (GET /api/v1/agents/{session_id}/answers) place an answer on an ask
// on a file an agent's conversation holds at that ask's address under the conversation, with no
// owner, and link it to that conversation's live view.
func TestTheSessionAnswersReadAddressesAnAnswerOnAnAskOfAConversationsFile(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	ask := storeConversationFileAsk(t, f.database, conversationSession)
	seedExec(t, f.database, "alice's answer on the ask of the conversation's file, published to its session", `
		with answered as (
			update asks set state = 'answered', answer = jsonb_build_object('user', 'alice', 'text', 'The second one.', 'at', now())
			where id = $1::uuid returning *
		)
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at, published_destinations)
		select artifact_id, 2, 'ask.answered', '{"kind":"user","id":"alice"}', to_jsonb(answered), true, now(), array[$2::text]
		from answered`, ask, contracts.LegacyAgentSubject(conversationSession))
	items := f.list(t, conversationSession, "").Items
	address := "dispatch://agent/" + conversationSession + "/ask/" + ask
	if len(items) != 1 || items[0].Kind != "answer" || items[0].ID != ask {
		t.Fatalf("the session's answers = %+v, want alice's answer on ask %s alone", items, ask)
	}
	if item := items[0]; item.Ref == nil || *item.Ref != address || item.Owner != nil || item.Href != "/agents/"+conversationSession+"/live" {
		t.Errorf("the answer is placed at ref %v, owner %+v, href %q; want ref %q, no owner and the conversation's live view",
			item.Ref, item.Owner, item.Href, address)
	}
}

// The answers a session reads place a comment on a file an agent's conversation holds at the
// comment's address under the conversation, with no owner, and link it to that conversation's live
// view, as they place an answer on an ask of such a file.
func TestTheSessionAnswersReadAddressesACommentOnAConversationsFile(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	comment := seedConversationFileComment(t, f.database)
	seedExec(t, f.database, "a delivered comment on the conversation's file", `
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at, published_destinations)
		select artifact_id, 1, 'comment.created', author, to_jsonb(c), true, now(), array[$2::text]
		from comments c where id = $1`, comment, contracts.LegacyAgentSubject(conversationSession))
	items := f.list(t, conversationSession, "").Items
	address := "dispatch://agent/" + conversationSession + "/comment/" + comment
	if len(items) != 1 || items[0].ID != comment {
		t.Fatalf("the session's answers = %+v, want the comment %s alone", items, comment)
	}
	if item := items[0]; item.Ref == nil || *item.Ref != address || item.Owner != nil || item.Href != "/agents/"+conversationSession+"/live" {
		t.Errorf("the comment is placed at ref %v, owner %+v, href %q; want ref %q, no owner and the conversation's live view",
			item.Ref, item.Owner, item.Href, address)
	}
}

// GET /api/v1/references?to= reads a short id under a conversation as the one item on that
// conversation's files that carries it, and the same short id under another conversation names
// nothing, as a short id under an issue names that issue's item alone.
func TestAReferenceResolvesAShortIDWithinTheConversationItNames(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ask := storeConversationFileAsk(t, database, escapedConversationSession)
	storeConversationFileAsk(t, database, conversationSession)
	read := func(session string) (int, string) {
		response := dispatchRequest(t, handler, http.MethodGet,
			"/api/v1/references?to="+url.QueryEscape("dispatch://agent/"+session+"/ask/"+ask[:8]), nil, "alice")
		if response.Code != http.StatusOK {
			return response.Code, ""
		}
		return response.Code, decodeBody[struct {
			Node struct {
				ID  string `json:"id"`
				Ref string `json:"ref"`
			} `json:"node"`
		}](t, response).Node.ID
	}
	if status, id := read(escapedConversationSession); status != http.StatusOK || id != ask {
		t.Errorf("the short id %s under %s answered %d with node %q, want 200 with %s", ask[:8], escapedConversationSession, status, id, ask)
	}
	if status, id := read(conversationSession); status != http.StatusNotFound {
		t.Errorf("the short id %s under %s answered %d with node %q, want 404", ask[:8], conversationSession, status, id)
	}
}

// TestTheReferencesRouteReadsADirectMessageOnlyAsItsConversationReads: GET /api/v1/references
// answers a direct message, and a block of one, whatever owner its reference spells, only to a
// caller GET /api/v1/messages/{id} admits - one acting for a person, or one naming a session in the
// conversation - and refuses every other caller with none of the message's node or text.
func TestTheReferencesRouteReadsADirectMessageOnlyAsItsConversationReads(t *testing.T) {
	t.Parallel()
	handler, database, direct, _, _ := directConversationFrom(t, "alice")
	const roleDirect = "00000000-0000-4000-8000-000000000543"
	seedExec(t, database, "a direct message to a role", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, '{"kind":"user","id":"alice"}'::jsonb, 'Who reviews the dashboard?', 'role:reviewer')
	`, roleDirect)
	scopeless := personalTokenOwnedBy(t, database, "carol")
	type refusal struct {
		caller   string
		response func(path string) *httptest.ResponseRecorder
		status   int
		code     string
	}
	refusals := []refusal{
		{"a person token without the person scope, its person not in the conversation", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, handler, http.MethodGet, path, nil, scopeless)
		}, http.StatusBadRequest, "SESSION_REQUIRED"},
		{"a session outside the conversation", func(path string) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodGet, path+"&session=s2", nil)
		}, http.StatusForbidden, "THREAD_FORBIDDEN"},
		{"a session the message to the role did not reach", func(path string) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodGet, path+"&session=s-reviewer", nil)
		}, http.StatusForbidden, "THREAD_FORBIDDEN"},
	}
	for _, id := range []string{direct.ID, roleDirect} {
		for _, reference := range []string{"dispatch://TEST-1/message/" + id, "dispatch://TEST-1/message/" + id + "#b-b1"} {
			path := "/api/v1/references?to=" + url.QueryEscape(reference)
			for _, refused := range refusals {
				response := refused.response(path)
				if response.Code != refused.status || !strings.Contains(response.Body.String(), `"code":"`+refused.code+`"`) ||
					strings.Contains(response.Body.String(), "dashboard") || strings.Contains(response.Body.String(), `"node"`) {
					t.Errorf("%s reading %s: status=%d body=%s, want %d %s with none of the message's node or text",
						refused.caller, reference, response.Code, response.Body.String(), refused.status, refused.code)
				}
			}
		}
	}

	address := "dispatch://agent/s1/message/" + direct.ID
	for _, read := range []struct {
		caller   string
		response func(path string) *httptest.ResponseRecorder
	}{
		{"its session", func(path string) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodGet, path+"&session=s1", nil)
		}},
		{"a person", func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
		}},
	} {
		for _, reference := range []string{address, address + "#b-b1"} {
			response := read.response("/api/v1/references?view=node&to=" + url.QueryEscape(reference))
			if response.Code != http.StatusOK {
				t.Errorf("%s reading %s: status=%d body=%s, want 200", read.caller, reference, response.Code, response.Body.String())
				continue
			}
			if node := decodeBody[graphReferencesRead](t, response).Node; node.Ref != reference {
				t.Errorf("%s reading %s: node %+v, want it addressed as %s", read.caller, reference, node.GraphNode, reference)
			}
		}
	}
	role := dispatchRequest(t, handler, http.MethodGet, "/api/v1/references?view=node&to="+url.QueryEscape("dispatch://role/reviewer/message/"+roleDirect), nil, "bob")
	if role.Code != http.StatusOK || decodeBody[graphReferencesRead](t, role).Node.Ref != "dispatch://role/reviewer/message/"+roleDirect {
		t.Errorf("a person reading the message to the role: status=%d body=%s, want 200 addressed under the role", role.Code, role.Body.String())
	}
}
