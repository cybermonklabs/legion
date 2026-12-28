package api

import (
	"context"
	"net/http"
	"net/url"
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
