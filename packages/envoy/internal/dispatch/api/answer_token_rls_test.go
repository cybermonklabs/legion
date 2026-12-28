package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func answerTokenProjectionServer(t *testing.T) (http.Handler, *store.Store, Deps, *server) {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	deps.Store = served.deps.Store
	if !deps.Store.Pool.IsRequest() {
		t.Fatal("answer token projections are not using the request pool")
	}
	seedExec(t, database, "the isolated answer-token Server policy", `
		alter table agent_tokens enable row level security;
		create policy answer_token_projection_false on agent_tokens as restrictive to dispatch_app
		using (false) with check (false)
	`)
	return handler, database, deps, served
}

func TestAnswerTokenProjectionKeepsContentAndOwnership(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := answerTokenProjectionServer(t)
	issue := createInteractionIssue(t, handler, "ANSBOUND", "Answer token projection", "A spec")
	proxy := mintPersonalToken(t, handler, "alice", "recorded-answer-maker", []string{model.ScopePerson, model.ScopeApprove})
	other := mintPersonalToken(t, handler, "bob", "other-person-token", []string{model.ScopePerson, model.ScopeApprove})
	answer := func(question, session string) string {
		t.Helper()
		id := openAskAs(t, handler, issue.Key, "projection-asking", question)
		tokenAnswer(t, handler, id, proxy.Token, session, "Yes")
		return id
	}
	legacy := answer("Visible legacy answer", "projection-legacy")
	recorded := answer("Visible recorded answer", "projection-recorded")
	foreign := answer("Visible answer naming another person's token", "projection-foreign")
	hiddenAsk := answer("Hidden projection ask", "projection-hidden-ask")
	hiddenEvent := answer("Visible ask with hidden answer event", "projection-hidden-event")
	bobAsk := openAskAs(t, handler, issue.Key, "projection-asking", "Bob's answer")
	handAskOn(t, handler, bobAsk, "bob", "alice")
	browserAnswer(t, handler, bobAsk, "bob", "No", nil)
	seedExec(t, database, "legacy and cross-person token attribution", `
		update events set actor = actor #- '{act,scopes}'
		where type = 'ask.answered' and payload->>'id' = $1;
	`, legacy)
	seedExec(t, database, "a foreign token reference", `
		update events set actor = jsonb_set(actor #- '{act,scopes}', '{act,token_id}', to_jsonb($2::text))
		where type = 'ask.answered' and payload->>'id' = $1
	`, foreign, other.ID)
	seedExec(t, database, "current token metadata differs from recorded attribution", `
		update agent_tokens set name = 'current-answer-maker', scopes = array['person'] where id = $1
	`, proxy.ID)
	seedExec(t, database, "hidden ask and event controls", fmt.Sprintf(`
		create policy answer_projection_hidden_ask on asks as restrictive to dispatch_app
		using (id <> '%s'::uuid);
		create policy answer_projection_hidden_event on events as restrictive to dispatch_app
		using (payload->>'id' is distinct from '%s')
	`, hiddenAsk, hiddenEvent))

	page := doneAnswers(t, handler, " ALICE ")
	if page.Total != 3 || len(page.Rows) != 3 {
		t.Fatalf("Alice's visible answer page = %+v, want three own visible answers", page)
	}
	requireThroughToken(t, "legacy scopes from the owned token", doneRowOf(t, page, legacy, "answer"),
		"projection-legacy", "recorded-answer-maker", []string{model.ScopePerson})
	requireThroughToken(t, "recorded scopes and name", doneRowOf(t, page, recorded, "answer"),
		"projection-recorded", "recorded-answer-maker", []string{model.ScopePerson, model.ScopeApprove})
	requireThroughToken(t, "another person's token supplies no scopes", doneRowOf(t, page, foreign, "answer"),
		"projection-foreign", "recorded-answer-maker", []string{})
	for _, row := range page.Rows {
		if !row.Current || row.EventID == nil || row.AskID == hiddenAsk || row.AskID == hiddenEvent || row.AskID == bobAsk {
			t.Fatalf("answer projection changed current/event visibility: %+v", row)
		}
	}
	bob := doneAnswers(t, handler, "bob")
	if bob.Total != 1 || len(bob.Rows) != 1 || bob.Rows[0].AskID != bobAsk {
		t.Fatalf("Bob's own answers = %+v, want only his browser answer", bob)
	}
	filtered := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers?through_token=recorded-answer-maker&limit=1&offset=1", nil, "alice")
	if filtered.Code != http.StatusOK {
		t.Fatalf("filtered answer page: status=%d body=%s", filtered.Code, filtered.Body.String())
	}
	if got := decodeBody[donePage](t, filtered); got.Total != 3 || len(got.Rows) != 1 || got.Rows[0].AskID != recorded {
		t.Fatalf("filtered answer page = %+v, want the second visible own answer and total three", got)
	}
	v2 := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/answers?limit=200", nil, "alice")
	if v2.Code != http.StatusOK {
		t.Fatalf("V2 answer projection: status=%d body=%s", v2.Code, v2.Body.String())
	}
	items := decodeBody[struct {
		Items []struct {
			AskID string `json:"ask_id"`
		} `json:"items"`
		Total int `json:"total"`
	}](t, v2)
	if items.Total != 3 || len(items.Items) != 3 {
		t.Fatalf("V2 answer page = %+v, want the same three visible answers", items)
	}
	for _, item := range items.Items {
		if item.AskID == hiddenAsk || item.AskID == hiddenEvent || item.AskID == bobAsk {
			t.Fatalf("V2 answer projection disclosed an unauthorized answer: %+v", item)
		}
	}
	ctx := store.WithViewer(t.Context(), store.Viewer{Open: true, Person: "alice"})
	var role string
	var visible int
	if err := deps.Store.Pool.QueryRow(ctx, `select current_user::text, (select count(*) from agent_tokens)`).Scan(&role, &visible); err != nil || role != store.RequestRole || visible != 0 {
		t.Fatalf("ordinary token read after projections: role=%q visible=%d err=%v", role, visible, err)
	}
}

