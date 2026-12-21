package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This file is the Go half of dispatch://INFRA-8121's c-done-server: the answers read names the
// personal token an answer was made through (R2), and a person's agree mark endorses one answer,
// which survives a change of the answer as the old mark followed by the change (R3). It reads every
// answer through HTTP and decodes it into the file's own shapes, so it compiles against the merge
// base, where each test fails by its own name.

// doneToken is a row's through_token as this file reads it.
type doneToken struct {
	Session   string   `json:"session"`
	TokenName string   `json:"token_name"`
	Scopes    []string `json:"scopes"`
}

// doneRow is one row of GET /api/v1/me/answers as this file reads it.
type doneRow struct {
	Kind            string     `json:"kind"`
	AskID           string     `json:"ask_id"`
	Current         bool       `json:"current"`
	EventID         *int64     `json:"event_id"`
	ThroughToken    *doneToken `json:"through_token"`
	WaitingOnPerson *string    `json:"waiting_on_person"`
	Project         *string    `json:"project"`
	Root            *string    `json:"root"`
	Answer          *struct {
		At       time.Time `json:"at"`
		Selected []string  `json:"selected"`
	} `json:"answer"`
	Reply *struct {
		ID string `json:"id"`
	} `json:"reply"`
}

// donePage is GET /api/v1/me/answers as this file reads it.
type donePage struct {
	Rows  []doneRow `json:"rows"`
	Total int       `json:"total"`
}

// doneAnswers reads login's answers page, failing unless it answers 200.
func doneAnswers(t *testing.T, handler http.Handler, login string) donePage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's answers: status=%d body=%s", login, response.Code, response.Body.String())
	}
	return decodeBody[donePage](t, response)
}

// doneRowsOf is the rows of page of the kind given on the ask askID, in the page's order.
func doneRowsOf(page donePage, askID, kind string) []doneRow {
	var rows []doneRow
	for _, row := range page.Rows {
		if row.AskID == askID && row.Kind == kind {
			rows = append(rows, row)
		}
	}
	return rows
}

// doneRowOf is the one row of page of the kind given on the ask askID.
func doneRowOf(t *testing.T, page donePage, askID, kind string) doneRow {
	t.Helper()
	rows := doneRowsOf(page, askID, kind)
	if len(rows) != 1 {
		t.Fatalf("the answers read lists %d %s rows of ask %s, want one: %+v", len(rows), kind, askID, page.Rows)
	}
	return rows[0]
}

