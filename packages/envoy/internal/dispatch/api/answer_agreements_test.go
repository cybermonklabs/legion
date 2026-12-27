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

type doneToken struct {
	Session   string   `json:"session"`
	TokenName string   `json:"token_name"`
	Scopes    []string `json:"scopes"`
}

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

type donePage struct {
	Rows  []doneRow `json:"rows"`
	Total int       `json:"total"`
}

func doneAnswers(t *testing.T, handler http.Handler, login string) donePage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's answers: status=%d body=%s", login, response.Code, response.Body.String())
	}
	return decodeBody[donePage](t, response)
}

func doneRowsOf(page donePage, askID, kind string) []doneRow {
	var rows []doneRow
	for _, row := range page.Rows {
		if row.AskID == askID && row.Kind == kind {
			rows = append(rows, row)
		}
	}
	return rows
}

func doneRowOf(t *testing.T, page donePage, askID, kind string) doneRow {
	t.Helper()
	rows := doneRowsOf(page, askID, kind)
	if len(rows) != 1 {
		t.Fatalf("the answers read lists %d %s rows of ask %s, want one: %+v", len(rows), kind, askID, page.Rows)
	}
	return rows[0]
}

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

func requireEventID(t *testing.T, what string, row doneRow, event int64) {
	t.Helper()
	if row.EventID == nil || *row.EventID != event {
		t.Fatalf("%s carries event_id %v, want %d, the id of the ask.answered event that records it", what, row.EventID, event)
	}
}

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

func tokenAnswer(t *testing.T, handler http.Handler, askID, token, session, selected string) {
	t.Helper()
	if answered := answerAsToken(t, handler, askID, token, session, map[string]any{"selected": []string{selected}}); answered.Code != http.StatusOK {
		t.Fatalf("session %s answers ask %s through a personal token: status=%d body=%s", session, askID, answered.Code, answered.Body.String())
	}
}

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

	if _, err := database.Pool.Exec(ctx, `update agent_tokens set scopes = array['person'] where id = $1`, approve.ID); err != nil {
		t.Fatalf("narrow the approve token: %v", err)
	}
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

	items, _ := v2AnswerPage(t, v2AnswersRead(t, handler, "alice", "?limit=200"))
	if len(items) != len(page.Rows) {
		t.Fatalf("/api/v2 lists %d of alice's answers and replies, want the %d /api/v1 lists", len(items), len(page.Rows))
	}
	for _, item := range items {
		for _, property := range []string{"project", "root"} {
			if _, carried := item[property]; carried {
				t.Fatalf("an item of /api/v2's answers read carries %s, which only /api/v1 carries: %v", property, item)
			}
		}
		kind, askID := itemMember[string](t, item, "kind"), itemMember[string](t, item, "ask_id")
		v1 := doneRowOf(t, page, askID, kind)
		if waiting := itemMember[*string](t, item, "waiting_on_person"); (waiting == nil) != (v1.WaitingOnPerson == nil) ||
			(waiting != nil && *waiting != *v1.WaitingOnPerson) {
			t.Fatalf("/api/v2's %s on ask %s waits on %s, want /api/v1's %s", kind, askID, personOrNone(waiting), personOrNone(v1.WaitingOnPerson))
		}
		if kind == "reply" {
			for _, property := range []string{"event_id", "through_token", "agreement"} {
				if _, carried := item[property]; carried {
					t.Fatalf("a reply on /api/v2 carries %s, which only an answer carries: %v", property, item)
				}
			}
			continue
		}
		event, token := itemMember[int64](t, item, "event_id"), itemMember[*doneToken](t, item, "through_token")
		if event != *v1.EventID || !sameDoneToken(token, v1.ThroughToken) {
			t.Fatalf("/api/v2's answer to ask %s carries event_id %d and through_token %+v, want /api/v1's %d and %+v",
				askID, event, token, *v1.EventID, v1.ThroughToken)
		}
	}
}

func personOrNone(person *string) string {
	if person == nil {
		return "nobody (null or absent)"
	}
	return *person
}

