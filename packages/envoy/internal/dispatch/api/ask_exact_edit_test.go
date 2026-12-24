package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestExactEditWireRetainsPreviewAndConsumerVersion(t *testing.T) {
	var input createAskInput
	if err := json.Unmarshal([]byte(`{"options":[{"label":"Ship separately","exact_edit":{"replacements":[{"block_id":"release","before":"Ship together.","after":"Ship separately."}]}},{"label":"No change"}]}`), &input); err != nil {
		t.Fatal(err)
	}
	want := `"replacements":[{"block_id":"release","before":"Ship together.","after":"Ship separately."}]`
	preview, err := json.Marshal(askOptionReads(input.Options))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(preview), want) {
		t.Errorf("option read = %s, want %s", preview, want)
	}

	var answer answerAskStateInput
	if err := json.Unmarshal([]byte(`{"state":"answered","selected":["Ship separately"],"expected_edited_at":null,"exact_edit_version":1}`), &answer); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["exact_edit_version"]) != "1" {
		t.Errorf("answer input lost exact_edit_version: %s", encoded)
	}
}

func TestExactEditAskChoices(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		method  string
		version string
		selects []string
		text    string
		login   string
		change  string
		status  int
		refusal string
	}{
		{name: "direct v2", method: http.MethodPut, version: "v2", selects: []string{"Split"}, login: "alice", status: 200},
		{name: "delegated v1", method: http.MethodPost, version: "v1", selects: []string{"Join"}, login: "delegate", status: 200},
		{name: "no change", method: http.MethodPost, version: "v1", selects: []string{"No change"}, login: "alice", status: 200},
		{name: "conflicting text", method: http.MethodPut, version: "v2", selects: []string{"Split"}, text: "Keep it together", login: "alice", status: 400, refusal: "INVALID_ANSWER"},
		{name: "custom text", method: http.MethodPut, version: "v2", text: "Ship three ways", login: "alice", status: 400, refusal: "INVALID_ANSWER"},
		{name: "multiple", method: http.MethodPost, version: "v1", selects: []string{"Split", "Join"}, login: "alice", status: 400, refusal: "INVALID_ANSWER"},
		{name: "different requirement", method: http.MethodPut, version: "v2", selects: []string{"Split"}, login: "alice", change: "requirement", status: 409, refusal: "REVIEW_VERSION_MOVED"},
		{name: "different check", method: http.MethodPost, version: "v1", selects: []string{"Split"}, login: "alice", change: "check", status: 409, refusal: "REVIEW_VERSION_MOVED"},
		{name: "changed target", method: http.MethodPost, version: "v1", selects: []string{"Split"}, login: "alice", change: "target", status: 409, refusal: "REVIEW_VERSION_MOVED"},
		{name: "earlier withdrawal", method: http.MethodPut, version: "v2", selects: []string{"Split"}, login: "alice", change: "withdrawal", status: 409, refusal: "REVIEW_VERSION_MOVED"},
		{name: "different person", method: http.MethodPut, version: "v2", selects: []string{"Split"}, login: "bob", status: 403, refusal: "NOT_ANSWERER"},
		{name: "token without approve", method: http.MethodPost, version: "v1", selects: []string{"Split"}, login: "unapproved token", status: 403, refusal: "OAUTH_SCOPE_REQUIRED"},
		{name: "cached token narrowed", method: http.MethodPost, version: "v1", selects: []string{"Split"}, login: "delegate", change: "narrow token", status: 403, refusal: "OAUTH_SCOPE_REQUIRED"},
		{name: "cached token revoked", method: http.MethodPost, version: "v1", selects: []string{"Split"}, login: "delegate", change: "revoke token", status: 401, refusal: "TOKEN_REVOKED"},
		{name: "old client", method: http.MethodPost, version: "v1", selects: []string{"No change"}, login: "alice", change: "no capability", status: 409, refusal: "ASK_KIND_FIXED"},
		{name: "graph mark after offer", method: http.MethodPut, version: "v2", selects: []string{"Split"}, login: "alice", change: "marked", status: 409, refusal: "ASK_KIND_FIXED"},
		{name: "review write rolls back the choice", method: http.MethodPost, version: "v1", selects: []string{"Split"}, login: "alice", change: "review failure", status: 500, refusal: "INTERNAL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			served.deps.ExactEditOffers = true
			registerExactEditTestProcess(t, database.Pool, served.deps.BuildCommit)
			const spec = "# Spec\n\n:::requirement{#release}\nShip together.\n:::\n\n:::requirement{#notes}\nPublish notes.\n:::\n"
			issue := createInteractionIssue(t, handler, "EXACT", "Exact change", spec)
			verificationText := "# Verification\n\n:::check{#review serves=\"dispatch://" + issue.Key + "/spec#b-release\"}\nRead the release.\n:::\n"
			verification := uploadFormDocument(t, handler, issue.Key, "verification.md", verificationText)
			for _, artifact := range []string{issue.PrimaryArtifactID, verification.ID} {
				target := "/api/v1/artifacts/" + artifact + "/reviews"
				if r := dispatchRequest(t, handler, http.MethodPost, target, map[string]any{"state": "approved"}, "alice"); r.Code != 201 {
					t.Fatalf("approve %s: %d %s", artifact, r.Code, r.Body.String())
				}
			}
			offer := exactEditTestOffer()
			if tc.name == "direct v2" {
				offer["anchor"] = map[string]string{"artifact": issue.PrimaryArtifactID, "quote": "Ship together."}
			}
			atOpen := exactEditVersionsAndReviews(t, database.Pool, issue.PrimaryArtifactID, verification.ID)
			opened := sessionRequest(t, handler, http.MethodPost, "/api/"+tc.version+"/issues/"+issue.Key+"/asks", offer)
			if opened.Code != 201 {
				t.Fatalf("offer: %d %s", opened.Code, opened.Body.String())
			}
			ask := decodeBody[model.Ask](t, opened)
			if ask.Options[0].ExactEdit == nil || len(ask.Options[0].ExactEdit.Base) != 2 || len(ask.Options[0].ExactEdit.AffectedRequirements) != 1 || len(ask.Options[0].ExactEdit.AffectedChecks) != 1 || ask.Options[2].ExactEdit != nil {
				t.Fatalf("incomplete option previews: %s", opened.Body.String())
			}
			if tc.name == "direct v2" && (ask.Anchor == nil || ask.Anchor.ArtifactID != issue.PrimaryArtifactID || exactEditVersionsAndReviews(t, database.Pool, issue.PrimaryArtifactID, verification.ID) != atOpen) {
				t.Fatalf("opening the anchored offer changed the document version or lost its anchor: %s", opened.Body.String())
			}
			served.deps.ExactEditOffers = false
			switch tc.change {
			case "requirement":
				uploadFormDocument(t, handler, issue.Key, "spec.md", strings.Replace(spec, "Publish notes.", "Send notes.", 1))
			case "check":
				uploadFormDocument(t, handler, issue.Key, "verification.md", strings.Replace(verificationText, "Read the release.", "Read both releases.", 1))
			case "target":
				uploadFormDocument(t, handler, issue.Key, "spec.md", strings.Replace(spec, "Ship together.", "Ship in phases.", 1))
			case "withdrawal":
				path := "/api/v1/artifacts/" + verification.ID + "/reviews"
				r := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"state": "changes_requested", "reason": "Review withdrawn"}, "alice")
				if r.Code != 201 {
					t.Fatalf("withdraw: %d %s", r.Code, r.Body.String())
				}
				if r := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"state": "approved"}, "alice"); r.Code != 201 {
					t.Fatalf("approve again: %d %s", r.Code, r.Body.String())
				}
			case "marked":
				tx, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(t.Context())
				err = graphstore.Write(t.Context(), tx, nil, []graphstore.Tuple{{
					FromKind: graphstore.KindIssue, FromID: issue.Key, Kind: "requirements_as_nodes",
					ToKind: graphstore.KindValue, ToID: "true", At: ask.CreatedAt,
					Who: model.Actor{Kind: "user", ID: "alice", Proven: true}, Asserted: true,
				}})
				if err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				served.deps.ExactEditOffers = true
				r := sessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", exactEditTestOffer())
				if r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "graph approval writer and reader") {
					t.Fatalf("marked issue accepted a document offer: %d %s", r.Code, r.Body.String())
				}
			case "review failure":
				if _, err := database.Pool.Exec(t.Context(), `
					create function refuse_new_exact_review() returns trigger language plpgsql as $$
					begin
					  if new.ask_id is not null then raise exception 'test review write refusal'; end if;
					  return new;
					end
					$$;
					create trigger refuse_new_exact_review before insert on artifact_reviews
					  for each row execute function refuse_new_exact_review()
				`); err != nil {
					t.Fatal(err)
				}
			}
			var reapprove string
			switch tc.change {
			case "requirement", "target":
				reapprove = issue.PrimaryArtifactID
			case "check":
				reapprove = verification.ID
			}
			if reapprove != "" {
				approval := readApproval(t, handler, reapprove).Approval
				if approval == nil || approval.State != "stale" || approval.Version == nil || *approval.Version >= approval.LatestVersion {
					t.Fatalf("an unapproved edit retained approval in the document read: %+v", approval)
				}
				r := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+reapprove+"/reviews", map[string]any{"state": "approved"}, "alice")
				if r.Code != http.StatusCreated {
					t.Fatalf("approve the changed package: %d %s", r.Code, r.Body.String())
				}
			}
			before := exactEditVersionsAndReviews(t, database.Pool, issue.PrimaryArtifactID, verification.ID)
			path := "/api/" + tc.version + "/asks/" + ask.ID
			body := map[string]any{"selected": tc.selects, "expected_edited_at": nil}
			if tc.version == "v1" {
				path += "/answer"
			} else {
				path += "/state"
				body["state"] = "answered"
			}
			if tc.change != "no capability" {
				body["exact_edit_version"] = 1
			}
			if tc.text != "" {
				body["text"] = tc.text
			}
			send := func(want int, refusal string) {
				t.Helper()
				login := tc.login
				if login == "delegate" || login == "unapproved token" {
					scopes := []string{model.ScopePerson}
					if login == "delegate" {
						scopes = append(scopes, model.ScopeApprove)
					}
					token := mintPersonalToken(t, handler, "alice", "choice-token", scopes)
					if tc.change == "narrow token" || tc.change == "revoke token" {
						if _, err := served.personalTokenActor(t.Context(), token.Token); err != nil {
							t.Fatalf("load the valid personal token: %v", err)
						}
						statement := `update agent_tokens set revoked_at = clock_timestamp() where id = $1`
						if tc.change == "narrow token" {
							statement = `update agent_tokens set scopes = array['person'] where id = $1`
						}
						if tag, err := database.Pool.Exec(t.Context(), statement, token.ID); err != nil || tag.RowsAffected() != 1 {
							t.Fatalf("change the token without clearing the reader's cache: %v (%s)", err, tag)
						}
						cached, err := served.personalTokenActor(t.Context(), token.Token)
						if err != nil || cached.Credential == nil || !cached.Credential.Holds(model.ScopeApprove) {
							t.Fatalf("the race control did not retain the admitted approve scope: %v", err)
						}
					}
					r := agentRequest(t, handler, tc.method, path, body, token.Token)
					if r.Code != want || (refusal != "" && responseCode(t, r) != refusal) {
						t.Fatalf("answer: %d %s; want %d %s", r.Code, r.Body.String(), want, refusal)
					}
					return
				}
				r := dispatchRequest(t, handler, tc.method, path, body, login)
				if r.Code != want || (refusal != "" && responseCode(t, r) != refusal) {
					t.Fatalf("answer: %d %s; want %d %s", r.Code, r.Body.String(), want, refusal)
				}
			}
			send(tc.status, tc.refusal)
			after := exactEditVersionsAndReviews(t, database.Pool, issue.PrimaryArtifactID, verification.ID)
			state, wantState := "", "open"
			if tc.status == 200 {
				wantState = "answered"
			}
			if err := database.Pool.QueryRow(t.Context(), `select state from asks where id = $1`, ask.ID).Scan(&state); err != nil || state != wantState {
				t.Fatalf("ask state = %s, error = %v, want %s", state, err, wantState)
			}
			if tc.status == http.StatusOK {
				assertExactAnswerReads(t, handler, database.Pool, ask.ID, tc.selects[0])
			}
			applied := tc.status == 200 && tc.selects[0] != "No change"
			if !applied {
				if after != before {
					t.Fatalf("answer changed document or review rows: before=%v after=%v", before, after)
				}
				if tc.change == "review failure" {
					r := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice")
					if r.Code != 200 || !strings.Contains(r.Body.String(), "Ship together.") || strings.Contains(r.Body.String(), "Ship separately.") {
						t.Fatalf("rolled-back choice leaked into the live document: %d %s", r.Code, r.Body.String())
					}
				}
				return
			}
			if after != [4]int{before[0] + 1, before[1] + 1, before[2], before[3]} {
				t.Fatalf("answer must write one spec version and review: before=%v after=%v", before, after)
			}
			wantedText := "Ship separately."
			if tc.login == "delegate" {
				wantedText = "Ship all at once."
			}
			var reason, actor string
			var delegate *string
			if err := database.Pool.QueryRow(t.Context(), `select reason, actor->>'id', actor->'act'->>'token_id' from artifact_reviews where ask_id = $1`, ask.ID).Scan(&reason, &actor, &delegate); err != nil || actor != "alice" || (delegate != nil) != (tc.login == "delegate") || reason == "" {
				t.Fatalf("choice review = %q %q %v: %v", reason, actor, delegate, err)
			}
			r := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice")
			if r.Code != 200 || !strings.Contains(r.Body.String(), wantedText) || !strings.Contains(r.Body.String(), "Publish notes.") || strings.Contains(r.Body.String(), "Ship together.") {
				t.Fatalf("applied text: %d %s", r.Code, r.Body.String())
			}
			if tc.login == "alice" {
				send(http.StatusConflict, "ASK_ANSWERED")
				if replay := exactEditVersionsAndReviews(t, database.Pool, issue.PrimaryArtifactID, verification.ID); replay != after {
					t.Fatalf("replay changed document or review rows: %v → %v", after, replay)
				}
			}
		})
	}
}

