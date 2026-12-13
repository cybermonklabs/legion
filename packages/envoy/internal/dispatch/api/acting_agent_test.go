// acting_agent_test.go proves what Dispatch records when an agent acts on a person's own routes
// with that person's credential: the act is the person's, and the agent that made it is named
// beside them in the actor's act. The routes a session has always called are unchanged - a
// comment is still the session's own write - and the two places an act cannot simply ride along
// on a stored actor have their own records: a credential decision's access-log line, and the
// accept, which refuses a message an agent wrote for its person rather than making it the words
// the person typed.
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// actingSession is the session an agent names when it acts for its person, and actingTokenName
// the name of the personal token it presents.
const (
	actingSession   = "session-acting-for-alice"
	actingTokenName = "architect"
)

// credentialResourceScopes returns a fresh literal resource set followed by extra, independent
// of the production scope lists.
func credentialResourceScopes(extra ...string) []string {
	return append([]string{
		"inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results",
	}, extra...)
}

// mintPersonalToken mints one of login's own personal agent tokens through the route a person
// mints one on, named name and holding scopes (nil omits scopes and takes the mint's default
// resource scopes, approve and issue-create). The answer carries the plaintext once for the agent to present.
func mintPersonalToken(t *testing.T, handler http.Handler, login, name string, scopes []string) agentTokenResponse {
	t.Helper()
	body := map[string]any{"name": name}
	if scopes != nil {
		body["scopes"] = scopes
	}
	minted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", body, login)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's %q token: status=%d body=%s", login, name, minted.Code, minted.Body.String())
	}
	return decodeBody[agentTokenResponse](t, minted)
}

// answerAsToken answers askID under token, naming session in ?session= when it is given, with the
// revision a question nobody reworded carries.
func answerAsToken(t *testing.T, handler http.Handler, askID, token, session string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/v1/asks/" + askID + "/answer"
	if session != "" {
		target += "?session=" + session
	}
	if _, named := body["expected_edited_at"]; !named {
		body["expected_edited_at"] = nil
	}
	return agentRequest(t, handler, http.MethodPost, target, body, token)
}

// storedAskAnswer is the answer the ask's row holds, as every reader of it decodes it.
func storedAskAnswer(t *testing.T, database *store.Store, askID string) model.AskAnswer {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `select answer from asks where id = $1`, askID).Scan(&raw); err != nil {
		t.Fatalf("read ask %s's answer: %v", askID, err)
	}
	var answer model.AskAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("decode ask %s's answer %s: %v", askID, raw, err)
	}
	return answer
}

// requireActingToken fails t unless act names session (empty for an act that names none), the
// token row given and exactly scopes.
func requireActingToken(t *testing.T, what string, act *model.ActorAct, session string, token agentTokenResponse, scopes ...string) {
	t.Helper()
	if act == nil {
		t.Fatalf("%s carries no act, want one naming the token %q", what, token.Name)
	}
	if act.Session != session || act.TokenID != token.ID || act.TokenName != token.Name || !slices.Equal(act.Scopes, scopes) {
		t.Fatalf("%s act = %+v, want session %q, token %s %q and scopes %v", what, *act, session, token.ID, token.Name, scopes)
	}
}

// requirePersonActor fails t unless actor is the person themselves, whoever acted for them.
func requirePersonActor(t *testing.T, what string, actor model.Actor, login string) {
	t.Helper()
	if actor.Kind != "user" || actor.ID != login {
		t.Fatalf("%s actor = %s:%s, want the person %s", what, actor.Kind, actor.ID, login)
	}
}

