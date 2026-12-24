package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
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

func TestExactPreviewIncludesTheSpecsOwnServingCheck(t *testing.T) {
	t.Parallel()
	const check = ":::check{#spec-only serves=\"dispatch://EXACT-1/spec#b-release@v1\" when=\"before_merge\"}\nCheck the release.\n:::"
	const spec = ":::requirement{#release}\nShip together.\n:::\n\n" + check + "\n"
	tree, err := pmdoc.ParseRendering(spec)
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatal(err)
	}
	blocks := make([]model.ArtifactBlock, 0, len(offsets))
	for _, offset := range offsets {
		blocks = append(blocks, model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To})
	}
	issue := "EXACT-1"
	p := exactPackage{spec: model.Artifact{ID: "approved-spec", RefKey: issue + "/spec", IssueKey: &issue, Slug: "spec"}}
	p.documents[0] = docs.ExactApprovedDocument{
		Snapshot: model.AskExactDocument{ArtifactID: p.spec.ID, Version: 1},
		Markdown: markdown,
		Blocks:   blocks,
	}
	_, _, checks, err := p.preview([]model.AskExactReplacement{
		{BlockID: "release", Before: "Ship together.", After: "Ship separately."},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []model.AskExactBlock{{ArtifactID: "approved-spec", BlockID: "spec-only", Text: check}}
	if !reflect.DeepEqual(checks, want) {
		t.Fatalf("affected checks = %#v, want %#v", checks, want)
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
	if r := dispatchRequest(t, handler, http.MethodPatch, issuePath, closeBody, "alice"); r.Code != http.StatusConflict || responseCode(t, r) != "EXACT_OFFER_OPEN" {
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
				if refusal.Code != "EXACT_OFFER_OPEN" || refusal.Changed == nil || len(refusal.Changed) != 0 {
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

func TestExactEditKeepsAnOrdinarySettledAsk(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	served.deps.ExactEditOffers = true
	registerExactEditTestProcess(t, database.Pool, served.deps.BuildCommit)

	const release = ":::requirement{#release}\nShip together.\n:::"
	const notes = ":::requirement{#notes}\nPublish notes.\n:::"
	const timing = ":::requirement{#timing}\nWait for the window.\n:::"
	const unrelated = ":::requirement{#unrelated}\nKeep the audit log.\n:::"
	requirements := "# Spec\n\n" + strings.Join([]string{release, notes, timing, unrelated}, "\n\n") + "\n"
	issue := createInteractionIssue(t, handler, "EXACT", "Exact change beside a settled ask", requirements)
	at := "dispatch://" + issue.Key + "/spec#b-"
	check := func(id, serves, body string) string {
		return fmt.Sprintf(":::check{#%s serves=%q when=\"before_merge\"}\n%s\n:::", id, serves, body)
	}
	sole := check("spec-only", at+"release", "Check the release.")
	overlap := check("overlap", at+"notes "+at+"timing", "Check the notes and timing.")
	specShared := check("shared", at+"notes", "Check the notes in the spec.")
	spec := requirements + "\n" + strings.Join([]string{sole, overlap, specShared}, "\n\n") + "\n\n" + transportAsk
	uploadFormDocument(t, handler, issue.Key, "spec.md", spec)
	artifact := issue.PrimaryArtifactID
	awaitIndexedAskBlock(t, handler, artifact, "decision", "Which transport?")
	ordinaryID := blockAskID(t, handler, issue.Key, "decision")
	ordinaryPath := "/api/v1/asks/" + ordinaryID
	const words = "REST first."
	ordinary := dispatchRequest(t, handler, http.MethodPost, ordinaryPath+"/answer", map[string]any{
		"selected": []string{"REST"}, "text": words, "expected_edited_at": readBlockAsk(t, handler, ordinaryID).EditedAt,
	}, "alice")
	if ordinary.Code != http.StatusOK {
		t.Fatalf("answer ordinary ask: %d %s", ordinary.Code, ordinary.Body.String())
	}
	settleIssue(t, deps.Docs.(*docs.Service), issue.Key)
	readAnswer := func() answerHistoryRead {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, ordinaryPath, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read ordinary ask: %d %s", response.Code, response.Body.String())
		}
		return decodeBody[answerHistoryRead](t, response)
	}
	beforeAnswer := readAnswer()
	if beforeAnswer.Ask.State != "answered" || len(beforeAnswer.Answers) != 1 {
		t.Fatalf("ordinary ask was not answered: %+v", beforeAnswer)
	}
	answer := beforeAnswer.Answers[0]
	if answer.User != "alice" || answer.At.IsZero() || !reflect.DeepEqual(answer.Selected, []string{"REST"}) ||
		answer.Text == nil || *answer.Text != words {
		t.Fatalf("ordinary answer did not record all fields: %+v", answer)
	}
	readStoredAnswer := func() model.AskAnswer {
		t.Helper()
		var state string
		var raw []byte
		if err := database.Pool.QueryRow(t.Context(), `select state, answer from asks where id = $1`, ordinaryID).Scan(&state, &raw); err != nil || state != "answered" {
			t.Fatalf("read the settled ask row: state=%s error=%v", state, err)
		}
		var stored model.AskAnswer
		if err := json.Unmarshal(raw, &stored); err != nil {
			t.Fatalf("read the stored ordinary answer: %v", err)
		}
		return stored
	}
	storedAnswer := readStoredAnswer()
	if storedAnswer.User != answer.User || !storedAnswer.At.Equal(answer.At) ||
		!reflect.DeepEqual(storedAnswer.Selected, answer.Selected) || !reflect.DeepEqual(storedAnswer.Text, answer.Text) {
		t.Fatalf("stored ordinary answer = %+v, want the published choice, response, actor and time: %+v", storedAnswer, answer)
	}
	type textWithAsks struct {
		Markdown string          `json:"markdown"`
		Asks     []model.TextAsk `json:"asks"`
	}
	readTextWithAsks := func() textWithAsks {
		t.Helper()
		read := textRead(t, handler, "/api/v1/artifacts/"+artifact+"/text", true)
		if read.Code != http.StatusOK {
			t.Fatalf("read spec text and asks: %d %s", read.Code, read.Body.String())
		}
		return decodeBody[textWithAsks](t, read)
	}
	beforeText := readTextWithAsks()
	expectedAsk := model.TextAsk{
		BlockID: "decision", State: "answered", AnsweredBy: "alice", AnsweredAt: answer.At.UTC().Format(time.RFC3339Nano),
		Selected: &[]string{"REST"}, Answer: new(words),
	}
	if beforeText.Markdown != spec || !reflect.DeepEqual(beforeText.Asks, []model.TextAsk{expectedAsk}) {
		t.Fatalf("spec text and asks did not carry the ordinary answer: %+v", beforeText)
	}

	outside := uploadFormDocument(t, handler, issue.Key, "other.md",
		"# Other\n\n:::requirement{#notes}\nPublish the other document.\n:::\n\n"+
			check("outside", at+"notes", "Check the notes in another document.")+"\n")
	verificationShared := check("shared", at+"timing", "Check the timing in verification.")
	linked := check("linked", at+"notes "+at+"timing", "Check both in verification.")
	colliding := check("spec-only", at+"unrelated", "Check the audit log.")
	wrongTarget := check("wrong-target", "dispatch://"+issue.Key+"/artifact/"+outside.Slug+"#b-notes", "Check the other document.")
	verificationText := "# Verification\n\n" + strings.Join([]string{verificationShared, linked, colliding, wrongTarget}, "\n\n") + "\n"
	verification := uploadFormDocument(t, handler, issue.Key, "verification.md", verificationText)
	for _, id := range []string{artifact, verification.ID} {
		r := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]any{"state": "approved"}, "alice")
		if r.Code != http.StatusCreated {
			t.Fatalf("approve %s: %d %s", id, r.Code, r.Body.String())
		}
	}
	beforeMarkdown := documentMarkdown(t, handler, artifact)
	if !strings.Contains(beforeMarkdown, `state="answered" answered_by="alice" answered_at="`+answer.At.UTC().Format(time.RFC3339Nano)+`"`) {
		t.Fatalf("approved spec did not hold the settled ask:\n%s", beforeMarkdown)
	}
	verifyApproval := readApproval(t, handler, verification.ID).Approval
	specApproval := readApproval(t, handler, artifact).Approval
	if specApproval == nil || specApproval.State != "approved" || specApproval.Version == nil ||
		verifyApproval == nil || verifyApproval.State != "approved" || verifyApproval.Version == nil {
		t.Fatalf("the fixture has no approved pair: spec=%+v verification=%+v", specApproval, verifyApproval)
	}
	narrowChecks := []model.AskExactBlock{{ArtifactID: artifact, BlockID: "spec-only", Text: sole}}
	broadChecks := []model.AskExactBlock{
		{ArtifactID: artifact, BlockID: "spec-only", Text: sole},
		{ArtifactID: artifact, BlockID: "overlap", Text: overlap},
		{ArtifactID: artifact, BlockID: "shared", Text: specShared},
		{ArtifactID: verification.ID, BlockID: "shared", Text: verificationShared},
		{ArtifactID: verification.ID, BlockID: "linked", Text: linked},
	}
	assertExactServingEdges(t, database.Pool, artifact, verification.ID, outside.ID, *specApproval.Version, *verifyApproval.Version)
	coverage := readCoverage(t, handler, issue.Key)
	if got := requirementOf(t, coverage, "release"); got.Checks != 1 {
		t.Fatalf("coverage of release before the projection change = %+v, want the same-spec check", got)
	}
	if got := requirementOf(t, coverage, "notes"); got.Checks != 4 {
		t.Fatalf("coverage of notes = %+v, want four checks including the third document", got)
	}
	plantExactCheckProjection(t, database.Pool, artifact, verification.ID, *verifyApproval.Version)
	if got := requirementOf(t, readCoverage(t, handler, issue.Key), "release"); got.Checks != 0 {
		t.Fatalf("coverage of release after the projection change = %+v, want no visible serving checks", got)
	}
	if approvedVerification := versionMarkdown(t, handler, verification.ID, *verifyApproval.Version); approvedVerification != verificationText {
		t.Fatalf("approved verification changed by the projected-only check:\n%s", approvedVerification)
	}

	offerPath := "/api/v2/issues/" + issue.Key + "/asks"
	questionBlockID := blockIDsByText(t, handler, artifact)["Which transport?"]
	if questionBlockID == "" || questionBlockID == "decision" {
		t.Fatalf("read the paragraph within the ask: block=%q", questionBlockID)
	}
	counts := exactEditVersionsAndReviews(t, database.Pool, artifact, verification.ID)
	for _, control := range []struct{ block, before, after string }{
		{"release", "Publish notes.", "Hide notes."},
		{questionBlockID, "Which transport?", "Which protocol?"},
		{"decision", `answered_by="alice"`, `answered_by="bob"`},
	} {
		forged := exactEditTestOffer()
		option := forged["options"].([]map[string]any)[0]
		option["exact_edit"] = map[string]any{"replacements": []map[string]string{
			{"block_id": control.block, "before": control.before, "after": control.after},
		}}
		r := sessionRequest(t, handler, http.MethodPost, offerPath, forged)
		if r.Code != http.StatusBadRequest || responseCode(t, r) != "INVALID_ASK" {
			t.Fatalf("offer for %q in %s: %d %s", control.before, control.block, r.Code, r.Body.String())
		}
	}
	if got := exactEditVersionsAndReviews(t, database.Pool, artifact, verification.ID); got != counts {
		t.Fatalf("refused offers changed versions or reviews: before=%v after=%v", counts, got)
	}
	offer := exactEditTestOffer()
	choices := offer["options"].([]map[string]any)
	const broad = "Split and update the checks"
	choices[1] = map[string]any{"label": broad, "exact_edit": map[string]any{"replacements": []map[string]string{
		{"block_id": "release", "before": "Ship together.", "after": "Ship separately."},
		{"block_id": "notes", "before": "Publish notes.", "after": "Publish separate notes."},
		{"block_id": "timing", "before": "Wait for the window.", "after": "Use separate windows."},
		{"block_id": "overlap", "before": "Check the notes and timing.", "after": "Check the separate notes and windows."},
	}}}
	opened := sessionRequest(t, handler, http.MethodPost, offerPath, offer)
	if opened.Code != http.StatusCreated {
		t.Fatalf("offer beside a settled ask: %d %s", opened.Code, opened.Body.String())
	}
	ask := decodeBody[model.Ask](t, opened)
	if len(ask.Options) != 3 || ask.Options[0].Label != "Split" || ask.Options[1].Label != broad || ask.Options[2].ExactEdit != nil {
		t.Fatalf("exact offer did not retain its options: %s", opened.Body.String())
	}
	narrowRequirements := []model.AskExactBlock{{ArtifactID: artifact, BlockID: "release", Text: release}}
	broadRequirements := []model.AskExactBlock{
		{ArtifactID: artifact, BlockID: "release", Text: release},
		{ArtifactID: artifact, BlockID: "notes", Text: notes},
		{ArtifactID: artifact, BlockID: "timing", Text: timing},
	}
	snapshot := func(id string, version int, markdown string) model.AskExactDocument {
		return model.AskExactDocument{ArtifactID: id, Version: version, ContentSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(markdown)))}
	}
	base := []model.AskExactDocument{
		snapshot(artifact, *specApproval.Version, beforeMarkdown),
		snapshot(verification.ID, *verifyApproval.Version, verificationText),
	}
	var approvedReviews []string
	for _, document := range base {
		var id string
		if err := database.Pool.QueryRow(t.Context(), `
			select id::text from artifact_reviews where artifact_id = $1 and version = $2 and state = 'approved'
		`, document.ArtifactID, document.Version).Scan(&id); err != nil {
			t.Fatalf("read the approval for %s@v%d: %v", document.ArtifactID, document.Version, err)
		}
		approvedReviews = append(approvedReviews, id)
	}
	broadEdit := strings.NewReplacer(
		"Ship together.", "Ship separately.",
		"Publish notes.", "Publish separate notes.",
		"Wait for the window.", "Use separate windows.",
		"Check the notes and timing.", "Check the separate notes and windows.",
	)
	wantMarkdown := broadEdit.Replace(beforeMarkdown)
	for i, want := range []struct {
		markdown             string
		requirements, checks []model.AskExactBlock
	}{
		{strings.Replace(beforeMarkdown, "Ship together.", "Ship separately.", 1), narrowRequirements, narrowChecks},
		{wantMarkdown, broadRequirements, broadChecks},
	} {
		option := ask.Options[i]
		preview := option.ExactEdit
		if preview == nil || !reflect.DeepEqual(preview.AffectedRequirements, want.requirements) ||
			!reflect.DeepEqual(preview.AffectedChecks, want.checks) {
			t.Fatalf("option %q preview = %+v, want requirements=%+v checks=%+v", option.Label, preview, want.requirements, want.checks)
		}
		result := []model.AskExactDocument{snapshot(artifact, base[0].Version+1, want.markdown), base[1]}
		if !reflect.DeepEqual(preview.Base, base) || !reflect.DeepEqual(preview.Result, result) ||
			preview.Approver != "alice" || !reflect.DeepEqual(preview.ApprovalReviews, approvedReviews) {
			t.Fatalf("option %q did not bind its approved base and exact result: %+v", option.Label, preview)
		}
	}
	if versionMarkdown(t, handler, artifact, base[0].Version) != beforeMarkdown {
		t.Fatal("approved spec bytes differ from the pinned base")
	}
	assertIncompleteExactOfferRefused(t, handler, database, issue.Key, ask.ID, artifact, verification.ID, counts)
	preview := ask.Options[1].ExactEdit
	digest := preview.Result[0].ContentSHA256
	chosen := dispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state": "answered", "selected": []string{broad}, "expected_edited_at": nil, "exact_edit_version": 1,
	}, "alice")
	if chosen.Code != http.StatusOK {
		t.Fatalf("apply the choice beside a settled ask: %d %s", chosen.Code, chosen.Body.String())
	}
	assertImmutableExactChoice(t, handler, database.Pool, ask, broad)
	settleIssue(t, deps.Docs.(*docs.Service), issue.Key)
	if got := documentMarkdown(t, handler, artifact); got != wantMarkdown {
		t.Fatalf("live spec:\n%s\nwant:\n%s", got, wantMarkdown)
	}
	if stored := versionMarkdown(t, handler, artifact, preview.Result[0].Version); stored != wantMarkdown {
		t.Fatalf("stored spec:\n%s\nwant:\n%s", stored, wantMarkdown)
	}
	approval := readApproval(t, handler, artifact).Approval
	if approval == nil || approval.State != "approved" || approval.Version == nil || *approval.Version != preview.Result[0].Version ||
		approval.AskID == nil || *approval.AskID != ask.ID {
		t.Fatalf("standing approval did not name the exact choice and result: %+v", approval)
	}
	var approvedDigest string
	if err := database.Pool.QueryRow(t.Context(), `select content_sha256 from artifact_reviews where ask_id = $1`, ask.ID).
		Scan(&approvedDigest); err != nil || approvedDigest != digest {
		t.Fatalf("stored approval digest=%q error=%v, want %s", approvedDigest, err, digest)
	}
	if got := exactEditVersionsAndReviews(t, database.Pool, artifact, verification.ID); got != [4]int{counts[0] + 1, counts[1] + 1, counts[2], counts[3]} {
		t.Fatalf("the choice did not write exactly one spec version and approval: before=%v after=%v", counts, got)
	}
	afterText := readTextWithAsks()
	if afterText.Markdown != broadEdit.Replace(spec) || !reflect.DeepEqual(afterText.Asks, beforeText.Asks) {
		t.Fatalf("spec text and asks changed outside the chosen wording: before=%+v after=%+v", beforeText, afterText)
	}
	if got := readStoredAnswer(); !reflect.DeepEqual(got, storedAnswer) {
		t.Fatalf("stored ordinary answer changed: got %+v, want %+v", got, storedAnswer)
	}
	if after := readAnswer(); !reflect.DeepEqual(after, beforeAnswer) {
		t.Fatalf("ordinary ask read changed: before=%+v after=%+v", beforeAnswer, after)
	}

	forgedUpload := strings.Replace(transportAsk, `multiple="false"}`, `multiple="false" state="answered" answered_by="bob" answered_at="2026-09-12T13:20:00Z" selected="[&#x22;gRPC&#x22;]" answer="gRPC first."}`, 1)
	uploaded := uploadFormDocument(t, handler, issue.Key, "upload-control.md", forgedUpload)
	if got := versionMarkdown(t, handler, uploaded.ID, 1); got != transportAsk {
		t.Fatalf("ordinary upload kept forged answer attributes:\n%s", got)
	}
}

