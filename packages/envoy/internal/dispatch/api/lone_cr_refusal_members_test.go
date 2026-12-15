package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/testwait"
)

// canonicalJSONDigest normalizes JSON key order and whitespace via encoding/json before hashing so
// two equivalent structured members compare equal by SHA-256 without printing any value.
func canonicalJSONDigest(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode JSON for digest: %v", err)
	}
	normalized, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("marshal JSON for digest: %v", err)
	}
	return digestSHA256(normalized)
}

func TestAnExceptedRefusalMemberIsTheCallersRead(t *testing.T) {
	t.Parallel()
	const (
		sideA = "EXCAA"
		sideB = "EXCBB"
	)
	legacyID := sideA + "\r" + sideB

	// 1. ISSUE_CLAIMED: refusal.claim matches caller's GET issue.claim by SHA-256; error holds no value.
	t.Run("ISSUE_CLAIMED", func(t *testing.T) {
		t.Parallel()
		listener := cleanTitleClaimListener(t, []string{legacyID, "clean-claimant"}, nil)
		handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
		key := claimIssueKey(t, handler, "todo")
		actorJSON, err := json.Marshal(model.Actor{Kind: "session", ID: legacyID})
		if err != nil {
			t.Fatal(err)
		}
		seedExec(t, database, "legacy claim", `update issues set claimed_by = $2::jsonb, claimed_at = now() where key = $1`, key, string(actorJSON))

		callerRead := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
		if callerRead.Code != http.StatusOK {
			t.Fatalf("caller GET issue: status=%d", callerRead.Code)
		}
		readObj := decodeBody[map[string]json.RawMessage](t, callerRead)
		wantDigest := canonicalJSONDigest(t, readObj["claim"])

		refusal := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim",
			map[string]any{"actor": claimActorBody("clean-claimant", "worker")})
		if refusal.Code != http.StatusConflict {
			t.Fatalf("ISSUE_CLAIMED status=%d, want 409", refusal.Code)
		}
		refObj := decodeBody[map[string]json.RawMessage](t, refusal)
		var code, errText string
		_ = json.Unmarshal(refObj["code"], &code)
		_ = json.Unmarshal(refObj["error"], &errText)
		if code != apicode.IssueClaimed.V1Name() {
			t.Fatalf("code=%q, want ISSUE_CLAIMED", code)
		}
		if gotDigest := canonicalJSONDigest(t, refObj["claim"]); gotDigest != wantDigest {
			t.Errorf("ISSUE_CLAIMED claim digest=%s, want caller read digest=%s", gotDigest, wantDigest)
		}
		if !strings.Contains(errText, heldLoneCRPlaceholder) {
			t.Errorf("ISSUE_CLAIMED error missing placeholder (sha256=%s)", digestSHA256([]byte(errText)))
		}
		assertNoLoneCRInResponse(t, "ISSUE_CLAIMED", refusal.Header(), mustJSON(t, errorBody{Code: code, Error: errText}), sideA, sideB)
	})

	// 2. CLAIM_CONTENDED: refusal.claim matches caller's GET issue.claim by SHA-256; error holds no value.
	t.Run("CLAIM_CONTENDED", func(t *testing.T) {
		t.Parallel()
		lookups := make(chan int, 8)
		held := make([]<-chan struct{}, 2)
		releases := make([]func(), 2)
		for i := range 2 {
			held[i], releases[i] = heldUntilReleased(t)
		}
		listener := cleanTitleClaimListener(t, []string{"session-one", "session-two", legacyID, "session-nine"}, func(lookup int) {
			lookups <- lookup
			if lookup <= 2 {
				<-held[lookup-1]
			}
		})
		handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
		key := claimIssueKey(t, handler, "todo")
		setClaim := func(id string) {
			actorJSON, _ := json.Marshal(model.Actor{Kind: "session", ID: id})
			seedExec(t, database, "claim holder", `update issues set claimed_by = $2::jsonb, claimed_at = now() where key = $1`, key, string(actorJSON))
		}
		setClaim("session-one")
		contested := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			contested <- bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+key+"/claim",
				map[string]any{"actor": claimActorBody("session-nine", "worker")})
		}()
		awaitLookup(t, lookups, 1)
		setClaim("session-two")
		releases[0]()
		awaitLookup(t, lookups, 2)
		setClaim(legacyID)
		releases[1]()

		refusal := testwait.Receive(t, "contended claim answer", contested)
		if refusal.Code != http.StatusConflict {
			t.Fatalf("CLAIM_CONTENDED status=%d, want 409", refusal.Code)
		}
		callerRead := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
		if callerRead.Code != http.StatusOK {
			t.Fatalf("caller GET issue: status=%d", callerRead.Code)
		}
		wantDigest := canonicalJSONDigest(t, decodeBody[map[string]json.RawMessage](t, callerRead)["claim"])

		refObj := decodeBody[map[string]json.RawMessage](t, refusal)
		var code, errText string
		_ = json.Unmarshal(refObj["code"], &code)
		_ = json.Unmarshal(refObj["error"], &errText)
		if code != apicode.ClaimContended.Name() {
			t.Fatalf("code=%q, want CLAIM_CONTENDED", code)
		}
		if gotDigest := canonicalJSONDigest(t, refObj["claim"]); gotDigest != wantDigest {
			t.Errorf("CLAIM_CONTENDED claim digest=%s, want caller read digest=%s", gotDigest, wantDigest)
		}
		if !strings.Contains(errText, heldLoneCRPlaceholder) {
			t.Errorf("CLAIM_CONTENDED error missing placeholder (sha256=%s)", digestSHA256([]byte(errText)))
		}
		assertNoLoneCRInResponse(t, "CLAIM_CONTENDED", refusal.Header(), mustJSON(t, errorBody{Code: code, Error: errText}), sideA, sideB)
	})

	// 3. STATE_STALE on v1 and v2: refusal.state matches caller's own state/mark read by SHA-256.
	t.Run("STATE_STALE", func(t *testing.T) {
		t.Parallel()
		handler, database := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "STAL", "Stale state", "# Spec\n")
		dismissedJSON, err := json.Marshal([]string{legacyID})
		if err != nil {
			t.Fatal(err)
		}
		seedExec(t, database, "legacy user_issue_state", `
			insert into user_issue_state (login, issue_key, pinned, last_read_seq, dismissed, seq)
			values ('alice', $1, true, 1, $2::jsonb, 5)
		`, issue.Key, string(dismissedJSON))

		t.Run("v1", func(t *testing.T) {
			readResp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/state", nil, "alice")
			if readResp.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/me/state status=%d", readResp.Code)
			}
			readMap := decodeBody[map[string]json.RawMessage](t, readResp)
			wantDigest := canonicalJSONDigest(t, readMap[issue.Key])

			refusal := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state",
				map[string]any{"pinned": false, "seq": 4}, "alice")
			if refusal.Code != http.StatusConflict {
				t.Fatalf("v1 STATE_STALE status=%d, want 409", refusal.Code)
			}
			refObj := decodeBody[map[string]json.RawMessage](t, refusal)
			var code, errText string
			_ = json.Unmarshal(refObj["code"], &code)
			_ = json.Unmarshal(refObj["error"], &errText)
			if code != apicode.StateStale.V1Name() {
				t.Fatalf("v1 code=%q, want STATE_STALE", code)
			}
			if gotDigest := canonicalJSONDigest(t, refObj["state"]); gotDigest != wantDigest {
				t.Errorf("v1 STATE_STALE state digest=%s, want caller read digest=%s", gotDigest, wantDigest)
			}
			assertNoLoneCRInResponse(t, "STATE_STALE/v1", refusal.Header(), mustJSON(t, errorBody{Code: code, Error: errText}), sideA, sideB)
		})

		t.Run("v2", func(t *testing.T) {
			readResp := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks?kind=issue", nil, "alice")
			if readResp.Code != http.StatusOK {
				t.Fatalf("GET /api/v2/me/marks status=%d", readResp.Code)
			}
			readPage := decodeBody[struct {
				Items []json.RawMessage `json:"items"`
			}](t, readResp)
			var wantRaw json.RawMessage
			for _, item := range readPage.Items {
				var probe struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				}
				if json.Unmarshal(item, &probe) == nil && probe.Kind == "issue" && probe.ID == issue.Key {
					wantRaw = item
					break
				}
			}
			if len(wantRaw) == 0 {
				t.Fatalf("v2 marks read missing issue %s", issue.Key)
			}
			wantDigest := canonicalJSONDigest(t, wantRaw)

			refusal := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/issue/"+issue.Key,
				map[string]any{"pinned": false, "seq": 4}, "alice")
			if refusal.Code != http.StatusConflict {
				t.Fatalf("v2 STATE_STALE status=%d, want 409", refusal.Code)
			}
			refObj := decodeBody[map[string]json.RawMessage](t, refusal)
			var code, errText string
			_ = json.Unmarshal(refObj["code"], &code)
			_ = json.Unmarshal(refObj["error"], &errText)
			if code != apicode.StateStale.Name() {
				t.Fatalf("v2 code=%q, want STATE_STALE", code)
			}
			if gotDigest := canonicalJSONDigest(t, refObj["state"]); gotDigest != wantDigest {
				t.Errorf("v2 STATE_STALE state digest=%s, want caller read digest=%s", gotDigest, wantDigest)
			}
			assertNoLoneCRInResponse(t, "STATE_STALE/v2", refusal.Header(), mustJSON(t, errorBody{Code: code, Error: errText}), sideA, sideB)
		})
	})

	// 4. Status change refused after step 1 committed AND its KEY_IN_FLIGHT repeat: changed[].issue
	// matches the step-0 snapshot (with legacy label and external link), never a later read.
	t.Run("status-change-midway-and-KEY_IN_FLIGHT", func(t *testing.T) {
		t.Parallel()
		legacyLink := "https://example.test/" + sideA + "\r" + sideB

		t.Run("midway-refusal", func(t *testing.T) {
			t.Parallel()
			rig := newRepeatRig(t)
			named := rig.file(t, "Parent with legacy metadata", "backlog", "")
			first := rig.file(t, "First child", "backlog", named)
			rig.file(t, "Second child", "backlog", named)
			seedExec(t, rig.database, "legacy label", `update issues set labels = $2 where key = $1`, named, []string{legacyID})
			seedExec(t, rig.database, "legacy external link", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, named, legacyLink)

			seqNamed := issueLastSeq(t, rig.database, named)
			var step0Digest string
			rig.afterStep(t, func(_ context.Context, step int) {
				if step == 0 {
					// Capture the exact issue read right after step 0 committed, before any later write.
					snap := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+named, nil, "alice")
					if snap.Code != http.StatusOK {
						t.Errorf("snapshot GET issue after step 0: status=%d", snap.Code)
						return
					}
					step0Digest = canonicalJSONDigest(t, mustJSON(t, decodeBody[model.Issue](t, snap)))
					return
				}
				if step == 1 {
					if retitled := rig.send(t, patchOf(named, map[string]any{"title": "Mutated after step 0"})); retitled.Code != http.StatusOK {
						t.Errorf("retitle %s: status=%d", named, retitled.Code)
					}
				}
			})

			write := statusChangeOf(named, map[string]any{"status": "todo", "include_children": true, "expected_sequence": seqNamed})
			refusal := rig.send(t, write)
			if refusal.Code != http.StatusConflict {
				t.Fatalf("midway refusal status=%d, want 409", refusal.Code)
			}
			body := decodeBody[struct {
				Code    string `json:"code"`
				Error   string `json:"error"`
				Changed []struct {
					Key   string      `json:"key"`
					Issue model.Issue `json:"issue"`
				} `json:"changed"`
			}](t, refusal)
			if body.Code != "ISSUE_CHANGED" || len(body.Changed) < 1 || body.Changed[0].Key != named {
				t.Fatalf("midway refusal code=%q changedLen=%d, want ISSUE_CHANGED with step 0 for %s (first=%s)", body.Code, len(body.Changed), named, first)
			}
			if gotDigest := canonicalJSONDigest(t, mustJSON(t, body.Changed[0].Issue)); gotDigest != step0Digest {
				t.Errorf("midway changed[0].issue digest=%s, want step-0 snapshot digest=%s", gotDigest, step0Digest)
			}
			assertNoLoneCRInResponse(t, "status-change/midway", refusal.Header(), mustJSON(t, errorBody{Code: body.Code, Error: body.Error}), sideA, sideB)
		})

		t.Run("KEY_IN_FLIGHT", func(t *testing.T) {
			t.Parallel()
			rig := newRepeatRig(t)
			named := rig.file(t, "In-flight parent with legacy metadata", "backlog", "")
			rig.file(t, "In-flight child", "backlog", named)
			seedExec(t, rig.database, "legacy label", `update issues set labels = $2 where key = $1`, named, []string{legacyID})
			seedExec(t, rig.database, "legacy external link", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, named, legacyLink)

			const key = "status-change-inflight-excepted"
			write := statusChangeOf(named, map[string]any{"status": "todo", "include_children": true})
			beforeTake := rig.clockBeforeTake(t)
			resume := rig.stopAfterStep(t, write, key, 0)
			defer func() { _ = resume() }()

			snap := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+named, nil, "alice")
			if snap.Code != http.StatusOK {
				t.Fatalf("snapshot GET issue after step 0: status=%d", snap.Code)
			}
			step0Digest := canonicalJSONDigest(t, mustJSON(t, decodeBody[model.Issue](t, snap)))

			// Mutate named after step 0 committed so a refreshed read would disagree with step0Digest.
			if patched := rig.send(t, patchOf(named, map[string]any{"title": "Touched while held"})); patched.Code != http.StatusOK {
				t.Fatalf("patch while held: status=%d", patched.Code)
			}
			rig.renewHeldLease(t, key, beforeTake)

			inFlight := rig.keyedStatusChange(t, write, key)
			if inFlight.Code != http.StatusConflict {
				t.Fatalf("KEY_IN_FLIGHT status=%d, want 409", inFlight.Code)
			}
			body := decodeBody[struct {
				Code    string `json:"code"`
				Error   string `json:"error"`
				Changed []struct {
					Key   string      `json:"key"`
					Issue model.Issue `json:"issue"`
				} `json:"changed"`
			}](t, inFlight)
			if body.Code != contracts.IdempotencyKeyInFlight || len(body.Changed) != 1 || body.Changed[0].Key != named {
				t.Fatalf("KEY_IN_FLIGHT code=%q changedLen=%d, want %s with 1 entry", body.Code, len(body.Changed), contracts.IdempotencyKeyInFlight)
			}
			if gotDigest := canonicalJSONDigest(t, mustJSON(t, body.Changed[0].Issue)); gotDigest != step0Digest {
				t.Errorf("KEY_IN_FLIGHT changed[0].issue digest=%s, want step-0 snapshot digest=%s", gotDigest, step0Digest)
			}
			assertNoLoneCRInResponse(t, "status-change/KEY_IN_FLIGHT", inFlight.Header(), mustJSON(t, errorBody{Code: body.Code, Error: body.Error}), sideA, sideB)
		})
	})

	// 5. ID_AMBIGUOUS comment candidate deleted by a lone-CR body actor: caller can read the comment,
	// so candidate.deleted_by matches the caller's GET comment deleted_by by SHA-256.
	t.Run("ID_AMBIGUOUS-readable-comment", func(t *testing.T) {
		t.Parallel()
		handler, database := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "CMTA", "Ambiguous deleted comment", "# Spec\n")
		id1, id2 := chosenID("c01a0001", 1), chosenID("c01a0001", 2)
		deletedByJSON, err := json.Marshal(model.Actor{Kind: "session", ID: legacyID})
		if err != nil {
			t.Fatal(err)
		}
		seedExec(t, database, "deleted comment 1", `
			insert into comments (id, issue_key, author, body, deleted_at, deleted_by)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, '', now(), $3::jsonb)
		`, id1, issue.Key, string(deletedByJSON))
		seedExec(t, database, "live comment 2", `
			insert into comments (id, issue_key, author, body)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Standing comment.')
		`, id2, issue.Key)

		readComment := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+id1, nil, "alice")
		if readComment.Code != http.StatusOK {
			t.Fatalf("GET deleted comment: status=%d", readComment.Code)
		}
		readObj := decodeBody[struct {
			Comment map[string]json.RawMessage `json:"comment"`
		}](t, readComment)
		wantDigest := canonicalJSONDigest(t, readObj.Comment["deleted_by"])

		refusal := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/c01a0001", nil, "alice")
		if refusal.Code != http.StatusConflict {
			t.Fatalf("ID_AMBIGUOUS status=%d, want 409", refusal.Code)
		}
		body := decodeBody[struct {
			Code       string `json:"code"`
			Error      string `json:"error"`
			Candidates []struct {
				ID        string          `json:"id"`
				DeletedBy json.RawMessage `json:"deleted_by"`
			} `json:"candidates"`
		}](t, refusal)
		if body.Code != contracts.IDAmbiguous || len(body.Candidates) != 2 {
			t.Fatalf("code=%q candidates=%d, want ID_AMBIGUOUS with 2", body.Code, len(body.Candidates))
		}
		var gotRaw json.RawMessage
		for _, c := range body.Candidates {
			if c.ID == id1 {
				gotRaw = c.DeletedBy
			}
		}
		if gotDigest := canonicalJSONDigest(t, gotRaw); gotDigest != wantDigest {
			t.Errorf("ID_AMBIGUOUS comment deleted_by digest=%s, want caller read digest=%s", gotDigest, wantDigest)
		}
		assertNoLoneCRInResponse(t, "ID_AMBIGUOUS/comment", refusal.Header(), mustJSON(t, errorBody{Code: body.Code, Error: body.Error}), sideA, sideB)
	})
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestARefusalMemberShowsThePlaceholderForALoneCRIdentifier(t *testing.T) {
	t.Parallel()

	// 1. SPEC_FORM 409 under a configured spec root: Verification doc name holds lone CR across
	// every name-bearing finding form (document, where, unreadable node, both term-second-definition
	// detail forms, refusal.more, unread note), while &#13; free text in excerpt and text node stays.
	t.Run("SPEC_FORM", func(t *testing.T) {
		t.Parallel()
		const (
			sideA = "SPFMAA"
			sideB = "SPFMBB"
		)

		// (a) Standard finding + free-text &#13; in excerpt and text node, plus CRLF and backslash-r controls.
		t.Run("name-and-free-text-entity", func(t *testing.T) {
			t.Parallel()
			const longInstruction = "Run the merge verification suite against the isolated fixture server so every single instruction sentence clearly exceeds the twenty word maximum."
			const specEntityMarkdown = "# Spec\n\n" +
				":::requirement{#req-entity}\nFirst&#13;sentence. Second sentence. Third sentence.\n:::\n"
			const verificationMarkdown = "# Verification\n\n" +
				":::procedure{#run-merge}\n1. " + longInstruction + "\n:::\n"
			for _, form := range []struct {
				name   string
				sep    string
				loneCR bool
			}{
				{"lone-cr", "\r", true},
				{"crlf", "\r\n", false},
				{"backslash-r", `\r`, false},
			} {
				t.Run(form.name, func(t *testing.T) {
					t.Parallel()
					tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
					issue := createFormIssue(t, tree.handler, tree.root, "Spec form member "+form.name, specEntityMarkdown)
					docName := sideA + form.sep + sideB + ".md"
					verID := uuid.NewString()
					seedExec(t, tree.database, "verification doc", `
						insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
						values ($1::uuid, $2, 'ACME', 'verification-md', $3, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
					`, verID, issue.Key, docName)
					seedExec(t, tree.database, "verification v1", `
						insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, $2)
					`, verID, verificationMarkdown)

					resp := requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, map[string]any{"include_verification": true})
					if resp.Code != http.StatusConflict {
						t.Fatalf("SPEC_FORM/%s: status=%d, want 409", form.name, resp.Code)
					}
					body := decodeBody[specFormError](t, resp)
					if body.Code != apicode.SpecForm.V1Name() {
						t.Fatalf("SPEC_FORM/%s: code=%q, want SPEC_FORM", form.name, body.Code)
					}
					wantDoc := docName
					if form.loneCR {
						wantDoc = heldLoneCRPlaceholder
					}
					sawExcerptCR, sawVerFinding := false, false
					for i, f := range body.Findings {
						switch f.ArtifactID {
						case verID:
							sawVerFinding = true
							if f.Document != wantDoc {
								t.Errorf("finding[%d].document mismatch (got sha256=%s, want sha256=%s)",
									i, digestSHA256([]byte(f.Document)), digestSHA256([]byte(wantDoc)))
							}
							wantWhere := wantDoc + " version 1"
							if f.Where != wantWhere {
								t.Errorf("finding[%d].where mismatch (got sha256=%s, want sha256=%s)",
									i, digestSHA256([]byte(f.Where)), digestSHA256([]byte(wantWhere)))
							}
						case issue.PrimaryArtifactID:
							if f.Node == "req-entity" && strings.Contains(f.Excerpt, "First\rsentence.") {
								sawExcerptCR = true
							}
						default:
							t.Errorf("finding[%d] unexpected artifact_id=%q", i, f.ArtifactID)
						}
					}
					if !sawVerFinding {
						t.Errorf("SPEC_FORM/%s: missing verification document finding", form.name)
					}
					if !sawExcerptCR {
						t.Errorf("SPEC_FORM/%s: free-text &#13; lone CR in excerpt was lost or not produced", form.name)
					}
					if form.loneCR {
						if strings.Contains(body.Error, sideA) || strings.Contains(body.Error, sideB) ||
							strings.Contains(body.Refusal, sideA) || strings.Contains(body.Refusal, sideB) {
							t.Errorf("SPEC_FORM/lone-cr: error or refusal leaked document name side token")
						}
						if !strings.Contains(body.Error, heldLoneCRPlaceholder+" version 1") {
							t.Errorf("SPEC_FORM/lone-cr: error missing placeholder in finding line")
						}
					}
				})
			}
		})

		// (b) Unreadable document finding: kind="document", rule="unreadable" -> node shows placeholder too.
		t.Run("unreadable-document-node", func(t *testing.T) {
			t.Parallel()
			tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
			issue := createFormIssue(t, tree.handler, tree.root, "Unreadable verification",
				"# Spec\n\n:::requirement{#clean}\nDispatch stores each record.\n:::\n")
			docName := sideA + "\r" + sideB + ".md"
			verID := uuid.NewString()
			seedExec(t, tree.database, "verification doc", `
				insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
				values ($1::uuid, $2, 'ACME', 'verification-md', $3, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
			`, verID, issue.Key, docName)
			seedExec(t, tree.database, "verification v1", `
				insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# Clean')
			`, verID)
			storeUnreadableVersion(t, tree.database, verID, 1)

			resp := requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, map[string]any{"include_verification": true})
			if resp.Code != http.StatusConflict {
				t.Fatalf("unreadable status=%d, want 409", resp.Code)
			}
			body := decodeBody[specFormError](t, resp)
			if len(body.Findings) != 1 {
				t.Fatalf("unreadable findings=%d, want 1", len(body.Findings))
			}
			f := body.Findings[0]
			if f.Kind != specform.KindDocument || f.Rule != "unreadable" {
				t.Fatalf("finding kind=%q rule=%q, want document/unreadable", f.Kind, f.Rule)
			}
			if f.Document != heldLoneCRPlaceholder || f.Node != heldLoneCRPlaceholder || f.Where != heldLoneCRPlaceholder+" version 1" {
				t.Errorf("unreadable finding did not replace document/node/where with placeholder")
			}
			assertNoLoneCRInResponse(t, "SPEC_FORM/unreadable", resp.Header(), resp.Body.Bytes(), sideA, sideB)
		})

		// (c) Both term-second-definition detail forms (under Terms and term_line outside Terms)
		// referencing an approved Verification doc whose stored name holds a lone CR.
		t.Run("term-second-definition-both-forms", func(t *testing.T) {
			t.Parallel()
			tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
			definer := createFormIssue(t, tree.handler, tree.root, "Defines windward",
				"# Spec\n\n:::requirement{#clean}\nDispatch stores each record.\n:::\n")
			docName := sideA + "\r" + sideB + ".md"
			verID := uuid.NewString()
			seedExec(t, tree.database, "definer verification", `
				insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
				values ($1::uuid, $2, 'ACME', 'verification-md', $3, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
			`, verID, definer.Key, docName)
			seedExec(t, tree.database, "definer verification v1", `
				insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, $2)
			`, verID, "# Verification\n\n## Terms\n\n- **windward**: The side facing the incoming breeze.\n")
			approveFormDocument(t, tree.handler, verID)

			// Second issue breaks BOTH forms: a definition under Terms AND a term-shaped line outside Terms.
			breaker := createFormIssue(t, tree.handler, tree.root, "Breaks windward twice",
				"# Spec\n\n## Overview\n\n- **windward**: A restated side facing the breeze.\n\n## Terms\n\n- **windward**: Another restated side facing the breeze.\n")
			resp := requestFormApproval(t, tree.handler, breaker.PrimaryArtifactID, nil)
			if resp.Code != http.StatusConflict {
				t.Fatalf("term-second-definition status=%d, want 409", resp.Code)
			}
			body := decodeBody[specFormError](t, resp)
			wantWhere := heldLoneCRPlaceholder + " version 1 of " + definer.Key
			sawDef, sawLine := false, false
			for _, f := range body.Findings {
				if f.Rule != "term-second-definition" {
					continue
				}
				if f.Kind == specform.KindDefinition && strings.HasPrefix(f.Detail, wantWhere+" already defines this term.") {
					sawDef = true
				}
				if f.Kind == specform.KindTermLine && strings.HasPrefix(f.Detail, wantWhere+" defines this term. This line has the form of a definition,") {
					sawLine = true
				}
			}
			if !sawDef || !sawLine {
				t.Errorf("term-second-definition placeholder missing: sawDef=%t sawLine=%t", sawDef, sawLine)
			}
			assertNoLoneCRInResponse(t, "SPEC_FORM/term-second-definition", resp.Header(), resp.Body.Bytes(), sideA, sideB)
		})
	})

	// 2. ID_AMBIGUOUS document candidate: first_line shows placeholder for lone CR, first_line_tree
	// stays nil, CRLF and literal backslash-r stay unchanged.
	t.Run("ID_AMBIGUOUS-document-candidate", func(t *testing.T) {
		t.Parallel()
		const (
			sideA = "DOCAA"
			sideB = "DOCBB"
		)
		for _, form := range []struct {
			name   string
			prefix string
			sep    string
			loneCR bool
		}{
			{"lone-cr", "f01a0001", "\r", true},
			{"crlf", "f01a0002", "\r\n", false},
			{"backslash-r", "f01a0003", `\r`, false},
		} {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "DAMP", "Ambiguous docs", "# Spec\n")
				docName := sideA + form.sep + sideB + ".md"
				for nth, name := range []string{docName, "clean-sibling.md"} {
					id := chosenID(form.prefix, nth+1)
					seedExec(t, database, "ambiguous doc", `
						insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
						values ($1::uuid, $2, 'DAMP', $3, $4, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
					`, id, issue.Key, fmt.Sprintf("doc-%d-md", nth+1), name)
					seedExec(t, database, "ambiguous doc v1", `
						insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# Doc')
					`, id)
				}
				req := httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+form.prefix, nil)
				req.Header.Set("X-Dispatch-User", "alice")
				req.Header.Set("Dispatch-Trees", "1")
				resp := httptest.NewRecorder()
				handler.ServeHTTP(resp, req)
				if resp.Code != http.StatusConflict {
					t.Fatalf("status=%d, want 409", resp.Code)
				}
				answer := decodeBody[ambiguousIDAnswer](t, resp)
				if answer.Code != contracts.IDAmbiguous || len(answer.Candidates) != 2 {
					t.Fatalf("code=%q candidates=%d, want ID_AMBIGUOUS with 2", answer.Code, len(answer.Candidates))
				}
				var target refs.Candidate
				for _, c := range answer.Candidates {
					if c.ID == chosenID(form.prefix, 1) {
						target = c
					}
				}
				if target.FirstLineTree != nil {
					t.Errorf("document candidate unexpectedly carried first_line_tree")
				}
				if form.loneCR {
					if target.FirstLine != heldLoneCRPlaceholder {
						t.Errorf("document candidate first_line mismatch (got sha256=%s, want placeholder)", digestSHA256([]byte(target.FirstLine)))
					}
					assertNoLoneCRInResponse(t, "ID_AMBIGUOUS/doc", resp.Header(), resp.Body.Bytes(), sideA, sideB)
				} else {
					// contracts.FirstNonEmptyLine splits on LF and trims only leading CR/whitespace, leaving a trailing CR on CRLF.
					wantFirstLine := docName
					if form.sep == "\r\n" {
						wantFirstLine = sideA + "\r"
					}
					if target.FirstLine != wantFirstLine {
						t.Errorf("control document candidate first_line changed (got sha256=%s, want sha256=%s)",
							digestSHA256([]byte(target.FirstLine)), digestSHA256([]byte(wantFirstLine)))
					}
				}
			})
		}
	})

	// 3. ID_AMBIGUOUS deleted direct-message candidate: outside-thread reader sees placeholder in
	// deleted_by (both id and act.session); admitted inside-thread reader sees exact deleted_by.
	t.Run("ID_AMBIGUOUS-deleted-direct-message", func(t *testing.T) {
		t.Parallel()
		const (
			sideA = "DMIDAA"
			sideB = "DMIDBB"
			actA  = "DMACTAA"
			actB  = "DMACTBB"
		)
		for _, form := range []struct {
			name   string
			prefix string
			sep    string
			loneCR bool
		}{
			{"lone-cr", "d01a0001", "\r", true},
			{"crlf", "d01a0002", "\r\n", false},
			{"backslash-r", "d01a0003", `\r`, false},
		} {
			t.Run(form.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				id1, id2 := chosenID(form.prefix, 1), chosenID(form.prefix, 2)
				delActor := model.Actor{
					Kind: "session",
					ID:   sideA + form.sep + sideB,
					Act:  &model.ActorAct{Session: actA + form.sep + actB},
				}
				delJSON, err := json.Marshal(delActor)
				if err != nil {
					t.Fatal(err)
				}
				// Seed direct messages and mark id1 deleted in isolated SQL (deleteAsAnOlderBuild pattern).
				seedExec(t, database, "direct message 1", `
					insert into messages (id, issue_key, author, body, target)
					values ($1::uuid, null, '{"kind":"user","id":"alice"}'::jsonb, 'Direct 1', 'session:thread-inside')
				`, id1)
				seedExec(t, database, "mark direct message 1 deleted", `
					update messages set body = '', deleted_at = now(), deleted_by = $2::jsonb where id = $1::uuid
				`, id1, string(delJSON))
				seedExec(t, database, "direct message 2", `
					insert into messages (id, issue_key, author, body, target)
					values ($1::uuid, null, '{"kind":"user","id":"alice"}'::jsonb, 'Direct 2', 'session:thread-inside')
				`, id2)

				readAs := func(session string) *httptest.ResponseRecorder {
					req := httptest.NewRequest(http.MethodGet, "/api/v1/messages/"+form.prefix+"?session="+url.QueryEscape(session), nil)
					req.Header.Set("Authorization", "Bearer agent-token")
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, req)
					return rec
				}

				outside := readAs("thread-outside")
				if outside.Code != http.StatusConflict {
					t.Fatalf("outside reader status=%d, want 409", outside.Code)
				}
				outAns := decodeBody[ambiguousIDAnswer](t, outside)
				var outCand refs.Candidate
				for _, c := range outAns.Candidates {
					if c.ID == id1 {
						outCand = c
					}
				}
				if outCand.DeletedBy == nil {
					t.Fatalf("outside reader missing deleted_by")
				}
				if form.loneCR {
					if outCand.DeletedBy.ID != heldLoneCRPlaceholder {
						t.Errorf("outside reader deleted_by.id did not show placeholder")
					}
					if outCand.DeletedBy.Act == nil || outCand.DeletedBy.Act.Session != heldLoneCRPlaceholder {
						t.Errorf("outside reader deleted_by.act.session did not show placeholder")
					}
					assertNoLoneCRInResponse(t, "ID_AMBIGUOUS/dm-outside", outside.Header(), outside.Body.Bytes(), sideA, sideB)
					assertNoLoneCRInResponse(t, "ID_AMBIGUOUS/dm-outside-act", outside.Header(), outside.Body.Bytes(), actA, actB)
				} else if outCand.DeletedBy.ID != delActor.ID || outCand.DeletedBy.Act == nil || outCand.DeletedBy.Act.Session != delActor.Act.Session {
					t.Errorf("control outside reader altered deleted_by")
				}

				// Admitted inside-thread reader keeps deleted_by exact (compared by SHA-256).
				inside := readAs("thread-inside")
				if inside.Code != http.StatusConflict {
					t.Fatalf("inside reader status=%d, want 409", inside.Code)
				}
				inAns := decodeBody[ambiguousIDAnswer](t, inside)
				var inCand refs.Candidate
				for _, c := range inAns.Candidates {
					if c.ID == id1 {
						inCand = c
					}
				}
				wantDigest := canonicalJSONDigest(t, delJSON)
				gotDigest := canonicalJSONDigest(t, mustJSON(t, inCand.DeletedBy))
				if gotDigest != wantDigest {
					t.Errorf("inside reader deleted_by digest=%s, want exact digest=%s", gotDigest, wantDigest)
				}
			})
		}
	})

	// 4. T35 fresh (APPROVAL_WAITS_ON_HUMAN 409): all 7 variants of the whole-question rule.
	t.Run("T35-fresh-approval-question", func(t *testing.T) {
		t.Parallel()
		const (
			sideA = "T35QAA"
			sideB = "T35QBB"
		)
		for _, variant := range []struct {
			name    string
			docName string
			summary string
			replace bool
		}{
			{"lone-cr-in-name", sideA + "\r" + sideB + ".md", "Approve it.", true},
			{"lone-cr-in-summary", "clean-t35.md", sideA + "\r" + sideB + ".", true},
			{"lone-cr-and-crlf", sideA + "\r" + sideB + ".md", "Line1\r\nLine2.", true},
			{"lone-cr-and-backslash-r", sideA + "\r" + sideB + ".md", `Keep \r literal.`, true},
			{"ordinary", "clean-t35.md", "Approve it.", false},
			{"crlf-only", sideA + "\r\n" + sideB + ".md", "Approve it.", false},
			{"backslash-r-only", sideA + `\r` + sideB + ".md", "Approve it.", false},
		} {
			t.Run(variant.name, func(t *testing.T) {
				t.Parallel()
				handler, database := newTestHandlerWithStore(t)
				issue := createInteractionIssue(t, handler, "T35P", "T35 fresh "+variant.name, "# Spec\n\nBody.\n")
				// Seed the document name before opening the request so ask.Approval.Documents carries it.
				seedExec(t, database, "legacy artifact name", `update artifacts set name = $2 where id = $1::uuid`, issue.PrimaryArtifactID, variant.docName)
				opened := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
					map[string]any{"actor": sessionActor(), "summary": "Initial summary."})
				if opened.Code != http.StatusCreated {
					t.Fatalf("open approval request: status=%d", opened.Code)
				}
				openedRead := decodeBody[approvalRequestRead](t, opened)
				askID := openedRead.Ask.ID
				wantQuestion := strings.TrimSuffix(openedRead.Ask.Question, " Initial summary.") + " " + variant.summary
				seedExec(t, database, "legacy approval question", `update asks set question = $2 where id = $1::uuid`, askID, wantQuestion)
				beforeDigest := digestSHA256([]byte(wantQuestion))
				resp := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
					map[string]any{"actor": sessionActor(), "summary": "A completely different summary."})
				if resp.Code != http.StatusConflict {
					t.Fatalf("T35/%s status=%d, want 409", variant.name, resp.Code)
				}
				code, msg := refusalOf(t, resp)
				if code != apicode.ApprovalWaitsOnHuman.V1Name() {
					t.Fatalf("T35/%s code=%q, want APPROVAL_WAITS_ON_HUMAN", variant.name, code)
				}
				if variant.replace {
					if !strings.Contains(msg, strconv.Quote(heldLoneCRQuestionPlaceholder)) {
						t.Errorf("T35/%s missing whole-question placeholder (sha256=%s)", variant.name, digestSHA256([]byte(msg)))
					}
					if strings.Contains(msg, "Approve ") {
						t.Errorf("T35/%s leaked original question prefix", variant.name)
					}
					assertNoLoneCRInResponse(t, "T35/"+variant.name, resp.Header(), resp.Body.Bytes(), sideA, sideB)
				} else {
					if !strings.Contains(msg, strconv.Quote(wantQuestion)) {
						t.Errorf("T35/%s control did not preserve quoted question (sha256=%s)", variant.name, digestSHA256([]byte(msg)))
					}
					if strings.Contains(msg, heldLoneCRQuestionPlaceholder) {
						t.Errorf("T35/%s control unexpectedly used placeholder", variant.name)
					}
				}
				var storedQuestion string
				if err := database.Pool.QueryRow(context.Background(), `select question from asks where id = $1::uuid`, askID).Scan(&storedQuestion); err != nil {
					t.Fatal(err)
				}
				if digestSHA256([]byte(storedQuestion)) != beforeDigest {
					t.Errorf("T35/%s rewrote stored asks.question", variant.name)
				}
			})
		}
	})
}