// An answer, a review and a snooze an agent makes with its person's own token are each recorded
// as the person - the actor every reader of them matches on - with an act naming the agent: the
// session the caller named through ?session=, the token's id and name, and the scopes that token
// held at the act. A caller that names no session leaves the act naming the token alone, and a
// broker-issued token's act names the session the broker itself proved, which no caller chooses.
func TestAnAgentsAnswerReviewAndSnoozeAreRecordedAsThePersonWithItsActBesideThem(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "ACT", "Recording who acted", "A spec")
	token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)

	named := openAskAs(t, handler, issue.Key, "session-asking", "Which option, with a session named?")
	if answered := answerAsToken(t, handler, named, token.Token, actingSession, map[string]any{
		"selected": []string{"Yes"},
	}); answered.Code != http.StatusOK {
		t.Fatalf("answer with a personal token: status=%d body=%s", answered.Code, answered.Body.String())
	}
	answer := storedAskAnswer(t, database, named)
	if answer.User != "alice" {
		t.Fatalf("the stored answer's user = %q, want the person alice", answer.User)
	}
	requireActingToken(t, "the stored answer's", answer.Act, actingSession, token, credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)...)
	event := latestAskEventActor(t, database, named, "ask.answered")
	requirePersonActor(t, "the ask.answered event's", event, "alice")
	requireActingToken(t, "the ask.answered event's", event.Act, actingSession, token, credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)...)

	unnamed := openAskAs(t, handler, issue.Key, "session-asking", "Which option, with no session named?")
	if answered := answerAsToken(t, handler, unnamed, token.Token, "", map[string]any{
		"selected": []string{"No"},
	}); answered.Code != http.StatusOK {
		t.Fatalf("answer naming no session: status=%d body=%s", answered.Code, answered.Body.String())
	}
	requireActingToken(t, "the answer of a caller that named no session", storedAskAnswer(t, database, unnamed).Act,
		"", token, credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)...)

	reviewed := agentRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews?session="+actingSession,
		map[string]any{"state": "approved"}, token.Token)
	if reviewed.Code != http.StatusCreated {
		t.Fatalf("review with a personal token: status=%d body=%s", reviewed.Code, reviewed.Body.String())
	}
	review := decodeBody[model.ArtifactReview](t, reviewed)
	requirePersonActor(t, "the review's", review.Actor, "alice")
	requireActingToken(t, "the review's", review.Actor.Act, actingSession, token, credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)...)

	// The route judges a snooze against the database's now() (putAskSnooze), so the snooze is set
	// past the run on that clock, and no gap between it and the test process's can make it passed.
	snoozed := agentRequest(t, handler, http.MethodPut,
		"/api/v1/me/asks/"+named+"/snooze?session="+actingSession,
		map[string]any{"snoozed_until": databaseNow(t, database.Pool).Add(pastTheRun).UTC().Format(time.RFC3339)}, token.Token)
	if snoozed.Code != http.StatusOK {
		t.Fatalf("snooze with a personal token: status=%d body=%s", snoozed.Code, snoozed.Body.String())
	}
	// The snooze's event is owned by the ask's project and carries no issue, so it is read by
	// its type alone.
	snooze := scanEventActor(t, database, `select actor from events where type = 'user_state.updated' order by id desc limit 1`)
	requirePersonActor(t, "the snooze's", snooze, "alice")
	requireActingToken(t, "the snooze's", snooze.Act, actingSession, token, credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)...)
}

// A broker-issued token proves its own session, so the act names that session and no token row;
// a ?session= naming another session is the disagreement actingPerson refuses.
func TestABrokerTokensAnswerActsAsTheSessionTheBrokerProved(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-dev-box-token-that-answers"
	rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))

	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": "BRK", "name": "Broker",
	}); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BRK", "title": "Answered under a broker token", "spec": "# Spec",
	})
	if issue.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", issue.Code, issue.Body.String())
	}
	key := decodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key
	askID := openAskAs(t, rig.handler, key, "session-asking", "Which option?")

	answered := rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", token, map[string]any{
		"selected": []string{"Yes"}, "expected_edited_at": nil,
	}))
	if answered.Code != http.StatusOK {
		t.Fatalf("answer under a broker token: status=%d body=%s", answered.Code, answered.Body.String())
	}
	answer := storedAskAnswer(t, rig.database, askID)
	if answer.User != brokerTestPerson {
		t.Fatalf("the stored answer's user = %q, want the person %q", answer.User, brokerTestPerson)
	}
	if answer.Act == nil || answer.Act.Session != brokerTestSession || answer.Act.TokenID != "" {
		t.Fatalf("the stored answer's act = %+v, want the session the broker proved and no token row", answer.Act)
	}
	// The act records the credential's whole set: an ordinary person-scoped broker token holds
	// all ten resource scopes and issue-create, without approve.
	if !slices.Equal(answer.Act.Scopes, credentialResourceScopes(model.ScopeIssueCreate)) {
		t.Fatalf("the stored answer's act scopes = %v, want all ten resource scopes and issue-create without approve", answer.Act.Scopes)
	}
}