func TestExactEditOfferMustBeDisposedBeforeClosingTheIssue(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	served.deps.ExactEditOffers = true
	issue := createInteractionIssue(t, handler, "EXACT", "Closing with a choice", "# Spec\n\n:::requirement{#release}\nShip together.\n:::\n")
	verification := uploadFormDocument(t, handler, issue.Key, "verification.md", "# Verification\n\nRead the release.\n")
	for _, artifact := range []string{issue.PrimaryArtifactID, verification.ID} {
		review := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", map[string]any{"state": "approved"}, "alice")
		if review.Code != http.StatusCreated {
			t.Fatalf("approve %s: %d %s", artifact, review.Code, review.Body.String())
		}
	}
	issuePath := "/api/v1/issues/" + issue.Key
	if r := sessionRequest(t, handler, http.MethodPost, issuePath+"/asks", exactEditTestOffer()); r.Code != http.StatusConflict || responseCode(t, r) != "ASK_KIND_FIXED" {
		t.Fatalf("offered an exact edit without an observed serving process: %d %s", r.Code, r.Body.String())
	}
	registerExactEditTestProcess(t, database.Pool, served.deps.BuildCommit)
	opened := sessionRequest(t, handler, http.MethodPost, issuePath+"/asks", exactEditTestOffer())
	if opened.Code != http.StatusCreated {
		t.Fatalf("offer: %d %s", opened.Code, opened.Body.String())
	}
	ask := decodeBody[model.Ask](t, opened)
	askPath := "/api/v1/asks/" + ask.ID
	before := exactEditVersionsAndReviews(t, database.Pool, issue.PrimaryArtifactID, verification.ID)
	closeBody := map[string]any{"status": "done"}
	if r := dispatchRequest(t, handler, http.MethodPatch, issuePath, closeBody, "alice"); r.Code != http.StatusConflict || responseCode(t, r) != "ASK_KIND_FIXED" {
		t.Fatalf("close with an exact choice outstanding: %d %s", r.Code, r.Body.String())
	}
	parentOpened := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "EXACT", "title": "Outer issue",
	}, "alice")
	if parentOpened.Code != http.StatusCreated {
		t.Fatalf("create outer issue: %d %s", parentOpened.Code, parentOpened.Body.String())
	}
	parent := decodeBody[model.Issue](t, parentOpened).Key
	if linked := dispatchRequest(t, handler, http.MethodPatch, issuePath, map[string]any{"parent": parent}, "alice"); linked.Code != http.StatusOK {
		t.Fatalf("link the issue with the offer to its parent: %d %s", linked.Code, linked.Body.String())
	}
	childOpened := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "EXACT", "title": "Open child", "parent": issue.Key,
	}, "alice")
	if childOpened.Code != http.StatusCreated {
		t.Fatalf("create open child: %d %s", childOpened.Code, childOpened.Body.String())
	}
	child := decodeBody[model.Issue](t, childOpened)
	if child.ClosedAt != nil || child.Parent == nil || *child.Parent != issue.Key {
		t.Fatalf("the fixture must have an open child: %s", childOpened.Body.String())
	}
	beforeClose := issueLastSeqs(t, database, parent, issue.Key, child.Key)
	for _, root := range []string{issue.Key, parent} {
		for _, route := range []struct{ method, path string }{
			{http.MethodPost, "/api/v1/issues/" + root + "/status-change"},
			{http.MethodPatch, "/api/v2/issues/" + root},
		} {
			for _, dry := range []bool{true, false} {
				body := map[string]any{"status": "done", "include_children": true, "dry_run": dry}
				r := dispatchRequest(t, handler, route.method, route.path, body, "alice")
				if r.Code != http.StatusConflict {
					t.Errorf("%s dry_run=%t: %d %s; want 409", route.path, dry, r.Code, r.Body.String())
					continue
				}
				refusal := decodeBody[statusChangeRefusal](t, r)
				if refusal.Code != "ASK_KIND_FIXED" || refusal.Changed == nil || len(refusal.Changed) != 0 {
					t.Errorf("%s dry_run=%t: wanted exact-offer refusal with changed=[], got %s", route.path, dry, r.Body.String())
				}
			}
		}
	}
	childRead := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child.Key, nil, "alice")
	if childRead.Code != http.StatusOK || decodeBody[model.Issue](t, childRead).ClosedAt != nil ||
		!maps.Equal(beforeClose, issueLastSeqs(t, database, parent, issue.Key, child.Key)) {
		t.Fatalf("a refused cascade changed an issue: %s", childRead.Body.String())
	}
	unlink := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+parent+"/status-change", map[string]any{
		"status": "done", "unlink_children": true, "dry_run": true,
	}, "alice")
	if unlink.Code != http.StatusOK {
		t.Fatalf("preview unlinking rather than closing the issue with the offer: %d %s", unlink.Code, unlink.Body.String())
	}
	unanswered := dispatchRequest(t, handler, http.MethodGet, askPath, nil, "alice")
	if get := decodeBody[answerHistoryRead](t, unanswered).Ask; unanswered.Code != http.StatusOK || get.State != "open" || get.Answer != nil || get.Resolution != nil {
		t.Fatalf("the refused close changed the held choice: %d %s", unanswered.Code, unanswered.Body.String())
	}
	retract := dispatchRequest(t, handler, http.MethodPost, askPath+"/resolve", map[string]any{"kind": "retracted", "reason": "The release will not go ahead."}, "alice")
	if retract.Code != http.StatusOK {
		t.Fatalf("explicitly retract the choice: %d %s", retract.Code, retract.Body.String())
	}
	if r := dispatchRequest(t, handler, http.MethodPost, issuePath+"/status-change", map[string]any{"status": "done", "include_children": true}, "alice"); r.Code != http.StatusOK {
		t.Fatalf("close after explicit retraction: %d %s", r.Code, r.Body.String())
	}
	if r := dispatchRequest(t, handler, http.MethodPatch, issuePath, map[string]any{"status": "todo"}, "alice"); r.Code != http.StatusOK {
		t.Fatalf("reopen after explicit retraction: %d %s", r.Code, r.Body.String())
	}
	reopened := dispatchRequest(t, handler, http.MethodGet, askPath, nil, "alice")
	if get := decodeBody[answerHistoryRead](t, reopened).Ask; reopened.Code != http.StatusOK || get.State != "resolved" || get.Resolution == nil || get.Resolution.Kind != "retracted" {
		t.Fatalf("reopen restored a retracted offer: %d %s", reopened.Code, reopened.Body.String())
	}
	if after := exactEditVersionsAndReviews(t, database.Pool, issue.PrimaryArtifactID, verification.ID); after != before {
		t.Fatalf("issue close and reopen changed the approved package: before=%v after=%v", before, after)
	}
}