func TestAgreementTokenProjectionPreservesMakersAndVersions(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := answerTokenProjectionServer(t)
	issue := createInteractionIssue(t, handler, "AGRBOUND", "Agreement token projection", "A spec")
	proxy := mintPersonalToken(t, handler, "alice", "agreement-maker", []string{model.ScopePerson, model.ScopeApprove})
	other := mintPersonalToken(t, handler, "bob", "other-person-token", []string{model.ScopePerson})
	checked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := store.WithBeforeCommit(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
			var role, person string
			var visible int
			if err := tx.QueryRow(ctx, `select current_user::text,
				current_setting('dispatch.viewer_person'), (select count(*) from agent_tokens)`).Scan(&role, &person, &visible); err != nil {
				return err
			}
			if role != store.RequestRole || person != "alice" || visible != 0 {
				return fmt.Errorf("agreement commit role=%q person=%q visible tokens=%d", role, person, visible)
			}
			return nil
		})
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
	makeAnswer := func(question string) (string, int64) {
		t.Helper()
		id := openAskAs(t, handler, issue.Key, "agreement-projection-asking", question)
		browserAnswer(t, handler, id, "alice", "Yes", nil)
		return id, answerEventIDsOf(t, database, id)[0]
	}
	visibleAsk, visibleEvent := makeAnswer("Visible agreement")
	requireTheBrowserMarkWins(t, checked, "alice", visibleAsk, visibleEvent, func(_ string, agreed bool) agreementWrite {
		return tokenMarks(t, checked, proxy.Token, "agreement-projection-maker", visibleAsk, visibleEvent, agreed)
	}, "agreement-projection-maker", "agreement-maker")
	first := tokenMarks(t, checked, proxy.Token, "agreement-projection-maker", visibleAsk, visibleEvent, true)
	seedExec(t, database, "rename the agreement's current token", `update agent_tokens set name = 'renamed-agreement-maker' where id = $1`, proxy.ID)
	again := tokenMarks(t, checked, proxy.Token, "agreement-projection-maker", visibleAsk, visibleEvent, true)
	if first.AgreedAt == nil || again.AgreedAt == nil || *again.AgreedAt != *first.AgreedAt {
		t.Fatalf("idempotent agreement changed time: first=%+v again=%+v", first, again)
	}
	requireMadeThrough(t, "the repeated stored mark", again.ThroughToken, "agreement-projection-maker", "renamed-agreement-maker")
	hiddenAsk, hiddenAskEvent := makeAnswer("Hidden agreement ask")
	tokenMarks(t, handler, proxy.Token, "agreement-hidden-ask", hiddenAsk, hiddenAskEvent, true)
	changedAsk, changedEvent := makeAnswer("Visible agreement with hidden events")
	tokenMarks(t, handler, proxy.Token, "agreement-hidden-event", changedAsk, changedEvent, true)
	before := doneRowOf(t, doneAnswers(t, handler, "alice"), changedAsk, "answer")
	browserAnswer(t, handler, changedAsk, "alice", "No", &before.Answer.At)
	changedEvents := answerEventIDsOf(t, database, changedAsk)
	foreignAsk, foreignEvent := makeAnswer("Visible agreement naming a foreign token")
	tokenMarks(t, handler, proxy.Token, "agreement-foreign", foreignAsk, foreignEvent, true)
	seedExec(t, database, "a foreign stored agreement token", `
		update answer_agreements set token_id = $2 where login = 'alice' and answer_event_id = $1
	`, foreignEvent, other.ID)
	bobAsk, bobEvent := makeAnswer("Bob's separate agreement")
	agreeWith(t, handler, "bob", bobAsk, bobEvent, true)
	seedExec(t, database, "hidden agreement ask and events", fmt.Sprintf(`
		create policy agreement_projection_hidden_ask on asks as restrictive to dispatch_app
		using (id <> '%s'::uuid);
		create policy agreement_projection_hidden_mark on answer_agreements as restrictive to dispatch_app
		using (ask_id <> '%s'::uuid);
		create policy agreement_projection_hidden_events on events as restrictive to dispatch_app
		using (payload->>'id' is distinct from '%s')
	`, hiddenAsk, hiddenAsk, changedAsk))

	page := agreementsOf(t, handler, "alice", "")
	if page.Total != 3 || len(page.Rows) != 3 || page.Limit != 50 || page.Offset != 0 {
		t.Fatalf("agreement page = %+v, want the three own visible marks", page)
	}
	if page.Rows[0].AnswerEventID != foreignEvent || page.Rows[1].AnswerEventID != changedEvent || page.Rows[2].AnswerEventID != visibleEvent {
		t.Fatalf("agreement order = %+v, want newest mark first", page.Rows)
	}
	visible := markOf(t, page, visibleEvent)
	requireMadeThrough(t, "the visible agreement list", visible.ThroughToken, "agreement-projection-maker", "renamed-agreement-maker")
	if !visible.Current || visible.Change != nil {
		t.Fatalf("visible current mark = %+v", visible)
	}
	changed := markOf(t, page, changedEvent)
	if changed.Current || changed.Change != nil || !changed.AnswerAt.Equal(before.Answer.At) {
		t.Fatalf("hidden event changed agreement visibility or version: %+v", changed)
	}
	requireMadeThrough(t, "the agreement whose event is hidden", changed.ThroughToken, "agreement-hidden-event", "renamed-agreement-maker")
	requireMadeThrough(t, "the foreign token name is withheld", markOf(t, page, foreignEvent).ThroughToken, "agreement-foreign", "")
	if bob := agreementsOf(t, handler, "bob", ""); bob.Total != 1 || len(bob.Rows) != 1 || bob.Rows[0].AnswerEventID != bobEvent {
		t.Fatalf("Bob's agreement page = %+v, want only his own mark", bob)
	}
	if paged := agreementsOf(t, handler, "alice", "?limit=1&offset=1"); paged.Total != 3 || len(paged.Rows) != 1 || paged.Rows[0].AnswerEventID != changedEvent {
		t.Fatalf("agreement pagination = %+v", paged)
	}
	if filtered := agreementsOf(t, handler, "alice", "?ask="+visibleAsk); filtered.Total != 1 || len(filtered.Rows) != 1 || filtered.Rows[0].AnswerEventID != visibleEvent {
		t.Fatalf("agreement ask filter = %+v", filtered)
	}
	requireAgreementRefusal(t, "hidden ask remains missing", putAgreement(t, checked, "alice", hiddenAsk, hiddenAskEvent, true), http.StatusNotFound, "NOT_FOUND")
	requireAgreementRefusal(t, "hidden answer event remains unreadable", putAgreement(t, checked, "alice", changedAsk, changedEvents[1], true), http.StatusConflict, "ANSWER_NOT_FOUND")
	requireAgreementRefusal(t, "another ask's event remains invalid", putAgreement(t, checked, "alice", visibleAsk, foreignEvent, true), http.StatusConflict, "ANSWER_NOT_FOUND")
	seedExec(t, database, "restore event visibility", `drop policy agreement_projection_hidden_events on events`)
	revealed := markOf(t, agreementsOf(t, handler, "alice", ""), changedEvent)
	if revealed.Current || revealed.Change == nil || revealed.Change.AnswerEventID != changedEvents[1] ||
		revealed.Change.By.Kind != "user" || revealed.Change.By.ID != "alice" {
		t.Fatalf("visible change projection = %+v, want the later browser answer", revealed)
	}
	revoked := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+proxy.ID, nil, "alice")
	if revoked.Code != http.StatusNoContent {
		t.Fatalf("revoke the agreement maker: status=%d body=%s", revoked.Code, revoked.Body.String())
	}
	requireMadeThrough(t, "a revoked token still names the recorded maker",
		markOf(t, agreementsOf(t, handler, "alice", ""), changedEvent).ThroughToken,
		"agreement-hidden-event", "renamed-agreement-maker")
}