// An act's session is proven only where the credential proved it. A personal token proves its
// person and no session, so the session its caller names, through ?session= or the body, is
// recorded without session_proven; a broker-issued token proved its own session, so its act
// carries session_proven whether the caller names that session again or not. The answer's actor
// is the person either way, and proven either way: each credential's kind proves whom it acts for.
func TestAnActsSessionIsProvenOnlyWhereTheCredentialProvedIt(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const brokerToken = "a-dev-box-token-whose-session-is-proven"
	rig.broker.Says(brokerToken, personScopedTokenAnswer(caller.jkt))
	fixture := seedProject(t, rig, brokerTestProject, "Broker")
	personal := mintPersonalToken(t, rig.handler, brokerTestPerson, actingTokenName, nil)
	presenting := func(t *testing.T, askID, query string, body map[string]any) *httptest.ResponseRecorder {
		body["expected_edited_at"] = nil
		return rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer"+query, brokerToken, body))
	}

	for _, answer := range []struct {
		name          string
		send          func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder
		session       string
		sessionProven bool
	}{
		{"a personal token naming its session in ?session=", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			return answerAsToken(t, rig.handler, askID, personal.Token, actingSession, body)
		}, actingSession, false},
		{"a personal token naming its session in the body", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = map[string]any{"kind": "session", "id": actingSession}
			return answerAsToken(t, rig.handler, askID, personal.Token, "", body)
		}, actingSession, false},
		// A forged body: its actor says proven and names an act whose session_proven is true.
		// Both are fields the strict decode takes, so the answer is written; the act still
		// records the session the body named as not proven, which a handler that copied the
		// body's act or mark would fail.
		{"a personal token whose body says its session is proven", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = map[string]any{
				"kind": "session", "id": actingSession, "proven": true,
				"act": map[string]any{"session": actingSession, "session_proven": true},
			}
			return answerAsToken(t, rig.handler, askID, personal.Token, "", body)
		}, actingSession, false},
		{"a broker-issued token naming no session", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			return presenting(t, askID, "", body)
		}, brokerTestSession, true},
		{"a broker-issued token naming its own session in ?session=", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			return presenting(t, askID, "?session="+brokerTestSession, body)
		}, brokerTestSession, true},
		{"a broker-issued token naming its own session in the body", func(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = map[string]any{"kind": "session", "id": brokerTestSession}
			return presenting(t, askID, "", body)
		}, brokerTestSession, true},
	} {
		t.Run(answer.name, func(t *testing.T) {
			askID := openAskAs(t, rig.handler, fixture.issue, "session-asking", "Which option for "+answer.name+"?")
			answered := answer.send(t, askID, map[string]any{"selected": []string{"Yes"}})
			if answered.Code != http.StatusOK {
				t.Fatalf("answer: status=%d body=%s", answered.Code, answered.Body.String())
			}
			event := latestAskEventActor(t, rig.database, askID, "ask.answered")
			requirePersonActor(t, "the ask.answered event's", event, brokerTestPerson)
			if !event.Proven {
				t.Fatalf("the ask.answered event's actor = %+v, want its person proven", event)
			}
			for what, act := range map[string]*model.ActorAct{
				"the ask.answered event's act": event.Act,
				"the stored answer's act":      storedAskAnswer(t, rig.database, askID).Act,
			} {
				if act == nil || act.Session != answer.session || act.SessionProven != answer.sessionProven {
					t.Fatalf("%s = %+v, want session %q with session_proven %t", what, act, answer.session, answer.sessionProven)
				}
			}
		})
	}
}

// The two handlers that already decode a body actor - the answer and a person's issue state -
// take the session it names for the act, where the caller's credential proved none of its own:
// a personal token names its agent nowhere else on a route whose body is read anyway. A
// credential that did prove a session decides it, and a body naming another is refused the way
// every other disagreement about the writer is.
func TestTheBodysActorNamesTheActingSessionWhereTheCredentialProvedNone(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "ACT", "The body names the acting session", "A spec")
	token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
	askID := openAskAs(t, handler, issue.Key, "session-asking", "Which option?")

	answered := agentRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"Yes"}, "expected_edited_at": nil,
		"actor": map[string]any{"kind": "session", "id": actingSession},
	}, token.Token)
	if answered.Code != http.StatusOK {
		t.Fatalf("answer with the session in the body: status=%d body=%s", answered.Code, answered.Body.String())
	}
	requireActingToken(t, "the answer of a caller that named its session in the body",
		storedAskAnswer(t, database, askID).Act, actingSession, token, credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)...)

	state := agentRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{
		"pinned": true, "actor": map[string]any{"kind": "session", "id": actingSession},
	}, token.Token)
	if state.Code != http.StatusOK {
		t.Fatalf("pin the issue with the session in the body: status=%d body=%s", state.Code, state.Body.String())
	}
	pinned := scanEventActor(t, database, `select actor from events where type = 'user_state.updated' order by id desc limit 1`)
	requirePersonActor(t, "the pin's", pinned, "alice")
	requireActingToken(t, "the pin's", pinned.Act, actingSession, token, credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)...)
}