func registerExactEditTestProcess(t *testing.T, db *store.Pool, commit string) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `
		insert into server_processes (instance, commit, schema_version, schema_creatable, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), $1, $2, $3, now() + interval '1 hour', $4)
	`, commit, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol); err != nil {
		t.Fatalf("register the serving build: %v", err)
	}
}

func assertExactAnswerReads(t *testing.T, handler http.Handler, q queryer, id, selected string) {
	t.Helper()
	var opened time.Time
	var eventHasExact bool
	if err := q.QueryRow(t.Context(), `
		select min(created_at), bool_or((payload->'options') @> '[{"exact_edit":{}}]' or coalesce((payload->'answer') ? 'exact_edit', false))
		from events where type in ('ask.opened','ask.answered') and payload->>'id' = $1`, id).Scan(&opened, &eventHasExact); err != nil || eventHasExact {
		t.Fatalf("read compatible event payloads: exact data leaked=%t error=%v", eventHasExact, err)
	}
	v1 := "/api/v1/asks/" + id
	old := dispatchRequest(t, handler, http.MethodGet, withAsOfValue(t, v1, timestampValue(opened)), nil, "alice")
	if old.Code != http.StatusOK {
		t.Fatalf("read the exact previews at the opening event: %d %s", old.Code, old.Body.String())
	}
	prior := decodeBody[answerHistoryRead](t, old)
	if len(prior.Ask.Options) == 0 || prior.Ask.Options[0].ExactEdit == nil || prior.Ask.Answer != nil {
		t.Fatalf("historical read lost the offer or published a later answer: %s", old.Body.String())
	}
	get := dispatchRequest(t, handler, http.MethodGet, v1, nil, "alice")
	if get.Code != http.StatusOK {
		t.Fatalf("V1 ask read: %d %s", get.Code, get.Body.String())
	}
	read := decodeBody[answerHistoryRead](t, get)
	if len(read.Answers) != 1 || read.Answers[0].ExactEdit == nil || read.Answers[0].ExactEdit.Option != selected {
		t.Fatalf("V1 ask history lost the choice receipt: %s", get.Body.String())
	}
	get = dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+id, nil, "alice")
	if get.Code != http.StatusOK {
		t.Fatalf("V2 ask read: %d %s", get.Code, get.Body.String())
	}
	ask := decodeBody[model.Ask](t, get)
	if ask.Answer == nil || ask.Answer.ExactEdit == nil || ask.Answer.ExactEdit.Option != selected || ask.Answer.ExactEdit.Reason == "" {
		t.Fatalf("V2 ask read lost the choice receipt: %s", get.Body.String())
	}
	if prior.Ask.Anchor != nil && (ask.Anchor == nil || !ask.Anchor.Orphaned) {
		t.Fatalf("V2 ask read lost the state of the replaced anchor quote: %s", get.Body.String())
	}
}

func exactEditTestOffer() map[string]any {
	option := func(label, after string) map[string]any {
		return map[string]any{"label": label, "exact_edit": map[string]any{"replacements": []map[string]string{
			{"block_id": "release", "before": "Ship together.", "after": after},
		}}}
	}
	return map[string]any{
		"question": "Which release shape?", "kind": "exact_edit", "actor": sessionActor(),
		"options": []map[string]any{option("Split", "Ship separately."), option("Join", "Ship all at once."), {"label": "No change"}},
	}
}

func exactEditVersionsAndReviews(t *testing.T, q queryer, spec, verification string) [4]int {
	t.Helper()
	var counts [4]int
	err := q.QueryRow(context.Background(), `
		select (select count(*) from artifact_versions where artifact_id = $1),
		       (select count(*) from artifact_reviews where artifact_id = $1),
		       (select count(*) from artifact_versions where artifact_id = $2),
		       (select count(*) from artifact_reviews where artifact_id = $2)`, spec, verification).
		Scan(&counts[0], &counts[1], &counts[2], &counts[3])
	if err != nil {
		t.Fatal(err)
	}
	return counts
}
