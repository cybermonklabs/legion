//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	famWholeSetProject = "FWS0"

	famWholeSetLegacyLabelLeft  = "WSLBLLEFT"
	famWholeSetLegacyLabelRight = "WSLBLRIGHT"
	famWholeSetLegacyLabel      = famWholeSetLegacyLabelLeft + "\r" + famWholeSetLegacyLabelRight

	famWholeSetLegacyURLLeft  = "WSURLLEFT"
	famWholeSetLegacyURLRight = "WSURLRIGHT"
	famWholeSetLegacyURL      = "https://example.test/legacy/" + famWholeSetLegacyURLLeft + "-" + famWholeSetLegacyURLRight + "\r"

	famWholeSetLegacyPathLeft  = "WSPATHLEFT"
	famWholeSetLegacyPathRight = "WSPATHRIGHT"
	famWholeSetLegacyPath      = ".github/workflows/" + famWholeSetLegacyPathLeft + "\r" + famWholeSetLegacyPathRight + ".yml"

	famWholeSetLegacyDismLeft  = "WSDISMLEFT"
	famWholeSetLegacyDismRight = "WSDISMRIGHT"
	famWholeSetLegacyDism      = famWholeSetLegacyDismLeft + "\r" + famWholeSetLegacyDismRight

	famWholeSetLegacyPinLeft  = "WSPINLEFT"
	famWholeSetLegacyPinRight = "WSPINRIGHT"
	famWholeSetLegacyPin      = famWholeSetLegacyPinLeft + "\r" + famWholeSetLegacyPinRight

	famWholeSetLegacyGrpMemLeft  = "WSGRPMLEFT"
	famWholeSetLegacyGrpMemRight = "WSGRPMRIGHT"
	famWholeSetLegacyGrpMem      = famWholeSetLegacyGrpMemLeft + "\r" + famWholeSetLegacyGrpMemRight
	famWholeSetCleanGrpMem       = "ws-clean-member-remove"
	famWholeSetKeptGrpMem        = "ws-kept-member-stay"
	famWholeSetLegacyGrpMemCorr  = famWholeSetLegacyGrpMemLeft + "2\r" + famWholeSetLegacyGrpMemRight
	famWholeSetCleanGrpMemCorr   = "ws-clean-member-remove-2"
	famWholeSetKeptGrpMemCorr    = "ws-kept-member-stay-2"
	famWholeSetLegacyFollLeft    = "WSFOLLLEFT"
	famWholeSetLegacyFollRight   = "WSFOLLRIGHT"
	famWholeSetLegacyFoll        = famWholeSetLegacyFollLeft + "\r" + famWholeSetLegacyFollRight
	famWholeSetCleanFoll         = "ws-clean-follower-remove"
)

type famWholeSetSeedState struct {
	seeded             bool
	labelIssue         string
	linkIssue          string
	dismIssue          string
	pinIssue           string
	pinBulkIssue       string
	groupID            string
	groupCorrectedID   string
	askID              string
	askCorrectedID     string
	commentID          string
	commentCorrectedID string
}

var famWholeSetState = &famWholeSetSeedState{}
var famWholeSetStateMu sync.Mutex

func init() {
	registerIdentifierWarningSeeder("famWholeSetSeed", famWholeSetSeedOnWarning)
	registerIdentifierFamily(identifierFamilyHook{
		Name:            "whole-set",
		Modes:           []string{idRefModeComplete, idRefModeProduction},
		Implemented:     true,
		NeedsUpgradedDB: true,
		Run:             famWholeSetRun,
	})
}