// A broker-issued token proves the session it acts for, so a body naming another session is 403
// ACTOR_SESSION_MISMATCH, and one naming that same session is taken.
func TestABodyActorNamingAnotherSessionThanTheCredentialProvedIsRefused(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-dev-box-token-whose-body-lies"
	rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": brokerTestProject, "name": "Broker",
	}); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": brokerTestProject, "title": "A body that names another session", "spec": "# Spec",
	})
	if issue.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", issue.Code, issue.Body.String())
	}
	key := decodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key

	refused := rig.serve(caller.presenting(t, http.MethodPost,
		"/api/v1/asks/"+openAskAs(t, rig.handler, key, "session-asking", "Whose session?")+"/answer", token, map[string]any{
			"selected": []string{"Yes"}, "expected_edited_at": nil,
			"actor": map[string]any{"kind": "session", "id": "session-someone-else"},
		}))
	if refused.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, refused).Code != "ACTOR_SESSION_MISMATCH" {
		t.Fatalf("answer naming another session: status=%d body=%s, want 403 ACTOR_SESSION_MISMATCH", refused.Code, refused.Body.String())
	}
	refusal := decodeBody[refusalAnswer](t, refused)
	if !strings.Contains(refusal.Error, "/api/v1/whoami") || strings.Contains(refusal.Error, brokerTestSession) {
		t.Fatalf("refusal = %+v, want a pointer to whoami without naming %s", refusal, brokerTestSession)
	}

	agreed := openAskAs(t, rig.handler, key, "session-asking", "The same session?")
	answered := rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/asks/"+agreed+"/answer", token, map[string]any{
		"selected": []string{"Yes"}, "expected_edited_at": nil,
		"actor": map[string]any{"kind": "session", "id": brokerTestSession},
	}))
	if answered.Code != http.StatusOK {
		t.Fatalf("answer naming the session the broker proved: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if act := storedAskAnswer(t, rig.database, agreed).Act; act == nil || act.Session != brokerTestSession {
		t.Fatalf("the stored answer's act = %+v, want the session the broker proved", act)
	}
}

// The answer an agent made is the person's own, so the person changes it from their browser
// rather than being refused as somebody else (NOT_ANSWERER), and the three reads that match an
// answer against the actor who wrote it - the ask's answer history, the person's own answers
// list and the event the broker notifies on - read it exactly as they read an answer typed in a
// browser, the act riding along on each.
func TestThePersonChangesTheAnswerTheirAgentMadeAndEveryReaderStillSeesThem(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "ACT", "Changing an agent's answer", "A spec")
	token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
	askID := openAskAs(t, handler, issue.Key, "session-asking", "Which option?")

	if answered := answerAsToken(t, handler, askID, token.Token, actingSession, map[string]any{
		"selected": []string{"Yes"}, "text": "The agent's answer.",
	}); answered.Code != http.StatusOK {
		t.Fatalf("the agent answers: status=%d body=%s", answered.Code, answered.Body.String())
	}
	agentAnswer := storedAskAnswer(t, database, askID)

	changed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"No"}, "text": "The person's own answer.",
		"expected_answer_at": agentAnswer.At.UTC().Format(time.RFC3339Nano),
	}, "alice")
	if changed.Code != http.StatusOK {
		t.Fatalf("alice changes the answer her agent made: status=%d body=%s", changed.Code, changed.Body.String())
	}
	if current := storedAskAnswer(t, database, askID); current.Act != nil || current.User != "alice" {
		t.Fatalf("the person's own answer = %+v, want alice's with no act", current)
	}

	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the ask: status=%d body=%s", read.Code, read.Body.String())
	}
	history := decodeBody[struct {
		Answers []model.AskAnswer `json:"answers"`
	}](t, read).Answers
	if len(history) != 2 {
		t.Fatalf("the ask's answer history = %+v, want the agent's answer and the person's", history)
	}
	requireActingToken(t, "the first answer in the history", history[0].Act, actingSession, token, credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)...)
	if history[1].Act != nil {
		t.Fatalf("the person's own answer in the history carries act %+v, want none", history[1].Act)
	}

	mine := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil, "alice")
	if mine.Code != http.StatusOK {
		t.Fatalf("read my answers: status=%d body=%s", mine.Code, mine.Body.String())
	}
	rows := decodeBody[displaymodel.MyAnswersResponse](t, mine).Rows
	if len(rows) != 2 || rows[0].Answer == nil || rows[1].Answer == nil {
		t.Fatalf("my answers = %+v, want both answers", rows)
	}
	// Newest first: the person's own answer, then the one their agent made.
	if rows[0].Answer.Act != nil {
		t.Fatalf("my answers' newest row carries act %+v, want none", rows[0].Answer.Act)
	}
	requireActingToken(t, "my answers' older row", rows[1].Answer.Act, actingSession, token, credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)...)

	var notified []bool
	rowsOfEvents, err := database.Pool.Query(context.Background(), `
		select notify from events where type = 'ask.answered' and payload->>'id' = $1 order by id
	`, askID)
	if err != nil {
		t.Fatalf("read the ask.answered events: %v", err)
	}
	defer rowsOfEvents.Close()
	for rowsOfEvents.Next() {
		var notify bool
		if err := rowsOfEvents.Scan(&notify); err != nil {
			t.Fatalf("scan an ask.answered event: %v", err)
		}
		notified = append(notified, notify)
	}
	if !slices.Equal(notified, []bool{true, true}) {
		t.Fatalf("the ask.answered events notify = %v, want both to notify as a browser's answer does", notified)
	}
}