// answerEventIDsOf is the id of every ask.answered event of the ask askID, oldest first.
func answerEventIDsOf(t *testing.T, database *store.Store, askID string) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select id from events where type = 'ask.answered' and payload->>'id' = $1 order by id`, askID)
	if err != nil {
		t.Fatalf("read ask %s's answer events: %v", askID, err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan an answer event of ask %s: %v", askID, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read ask %s's answer events: %v", askID, err)
	}
	return ids
}

// requireEventID fails unless row carries the id of event as its event_id.
func requireEventID(t *testing.T, what string, row doneRow, event int64) {
	t.Helper()
	if row.EventID == nil || *row.EventID != event {
		t.Fatalf("%s carries event_id %v, want %d, the id of the ask.answered event that records it", what, row.EventID, event)
	}
}

// requireThroughToken fails unless row names the personal token it was made through with the
// session and name given and exactly scopes.
func requireThroughToken(t *testing.T, what string, row doneRow, session, name string, scopes []string) {
	t.Helper()
	token := row.ThroughToken
	if token == nil {
		t.Fatalf("%s carries no through_token, want one naming the token %q of session %s", what, name, session)
	}
	if token.Session != session || token.TokenName != name || token.Scopes == nil || !slices.Equal(token.Scopes, scopes) {
		t.Fatalf("%s through_token = %+v, want session %q, token %q and scopes %q", what, *token, session, name, scopes)
	}
}

// browserAnswer answers askID as login in the browser, choosing selected; a non-nil replaces is
// the `at` of the answer the change replaces.
func browserAnswer(t *testing.T, handler http.Handler, askID, login, selected string, replaces *time.Time) {
	t.Helper()
	body := map[string]any{"selected": []string{selected}}
	if replaces != nil {
		body["expected_answer_at"] = replaces.UTC().Format(time.RFC3339Nano)
	}
	if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", body, login); answered.Code != http.StatusOK {
		t.Fatalf("%s answers ask %s in the browser: status=%d body=%s", login, askID, answered.Code, answered.Body.String())
	}
}

// tokenAnswer answers askID through token, naming session, choosing selected.
func tokenAnswer(t *testing.T, handler http.Handler, askID, token, session, selected string) {
	t.Helper()
	if answered := answerAsToken(t, handler, askID, token, session, map[string]any{"selected": []string{selected}}); answered.Code != http.StatusOK {
		t.Fatalf("session %s answers ask %s through a personal token: status=%d body=%s", session, askID, answered.Code, answered.Body.String())
	}
}

// R2: the answers read names, for an answer made through a personal token, the session that acted
// and the scopes the token held as the act recorded them, approve only where the token held it,
// and names nothing of the kind for an answer given in the browser. Where an act recorded no
// scopes, they are the token's own, read from its row, and none where no row holds the token. Each
// answer row carries the id of the event that records it, and every row the person its ask waits
// on.
func TestTheAnswersReadNamesThePersonalTokenAnAnswerWasMadeThrough(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "DONE", "Answers made for a person", "A spec")
	approve := mintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
	personOnly := mintPersonalToken(t, handler, "alice", "helper", []string{model.ScopePerson})
	legacy := mintPersonalToken(t, handler, "alice", "legacy", []string{model.ScopePerson, model.ScopeApprove})

	approveAsk := openAskAs(t, handler, issue.Key, "session-asking", "Answered through the approve token?")
	tokenAnswer(t, handler, approveAsk, approve.Token, "session-owner-proxy", "Yes")
	personAsk := openAskAs(t, handler, issue.Key, "session-asking", "Answered through a token without approve?")
	tokenAnswer(t, handler, personAsk, personOnly.Token, "session-helper", "Yes")
	browserAsk := openAskAs(t, handler, issue.Key, "session-asking", "Answered in the browser?")
	handAskOn(t, handler, browserAsk, "bob", "alice")
	browserAnswer(t, handler, browserAsk, "alice", "Yes", nil)
	legacyAsk := openAskAs(t, handler, issue.Key, "session-asking", "Answered by an act that recorded no scopes?")
	tokenAnswer(t, handler, legacyAsk, legacy.Token, "session-legacy", "No")
	goneAsk := openAskAs(t, handler, issue.Key, "session-asking", "Answered through a token no row holds?")
	tokenAnswer(t, handler, goneAsk, personOnly.Token, "session-gone", "No")
	if replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"ask_id": browserAsk, "body": "Alice's reply.",
	}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("alice replies on the browser ask: status=%d body=%s", replied.Code, replied.Body.String())
	}

	// The act's scopes are a snapshot: narrowing the approve token after its answer narrows what it
	// may do next, never what it held when it answered.
	if _, err := database.Pool.Exec(ctx, `update agent_tokens set scopes = array['person'] where id = $1`, approve.ID); err != nil {
		t.Fatalf("narrow the approve token: %v", err)
	}
	// An act recorded before acts carried scopes: the legacy answer's act loses them, and the gone
	// answer's names a token no row holds besides.
	for _, restated := range []struct{ askID, statement string }{
		{legacyAsk, `update events set actor = actor #- '{act,scopes}' where type = 'ask.answered' and payload->>'id' = $1`},
		{goneAsk, `update events set actor = jsonb_set(actor #- '{act,scopes}', '{act,token_id}', '"00000000-0000-4000-8000-00000000dead"')
			where type = 'ask.answered' and payload->>'id' = $1`},
	} {
		if moved, err := database.Pool.Exec(ctx, restated.statement, restated.askID); err != nil || moved.RowsAffected() != 1 {
			t.Fatalf("restate the act of ask %s's answer: %d rows, %v", restated.askID, moved.RowsAffected(), err)
		}
	}

	page := doneAnswers(t, handler, "alice")
	approveRow := doneRowOf(t, page, approveAsk, "answer")
	requireEventID(t, "the approve token's answer", approveRow, answerEventIDsOf(t, database, approveAsk)[0])
	requireThroughToken(t, "the approve token's answer", approveRow, "session-owner-proxy", "owner-proxy",
		[]string{model.ScopePerson, model.ScopeApprove})

	personRow := doneRowOf(t, page, personAsk, "answer")
	requireEventID(t, "the person token's answer", personRow, answerEventIDsOf(t, database, personAsk)[0])
	requireThroughToken(t, "the person token's answer", personRow, "session-helper", "helper", []string{model.ScopePerson})

	browserRow := doneRowOf(t, page, browserAsk, "answer")
	requireEventID(t, "the browser's answer", browserRow, answerEventIDsOf(t, database, browserAsk)[0])
	if browserRow.ThroughToken != nil {
		t.Fatalf("the browser's answer carries through_token %+v, want none: the person answered in the browser", *browserRow.ThroughToken)
	}

	legacyRow := doneRowOf(t, page, legacyAsk, "answer")
	requireThroughToken(t, "the answer whose act recorded no scopes", legacyRow, "session-legacy", "legacy",
		[]string{model.ScopePerson, model.ScopeApprove})
	goneRow := doneRowOf(t, page, goneAsk, "answer")
	requireThroughToken(t, "the answer through a token no row holds", goneRow, "session-gone", "helper", []string{})

	replyRow := doneRowOf(t, page, browserAsk, "reply")
	if replyRow.EventID != nil || replyRow.ThroughToken != nil {
		t.Fatalf("the reply row carries event_id %v and through_token %v, want neither", replyRow.EventID, replyRow.ThroughToken)
	}
	for _, waits := range []struct {
		what   string
		row    doneRow
		person string
	}{
		{"the answer to the ask handed to bob", browserRow, "bob"},
		{"the reply on the ask handed to bob", replyRow, "bob"},
		{"the answer to the ask on alice's issue", approveRow, "alice"},
	} {
		if waits.row.WaitingOnPerson == nil || *waits.row.WaitingOnPerson != waits.person {
			t.Fatalf("%s carries waiting_on_person %v, want %s, the person its ask waits on", waits.what, waits.row.WaitingOnPerson, waits.person)
		}
	}

	// The history narrowing and the exact-answer metadata describe the same recorded answer.
	filtered := dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/me/answers?project=DONE&root="+issue.Key+"&through_token=owner-proxy", nil, "alice")
	if filtered.Code != http.StatusOK {
		t.Fatalf("read filtered answers: status=%d body=%s", filtered.Code, filtered.Body.String())
	}
	filteredPage := decodeBody[donePage](t, filtered)
	if filteredPage.Total != 1 || len(filteredPage.Rows) != 1 {
		t.Fatalf("filtered history = %+v, want only the owner-proxy answer", filteredPage)
	}
	filteredRow := doneRowOf(t, filteredPage, approveAsk, "answer")
	requireEventID(t, "the filtered answer", filteredRow, *approveRow.EventID)
	requireThroughToken(t, "the filtered answer", filteredRow, "session-owner-proxy", "owner-proxy",
		[]string{model.ScopePerson, model.ScopeApprove})
	if filteredRow.Project == nil || *filteredRow.Project != "DONE" ||
		filteredRow.Root == nil || *filteredRow.Root != issue.Key {
		t.Fatalf("filtered answer context = project %v root %v, want DONE and %s",
			filteredRow.Project, filteredRow.Root, issue.Key)
	}

	// V2 stands at its freeze: it lists the same items without any v1-only context or answer
	// metadata, so a client that refuses undeclared properties reads it as before.
	v2 := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/answers?limit=200", nil, "alice")
	if v2.Code != http.StatusOK {
		t.Fatalf("read alice's answers on /api/v2: status=%d body=%s", v2.Code, v2.Body.String())
	}
	var v2Page struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(v2.Body.Bytes(), &v2Page); err != nil {
		t.Fatalf("decode alice's answers on /api/v2: %v", err)
	}
	if len(v2Page.Items) != len(page.Rows) {
		t.Fatalf("/api/v2 lists %d of alice's answers and replies, want the %d /api/v1 lists", len(v2Page.Items), len(page.Rows))
	}
	for _, item := range v2Page.Items {
		for _, property := range []string{"event_id", "through_token", "waiting_on_person", "project", "root"} {
			if _, carried := item[property]; carried {
				t.Fatalf("an item of /api/v2's answers read carries %s, which only /api/v1 carries: %s", property, v2.Body.String())
			}
		}
	}
}