// v2AnswersRead reads login's answers on /api/v2 with query, and fails unless it is answered 200.
func v2AnswersRead(t *testing.T, handler http.Handler, login, query string) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/answers"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's answers on /api/v2%s: status=%d body=%s", login, query, response.Code, response.Body.String())
	}
	return response
}

// v2AnswerPage is the items of a read of /api/v2's answers, each as its members, and its total.
func v2AnswerPage(t *testing.T, response *httptest.ResponseRecorder) ([]map[string]json.RawMessage, int) {
	t.Helper()
	var read struct {
		Items []map[string]json.RawMessage `json:"items"`
		Total int                          `json:"total"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode a read of /api/v2's answers: %v", err)
	}
	return read.Items, read.Total
}

// itemMember decodes the member name of item, and fails where item has no such member: a member
// the read declares required and nullable is null where it has no value, never absent.
func itemMember[T any](t *testing.T, item map[string]json.RawMessage, name string) T {
	t.Helper()
	raw, present := item[name]
	if !present {
		t.Fatalf("an item of /api/v2's answers read has no %s: %v", name, item)
	}
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s of an item of /api/v2's answers read: %v", name, err)
	}
	return value
}

func sameDoneToken(left, right *doneToken) bool {
	if left == nil || right == nil {
		return left == right
	}
	return left.Session == right.Session && left.TokenName == right.TokenName &&
		(left.Scopes == nil) == (right.Scopes == nil) && slices.Equal(left.Scopes, right.Scopes)
}

type markToken struct {
	Session   string `json:"session"`
	TokenName string `json:"token_name"`
}

type agreementWrite struct {
	AskID         string     `json:"ask_id"`
	AnswerEventID int64      `json:"answer_event_id"`
	Agreed        bool       `json:"agreed"`
	AgreedAt      *string    `json:"agreed_at"`
	ThroughToken  *markToken `json:"through_token"`
}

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

type agreementsPage struct {
	Rows   []agreementRow `json:"rows"`
	Total  int            `json:"total"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}

func putAgreement(t *testing.T, handler http.Handler, login, askID string, event int64, agreed bool) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/agreement",
		map[string]any{"answer_event_id": event, "agreed": agreed}, login)
}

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

func agreementsOf(t *testing.T, handler http.Handler, login, query string) agreementsPage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agreements"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's agreements%s: status=%d body=%s", login, query, response.Code, response.Body.String())
	}
	return decodeBody[agreementsPage](t, response)
}

func requireAgreementRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || decodeBody[refusedAnswer](t, response).Code != code {
		t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
}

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

func requireMadeThrough(t *testing.T, what string, token *markToken, session, name string) {
	t.Helper()
	if token == nil {
		t.Fatalf("%s carries no through_token, want one naming the token %q of session %s that made it", what, name, session)
	}
	if token.Session != session || token.TokenName != name {
		t.Fatalf("%s through_token = %+v, want session %q and token %q", what, *token, session, name)
	}
}

func requireMadeInBrowser(t *testing.T, what string, token *markToken) {
	t.Helper()
	if token != nil {
		t.Fatalf("%s carries through_token %+v, want none: the person made it in the browser", what, *token)
	}
}

func (w agreementWrite) String() string {
	agreedAt := "null"
	if w.AgreedAt != nil {
		agreedAt = *w.AgreedAt
	}
	return fmt.Sprintf("{ask %s, answer event %d, agreed %t, agreed_at %s, through_token %v}",
		w.AskID, w.AnswerEventID, w.Agreed, agreedAt, w.ThroughToken)
}

func (m *markToken) String() string {
	if m == nil {
		return "none"
	}
	return fmt.Sprintf("{session %q, token_name %q}", m.Session, m.TokenName)
}

type agentAgreement func(what string, agreed bool) agreementWrite