func famWholeSetSeedOnWarning(t *testing.T, w *identifierRoleStack) {
	t.Helper()
	fieldRowEnsureProject(t, w, famWholeSetProject)

	labelIssue, _ := fieldRowCreateIssue(t, w, famWholeSetProject, "Whole-set labels legacy issue")
	famWholeSetMustStatus(t, w, credPersonalPerson, http.MethodPatch, "/api/v1/issues/"+labelIssue, map[string]any{
		"labels": []string{famWholeSetLegacyLabel, "ws-existing-clean"},
		"actor":  map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}, http.StatusOK)

	linkIssue, _ := fieldRowCreateIssue(t, w, famWholeSetProject, "Whole-set links legacy issue")
	famWholeSetMustStatus(t, w, credPersonalPerson, http.MethodPatch, "/api/v1/issues/"+linkIssue, map[string]any{
		"external_links": []map[string]string{
			{"url": famWholeSetLegacyURL},
			{"url": "https://example.test/clean/existing"},
		},
		"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}, http.StatusOK)

	dismIssue, _ := fieldRowCreateIssue(t, w, famWholeSetProject, "Whole-set dismissed legacy issue")
	famWholeSetMustStatus(t, w, credPersonalPerson, http.MethodPut, "/api/v1/me/issues/"+dismIssue+"/state", map[string]any{
		"dismissed": []string{famWholeSetLegacyDism, "ws-clean-dism-keep"},
	}, http.StatusOK)

	pinIssue, _ := fieldRowCreateIssue(t, w, famWholeSetProject, "Whole-set pinned legacy issue")
	famWholeSetMustStatus(t, w, credPersonalPerson, http.MethodPatch, "/api/v2/me/marks/issue/"+pinIssue, map[string]any{
		"pinned_items": []string{famWholeSetLegacyPin, "ws-clean-pin-keep"},
	}, http.StatusOK)

	pinBulkIssue, _ := fieldRowCreateIssue(t, w, famWholeSetProject, "Whole-set pinned bulk target")

	groupID := fieldRowCreateSessionGroup(t, w, "ws-legacy-group", []string{
		famWholeSetLegacyGrpMem, famWholeSetCleanGrpMem, famWholeSetKeptGrpMem,
	})
	groupCorrectedID := fieldRowCreateSessionGroup(t, w, "ws-legacy-group-corrected", []string{
		famWholeSetLegacyGrpMemCorr, famWholeSetCleanGrpMemCorr, famWholeSetKeptGrpMemCorr,
	})

	follIssue, _ := fieldRowCreateIssue(t, w, famWholeSetProject, "Whole-set follower legacy issue")
	askID := fieldRowCreateAsk(t, w, follIssue, "Whole-set follower question?")
	famWholeSetMustStatus(t, w, credPersonCookie, http.MethodPut,
		"/api/v1/asks/"+askID+"/followers/"+fieldRowPathEscape(famWholeSetLegacyFoll), nil, http.StatusNoContent)
	famWholeSetMustStatus(t, w, credPersonCookie, http.MethodPut,
		"/api/v1/asks/"+askID+"/followers/"+fieldRowPathEscape(famWholeSetCleanFoll), nil, http.StatusNoContent)
	askCorrectedID := fieldRowCreateAsk(t, w, follIssue, "Whole-set follower corrected question?")
	famWholeSetMustStatus(t, w, credPersonCookie, http.MethodPut,
		"/api/v1/asks/"+askCorrectedID+"/followers/"+fieldRowPathEscape(famWholeSetLegacyFoll), nil, http.StatusNoContent)
	famWholeSetMustStatus(t, w, credPersonCookie, http.MethodPut,
		"/api/v1/asks/"+askCorrectedID+"/followers/"+fieldRowPathEscape(famWholeSetCleanFoll), nil, http.StatusNoContent)

	commentID := fieldRowCreateComment(t, w, follIssue, "Whole-set thread root")
	famWholeSetMustStatus(t, w, credPersonCookie, http.MethodPut,
		"/api/v1/comments/"+commentID+"/followers/"+fieldRowPathEscape(famWholeSetLegacyFoll), nil, http.StatusNoContent)
	famWholeSetMustStatus(t, w, credPersonCookie, http.MethodPut,
		"/api/v1/comments/"+commentID+"/followers/"+fieldRowPathEscape(famWholeSetCleanFoll), nil, http.StatusNoContent)
	commentCorrectedID := fieldRowCreateComment(t, w, follIssue, "Whole-set thread root corrected")
	famWholeSetMustStatus(t, w, credPersonCookie, http.MethodPut,
		"/api/v1/comments/"+commentCorrectedID+"/followers/"+fieldRowPathEscape(famWholeSetLegacyFoll), nil, http.StatusNoContent)
	famWholeSetMustStatus(t, w, credPersonCookie, http.MethodPut,
		"/api/v1/comments/"+commentCorrectedID+"/followers/"+fieldRowPathEscape(famWholeSetCleanFoll), nil, http.StatusNoContent)

	famWholeSetMustStatus(t, w, credPersonalPerson, http.MethodPut, "/api/v1/settings/delivery",
		fieldRowDeliverySettingsPayload("deploy_workflow_path", famWholeSetLegacyPath), http.StatusOK)

	famWholeSetStateMu.Lock()
	famWholeSetState.seeded = true
	famWholeSetState.labelIssue = labelIssue
	famWholeSetState.linkIssue = linkIssue
	famWholeSetState.dismIssue = dismIssue
	famWholeSetState.pinIssue = pinIssue
	famWholeSetState.pinBulkIssue = pinBulkIssue
	famWholeSetState.groupID = groupID
	famWholeSetState.groupCorrectedID = groupCorrectedID
	famWholeSetState.askID = askID
	famWholeSetState.askCorrectedID = askCorrectedID
	famWholeSetState.commentID = commentID
	famWholeSetState.commentCorrectedID = commentCorrectedID
	famWholeSetStateMu.Unlock()
}

func famWholeSetSeedDirectSQL(t *testing.T, stack *identifierRoleStack) {
	t.Helper()
	ctx := context.Background()
	fieldRowEnsureProject(t, stack, famWholeSetProject)

	labelIssue, _ := fieldRowCreateIssue(t, stack, famWholeSetProject, "Whole-set labels legacy issue")
	if _, err := stack.Pool.Exec(ctx, `UPDATE issues SET labels = ARRAY[$2::text, $3::text] WHERE key = $1`,
		labelIssue, famWholeSetLegacyLabel, "ws-existing-clean"); err != nil {
		t.Fatal(err)
	}

	linkIssue, _ := fieldRowCreateIssue(t, stack, famWholeSetProject, "Whole-set links legacy issue")
	if _, err := stack.Pool.Exec(ctx,
		`INSERT INTO issue_external_links (issue_key, url, kind) VALUES ($1, $2, 'url'), ($1, $3, 'url')`,
		linkIssue, famWholeSetLegacyURL, "https://example.test/clean/existing"); err != nil {
		t.Fatal(err)
	}

	dismIssue, _ := fieldRowCreateIssue(t, stack, famWholeSetProject, "Whole-set dismissed legacy issue")
	famWholeSetMustStatus(t, stack, credPersonalPerson, http.MethodPut, "/api/v1/me/issues/"+dismIssue+"/state", map[string]any{
		"dismissed": []string{"ws-clean-dism-keep"},
	}, http.StatusOK)
	dismJSON, _ := json.Marshal([]string{famWholeSetLegacyDism, "ws-clean-dism-keep"})
	if _, err := stack.Pool.Exec(ctx, `UPDATE user_issue_state SET dismissed = $2::jsonb WHERE issue_key = $1`,
		dismIssue, string(dismJSON)); err != nil {
		t.Fatal(err)
	}

	pinIssue, _ := fieldRowCreateIssue(t, stack, famWholeSetProject, "Whole-set pinned legacy issue")
	famWholeSetMustStatus(t, stack, credPersonalPerson, http.MethodPatch, "/api/v2/me/marks/issue/"+pinIssue, map[string]any{
		"pinned_items": []string{"ws-clean-pin-keep"},
	}, http.StatusOK)
	pinJSON, _ := json.Marshal([]string{famWholeSetLegacyPin, "ws-clean-pin-keep"})
	if _, err := stack.Pool.Exec(ctx, `UPDATE user_issue_state SET dismissed = $2::jsonb WHERE issue_key = $1`,
		pinIssue, string(pinJSON)); err != nil {
		t.Fatal(err)
	}

	pinBulkIssue, _ := fieldRowCreateIssue(t, stack, famWholeSetProject, "Whole-set pinned bulk target")

	groupID := fieldRowCreateSessionGroup(t, stack, "ws-legacy-group", []string{
		famWholeSetCleanGrpMem, famWholeSetKeptGrpMem,
	})
	if _, err := stack.Pool.Exec(ctx,
		`INSERT INTO delivery_session_group_members (group_id, session_id) VALUES ($1::uuid, $2)`,
		groupID, famWholeSetLegacyGrpMem); err != nil {
		t.Fatal(err)
	}
	groupCorrectedID := fieldRowCreateSessionGroup(t, stack, "ws-legacy-group-corrected", []string{
		famWholeSetCleanGrpMemCorr, famWholeSetKeptGrpMemCorr,
	})
	if _, err := stack.Pool.Exec(ctx,
		`INSERT INTO delivery_session_group_members (group_id, session_id) VALUES ($1::uuid, $2)`,
		groupCorrectedID, famWholeSetLegacyGrpMemCorr); err != nil {
		t.Fatal(err)
	}

	follIssue, _ := fieldRowCreateIssue(t, stack, famWholeSetProject, "Whole-set follower legacy issue")
	askID := fieldRowCreateAsk(t, stack, follIssue, "Whole-set follower question?")
	fieldRowSeedFollowerSQL(t, stack, "ask", askID, famWholeSetLegacyFoll)
	fieldRowSeedFollowerSQL(t, stack, "ask", askID, famWholeSetCleanFoll)
	askCorrectedID := fieldRowCreateAsk(t, stack, follIssue, "Whole-set follower corrected question?")
	fieldRowSeedFollowerSQL(t, stack, "ask", askCorrectedID, famWholeSetLegacyFoll)
	fieldRowSeedFollowerSQL(t, stack, "ask", askCorrectedID, famWholeSetCleanFoll)

	commentID := fieldRowCreateComment(t, stack, follIssue, "Whole-set thread root")
	fieldRowSeedFollowerSQL(t, stack, "comment", commentID, famWholeSetLegacyFoll)
	fieldRowSeedFollowerSQL(t, stack, "comment", commentID, famWholeSetCleanFoll)
	commentCorrectedID := fieldRowCreateComment(t, stack, follIssue, "Whole-set thread root corrected")
	fieldRowSeedFollowerSQL(t, stack, "comment", commentCorrectedID, famWholeSetLegacyFoll)
	fieldRowSeedFollowerSQL(t, stack, "comment", commentCorrectedID, famWholeSetCleanFoll)

	famWholeSetMustStatus(t, stack, credPersonalPerson, http.MethodPut, "/api/v1/settings/delivery",
		fieldRowDeliverySettingsPayload("deploy_workflow_path", ".github/workflows/clean-seed.yml"), http.StatusOK)
	if _, err := stack.Pool.Exec(ctx, `UPDATE delivery_settings SET deploy_workflow_path = $1`, famWholeSetLegacyPath); err != nil {
		t.Fatal(err)
	}

	famWholeSetStateMu.Lock()
	famWholeSetState.seeded = true
	famWholeSetState.labelIssue = labelIssue
	famWholeSetState.linkIssue = linkIssue
	famWholeSetState.dismIssue = dismIssue
	famWholeSetState.pinIssue = pinIssue
	famWholeSetState.pinBulkIssue = pinBulkIssue
	famWholeSetState.groupID = groupID
	famWholeSetState.groupCorrectedID = groupCorrectedID
	famWholeSetState.askID = askID
	famWholeSetState.askCorrectedID = askCorrectedID
	famWholeSetState.commentID = commentID
	famWholeSetState.commentCorrectedID = commentCorrectedID
	famWholeSetStateMu.Unlock()
}

func famWholeSetMustStatus(t *testing.T, stack *identifierRoleStack, cred identifierCredentialKind, method, path string, body any, want int) httpAnswer {
	t.Helper()
	var bodyStr string
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		bodyStr = string(raw)
	}
	ans := fieldRowDirectSend(t, stack, cred, method, path, bodyStr, nil)
	if ans.status != want {
		t.Fatalf("%s %s %s: status=%d, want %d (body=%s)", stack.Role, method, path, ans.status, want, string(ans.body))
	}
	return ans
}

func famWholeSetAssertRefusedNoEffect(t *testing.T, stack *identifierRoleStack, req identifierBuiltRequest, wantCode, wantField string) {
	t.Helper()
	stack.quiesce(t, req.UserAgent)
	before := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, req.ExtraTables)
	ans, _, logLines := stack.sendBuilt(t, req)
	after := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, req.ExtraTables)

	if ans.status != http.StatusBadRequest {
		t.Errorf("%s %s: status=%d, want 400", req.Method, req.Path, ans.status)
	}
	rb, err := parseRefusalBody(ans.body)
	if err != nil {
		t.Errorf("%s %s: invalid refusal JSON: %v", req.Method, req.Path, err)
	} else {
		if rb.Code != wantCode {
			t.Errorf("%s %s: code=%q, want %q", req.Method, req.Path, rb.Code, wantCode)
		}
		low := strings.ToLower(rb.Error)
		if !strings.Contains(low, strings.ToLower(wantField)) || !strings.Contains(low, "lone carriage return") || !strings.Contains(low, "remove") {
			t.Errorf("%s %s: error must name %q, 'lone carriage return' and 'remove'", req.Method, req.Path, wantField)
		}
	}
	if req.IdempotencyKey != "" && ans.header.Get("Idempotency-Key") != "" {
		t.Errorf("%s %s: pre-claim refusal echoed Idempotency-Key", req.Method, req.Path)
	}
	if findings := scanIdentifierLeaks(ans.body, ans.header, logLines, identifierLeakScanConfig{
		CaseID: req.UserAgent,
		Tokens: req.SideTokens,
	}); len(findings) != 0 {
		t.Errorf("%s %s: leak scan hit: %s", req.Method, req.Path, formatLeakFindingsSummary(findings))
	}
	assertEffectSnapshotEqual(t, req.UserAgent, before, after)
}