// The list of what people wrote to a session carries the act of an answer an agent made for its
// person, so a session reading its own answers sees which agent answered as well as who for.
func TestTheSessionsAnswersListCarriesTheActOfAnAnswerMadeForThePerson(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	token := mintPersonalToken(t, f.handler, "alice", actingTokenName, nil)
	askID := f.ask(t, answersSession, "Which database backs the queue?")
	if answered := answerAsToken(t, f.handler, askID, token.Token, actingSession, map[string]any{
		"selected": []string{"Postgres"},
	}); answered.Code != http.StatusOK {
		t.Fatalf("the agent answers: status=%d body=%s", answered.Code, answered.Body.String())
	}
	f.publishOutbox(t)

	item := f.only(t, answersSession)
	requirePersonActor(t, "the listed answer's author", item.Author, "alice")
	requireActingToken(t, "the listed answer's author", item.Author.Act, actingSession, token, credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)...)
}

// A message an agent sent for its person is recorded as the person with its act, and the accept
// refuses it: it is never taken as the session's own user turn, because the person did not type
// it. The same message the person sends in a browser is accepted, so the act alone is what
// refuses.
func TestAMessageAnAgentSentForItsPersonIsRecordedWithItsActAndRefusedByTheAccept(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, database := newTargetedMessageHandler(t, listener.URL)
	token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)

	created := agentRequest(t, handler, http.MethodPost, "/api/v1/agents/s1/messages?session="+actingSession, map[string]any{
		"body": "Where is the dashboard?", "delivery": "aside",
	}, token.Token)
	if created.Code != http.StatusCreated {
		t.Fatalf("send a direct message with a personal token: status=%d body=%s", created.Code, created.Body.String())
	}
	message := decodeBody[model.Message](t, created)
	requirePersonActor(t, "the message's author", message.Author, "alice")
	requireActingToken(t, "the message's author", message.Author.Act, actingSession, token, credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)...)

	refused := acceptDelivery(t, handler, message.ID, 1, "s1")
	if refused.Code != http.StatusConflict || responseCode(t, refused) != "ACCEPT_WRITTEN_BY_AGENT" {
		t.Fatalf("accept a message an agent wrote: status=%d body=%s, want 409 ACCEPT_WRITTEN_BY_AGENT", refused.Code, refused.Body.String())
	}
	if len(acceptedEvents(t, database, message.ID)) != 0 {
		t.Fatal("the refused accept appended a message.accepted event")
	}

	own := postAgentMessage(t, handler, "s1", map[string]any{
		"body": "And where are the logs?", "delivery": "aside",
	}, "alice")
	if own.Code != http.StatusCreated {
		t.Fatalf("send the same message in a browser: status=%d body=%s", own.Code, own.Body.String())
	}
	typed := decodeBody[model.Message](t, own)
	if typed.Author.Act != nil {
		t.Fatalf("a browser's message carries act %+v, want none", typed.Author.Act)
	}
	if accepted := acceptDelivery(t, handler, typed.ID, 1, "s1"); accepted.Code != http.StatusOK {
		t.Fatalf("accept the message the person typed: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
}

// A comment is recorded as it always was: the route was never one only a browser could call, so
// an agent presenting its person's token writes as the session it names, with that person as the
// owner behind it and no act at all.
func TestACommentUnderAPersonalTokenIsStillTheSessionsOwnWrite(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "ACT", "Comments are unchanged", "A spec")
	token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)

	commented := agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The session's own comment.", "actor": map[string]any{"kind": "session", "id": actingSession},
	}, token.Token)
	if commented.Code != http.StatusCreated {
		t.Fatalf("comment with a personal token: status=%d body=%s", commented.Code, commented.Body.String())
	}
	commentID := decodeBody[struct {
		ID string `json:"id"`
	}](t, commented).ID

	author := storedAuthor(t, database, commentID)
	if author.Kind != "session" || author.ID != actingSession {
		t.Fatalf("the comment's author = %s:%s, want the session it named", author.Kind, author.ID)
	}
	if author.Owner == nil || *author.Owner != "alice" {
		t.Fatalf("the comment's owner = %v, want the token's owner alice", author.Owner)
	}
	if author.Act != nil {
		t.Fatalf("the comment's author carries act %+v, want none: a comment is the session's own write", author.Act)
	}
}