func requireTheBrowserMarkWins(t *testing.T, handler http.Handler, login, askID string, event int64, agent agentAgreement, session, name string) {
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

type v2Agreement struct {
	AgreedAt time.Time `json:"agreed_at"`
	Change   *struct {
		AnswerEventID int64       `json:"answer_event_id"`
		At            time.Time   `json:"at"`
		By            model.Actor `json:"by"`
	} `json:"change"`
	ThroughToken *markToken `json:"through_token"`
}

// One page of /api/v2's answers holds both kinds of item and holds to the committed document, and
// each answer carries alice's own mark as /api/v1's agreements read gives it, member by member: its
// time, the change after it, and the token the mark was made through, which is the mark's and not
// the answer's (two answers are marked another way than they were given). bob's mark on one of her
// answers is not hers. Every page of one item is the item the whole read holds at its offset, and
// the page past the last item holds none; each carries the whole read's total.
func TestTheAnswersReadOnAPIV2CarriesTheCallersOwnMarkOnEachAnswer(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	route, mounted := tourRouteIndex(served)[http.MethodGet+" /api/v2/me/answers"]
	if !mounted {
		t.Fatal("the server mounts no GET /api/v2/me/answers")
	}
	issue := createInteractionIssue(t, handler, "MARKS", "Marks on the answers read", "A spec")
	proxy := mintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
	answered := func(question string, throughToken bool) (string, int64) {
		ask := openAskAs(t, handler, issue.Key, "session-asking", question)
		if throughToken {
			tokenAnswer(t, handler, ask, proxy.Token, "session-owner-proxy", "Yes")
		} else {
			browserAnswer(t, handler, ask, "alice", "Yes", nil)
		}
		return ask, answerEventIDsOf(t, database, ask)[0]
	}
	markAnswer := func(ask string, event int64, throughToken bool) {
		if throughToken {
			tokenMarks(t, handler, proxy.Token, "session-owner-proxy", ask, event, true)
		} else {
			agreeWith(t, handler, "alice", ask, event, true)
		}
	}
	crossed := 0
	for _, way := range []struct {
		question                     string
		answeredByToken, markByToken bool
	}{
		{"Answered and marked in the browser?", false, false},
		{"Answered and marked through the token?", true, true},
		{"Answered in the browser and marked through the token?", false, true},
		{"Answered through the token and marked in the browser?", true, false},
	} {
		ask, event := answered(way.question, way.answeredByToken)
		markAnswer(ask, event, way.markByToken)
		if way.answeredByToken != way.markByToken {
			crossed++
		}
	}
	if crossed != 2 {
		t.Fatalf("UNKNOWN: %d of alice's marks are made another way than their answer was given, want 2: "+
			"without them a mark's token taken from its answer passes", crossed)
	}
	bobMarked, bobEvent := answered("Marked by bob alone?", false)
	agreeWith(t, handler, "bob", bobMarked, bobEvent, true)
	changed, firstEvent := answered("Changed after the mark?", false)
	markAnswer(changed, firstEvent, false)
	first := doneRowOf(t, doneAnswers(t, handler, "alice"), changed, "answer")
	browserAnswer(t, handler, changed, "alice", "No", &first.Answer.At)
	changeEvent := answerEventIDsOf(t, database, changed)[1]
	if replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"ask_id": bobMarked, "body": "Alice's reply.",
	}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("alice replies: status=%d body=%s", replied.Code, replied.Body.String())
	}

	if bobs := agreementsOf(t, handler, "bob", "").Rows; len(bobs) != 1 || bobs[0].AnswerEventID != bobEvent {
		t.Fatalf("bob's agreements on /api/v1 = %+v, want his one mark on alice's answer %d", bobs, bobEvent)
	}
	marks := map[int64]agreementRow{}
	for _, row := range agreementsOf(t, handler, "alice", "").Rows {
		marks[row.AnswerEventID] = row
	}
	if len(marks) != 5 || marks[firstEvent].Change == nil || marks[firstEvent].Change.AnswerEventID != changeEvent {
		t.Fatalf("alice's agreements on /api/v1 = %+v, want her five marks, the one on answer %d changed by %d", marks, firstEvent, changeEvent)
	}
	response := v2AnswersRead(t, handler, "alice", "?limit=200")
	newTourContract(t).hold(t, route, response)
	full, total := v2AnswerPage(t, response)
	kinds := map[string]int{}
	agreements := map[int64]*v2Agreement{}
	for _, item := range full {
		kind := itemMember[string](t, item, "kind")
		kinds[kind]++
		if kind == "reply" {
			for _, property := range []string{"event_id", "through_token", "agreement"} {
				if _, carried := item[property]; carried {
					t.Fatalf("alice's reply on /api/v2 carries %s, which only an answer carries: %v", property, item)
				}
			}
			continue
		}
		event := itemMember[int64](t, item, "event_id")
		agreements[event] = itemMember[*v2Agreement](t, item, "agreement")
	}
	if len(full) != 8 || total != len(full) || kinds["answer"] != 7 || kinds["reply"] != 1 || len(agreements) != 7 {
		t.Fatalf("alice's page on /api/v2 holds %d items of kinds %v and total %d, want her seven answers and one reply on one page",
			len(full), kinds, total)
	}
	for event := range marks {
		if _, listed := agreements[event]; !listed {
			t.Fatalf("alice's mark on answer event %d is on no answer of her page on /api/v2", event)
		}
	}
	for event, got := range agreements {
		mark, marked := marks[event]
		if !marked {
			if got != nil {
				t.Fatalf("answer event %d carries agreement %+v, want null: alice made no mark on it", event, *got)
			}
			continue
		}
		want, _ := json.Marshal(v2Agreement{AgreedAt: mark.AgreedAt, Change: mark.Change, ThroughToken: mark.ThroughToken})
		if held, _ := json.Marshal(got); string(held) != string(want) {
			t.Fatalf("answer event %d carries agreement %s, want alice's mark as /api/v1's agreements read gives it: %s", event, held, want)
		}
	}

	for offset := range len(full) + 1 {
		paged, pagedTotal := v2AnswerPage(t, v2AnswersRead(t, handler, "alice", "?limit=1&offset="+strconv.Itoa(offset)))
		want := "[]"
		if offset < len(full) {
			item, _ := json.Marshal(full[offset])
			want = "[" + string(item) + "]"
		}
		if got, _ := json.Marshal(paged); string(got) != want || pagedTotal != total {
			t.Fatalf("the page at offset %d = %s with total %d, want %s with the whole read's total %d", offset, got, pagedTotal, want, total)
		}
	}
}