func famWholeSetRun(t *testing.T, h *identifierRefusalsHarness) {
	var stack *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		stack = h.ensureUpgradedFromWarning(t)
	} else {
		// Production mode seeds delivery_settings directly, which requires the GitHub App.
		stack = h.startGitHubEntryStack(t, "whole-set-production", h.Inputs.Head, false)
		famWholeSetSeedDirectSQL(t, stack)
	}

	famWholeSetStateMu.Lock()
	st := *famWholeSetState
	famWholeSetStateMu.Unlock()
	if !st.seeded {
		t.Fatalf("whole-set fixtures were not seeded before running")
	}

	actorObj := map[string]string{"kind": "session", "id": idRefSharedAgentSess}
	mustJSON := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	t.Run("labels", func(t *testing.T) {
		tokens := []identifierSideTokenPair{{FieldID: "labels[]", Left: famWholeSetLegacyLabelLeft, Right: famWholeSetLegacyLabelRight}}
		t.Run("legacy-member-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, stack, identifierBuiltRequest{
				Method:         http.MethodPatch,
				Path:           "/api/v1/issues/" + st.labelIssue,
				Body:           mustJSON(map[string]any{"labels": []string{famWholeSetLegacyLabel, "ws-existing-clean"}, "actor": actorObj}),
				Credential:     credPersonalPerson,
				UserAgent:      h.nextUserAgent("ws-labels-legacy"),
				IdempotencyKey: fieldRowDeterministicUUID("ws-labels-legacy"),
				SideTokens:     tokens,
				ExtraTables:    []string{"issues"},
			}, "LABELS_INPUT", "labels")
		})
		t.Run("mixed-change-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, stack, identifierBuiltRequest{
				Method: http.MethodPatch,
				Path:   "/api/v2/issues/" + st.labelIssue,
				Body: mustJSON(map[string]any{
					"title":  "Mixed change title must not land",
					"labels": []string{famWholeSetLegacyLabel, "ws-added-clean"},
					"actor":  actorObj,
				}),
				Credential:     credPersonalPerson,
				UserAgent:      h.nextUserAgent("ws-labels-mixed"),
				IdempotencyKey: fieldRowDeterministicUUID("ws-labels-mixed"),
				SideTokens:     tokens,
				ExtraTables:    []string{"issues"},
			}, "LABELS_INPUT", "labels")
		})
		t.Run("corrected-request-succeeds", func(t *testing.T) {
			ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPatch,
				Path:   "/api/v2/issues/" + st.labelIssue,
				Body: mustJSON(map[string]any{
					"labels": []string{"ws-existing-clean", "ws-added-clean"},
					"actor":  actorObj,
				}),
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("ws-labels-corrected"),
			})
			if ans.status != http.StatusOK {
				t.Fatalf("corrected labels status=%d, want 200", ans.status)
			}
			var stored []string
			if err := stack.Pool.QueryRow(context.Background(), `SELECT labels FROM issues WHERE key = $1`, st.labelIssue).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(stored, "ws-added-clean") || slices.Contains(stored, famWholeSetLegacyLabel) {
				t.Fatalf("corrected labels did not replace legacy member cleanly")
			}
		})
	})

	t.Run("external-links", func(t *testing.T) {
		tokens := []identifierSideTokenPair{{FieldID: "external_links[].url", Left: famWholeSetLegacyURLLeft, Right: famWholeSetLegacyURLRight}}
		t.Run("legacy-member-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, stack, identifierBuiltRequest{
				Method: http.MethodPatch,
				Path:   "/api/v1/issues/" + st.linkIssue,
				Body: mustJSON(map[string]any{
					"external_links": []map[string]string{{"url": famWholeSetLegacyURL}, {"url": "https://example.test/clean/existing"}},
					"actor":          actorObj,
				}),
				Credential:     credPersonalPerson,
				UserAgent:      h.nextUserAgent("ws-links-legacy"),
				IdempotencyKey: fieldRowDeterministicUUID("ws-links-legacy"),
				SideTokens:     tokens,
				ExtraTables:    []string{"issue_external_links", "issues"},
			}, "INVALID_URL", "url")
		})
		t.Run("mixed-change-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, stack, identifierBuiltRequest{
				Method: http.MethodPatch,
				Path:   "/api/v2/issues/" + st.linkIssue,
				Body: mustJSON(map[string]any{
					"title": "Mixed link title must not land",
					"external_links": []map[string]string{
						{"url": famWholeSetLegacyURL},
						{"url": "https://example.test/clean/new-link"},
					},
					"actor": actorObj,
				}),
				Credential:     credPersonalPerson,
				UserAgent:      h.nextUserAgent("ws-links-mixed"),
				IdempotencyKey: fieldRowDeterministicUUID("ws-links-mixed"),
				SideTokens:     tokens,
				ExtraTables:    []string{"issue_external_links", "issues"},
			}, "INVALID_URL", "url")
		})
		t.Run("corrected-request-succeeds", func(t *testing.T) {
			ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPatch,
				Path:   "/api/v2/issues/" + st.linkIssue,
				Body: mustJSON(map[string]any{
					"external_links": []map[string]string{
						{"url": "https://example.test/clean/existing"},
						{"url": "https://example.test/clean/new-link"},
					},
					"actor": actorObj,
				}),
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("ws-links-corrected"),
			})
			if ans.status != http.StatusOK {
				t.Fatalf("corrected external_links status=%d, want 200", ans.status)
			}
			var n int
			if err := stack.Pool.QueryRow(context.Background(),
				`SELECT COUNT(*) FROM issue_external_links WHERE issue_key = $1 AND url = $2`,
				st.linkIssue, "https://example.test/clean/new-link").Scan(&n); err != nil || n != 1 {
				t.Fatalf("corrected external_links did not store new link: count=%d err=%v", n, err)
			}
		})
	})

	t.Run("delivery-settings", func(t *testing.T) {
		deliveryStack := stack
		if h.Inputs.Mode == idRefModeComplete {
			// PUT /settings/delivery calls GitHub.CheckSource, so run this subtest on a short-lived
			// App-enabled process on the upgraded DB and stop it before the next subtest.
			started := time.Now()
			deliveryStack = startIdentifierRoleStackWith(t, h.Inputs.Head.Role+"-ws-delivery", h.Inputs.Head, h.Rig, identifierStackOptions{
				DatabaseURL: stack.DatabaseURL,
				GitHub:      true,
			})
			t.Cleanup(func() {
				elapsed := time.Since(started)
				t.Logf("App family group whole-set/delivery-settings role=%s elapsed=%s window=10m", deliveryStack.Role, elapsed.Round(time.Millisecond))
				if elapsed >= 10*time.Minute {
					t.Errorf("App family group whole-set/delivery-settings outlasted its rate-reading window: %s", elapsed)
				}
				deliveryStack.stop(t)
			})
		}
		tokens := []identifierSideTokenPair{{FieldID: "deploy_workflow_path", Left: famWholeSetLegacyPathLeft, Right: famWholeSetLegacyPathRight}}
		t.Run("legacy-member-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, deliveryStack, identifierBuiltRequest{
				Method:      http.MethodPut,
				Path:        "/api/v1/settings/delivery",
				Body:        mustJSON(fieldRowDeliverySettingsPayload("deploy_workflow_path", famWholeSetLegacyPath)),
				Credential:  credPersonalPerson,
				UserAgent:   h.nextUserAgent("ws-delivery-legacy"),
				SideTokens:  tokens,
				ExtraTables: []string{"delivery_settings"},
			}, "DELIVERY_SETTINGS_INPUT", "deploy_workflow_path")
		})
		t.Run("mixed-change-refused", func(t *testing.T) {
			mixed := fieldRowDeliverySettingsPayload("deploy_workflow_path", famWholeSetLegacyPath)
			mixed["staging_e2e_job_name"] = "valid-new-staging-e2e"
			famWholeSetAssertRefusedNoEffect(t, deliveryStack, identifierBuiltRequest{
				Method:      http.MethodPut,
				Path:        "/api/v2/settings/delivery",
				Body:        mustJSON(mixed),
				Credential:  credPersonalPerson,
				UserAgent:   h.nextUserAgent("ws-delivery-mixed"),
				SideTokens:  tokens,
				ExtraTables: []string{"delivery_settings"},
			}, "DELIVERY_SETTINGS_INPUT", "deploy_workflow_path")
		})
		t.Run("corrected-request-succeeds", func(t *testing.T) {
			clean := fieldRowDeliverySettingsPayload("deploy_workflow_path", ".github/workflows/deploy-clean.yml")
			clean["staging_e2e_job_name"] = "valid-new-staging-e2e"
			ans, _, _ := deliveryStack.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodPut,
				Path:       "/api/v2/settings/delivery",
				Body:       mustJSON(clean),
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("ws-delivery-corrected"),
			})
			if ans.status != http.StatusOK {
				t.Fatalf("corrected delivery settings status=%d, want 200", ans.status)
			}
			var gotPath, gotJob string
			if err := deliveryStack.Pool.QueryRow(context.Background(),
				`SELECT deploy_workflow_path, COALESCE(staging_e2e_job_name, '') FROM delivery_settings`).Scan(&gotPath, &gotJob); err != nil {
				t.Fatal(err)
			}
			if gotPath != ".github/workflows/deploy-clean.yml" || gotJob != "valid-new-staging-e2e" {
				t.Fatalf("corrected delivery settings stored unexpected values")
			}
		})
	})

	t.Run("dismissed", func(t *testing.T) {
		tokens := []identifierSideTokenPair{{FieldID: "dismissed[]", Left: famWholeSetLegacyDismLeft, Right: famWholeSetLegacyDismRight}}
		t.Run("legacy-member-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, stack, identifierBuiltRequest{
				Method:      http.MethodPut,
				Path:        "/api/v1/me/issues/" + st.dismIssue + "/state",
				Body:        mustJSON(map[string]any{"dismissed": []string{famWholeSetLegacyDism, "ws-clean-dism-keep"}}),
				Credential:  credPersonalPerson,
				UserAgent:   h.nextUserAgent("ws-dismissed-legacy"),
				SideTokens:  tokens,
				ExtraTables: []string{"user_issue_state"},
			}, "INVALID_STATE", "dismissed")
		})
		t.Run("mixed-change-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, stack, identifierBuiltRequest{
				Method:      http.MethodPut,
				Path:        "/api/v1/me/issues/" + st.dismIssue + "/state",
				Body:        mustJSON(map[string]any{"pinned": true, "dismissed": []string{famWholeSetLegacyDism, "ws-clean-dism-new"}}),
				Credential:  credPersonalPerson,
				UserAgent:   h.nextUserAgent("ws-dismissed-mixed"),
				SideTokens:  tokens,
				ExtraTables: []string{"user_issue_state"},
			}, "INVALID_STATE", "dismissed")
		})
		t.Run("corrected-request-succeeds", func(t *testing.T) {
			ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodPut,
				Path:       "/api/v1/me/issues/" + st.dismIssue + "/state",
				Body:       mustJSON(map[string]any{"pinned": true, "dismissed": []string{"ws-clean-dism-keep", "ws-clean-dism-new"}}),
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("ws-dismissed-corrected"),
			})
			if ans.status != http.StatusOK {
				t.Fatalf("corrected dismissed status=%d, want 200", ans.status)
			}
			var raw string
			if err := stack.Pool.QueryRow(context.Background(), `SELECT dismissed::text FROM user_issue_state WHERE issue_key = $1`, st.dismIssue).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(raw, "ws-clean-dism-new") || strings.Contains(raw, famWholeSetLegacyDismLeft) {
				t.Fatalf("corrected dismissed did not update cleanly")
			}
		})
	})

	t.Run("pinned-items", func(t *testing.T) {
		tokens := []identifierSideTokenPair{{FieldID: "pinned_items[]", Left: famWholeSetLegacyPinLeft, Right: famWholeSetLegacyPinRight}}
		t.Run("legacy-member-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, stack, identifierBuiltRequest{
				Method:         http.MethodPatch,
				Path:           "/api/v2/me/marks/issue/" + st.pinIssue,
				Body:           mustJSON(map[string]any{"pinned_items": []string{famWholeSetLegacyPin, "ws-clean-pin-keep"}}),
				Credential:     credPersonalPerson,
				UserAgent:      h.nextUserAgent("ws-pinned-legacy"),
				IdempotencyKey: fieldRowDeterministicUUID("ws-pinned-legacy"),
				SideTokens:     tokens,
				ExtraTables:    []string{"user_issue_state"},
			}, "INVALID_STATE", "pinned_items")
		})
		t.Run("mixed-change-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, stack, identifierBuiltRequest{
				Method: http.MethodPatch,
				Path:   "/api/v2/me/marks",
				Body: mustJSON(map[string]any{
					"items": []map[string]any{
						{"kind": "issue", "id": st.pinBulkIssue, "pinned": true, "pinned_items": []string{"ws-bulk-clean"}},
						{"kind": "issue", "id": st.pinIssue, "pinned": true, "pinned_items": []string{famWholeSetLegacyPin, "ws-clean-pin-new"}},
					},
				}),
				Credential:     credPersonalPerson,
				UserAgent:      h.nextUserAgent("ws-pinned-mixed"),
				IdempotencyKey: fieldRowDeterministicUUID("ws-pinned-mixed"),
				SideTokens:     tokens,
				ExtraTables:    []string{"user_issue_state"},
			}, "INVALID_STATE", "pinned_items")
		})
		t.Run("corrected-request-succeeds", func(t *testing.T) {
			ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodPatch,
				Path:       "/api/v2/me/marks/issue/" + st.pinIssue,
				Body:       mustJSON(map[string]any{"pinned": true, "pinned_items": []string{"ws-clean-pin-keep", "ws-clean-pin-new"}}),
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("ws-pinned-corrected"),
			})
			if ans.status != http.StatusOK {
				t.Fatalf("corrected pinned_items status=%d, want 200", ans.status)
			}
			var raw string
			if err := stack.Pool.QueryRow(context.Background(), `SELECT dismissed::text FROM user_issue_state WHERE issue_key = $1`, st.pinIssue).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(raw, "ws-clean-pin-new") || strings.Contains(raw, famWholeSetLegacyPinLeft) {
				t.Fatalf("corrected pinned_items did not update cleanly")
			}
		})
	})

	t.Run("group-remove", func(t *testing.T) {
		tokens := []identifierSideTokenPair{{FieldID: "remove[]", Left: famWholeSetLegacyGrpMemLeft, Right: famWholeSetLegacyGrpMemRight}}
		t.Run("legacy-member-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, stack, identifierBuiltRequest{
				Method:         http.MethodPatch,
				Path:           "/api/v2/session-groups/" + st.groupID,
				Body:           mustJSON(map[string]any{"remove": []string{famWholeSetLegacyGrpMem}, "actor": actorObj}),
				Credential:     credPersonalPerson,
				UserAgent:      h.nextUserAgent("ws-group-legacy"),
				IdempotencyKey: fieldRowDeterministicUUID("ws-group-legacy"),
				SideTokens:     tokens,
				ExtraTables:    []string{"delivery_session_groups", "delivery_session_group_members"},
			}, "SESSION_GROUP_INPUT", "remove")
		})
		t.Run("mixed-change-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, stack, identifierBuiltRequest{
				Method: http.MethodPatch,
				Path:   "/api/v1/delivery/session-groups/" + st.groupID,
				Body: mustJSON(map[string]any{
					"add":    []string{"ws-added-during-mixed"},
					"remove": []string{famWholeSetCleanGrpMem, famWholeSetLegacyGrpMem},
					"actor":  actorObj,
				}),
				Credential:     credPersonalPerson,
				UserAgent:      h.nextUserAgent("ws-group-mixed"),
				IdempotencyKey: fieldRowDeterministicUUID("ws-group-mixed"),
				SideTokens:     tokens,
				ExtraTables:    []string{"delivery_session_groups", "delivery_session_group_members"},
			}, "SESSION_GROUP_INPUT", "remove")
		})
		t.Run("corrected-request-succeeds", func(t *testing.T) {
			ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodPatch,
				Path:       "/api/v2/session-groups/" + st.groupCorrectedID,
				Body:       mustJSON(map[string]any{"remove": []string{famWholeSetCleanGrpMemCorr}, "actor": actorObj}),
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("ws-group-corrected"),
			})
			if ans.status != http.StatusOK {
				t.Fatalf("corrected group remove status=%d, want 200", ans.status)
			}
			var cleanCount, legacyCount int
			if err := stack.Pool.QueryRow(context.Background(),
				`SELECT COUNT(*) FROM delivery_session_group_members WHERE group_id = $1::uuid AND session_id = $2`,
				st.groupCorrectedID, famWholeSetCleanGrpMemCorr).Scan(&cleanCount); err != nil || cleanCount != 0 {
				t.Fatalf("clean member should be removed: count=%d err=%v", cleanCount, err)
			}
			if err := stack.Pool.QueryRow(context.Background(),
				`SELECT COUNT(*) FROM delivery_session_group_members WHERE group_id = $1::uuid AND session_id = $2`,
				st.groupCorrectedID, famWholeSetLegacyGrpMemCorr).Scan(&legacyCount); err != nil || legacyCount != 1 {
				t.Fatalf("legacy interior-CR group member must stay untouched: count=%d err=%v", legacyCount, err)
			}
		})
	})

	t.Run("unfollow", func(t *testing.T) {
		tokens := []identifierSideTokenPair{{FieldID: "path:session_id", Left: famWholeSetLegacyFollLeft, Right: famWholeSetLegacyFollRight}}
		t.Run("legacy-member-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, stack, identifierBuiltRequest{
				Method:         http.MethodDelete,
				Path:           "/api/v2/asks/" + st.askID + "/followers/" + fieldRowPathEscape(famWholeSetLegacyFoll),
				Credential:     credPersonCookie,
				UserAgent:      h.nextUserAgent("ws-unfollow-ask-legacy"),
				IdempotencyKey: fieldRowDeterministicUUID("ws-unfollow-ask-legacy"),
				SideTokens:     tokens,
				ExtraTables:    []string{"ask_followers"},
			}, "FOLLOWER_INPUT", "session_id")
		})
		t.Run("mixed-change-refused", func(t *testing.T) {
			famWholeSetAssertRefusedNoEffect(t, stack, identifierBuiltRequest{
				Method:      http.MethodDelete,
				Path:        "/api/v1/comments/" + st.commentID + "/followers/" + fieldRowPathEscape(famWholeSetLegacyFoll),
				Credential:  credPersonCookie,
				UserAgent:   h.nextUserAgent("ws-unfollow-comment-legacy"),
				SideTokens:  tokens,
				ExtraTables: []string{"comment_thread_follows"},
			}, "FOLLOWER_INPUT", "session_id")
		})
		t.Run("corrected-request-succeeds", func(t *testing.T) {
			ansAsk, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodDelete,
				Path:       "/api/v2/asks/" + st.askCorrectedID + "/followers/" + fieldRowPathEscape(famWholeSetCleanFoll),
				Credential: credPersonCookie,
				UserAgent:  h.nextUserAgent("ws-unfollow-ask-clean"),
			})
			if ansAsk.status != http.StatusNoContent {
				t.Fatalf("clean ask unfollow status=%d, want 204", ansAsk.status)
			}
			ansCom, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodDelete,
				Path:       "/api/v1/comments/" + st.commentCorrectedID + "/followers/" + fieldRowPathEscape(famWholeSetCleanFoll),
				Credential: credPersonCookie,
				UserAgent:  h.nextUserAgent("ws-unfollow-comment-clean"),
			})
			if ansCom.status != http.StatusNoContent {
				t.Fatalf("clean comment unfollow status=%d, want 204", ansCom.status)
			}
			var cleanAsk, legacyAsk, legacyCom int
			if err := stack.Pool.QueryRow(context.Background(),
				`SELECT COUNT(*) FROM ask_followers WHERE ask_id = $1::uuid AND session_id = $2`,
				st.askCorrectedID, famWholeSetCleanFoll).Scan(&cleanAsk); err != nil || cleanAsk != 0 {
				t.Fatalf("clean ask follower should be removed: count=%d err=%v", cleanAsk, err)
			}
			if err := stack.Pool.QueryRow(context.Background(),
				`SELECT COUNT(*) FROM ask_followers WHERE ask_id = $1::uuid AND session_id = $2`,
				st.askCorrectedID, famWholeSetLegacyFoll).Scan(&legacyAsk); err != nil || legacyAsk != 1 {
				t.Fatalf("legacy ask follower must stay: count=%d err=%v", legacyAsk, err)
			}
			if err := stack.Pool.QueryRow(context.Background(),
				`SELECT COUNT(*) FROM comment_thread_follows WHERE comment_id = $1::uuid AND session_id = $2 AND follows = true`,
				st.commentCorrectedID, famWholeSetLegacyFoll).Scan(&legacyCom); err != nil || legacyCom != 1 {
				t.Fatalf("legacy comment follower must stay: count=%d err=%v", legacyCom, err)
			}
		})
	})
}