func assertExactServingEdges(t *testing.T, q queryer, spec, verification, outside string, specVersion, verificationVersion int) {
	t.Helper()
	ctx := t.Context()
	rows, err := q.Query(ctx, `
		select s.artifact_id::text, s.block_id, d.artifact_id::text, d.block_id
		from block_refs r
		join document_blocks s using (artifact_id, block_id)
		join document_block_versions v using (artifact_id)
		join document_blocks d on d.node_id = r.to_id
		where r.kind = 'serves' and r.to_kind = 'block' and s.type = 'check' and d.type = 'requirement'
		  and r.created_version <= v.version
		  and ((s.artifact_id = $1 and v.version = $4) or
		       (s.artifact_id = $2 and v.version = $5) or s.artifact_id = $3)
	`, spec, verification, outside, specVersion, verificationVersion)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type edge [4]string
	got := map[edge]int{}
	for rows.Next() {
		var e edge
		if err := rows.Scan(&e[0], &e[1], &e[2], &e[3]); err != nil {
			t.Fatal(err)
		}
		got[e]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[edge]int{
		{spec, "spec-only", spec, "release"}:             1,
		{spec, "overlap", spec, "notes"}:                 1,
		{spec, "overlap", spec, "timing"}:                1,
		{spec, "shared", spec, "notes"}:                  1,
		{verification, "shared", spec, "timing"}:         1,
		{verification, "linked", spec, "notes"}:          1,
		{verification, "linked", spec, "timing"}:         1,
		{verification, "spec-only", spec, "unrelated"}:   1,
		{verification, "wrong-target", outside, "notes"}: 1,
		{outside, "outside", spec, "notes"}:              1,
	}
	if !maps.Equal(got, want) {
		t.Fatalf("typed serves at the approved versions = %v, want %v", got, want)
	}
}

func plantExactCheckProjection(t *testing.T, pool *store.Pool, spec, verification string, version int) {
	t.Helper()
	ctx := t.Context()
	for _, seed := range []struct {
		statement string
		args      []any
	}{
		{`update graph_nodes n set state = 'proposed'
		  from document_blocks d where d.artifact_id = $1 and d.block_id = 'spec-only'
		    and n.kind = 'block' and n.id = d.node_id`, []any{spec}},
		{`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
		  select 'block', ref_key || '#proposed-only', 'check', 'project', 'proposed', created_at, created_by, 0, project_key
		  from artifacts where id = $1`, []any{verification}},
		{`insert into document_blocks
		    (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		  select id, 'proposed-only', ref_key || '#proposed-only', 'check', 'not-approved', 'A proposed check.', $2, now()
		  from artifacts where id = $1`, []any{verification, version}},
		{`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, to_types)
		  select a.id, 'proposed-only', a.ref_key || '#proposed-only', 'block', d.node_id, 'serves', $3, array['requirement']
		  from artifacts a cross join document_blocks d
		  where a.id = $1 and d.artifact_id = $2 and d.block_id = 'release'`, []any{verification, spec, version}},
	} {
		if tag, err := pool.Exec(ctx, seed.statement, seed.args...); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("plant an inconsistent check projection: %s: %v (%s)", seed.statement, err, tag)
		}
	}
}