var myAnswersHeadFixture = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-api", "my-answers-head.json")

var myAnswersVarying = regexp.MustCompile(`([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})` +
	`|(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))` +
	`|"event_id": (\d+)`)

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

// If this test fails because it is brittle, delete it.
func TestTheAnswersReadRecordsTheRowsTheDoneViewDraws(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "DONE", "The rows the Done view draws", "A spec")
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
	if strings.Count(string(v2), `"waiting_on_person"`) != 3 {
		t.Fatalf("the recorded /api/v2 answers read names waiting_on_person %d times, want once on each of its three items:\n%s",
			strings.Count(string(v2), `"waiting_on_person"`), v2)
	}
	for _, property := range []string{"event_id", "through_token", "agreement"} {
		if strings.Count(string(v2), `"`+property+`"`) != 2 {
			t.Fatalf("the recorded /api/v2 answers read names %s %d times, want once on each of the two answers and never on the reply:\n%s",
				property, strings.Count(string(v2), `"`+property+`"`), v2)
		}
	}
	if strings.Count(string(v2), `"ask_id"`) != 3 {
		t.Fatalf("the recorded /api/v2 answers read holds %d items, want the three /api/v1 lists:\n%s",
			strings.Count(string(v2), `"ask_id"`), v2)
	}

	requireRecordedAnswersRead(t, myAnswersHeadFixture, v1)
	requireRecordedAnswersRead(t, myAnswersHeadV2Fixture, v2)
}

var myAnswersHeadV2Fixture = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-api", "my-answers-head-v2.json")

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