// A machine login's decision writes no Dispatch event - the broker records it - so the agent that
// decided for its person is named on Dispatch's own access-log line: the session the caller named,
// and otherwise the token, by its owner, with the credential beside it either way. The decision
// Dispatch relays names the token's owner as the approver, which the broker takes on Dispatch's
// word (credential_requests.go).
func TestAMachineLoginDecisionNamesTheActingAgentOnItsAccessLogLine(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	for _, test := range []struct {
		name    string
		session string
		want    []string
	}{
		{name: "a caller that names its session", session: actingSession, want: []string{
			"caller_kind=session", "caller=" + actingSession, "credential=token:alice",
		}},
		{name: "a caller that names none", session: "", want: []string{
			"caller_kind=token", "caller=alice",
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			broker := newFakeBrokerRig(t)
			handler := newCredentialTestHandler(t, broker.server.URL)
			token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
			logged := captureLog(t)

			target := "/api/v1/credential-requests/rec1/approve"
			if test.session != "" {
				target += "?session=" + test.session
			}
			approved := agentRequest(t, handler, http.MethodPost, target, map[string]any{"code": "123456"}, token.Token)
			if approved.Code != http.StatusOK {
				t.Fatalf("approve a machine login with a personal token: status=%d body=%s", approved.Code, approved.Body.String())
			}
			if want := `{"approver":"alice","code":"123456"}`; broker.lastBody != want {
				t.Fatalf("the approve sent the secrets broker %s, want %s: the token's owner is the approver", broker.lastBody, want)
			}
			lines := accessLines(t, logged)
			if len(lines) != 1 {
				t.Fatalf("the approve wrote %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			for _, want := range test.want {
				if !strings.Contains(lines[0], want) {
					t.Fatalf("access line %q does not carry %q", lines[0], want)
				}
			}
		})
	}
}

// Answering an approval request approves the document it names, so it needs approve beside asks,
// the route's own scope. A personal token narrowed to asks and an ordinary person-scoped broker
// token both hold asks without approve. Each passes the row's gate and is refused inside the
// answer (answerAsk) exactly as the gate refuses it - the code, the scope named and the challenge
// header - with the request left open. Each answers any other kind of ask, so it is the ask's kind
// alone that refuses. The broker-issued token is held to the same on PUT /api/v2/asks/{id}/state,
// the /api/v2 route that answers an ask.
func TestAnsweringAnApprovalAskNeedsTheApproveScope(t *testing.T) {
	t.Parallel()
	for _, credential := range []struct {
		name    string
		approve bool
		// holding readies the credential on rig and answers what sending an ask's answer under it
		// answers: the ask's id and the answer's body.
		holding func(t *testing.T, rig *brokerTokenRig) func(askID string, body map[string]any) *httptest.ResponseRecorder
	}{
		{"a personal token narrowed to asks", false, func(t *testing.T, rig *brokerTokenRig) func(string, map[string]any) *httptest.ResponseRecorder {
			narrow := mintPersonalToken(t, rig.handler, brokerTestPerson, "planner", []string{model.ScopeAsks})
			return func(askID string, body map[string]any) *httptest.ResponseRecorder {
				return answerAsToken(t, rig.handler, askID, narrow.Token, actingSession, body)
			}
		}},
		{"a broker-issued token acting for its person", false, func(t *testing.T, rig *brokerTokenRig) func(string, map[string]any) *httptest.ResponseRecorder {
			caller := newBrokerCaller(t)
			const token = "a-dev-box-token-that-would-answer-an-approval"
			rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
			return func(askID string, body map[string]any) *httptest.ResponseRecorder {
				body["expected_edited_at"] = nil
				return rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", token, body))
			}
		}},
		{"a broker-issued token acting for its person, on /api/v2", false, func(t *testing.T, rig *brokerTokenRig) func(string, map[string]any) *httptest.ResponseRecorder {
			caller := newBrokerCaller(t)
			const token = "a-dev-box-token-that-would-answer-an-approval-on-v2"
			rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
			return func(askID string, body map[string]any) *httptest.ResponseRecorder {
				body["state"], body["expected_edited_at"] = "answered", nil
				return rig.serve(caller.presenting(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token, body))
			}
		}},
		{"a confirmed box sign-in, on /api/v1", true, func(t *testing.T, rig *brokerTokenRig) func(string, map[string]any) *httptest.ResponseRecorder {
			caller := newBrokerCaller(t)
			const token = "confirmed-box-answer-v1"
			rig.broker.Says(token, signInApproveAnswer(caller.jkt))
			return func(askID string, body map[string]any) *httptest.ResponseRecorder {
				body["expected_edited_at"] = nil
				return rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", token, body))
			}
		}},
		{"a confirmed box sign-in, on /api/v2", true, func(t *testing.T, rig *brokerTokenRig) func(string, map[string]any) *httptest.ResponseRecorder {
			caller := newBrokerCaller(t)
			const token = "confirmed-box-answer-v2"
			rig.broker.Says(token, signInApproveAnswer(caller.jkt))
			return func(askID string, body map[string]any) *httptest.ResponseRecorder {
				body["state"], body["expected_edited_at"] = "answered", nil
				return rig.serve(caller.presenting(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token, body))
			}
		}},
	} {
		t.Run(credential.name, func(t *testing.T) {
			rig := newBrokerTokenRig(t)
			answer := credential.holding(t, rig)
			issue := createInteractionIssue(t, rig.handler, "ACT", "Approving needs approve", "A spec")

			requested := sessionRequest(t, rig.handler, http.MethodPost,
				"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": sessionActor()})
			if requested.Code != http.StatusCreated {
				t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
			}
			approvalAsk := decodeBody[struct {
				Ask struct {
					ID string `json:"id"`
				} `json:"ask"`
			}](t, requested).Ask.ID

			refused := answer(approvalAsk, map[string]any{"selected": []string{docs.ApprovalOptionApprove}})
			if credential.approve {
				if refused.Code != http.StatusOK {
					t.Fatalf("answer an approval ask with the confirmed box sign-in: status=%d body=%s, want 200", refused.Code, refused.Body.String())
				}
				if got := storedAskAnswer(t, rig.database, approvalAsk); !slices.Equal(got.Selected, []string{docs.ApprovalOptionApprove}) {
					t.Fatalf("stored approval ask answer = %+v, want the approve option", got)
				}
				return
			}
			if refused.Code != http.StatusForbidden {
				t.Fatalf("answer an approval ask without approve: status=%d body=%s, want 403", refused.Code, refused.Body.String())
			}
			body := decodeBody[refusalAnswer](t, refused)
			if body.Code != apicode.OAuthScopeRequired.V1Name() || !strings.Contains(body.Error, model.ScopeApprove) {
				t.Fatalf("the refusal = %+v, want %s naming the approve scope", body, apicode.OAuthScopeRequired.V1Name())
			}
			if got, want := refused.Header().Get("WWW-Authenticate"), insufficientScopeChallenge(model.ScopeApprove); got != want {
				t.Fatalf("the refusal's challenge = %q, want %q", got, want)
			}
			var state string
			if err := rig.database.Pool.QueryRow(context.Background(), `select state from asks where id = $1`, approvalAsk).Scan(&state); err != nil {
				t.Fatalf("read the approval ask's state: %v", err)
			}
			if state != "open" {
				t.Fatalf("the approval ask is %q after the refusal, want it still open", state)
			}

			question := openAskAs(t, rig.handler, issue.Key, "session-asking", "Which option?")
			if answered := answer(question, map[string]any{"selected": []string{"Yes"}}); answered.Code != http.StatusOK {
				t.Fatalf("answer an ordinary question with the same credential: status=%d body=%s", answered.Code, answered.Body.String())
			}
		})
	}
}