func assertIncompleteExactOfferRefused(t *testing.T, handler http.Handler, database *store.Store, issue, source, spec, verification string, counts [4]int) {
	t.Helper()
	ctx := t.Context()
	pool := database.Pool
	const id = "eac70000-0000-4000-8000-000000000001"
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select public.dispatch_permit_exact_ask('offer', $1)`, id); err != nil {
		t.Fatal(err)
	}
	if tag, err := tx.Exec(ctx, `
		insert into asks (id, issue_key, author, question, options, kind, asked_of, asked_of_by, asked_of_at)
		select $1, issue_key, author, question, options #- '{0,exact_edit,affected_checks}', kind, asked_of, asked_of_by, asked_of_at
		from asks where id = $2
	`, id, source); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store an old-format offer that omitted the spec check: %v (%s)", err, tag)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	seedAskOpenedEvent(t, database, issue, id)
	r := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{
		"selected": []string{"Split"}, "expected_edited_at": nil, "exact_edit_version": 1,
	}, "alice")
	if r.Code != http.StatusConflict || responseCode(t, r) != "REVIEW_VERSION_MOVED" {
		t.Fatalf("answering the omitted check: %d %s", r.Code, r.Body.String())
	}
	var held bool
	if err := pool.QueryRow(ctx, `
		select state = 'open' and answer is null and not ((options #> '{0,exact_edit}') ? 'affected_checks')
		from asks where id = $1`, id).Scan(&held); err != nil || !held {
		t.Fatalf("the refused answer modified the old offer: %t, %v", held, err)
	}
	if got := exactEditVersionsAndReviews(t, pool, spec, verification); got != counts {
		t.Fatalf("the incomplete choice wrote documents or reviews: before=%v after=%v", counts, got)
	}
}

func assertImmutableExactChoice(t *testing.T, handler http.Handler, pool *store.Pool, opened model.Ask, selected string) {
	t.Helper()
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `update asks set options = options #- '{1,exact_edit,affected_checks,0}' where id = $1`, opened.ID); err == nil ||
		!strings.Contains(err.Error(), "the exact-edit ask requires a compatible server") {
		t.Fatalf("rewriting the selected option after answer was not refused: %v", err)
	}
	var options []model.AskOption
	var answer model.AskAnswer
	if err := pool.QueryRow(ctx, `select options, answer from asks where id = $1 and state = 'answered'`, opened.ID).Scan(&options, &answer); err != nil {
		t.Fatal(err)
	}
	offered := append([]model.AskOption(nil), opened.Options...)
	for i := range offered {
		offered[i].ID = ""
	}
	if !reflect.DeepEqual(options, offered) {
		got, _ := json.Marshal(options)
		want, _ := json.Marshal(offered)
		t.Fatalf("stored options = %s, want %s", got, want)
	}
	if answer.User != "alice" || answer.Act != nil ||
		!reflect.DeepEqual(answer.Selected, []string{selected}) || answer.ExactEdit == nil || answer.ExactEdit.Option != selected ||
		answer.ExactEdit.Approver != "alice" || answer.ExactEdit.Reason == "" {
		t.Fatalf("stored choice does not name the immutable option and its authority: answer=%+v receipt=%+v", answer, answer.ExactEdit)
	}
	preview := options[1].ExactEdit
	if options[1].Label != answer.ExactEdit.Option || !reflect.DeepEqual(answer.ExactEdit.Base, preview.Base) ||
		!reflect.DeepEqual(answer.ExactEdit.Result, preview.Result) ||
		!reflect.DeepEqual(answer.ExactEdit.ApprovalReviews, preview.ApprovalReviews) {
		t.Fatalf("receipt disagrees with its selected option: receipt=%+v option=%+v", answer.ExactEdit, preview)
	}
	assertExactAnswerReads(t, handler, pool, opened.ID, selected)
	v1 := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+opened.ID, nil, "alice")
	v2 := dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+opened.ID, nil, "alice")
	for _, read := range []model.Ask{decodeBody[answerHistoryRead](t, v1).Ask, decodeBody[model.Ask](t, v2)} {
		for i := range read.Options {
			read.Options[i].ID = ""
		}
		if !reflect.DeepEqual(read.Options, options) || read.Answer == nil ||
			!reflect.DeepEqual(read.Answer.ExactEdit, answer.ExactEdit) {
			t.Fatalf("read did not return the selected option and stored receipt: %+v", read)
		}
	}
	t.Logf("exact offer: %s\nselected receipt and immutable offer: %s", opened.ID, v2.Body.String())
}