// markToken is a mark's through_token as this file reads it.
type markToken struct {
	Session   string `json:"session"`
	TokenName string `json:"token_name"`
}

// agreementWrite is PUT /api/v1/asks/{id}/agreement's answer as this file reads it.
type agreementWrite struct {
	AskID         string     `json:"ask_id"`
	AnswerEventID int64      `json:"answer_event_id"`
	Agreed        bool       `json:"agreed"`
	AgreedAt      *string    `json:"agreed_at"`
	ThroughToken  *markToken `json:"through_token"`
}

// agreementRow is one row of GET /api/v1/me/agreements as this file reads it.
type agreementRow struct {
	AskID         string    `json:"ask_id"`
	AnswerEventID int64     `json:"answer_event_id"`
	AnswerAt      time.Time `json:"answer_at"`
	AgreedAt      time.Time `json:"agreed_at"`
	Current       bool      `json:"current"`
	Change        *struct {
		AnswerEventID int64       `json:"answer_event_id"`
		At            time.Time   `json:"at"`
		By            model.Actor `json:"by"`
	} `json:"change"`
	ThroughToken *markToken `json:"through_token"`
}

// agreementsPage is GET /api/v1/me/agreements as this file reads it.
type agreementsPage struct {
	Rows   []agreementRow `json:"rows"`
	Total  int            `json:"total"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}

// putAgreement sends login's mark, or unmark, of the answer event records on the ask askID.
func putAgreement(t *testing.T, handler http.Handler, login, askID string, event int64, agreed bool) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/agreement",
		map[string]any{"answer_event_id": event, "agreed": agreed}, login)
}

// agreeWith marks or unmarks as putAgreement does, failing unless the route answers 200 with the
// mark it was sent.
func agreeWith(t *testing.T, handler http.Handler, login, askID string, event int64, agreed bool) agreementWrite {
	t.Helper()
	response := putAgreement(t, handler, login, askID, event, agreed)
	if response.Code != http.StatusOK {
		t.Fatalf("%s sets agreed=%t on answer event %d of ask %s: status=%d body=%s", login, agreed, event, askID, response.Code, response.Body.String())
	}
	written := decodeBody[agreementWrite](t, response)
	if written.AskID != askID || written.AnswerEventID != event || written.Agreed != agreed || (written.AgreedAt != nil) != agreed {
		t.Fatalf("%s's agreed=%t on answer event %d of ask %s answered %+v, want that mark", login, agreed, event, askID, written)
	}
	return written
}

// agreementsOf reads login's marks with query, failing unless the route answers 200.
func agreementsOf(t *testing.T, handler http.Handler, login, query string) agreementsPage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agreements"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's agreements%s: status=%d body=%s", login, query, response.Code, response.Body.String())
	}
	return decodeBody[agreementsPage](t, response)
}

// requireAgreementRefusal fails unless response is a refusal at status with code.
func requireAgreementRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || decodeBody[refusedAnswer](t, response).Code != code {
		t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
}

// R3: the agree route stores a person's mark on the answer an ask holds now, named by its event
// id, and the read returns it until agreed false takes it off. The mark is the signed-in person's
// alone: a second person's request on the same answer neither changes nor shows the first's, and
// the owner proxy's personal token, holding person and approve, reads its person's marks. A mark on
// an answer the ask no longer holds, and on an event that records none of its answers, is refused.
func TestAnAgreeMarkIsThePersonsOwnAndOnlyOnTheCurrentAnswer(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "AGREE", "Agreeing with an answer", "A spec")
	askID := openAskAs(t, handler, issue.Key, "session-asking", "Which transport?")
	otherAsk := openAskAs(t, handler, issue.Key, "session-asking", "Which region?")
	browserAnswer(t, handler, askID, "alice", "Yes", nil)
	browserAnswer(t, handler, otherAsk, "alice", "No", nil)
	row := doneRowOf(t, doneAnswers(t, handler, "alice"), askID, "answer")
	answered := answerEventIDsOf(t, database, askID)
	requireEventID(t, "alice's answer", row, answered[0])
	event := *row.EventID

	marked := agreeWith(t, handler, "alice", askID, event, true)
	read := agreementsOf(t, handler, "alice", "")
	if read.Total != 1 || len(read.Rows) != 1 || read.Limit != 50 || read.Offset != 0 {
		t.Fatalf("alice's agreements = %+v, want her one mark on the default page", read)
	}
	mark := read.Rows[0]
	if mark.AskID != askID || mark.AnswerEventID != event || !mark.Current || mark.Change != nil || !mark.AnswerAt.Equal(row.Answer.At) {
		t.Fatalf("alice's mark = %+v, want the current answer %d of ask %s, at %s, with no change", mark, event, askID, row.Answer.At)
	}
	if again := agreeWith(t, handler, "alice", askID, event, true); *again.AgreedAt != *marked.AgreedAt {
		t.Fatalf("marking the answer again answered agreed_at %s, want the first mark's %s", *again.AgreedAt, *marked.AgreedAt)
	}

	// Bob's requests on the same answer write and read his own mark alone.
	if bobs := agreementsOf(t, handler, "bob", ""); bobs.Total != 0 || len(bobs.Rows) != 0 {
		t.Fatalf("bob reads %+v before he marks anything, want no mark: alice's is hers", bobs)
	}
	agreeWith(t, handler, "bob", askID, event, false)
	if kept := agreementsOf(t, handler, "alice", ""); len(kept.Rows) != 1 || kept.Rows[0].AnswerEventID != event || !kept.Rows[0].AgreedAt.Equal(mark.AgreedAt) {
		t.Fatalf("after bob's unmark alice's agreements = %+v, want her mark as it was", kept)
	}
	bobMarked := agreeWith(t, handler, "bob", askID, event, true)
	if *bobMarked.AgreedAt == *marked.AgreedAt {
		t.Fatalf("bob's mark answered agreed_at %s, alice's own: a second person's mark shows the first's", *bobMarked.AgreedAt)
	}
	if bobs := agreementsOf(t, handler, "bob", ""); len(bobs.Rows) != 1 || bobs.Rows[0].AgreedAt.Equal(mark.AgreedAt) {
		t.Fatalf("bob's agreements = %+v, want his own one mark", bobs)
	}
	agreeWith(t, handler, "bob", askID, event, false)
	if kept := agreementsOf(t, handler, "alice", ""); len(kept.Rows) != 1 || !kept.Rows[0].AgreedAt.Equal(mark.AgreedAt) {
		t.Fatalf("after bob took his mark off alice's agreements = %+v, want her mark as it was", kept)
	}

	// The owner proxy's personal token reads its person's marks, and the read narrows to the asks
	// it names.
	proxy := mintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
	viaToken := agentRequest(t, handler, http.MethodGet, "/api/v1/me/agreements?ask="+askID, nil, proxy.Token)
	if viaToken.Code != http.StatusOK {
		t.Fatalf("the owner proxy's token reads alice's agreements: status=%d body=%s", viaToken.Code, viaToken.Body.String())
	}
	if proxied := decodeBody[agreementsPage](t, viaToken); len(proxied.Rows) != 1 || proxied.Rows[0].AnswerEventID != event {
		t.Fatalf("the owner proxy's token read %+v, want alice's one mark", proxied)
	}
	if narrowed := agreementsOf(t, handler, "alice", "?ask="+otherAsk); narrowed.Total != 0 || len(narrowed.Rows) != 0 {
		t.Fatalf("alice's agreements on the other ask = %+v, want none", narrowed)
	}
	requireAgreementRefusal(t, "an ask list holding no ask id", dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agreements?ask=not-an-ask", nil, "alice"),
		http.StatusBadRequest, "INVALID_QUERY")

	agreeWith(t, handler, "alice", askID, event, false)
	if cleared := agreementsOf(t, handler, "alice", ""); cleared.Total != 0 || len(cleared.Rows) != 0 {
		t.Fatalf("after agreed false alice's agreements = %+v, want none", cleared)
	}

	// Refused: a body that names no answer, an event of another ask, an event nothing records, and
	// an answer the ask no longer holds.
	missing := dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/agreement", map[string]any{"agreed": true}, "alice")
	requireAgreementRefusal(t, "a mark naming no answer", missing, http.StatusBadRequest, "INVALID_BODY")
	requireAgreementRefusal(t, "a mark on another ask's answer", putAgreement(t, handler, "alice", askID, answerEventIDsOf(t, database, otherAsk)[0], true),
		http.StatusConflict, "ANSWER_NOT_FOUND")
	requireAgreementRefusal(t, "a mark on an event nothing records", putAgreement(t, handler, "alice", askID, event+1_000_000, true),
		http.StatusConflict, "ANSWER_NOT_FOUND")
	browserAnswer(t, handler, askID, "alice", "No", &row.Answer.At)
	requireAgreementRefusal(t, "a mark on the replaced answer", putAgreement(t, handler, "alice", askID, event, true),
		http.StatusConflict, "ANSWER_NOT_CURRENT")
	if refused := agreementsOf(t, handler, "alice", ""); len(refused.Rows) != 0 {
		t.Fatalf("after the refused marks alice's agreements = %+v, want none", refused)
	}
}

// tokenMarks marks, or with agreed false unmarks, through the personal token token and naming
// session, the answer event records on the ask askID, failing unless the route answers 200 on that
// answer. It returns the mark as the route answers it, which the person's own mark can decide.
func tokenMarks(t *testing.T, handler http.Handler, token, session, askID string, event int64, agreed bool) agreementWrite {
	t.Helper()
	response := agentRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/agreement?session="+session,
		map[string]any{"answer_event_id": event, "agreed": agreed}, token)
	if response.Code != http.StatusOK {
		t.Fatalf("session %s sets agreed=%t on answer event %d of ask %s through a personal token: status=%d body=%s",
			session, agreed, event, askID, response.Code, response.Body.String())
	}
	written := decodeBody[agreementWrite](t, response)
	if written.AskID != askID || written.AnswerEventID != event {
		t.Fatalf("session %s's agreed=%t on answer event %d of ask %s answered %+v, want that answer", session, agreed, event, askID, written)
	}
	return written
}

// markOf is the one row of page that marks the answer event records.
func markOf(t *testing.T, page agreementsPage, event int64) agreementRow {
	t.Helper()
	var found []agreementRow
	for _, row := range page.Rows {
		if row.AnswerEventID == event {
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the agreements read holds %d marks on answer event %d, want one: %+v", len(found), event, page.Rows)
	}
	return found[0]
}

// requireMadeThrough fails unless token names the personal token name, presented by session, as
// the mark's maker.
func requireMadeThrough(t *testing.T, what string, token *markToken, session, name string) {
	t.Helper()
	if token == nil {
		t.Fatalf("%s carries no through_token, want one naming the token %q of session %s that made it", what, name, session)
	}
	if token.Session != session || token.TokenName != name {
		t.Fatalf("%s through_token = %+v, want session %q and token %q", what, *token, session, name)
	}
}

// requireMadeInBrowser fails unless token is absent: the person made the mark in the browser.
func requireMadeInBrowser(t *testing.T, what string, token *markToken) {
	t.Helper()
	if token != nil {
		t.Fatalf("%s carries through_token %+v, want none: the person made it in the browser", what, *token)
	}
}

// String spells a mark as a failure names it: its agreed_at and maker, not their addresses.
func (w agreementWrite) String() string {
	agreedAt := "null"
	if w.AgreedAt != nil {
		agreedAt = *w.AgreedAt
	}
	return fmt.Sprintf("{ask %s, answer event %d, agreed %t, agreed_at %s, through_token %v}",
		w.AskID, w.AnswerEventID, w.Agreed, agreedAt, w.ThroughToken)
}

// String spells a mark's maker as a failure names it, "none" for a mark made in the browser.
func (m *markToken) String() string {
	if m == nil {
		return "none"
	}
	return fmt.Sprintf("{session %q, token_name %q}", m.Session, m.TokenName)
}

// agentAgreement sends one PUT /api/v1/asks/{id}/agreement an agent writes for the person, agreed
// or not, on the answer a test drives, and returns the mark as the route answers it; what names
// the write in a failure.
type agentAgreement func(what string, agreed bool) agreementWrite

// requireTheBrowserMarkWins drives the marks agent writes for login, which name session and the
// token name (empty for a signed-in session) as their maker, and login's own marks in the browser,
// on the answer event records of the ask askID, and fails unless the person's own browser mark is
// never lost to the agent. Every step reads the route's answer and the read
// (GET /api/v1/me/agreements) alike:
//   - the agent marks, a second mark of its keeps its first agreed_at, and its unmark takes its own
//     mark off;
//   - the person's browser mark over the agent's replaces it, and a second one keeps its agreed_at;
//   - the agent's mark and unmark over the person's browser mark change nothing, and the route
//     answers the person's mark, agreed, with its agreed_at and no through_token;
//   - the person's own unmark takes any mark off: their own, and the agent's.
//
// It is no helper (t.Helper), so a failure names the step's own line.
func requireTheBrowserMarkWins(t *testing.T, handler http.Handler, login, askID string, event int64, agent agentAgreement, session, name string) {
	// stored is login's mark on event as the read answers it, nil where there is none.
	stored := func() *agreementRow {
		t.Helper()
		for _, row := range agreementsOf(t, handler, login, "?ask="+askID).Rows {
			if row.AnswerEventID == event {
				return &row
			}
		}
		return nil
	}
	requireAgentMark := func(what string, written agreementWrite) {
		t.Helper()
		if !written.Agreed || written.AgreedAt == nil {
			t.Fatalf("%s answered %+v, want a mark", what, written)
		}
		requireMadeThrough(t, what+", as the route answers it", written.ThroughToken, session, name)
		mark := stored()
		if mark == nil {
			t.Fatalf("after %s the read holds no mark on answer event %d, want the agent's", what, event)
		}
		requireMadeThrough(t, what+", in the read", mark.ThroughToken, session, name)
	}
	requireBrowserMark := func(what string, written agreementWrite, agreedAt string) {
		t.Helper()
		if !written.Agreed || written.AgreedAt == nil || *written.AgreedAt != agreedAt || written.ThroughToken != nil {
			t.Fatalf("%s answered %+v, want %s's browser mark agreed at %s, with no through_token", what, written, login, agreedAt)
		}
		want, err := time.Parse(time.RFC3339Nano, agreedAt)
		if err != nil {
			t.Fatalf("read the agreed_at %q the route answered: %v", agreedAt, err)
		}
		if mark := stored(); mark == nil || mark.ThroughToken != nil || !mark.AgreedAt.Equal(want) {
			t.Fatalf("after %s the read holds %+v, want %s's browser mark agreed at %s, with no through_token", what, mark, login, agreedAt)
		}
	}
	requireNoMark := func(what string) {
		t.Helper()
		if mark := stored(); mark != nil {
			t.Fatalf("after %s the read holds %+v, want no mark on answer event %d", what, *mark, event)
		}
	}

	first := agent("the agent's mark", true)
	requireAgentMark("the agent's mark", first)
	again := agent("the agent's second mark", true)
	requireAgentMark("the agent's second mark", again)
	if *again.AgreedAt != *first.AgreedAt {
		t.Fatalf("the agent's second mark answered agreed_at %s, want its first one's %s", *again.AgreedAt, *first.AgreedAt)
	}
	if off := agent("the agent's unmark of its own mark", false); off.Agreed || off.AgreedAt != nil || off.ThroughToken != nil {
		t.Fatalf("the agent's unmark of its own mark answered %+v, want no mark", off)
	}
	requireNoMark("the agent's unmark of its own mark")

	requireAgentMark("the agent's mark before the person's", agent("the agent's mark before the person's", true))
	person := agreeWith(t, handler, login, askID, event, true)
	requireBrowserMark("the person's browser mark over the agent's", person, *person.AgreedAt)
	requireBrowserMark("the person's second browser mark", agreeWith(t, handler, login, askID, event, true), *person.AgreedAt)

	requireBrowserMark("the agent's mark over the person's browser mark",
		agent("the agent's mark over the person's browser mark", true), *person.AgreedAt)
	requireBrowserMark("the agent's unmark of the person's browser mark",
		agent("the agent's unmark of the person's browser mark", false), *person.AgreedAt)

	agreeWith(t, handler, login, askID, event, false)
	requireNoMark("the person's unmark of their own mark")
	requireAgentMark("the agent's mark after the person's unmark", agent("the agent's mark after the person's unmark", true))
	agreeWith(t, handler, login, askID, event, false)
	requireNoMark("the person's unmark of the agent's mark")
}

// R3, read by the owner proxy: a mark records who made it. A mark the owner proxy writes through
// the person's personal token, holding person and approve, names the session and the token that
// made it (through_token), in the route's answer and in the read, also as the token reads it, so
// no reader takes it for the person's own agreement; a mark the person makes in the browser names
// none. The person's browser mark is never lost to the proxy (requireTheBrowserMarkWins).
func TestAnAgreeMarkRecordsWhetherAPersonalTokenMadeIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "MAKER", "Who agreed", "A spec")
	proxy := mintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
	const proxySession = "session-owner-proxy"
	proxyAsk := openAskAs(t, handler, issue.Key, "session-asking", "Which transport?")
	tokenAnswer(t, handler, proxyAsk, proxy.Token, proxySession, "Yes")
	browserAsk := openAskAs(t, handler, issue.Key, "session-asking", "Which region?")
	browserAnswer(t, handler, browserAsk, "alice", "No", nil)
	proxyEvent := answerEventIDsOf(t, database, proxyAsk)[0]
	browserEvent := answerEventIDsOf(t, database, browserAsk)[0]

	byProxy := tokenMarks(t, handler, proxy.Token, proxySession, proxyAsk, proxyEvent, true)
	requireMadeThrough(t, "the owner proxy's mark as the route answers it", byProxy.ThroughToken, proxySession, "owner-proxy")
	byAlice := agreeWith(t, handler, "alice", browserAsk, browserEvent, true)
	requireMadeInBrowser(t, "alice's browser mark as the route answers it", byAlice.ThroughToken)
	read := agreementsOf(t, handler, "alice", "")
	requireMadeThrough(t, "the owner proxy's mark in alice's agreements", markOf(t, read, proxyEvent).ThroughToken, proxySession, "owner-proxy")
	requireMadeInBrowser(t, "alice's browser mark in alice's agreements", markOf(t, read, browserEvent).ThroughToken)
	// The proxy reads the same of its own mark through the token.
	viaToken := agentRequest(t, handler, http.MethodGet, "/api/v1/me/agreements?ask="+proxyAsk, nil, proxy.Token)
	if viaToken.Code != http.StatusOK {
		t.Fatalf("the owner proxy's token reads alice's agreements: status=%d body=%s", viaToken.Code, viaToken.Body.String())
	}
	requireMadeThrough(t, "the owner proxy's mark as its token reads it", markOf(t, decodeBody[agreementsPage](t, viaToken), proxyEvent).ThroughToken,
		proxySession, "owner-proxy")

	requireTheBrowserMarkWins(t, handler, "alice", proxyAsk, proxyEvent, func(what string, agreed bool) agreementWrite {
		t.Helper()
		return tokenMarks(t, handler, proxy.Token, proxySession, proxyAsk, proxyEvent, agreed)
	}, proxySession, "owner-proxy")
}

// R3, read by the owner proxy: a mark a signed-in session makes for its person is an agent's mark
// too. A dev box session's broker-issued token acting as its person (personScopedTokenAnswer),
// which proves its session and presents no personal token, writes a mark that names that session
// and no token (through_token), in the route's answer and in the read, so no reader takes it for
// the person's own agreement, and the person's browser mark is never lost to it
// (requireTheBrowserMarkWins).
func TestAnAgreeMarkASignedInSessionMadeNamesThatSession(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-signed-in-session-token"
	rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
	issue := createInteractionIssue(t, rig.handler, "SIGNED", "Agreed by a signed-in session", "A spec")
	askID := openAskAs(t, rig.handler, issue.Key, "session-asking", "Which transport?")
	browserAnswer(t, rig.handler, askID, brokerTestPerson, "Yes", nil)
	event := answerEventIDsOf(t, rig.database, askID)[0]

	// The session's token names its session itself, so the request names none.
	requireTheBrowserMarkWins(t, rig.handler, brokerTestPerson, askID, event, func(what string, agreed bool) agreementWrite {
		t.Helper()
		response := rig.serve(caller.presenting(t, http.MethodPut, "/api/v1/asks/"+askID+"/agreement", token,
			map[string]any{"answer_event_id": event, "agreed": agreed}))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		written := decodeBody[agreementWrite](t, response)
		if written.AskID != askID || written.AnswerEventID != event {
			t.Fatalf("%s answered %+v, want the answer on answer event %d of ask %s", what, written, event, askID)
		}
		return written
	}, brokerTestSession, "")
}

// R3: a mark endorses the answer the ask held when the person marked it. Once the answer changes,
// the read returns the old mark on the old answer's event, no longer current, followed by the
// change, and no mark on the new answer: once for an answer the owner proxy gave through the
// person's approve token that the person then changed in the browser, and once for an answer the
// person gave and changed in the browser.
func TestAnAgreeMarkStaysOnTheAnswerItEndorsedWhenTheAnswerChanges(t *testing.T) {
	t.Parallel()
	for _, start := range []struct {
		name    string
		session string
	}{
		{"an answer through the approve token", "session-owner-proxy"},
		{"an answer in the browser", ""},
	} {
		t.Run(start.name, func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			issue := createInteractionIssue(t, handler, "CHANGE", "A changed answer", "A spec")
			askID := openAskAs(t, handler, issue.Key, "session-asking", "Which transport?")
			if start.session != "" {
				proxy := mintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
				tokenAnswer(t, handler, askID, proxy.Token, start.session, "Yes")
			} else {
				browserAnswer(t, handler, askID, "alice", "Yes", nil)
			}
			first := doneRowOf(t, doneAnswers(t, handler, "alice"), askID, "answer")
			if (first.ThroughToken != nil) != (start.session != "") {
				t.Fatalf("the first answer's through_token = %+v, want one exactly for the token's answer", first.ThroughToken)
			}
			requireEventID(t, "the first answer", first, answerEventIDsOf(t, database, askID)[0])
			agreeWith(t, handler, "alice", askID, *first.EventID, true)

			browserAnswer(t, handler, askID, "alice", "No", &first.Answer.At)
			events := answerEventIDsOf(t, database, askID)
			if len(events) != 2 {
				t.Fatalf("ask %s has answer events %v, want the first answer's and the change's", askID, events)
			}
			changed := doneAnswers(t, handler, "alice")
			var newer *doneRow
			for _, row := range doneRowsOf(changed, askID, "answer") {
				if row.EventID != nil && *row.EventID == events[1] {
					newer = &row
				}
			}
			if newer == nil || !newer.Current {
				t.Fatalf("the answers read = %+v, want the change as the ask's current answer, event %d", changed.Rows, events[1])
			}

			read := agreementsOf(t, handler, "alice", "")
			if len(read.Rows) != 1 {
				t.Fatalf("alice's agreements after the change = %+v, want the one mark on the first answer", read)
			}
			mark := read.Rows[0]
			if mark.AnswerEventID != *first.EventID || mark.Current {
				t.Fatalf("alice's mark after the change = %+v, want the first answer %d, no longer current", mark, *first.EventID)
			}
			change := mark.Change
			if change == nil || change.AnswerEventID != events[1] || !change.At.Equal(newer.Answer.At) {
				t.Fatalf("alice's mark after the change carries change %+v, want the change, event %d at %s", change, events[1], newer.Answer.At)
			}
			if change.By.Kind != "user" || change.By.ID != "alice" || change.By.Act != nil {
				t.Fatalf("the change was made by %+v, want alice in the browser, with no act", change.By)
			}
			for _, row := range read.Rows {
				if row.AnswerEventID == events[1] {
					t.Fatalf("alice's agreements hold a mark on the new answer %d: %+v", events[1], row)
				}
			}
		})
	}
}

// myAnswersHeadFixture is where TestTheAnswersReadRecordsTheRowsTheDoneViewDraws commits the
// answers read, from this package's directory.
var myAnswersHeadFixture = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-api", "my-answers-head.json")

// myAnswersVarying matches, in the encoded answers read, each value that differs from one run to
// the next, the value alone being the one group that matched: a uuid, a time in RFC 3339, and an
// event id.
var myAnswersVarying = regexp.MustCompile(`([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})` +
	`|(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))` +
	`|"event_id": (\d+)`)

// normalizeMyAnswers replaces each value of encoded that myAnswersVarying matches with a stand-in
// of the same form, so a value that recurs gets the same stand-in each time and every run writes
// the same bytes. The nth uuid in order of first appearance is 00000000-0000-4000-8000-<n in 12
// digits>. Times and event ids keep their order: the nth earliest time is n seconds past
// 2026-01-01T00:00:00Z and the nth smallest event id is n, so the rows still read newest first and
// a later answer still has the larger event id.
func normalizeMyAnswers(t *testing.T, encoded []byte) []byte {
	t.Helper()
	kinds := []string{1: "uuid", 2: "time", 3: "event"}
	type found struct {
		start, end int
		kind       string
		value      string
	}
	var matches []found
	distinct := map[string][]string{}
	for _, match := range myAnswersVarying.FindAllSubmatchIndex(encoded, -1) {
		for group := 1; group < len(kinds); group++ {
			start, end := match[2*group], match[2*group+1]
			if start < 0 {
				continue
			}
			value := string(encoded[start:end])
			if !slices.Contains(distinct[kinds[group]], value) {
				distinct[kinds[group]] = append(distinct[kinds[group]], value)
			}
			matches = append(matches, found{start, end, kinds[group], value})
			break
		}
	}
	slices.SortFunc(distinct["time"], func(left, right string) int {
		leftTime, leftErr := time.Parse(time.RFC3339Nano, left)
		rightTime, rightErr := time.Parse(time.RFC3339Nano, right)
		if leftErr != nil || rightErr != nil {
			t.Fatalf("a time of the answers read is no RFC 3339 time: %q, %q", left, right)
		}
		return leftTime.Compare(rightTime)
	})
	slices.SortFunc(distinct["event"], func(left, right string) int {
		leftID, leftErr := strconv.ParseInt(left, 10, 64)
		rightID, rightErr := strconv.ParseInt(right, 10, 64)
		if leftErr != nil || rightErr != nil {
			t.Fatalf("an event id of the answers read is no integer: %q, %q", left, right)
		}
		return cmp.Compare(leftID, rightID)
	})
	epoch := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stands := map[string]string{}
	for kind, values := range distinct {
		for index, value := range values {
			n := index + 1
			switch kind {
			case "uuid":
				stands[kind+" "+value] = fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
			case "time":
				stands[kind+" "+value] = epoch.Add(time.Duration(n) * time.Second).Format(time.RFC3339)
			default:
				stands[kind+" "+value] = strconv.Itoa(n)
			}
		}
	}
	var normalized []byte
	last := 0
	for _, match := range matches {
		normalized = append(normalized, encoded[last:match.start]...)
		normalized = append(normalized, stands[match.kind+" "+match.value]...)
		last = match.end
	}
	return append(normalized, encoded[last:]...)
}

// The answers read as the head serves it, recorded for the web half of dispatch://INFRA-8121:
// packages/contracts/fixtures/dispatch-api/my-answers-head.json holds GET /api/v1/me/answers's
// body for a person with an answer they gave in the browser, an answer the owner proxy gave
// through their approve token on an ask handed to bob (through_token, event_id, waiting_on_person),
// and a reply, and my-answers-head-v2.json beside it GET /api/v2/me/answers's body for the same
// rows, which carries none of the three. Their ids, times and event ids are replaced by stand-ins
// that keep the order of the times and of the event ids (normalizeMyAnswers). A web unit test
// reads each with the merge base's schema of its version, so a property the read renamed or took
// away, or one /api/v2 does not declare, is named there. Rewrite both with
// `go test ./internal/dispatch/api -run '^TestTheAnswersReadRecordsTheRowsTheDoneViewDraws$' -update`.
func TestTheAnswersReadRecordsTheRowsTheDoneViewDraws(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "DONE", "The rows the Done view draws", "A spec")
	setIssuePriority(t, handler, issue.Key, 1)
	moved := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{
		"status": "in_progress",
	}, "alice")
	if moved.Code != http.StatusOK {
		t.Fatalf("move the answer owner: status=%d body=%s", moved.Code, moved.Body.String())
	}
	proxy := mintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
	browserAsk := openAskAs(t, handler, issue.Key, "session-asking", "Which transport?")
	browserAnswer(t, handler, browserAsk, "alice", "Yes", nil)
	proxyAsk := openAskAs(t, handler, issue.Key, "session-asking", "Which region?")
	handAskOn(t, handler, proxyAsk, "bob", "alice")
	if answered := answerAsToken(t, handler, proxyAsk, proxy.Token, "session-owner-proxy", map[string]any{
		"selected": []string{"No"}, "text": "The owner proxy's answer.",
	}); answered.Code != http.StatusOK {
		t.Fatalf("the owner proxy answers: status=%d body=%s", answered.Code, answered.Body.String())
	}
	replyAsk := openAskAs(t, handler, issue.Key, "session-asking", "Which database?")
	if replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"ask_id": replyAsk, "body": "Alice's reply.",
	}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("alice replies: status=%d body=%s", replied.Code, replied.Body.String())
	}

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read alice's answers: status=%d body=%s", response.Code, response.Body.String())
	}
	page := decodeBody[donePage](t, response)
	if len(page.Rows) != 3 {
		t.Fatalf("alice's answers = %+v, want the reply, the owner proxy's answer and her own", page.Rows)
	}
	requireThroughToken(t, "the owner proxy's answer", doneRowOf(t, page, proxyAsk, "answer"), "session-owner-proxy", "owner-proxy",
		[]string{model.ScopePerson, model.ScopeApprove})
	if row := doneRowOf(t, page, proxyAsk, "answer"); row.EventID == nil || row.WaitingOnPerson == nil || *row.WaitingOnPerson != "bob" {
		t.Fatalf("the owner proxy's answer = %+v, want its event_id and bob as the person its ask waits on", row)
	}
	if row := doneRowOf(t, page, browserAsk, "answer"); row.EventID == nil || row.ThroughToken != nil {
		t.Fatalf("alice's own answer = %+v, want its event_id and no through_token", row)
	}
	doneRowOf(t, page, replyAsk, "reply")
	v1 := recordedAnswersRead(t, response)
	if strings.Count(string(v1), `"through_token"`) != 1 {
		t.Fatalf("the recorded answers read names through_token %d times, want once, on the owner proxy's answer:\n%s",
			strings.Count(string(v1), `"through_token"`), v1)
	}

	v2Response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/answers", nil, "alice")
	if v2Response.Code != http.StatusOK {
		t.Fatalf("read alice's answers on /api/v2: status=%d body=%s", v2Response.Code, v2Response.Body.String())
	}
	v2 := recordedAnswersRead(t, v2Response)
	for _, property := range []string{"event_id", "through_token", "waiting_on_person", "issue_status", "priority", "resolved_priority", "priority_from"} {
		if strings.Contains(string(v2), `"`+property+`"`) {
			t.Fatalf("the recorded /api/v2 answers read carries %s, which only /api/v1 carries:\n%s", property, v2)
		}
	}
	if strings.Count(string(v2), `"ask_id"`) != 3 {
		t.Fatalf("the recorded /api/v2 answers read holds %d items, want the three /api/v1 lists:\n%s",
			strings.Count(string(v2), `"ask_id"`), v2)
	}

	requireRecordedAnswersRead(t, myAnswersHeadFixture, v1)
	requireRecordedAnswersRead(t, myAnswersHeadV2Fixture, v2)
}

// myAnswersHeadV2Fixture is where TestTheAnswersReadRecordsTheRowsTheDoneViewDraws commits the
// /api/v2 answers read, from this package's directory.
var myAnswersHeadV2Fixture = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-api", "my-answers-head-v2.json")

// recordedAnswersRead is the body of response as a fixture records it: its keys sorted, indented,
// ending in a newline, every varying value replaced by its stand-in (normalizeMyAnswers).
func recordedAnswersRead(t *testing.T, response *httptest.ResponseRecorder) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.UseNumber()
	var body any
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode the answers read: %v", err)
	}
	encoded, err := json.MarshalIndent(body, "", "  ")
	if err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	return normalizeMyAnswers(t, append(encoded, '\n'))
}

// requireRecordedAnswersRead writes got to path under -update, and otherwise fails unless path
// holds exactly got.
func requireRecordedAnswersRead(t *testing.T, path string, got []byte) {
	t.Helper()
	if *updateFixtures {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", path)
		return
	}
	const rewrite = "go test ./internal/dispatch/api -run '^TestTheAnswersReadRecordsTheRowsTheDoneViewDraws$' -update"
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s (%s writes it): %v", path, rewrite, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the answers read this run served; when the change is meant, rewrite it with %s:\n%s",
			path, rewrite, got)
	}
}