func TestAnswerTokenProjectionRequiresItsDeclaredRules(t *testing.T) {
	t.Parallel()
	handler, database, _, served := answerTokenProjectionServer(t)
	issue := createInteractionIssue(t, handler, "RULEBOUND", "Required answer projection rules", "A spec")
	proxy := mintPersonalToken(t, handler, "alice", "projection-rule-maker", []string{model.ScopePerson, model.ScopeApprove})
	askID := openAskAs(t, handler, issue.Key, "projection-rule-asking", "Which answer?")
	tokenAnswer(t, handler, askID, proxy.Token, "projection-rule-maker", "Yes")
	event := answerEventIDsOf(t, database, askID)[0]
	mark := tokenMarks(t, handler, proxy.Token, "projection-rule-maker", askID, event, true)
	seedExec(t, database, "legacy scopes requiring the projection boundary", `
		update events set actor = actor #- '{act,scopes}' where id = $1
	`, event)
	without := http.NewServeMux()
	for _, route := range served.routes() {
		switch route.Pattern {
		case "/api/v1/me/answers", "/api/v2/me/answers", "/api/v1/me/agreements", "/api/v1/asks/{id}/agreement":
		default:
			continue
		}
		route.OwnerRules = slices.DeleteFunc(slices.Clone(route.OwnerRules), func(rule store.OwnerRule) bool {
			return rule == store.OwnerReadsOwnAnswerTokenScopes || rule == store.OwnerReadsOwnAgreementTokenNames
		})
		without.HandleFunc(route.Method+" "+route.Pattern, served.routeHandler(route))
	}
	for path, rule := range map[string]store.OwnerRule{
		"/api/v1/me/answers":    store.OwnerReadsOwnAnswerTokenScopes,
		"/api/v2/me/answers":    store.OwnerReadsOwnAnswerTokenScopes,
		"/api/v1/me/agreements": store.OwnerReadsOwnAgreementTokenNames,
	} {
		response := dispatchRequest(t, refusingRule(t, without, rule), http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusInternalServerError {
			t.Fatalf("%s without its narrow projection rule: status=%d body=%s, want 500", path, response.Code, response.Body.String())
		}
	}
	refused := agentRequest(t, refusingRule(t, without, store.OwnerReadsOwnAgreementTokenNames), http.MethodPut, "/api/v1/asks/"+askID+"/agreement?session=projection-rule-other",
		map[string]any{"answer_event_id": event, "agreed": true}, proxy.Token)
	if refused.Code != http.StatusInternalServerError {
		t.Fatalf("agreement upsert without its projection rule: status=%d body=%s, want 500", refused.Code, refused.Body.String())
	}
	kept := markOf(t, agreementsOf(t, handler, "alice", ""), event)
	requireMadeThrough(t, "the refused upsert rolled back its maker", kept.ThroughToken, "projection-rule-maker", "projection-rule-maker")
	if mark.AgreedAt == nil || kept.AgreedAt.UTC().Format(time.RFC3339Nano) != *mark.AgreedAt {
		t.Fatalf("the refused upsert changed agreed_at: stored=%s first=%v", kept.AgreedAt, mark.AgreedAt)
	}
	if strings.Contains(refused.Body.String(), proxy.Token) {
		t.Fatal("the refused projection returned the token secret")
	}
}

func TestAgreementTokenProjectionUsesTheContentSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads("with page as")
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: storetest.TracedStore(t, database, commits),
	})
	seedExec(t, database, "the isolated snapshot token Server policy", `
		alter table agent_tokens enable row level security;
		create policy agreement_snapshot_token_false on agent_tokens as restrictive to dispatch_app
		using (false) with check (false)
	`)
	issue := createInteractionIssue(t, handler, "AGRSNAP", "Agreement projection snapshot", "A spec")
	proxy := mintPersonalToken(t, handler, "alice", "snapshot-maker", []string{model.ScopePerson})
	askID := openAskAs(t, handler, issue.Key, "agreement-snapshot-asking", "Which answer?")
	browserAnswer(t, handler, askID, "alice", "Yes", nil)
	event := answerEventIDsOf(t, database, askID)[0]
	tokenMarks(t, handler, proxy.Token, "agreement-snapshot-maker", askID, event, true)
	commits.Arm(func() {
		seedExec(t, database, "commit token metadata after the content read", `
			update agent_tokens set name = 'after-the-snapshot' where id = $1
		`, proxy.ID)
	})
	during := markOf(t, agreementsOf(t, handler, "alice", ""), event)
	if !commits.Fired() {
		t.Fatal("the metadata change did not commit between the content and token projections")
	}
	requireMadeThrough(t, "the agreement and metadata in one snapshot", during.ThroughToken,
		"agreement-snapshot-maker", "snapshot-maker")
	after := markOf(t, agreementsOf(t, handler, "alice", ""), event)
	requireMadeThrough(t, "the next agreement snapshot", after.ThroughToken,
		"agreement-snapshot-maker", "after-the-snapshot")
	ctx := store.WithViewer(t.Context(), store.Viewer{Open: true, Person: "alice"})
	var role string
	var visible int
	if err := served.deps.Store.Pool.QueryRow(ctx, `select current_user::text, (select count(*) from agent_tokens)`).Scan(&role, &visible); err != nil || role != store.RequestRole || visible != 0 {
		t.Fatalf("ordinary token read after the snapshot: role=%q visible=%d err=%v", role, visible, err)
	}
}