// An approval request its person answered with a credential that holds approve is answered as it
// stands, writing nothing, to that credential sending the same answer again on PUT
// /api/v2/asks/{id}/state (the no-op rule, putChangesNothing).
// A token of the same person narrowed to asks, and an ordinary person-scoped broker-issued token,
// each hold asks without approve. Both are refused 403 OAUTH_SCOPE_REQUIRED naming approve,
// with its challenge, rather than told the approval stands.
func TestTheV2NoOpAnswerOfAnApprovalAskNeedsTheApproveScope(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	handler, database := rig.handler, rig.database
	issue := createInteractionIssue(t, handler, "ACT", "Approving again needs approve", "A spec")
	approver := mintPersonalToken(t, handler, brokerTestPerson, actingTokenName, []string{model.ScopeAsks, model.ScopeApprove})
	narrow := mintPersonalToken(t, handler, brokerTestPerson, "planner", []string{model.ScopeAsks})
	caller := newBrokerCaller(t)
	const brokerToken = "a-dev-box-token-that-would-approve-again"
	rig.broker.Says(brokerToken, personScopedTokenAnswer(caller.jkt))
	requested := sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": sessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	approvalAsk := decodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID

	state := "/api/v2/asks/" + approvalAsk + "/state"
	target := state + "?session=" + actingSession
	answer := map[string]any{"state": "answered", "selected": []string{docs.ApprovalOptionApprove}, "expected_edited_at": nil}
	if approved := agentRequest(t, handler, http.MethodPut, target, answer, approver.Token); approved.Code != http.StatusOK {
		t.Fatalf("approve with a token holding approve: status=%d body=%s", approved.Code, approved.Body.String())
	}
	stored := storedAskAnswer(t, database, approvalAsk)
	answered := func() int {
		var count int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from events where issue_key = $1 and type = 'ask.answered'`, issue.Key).Scan(&count); err != nil {
			t.Fatalf("count ask.answered events: %v", err)
		}
		return count
	}
	events := answered()

	assertScopeRefused(t, "the same approval sent again by alice's token without approve",
		agentRequest(t, handler, http.MethodPut, target, answer, narrow.Token), model.ScopeApprove)
	// The broker token proves its own session, so it names none: a session parameter naming
	// another would be refused for that before the answer is read.
	assertScopeRefused(t, "the same approval sent again by alice's broker token",
		rig.serve(caller.presenting(t, http.MethodPut, state, brokerToken, answer)), model.ScopeApprove)
	again := agentRequest(t, handler, http.MethodPut, target, answer, approver.Token)
	if again.Code != http.StatusOK {
		t.Fatalf("the same approval sent again by the token that gave it: status=%d body=%s, want 200", again.Code, again.Body.String())
	}
	if after := answered(); after != events {
		t.Fatalf("the approval sent again appended %d ask.answered events, want none", after-events)
	}
	if now := storedAskAnswer(t, database, approvalAsk); !now.At.Equal(stored.At) {
		t.Fatalf("the approval sent again rewrote the answer at %v, want it kept at %v", now.At, stored.At)
	}
}

// newestEventActor is the actor of the newest event of type on issueKey, read from the issue's
// own event log as any reader of it would.
func newestEventActor(t *testing.T, handler http.Handler, issueKey, eventType string) model.Actor {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's events: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	logged := decodeBody[[]struct {
		Type  string      `json:"type"`
		Actor model.Actor `json:"actor"`
	}](t, response)
	for index := len(logged) - 1; index >= 0; index-- {
		if logged[index].Type == eventType {
			return logged[index].Actor
		}
	}
	t.Fatalf("%s holds no %s event", issueKey, eventType)
	return model.Actor{}
}

// An agent acting on its own ask and its own following is doing its own work, not its person's,
// so it is recorded as the session acting for its owner, exactly as it was before the person
// scope existed. That matters beyond the record: events.Broker.Notify reads an actor of kind
// user as a person's act and sends it on, so a session recorded as its person would be handed
// back its own reword and its own follow as deliveries. The person's scope opens the other
// half - another session's ask, another session's following - which the test after this one
// holds.
func TestAnAgentsOwnRewordAndFollowAreStillTheSessionsOwnAct(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "OWN", "An agent's own acts", "A spec")
	token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
	askID := openAskAs(t, handler, issue.Key, actingSession, "Which option?")

	reworded := agentRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID,
		map[string]any{
			"question": "Which option, as the agent rewords its own?",
			"actor":    map[string]any{"kind": "session", "id": actingSession},
		}, token.Token)
	if reworded.Code != http.StatusOK {
		t.Fatalf("the agent rewords its own ask: status=%d body=%s", reworded.Code, reworded.Body.String())
	}
	if actor := newestEventActor(t, handler, issue.Key, "ask.edited"); actor.Kind != "session" || actor.ID != actingSession || actor.Act != nil {
		t.Fatalf("ask.edited actor = %#v, want the session %s acting for its owner with no act", actor, actingSession)
	}

	// Another session's ask, since a session already follows every ask it opened and a repeated
	// PUT is a no-op with no event: the agent joining that ask is still its own act.
	otherAsk := openAskAs(t, handler, issue.Key, "session-somebody-else", "Which other option?")
	followed := agentRequest(t, handler, http.MethodPut, "/api/v1/asks/"+otherAsk+"/followers/"+actingSession,
		map[string]any{"actor": map[string]any{"kind": "session", "id": actingSession}}, token.Token)
	if followed.Code != http.StatusNoContent {
		t.Fatalf("the agent follows an ask for itself: status=%d body=%s", followed.Code, followed.Body.String())
	}
	if actor := newestEventActor(t, handler, issue.Key, "ask.follower_added"); actor.Kind != "session" || actor.ID != actingSession || actor.Act != nil {
		t.Fatalf("ask.follower_added actor = %#v, want the session %s acting for its owner with no act", actor, actingSession)
	}
}

// The other half: acting on another session's ask, or putting another session on one, is the
// person's act, so it is recorded as the person with the agent named beside them.
func TestAnAgentsActOnAnotherSessionIsRecordedAsThePerson(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "OTH", "An act for the person", "A spec")
	token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
	askID := openAskAs(t, handler, issue.Key, "session-somebody-else", "Which option?")

	reworded := agentRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID,
		map[string]any{
			"question": "Which option, as her agent words it for her?",
			"actor":    map[string]any{"kind": "session", "id": actingSession},
		}, token.Token)
	if reworded.Code != http.StatusOK {
		t.Fatalf("the agent rewords another session's ask: status=%d body=%s", reworded.Code, reworded.Body.String())
	}
	actor := newestEventActor(t, handler, issue.Key, "ask.edited")
	if actor.Kind != "user" || actor.ID != "alice" || actor.Act == nil || actor.Act.Session != actingSession {
		t.Fatalf("ask.edited actor = %#v, want alice acting through session %s", actor, actingSession)
	}

	followed := agentRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/followers/session-watching",
		map[string]any{"actor": map[string]any{"kind": "session", "id": actingSession}}, token.Token)
	if followed.Code != http.StatusNoContent {
		t.Fatalf("the agent follows the ask for another session: status=%d body=%s", followed.Code, followed.Body.String())
	}
	added := newestEventActor(t, handler, issue.Key, "ask.follower_added")
	if added.Kind != "user" || added.ID != "alice" || added.Act == nil || added.Act.Session != actingSession {
		t.Fatalf("ask.follower_added actor = %#v, want alice acting through session %s", added, actingSession)
	}
}
