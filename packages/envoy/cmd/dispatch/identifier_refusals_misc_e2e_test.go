//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type famMiscSeeds struct {
	ClaimIssueKey     string
	ClaimLeft         string
	ClaimRight        string
	StateIssueKey     string
	StateLeft         string
	StateRight        string
	RenameIssueKey    string
	RenameLegacySlug  string
	RenameLegacyID    string
	RenameLeft        string
	RenameRight       string
	LogDocIssueKey    string
	LogDocLegacyName  string
	LogDocLeft        string
	LogDocRight       string
	HistoricalDocID   string
	HistoricalDocText string
}

var (
	famMiscMu   sync.Mutex
	famMiscSeed *famMiscSeeds
)

func init() {
	registerIdentifierWarningSeeder("famMisc-warning-seeds", famMiscSeedWarning)
	registerIdentifierFamily(identifierFamilyHook{
		Name:            "structured-member",
		Modes:           []string{idRefModeComplete, idRefModeProduction},
		Implemented:     true,
		NeedsUpgradedDB: true,
		Run:             famMiscRunStructuredMember,
	})
	registerIdentifierFamily(identifierFamilyHook{
		Name:            "stored-identifier",
		Modes:           []string{idRefModeComplete, idRefModeProduction},
		Implemented:     true,
		NeedsUpgradedDB: true,
		Run:             famMiscRunStoredIdentifier,
	})
	registerIdentifierFamily(identifierFamilyHook{
		Name:            "mixed-build",
		Modes:           []string{idRefModeComplete},
		Implemented:     true,
		NeedsUpgradedDB: true,
		Run:             famMiscRunMixedBuild,
	})
	registerIdentifierFamily(identifierFamilyHook{
		Name:            "free-text",
		Modes:           []string{idRefModeComplete, idRefModeProduction},
		Implemented:     true,
		NeedsUpgradedDB: true,
		Run:             famMiscRunFreeText,
	})
	registerIdentifierFamily(identifierFamilyHook{
		Name:            "logs",
		Modes:           []string{idRefModeComplete, idRefModeProduction},
		Implemented:     true,
		NeedsUpgradedDB: true,
		Run:             famMiscRunLogs,
	})
}

func famMiscSeedWarning(t *testing.T, w *identifierRoleStack) {
	t.Helper()
	s := &famMiscSeeds{
		ClaimLeft:         "FMSTCLMA",
		ClaimRight:        "FMSTCLMB",
		StateLeft:         "FMSTDISA",
		StateRight:        "FMSTDISB",
		RenameLeft:        "FMSTRENA",
		RenameRight:       "FMSTRENB",
		LogDocLeft:        "FLOGPTHA",
		LogDocRight:       "FLOGPTHB",
		HistoricalDocText: "Historical first\rsecond line\n\n> Quoted\rthird line\n",
	}

	const proj = "FMSC"
	run := func(name string, seed func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			famKeyedCreateProject(t, w, proj)
			seed(t)
		})
	}

	run("structured-member/claim-and-state/w-seed-claim", func(t *testing.T) {
		s.ClaimIssueKey, _ = famKeyedCreateIssue(t, w, proj, "Structured member claim seed", "")
		claimAns, _, _ := w.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodPost,
			Path:       "/api/v1/issues/" + s.ClaimIssueKey + "/claim",
			Body:       famKeyedJSON(t, map[string]any{"actor": map[string]string{"kind": "session", "id": s.ClaimLeft + "\r" + s.ClaimRight}}),
			Credential: credSharedAgent,
			UserAgent:  "fam-misc-seed-claim",
		})
		if claimAns.status != http.StatusOK {
			t.Fatalf("W seed legacy claim: status=%d code=%s", claimAns.status, claimAns.code())
		}
	})

	run("structured-member/claim-and-state/w-seed-state", func(t *testing.T) {
		s.StateIssueKey, _ = famKeyedCreateIssue(t, w, proj, "Structured member state seed", "")
		stateAns, _, _ := w.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodPut,
			Path:       "/api/v1/me/issues/" + s.StateIssueKey + "/state",
			Body:       famKeyedJSON(t, map[string]any{"dismissed": []string{s.StateLeft + "\r" + s.StateRight}, "seq": 1}),
			Credential: credPersonCookie,
			UserAgent:  "fam-misc-seed-state",
		})
		if stateAns.status != http.StatusOK {
			t.Fatalf("W seed legacy dismissed state: status=%d code=%s", stateAns.status, stateAns.code())
		}
	})

	run("stored-identifier/rename-to-a-legacy-slug/w-seed", func(t *testing.T) {
		s.RenameIssueKey, _ = famKeyedCreateIssue(t, w, proj, "Stored identifier rename seed", "")
		renAns, _, _ := w.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost,
			Path:   "/api/v1/issues/" + s.RenameIssueKey + "/artifacts",
			Body: famKeyedJSON(t, map[string]any{
				"name":    s.RenameLeft + "\r" + s.RenameRight + ".md",
				"content": "# Legacy\n\nSeeded on warning build.\n",
				"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
			}),
			Credential: credPersonalPerson,
			UserAgent:  "fam-misc-seed-rename-doc",
		})
		if renAns.status != http.StatusCreated {
			t.Fatalf("W seed legacy rename document: status=%d code=%s", renAns.status, renAns.code())
		}
		var renUp famReplayUploaded
		if err := json.Unmarshal(renAns.body, &renUp); err != nil || renUp.Artifact.Slug == "" {
			t.Fatalf("W decode legacy rename document: err=%v", err)
		}
		s.RenameLegacySlug = renUp.Artifact.Slug
		s.RenameLegacyID = renUp.Artifact.ID
	})

	run("logs/refusal-build/w-seed", func(t *testing.T) {
		s.LogDocIssueKey, _ = famKeyedCreateIssue(t, w, proj, "Access log legacy path seed", "")
		s.LogDocLegacyName = s.LogDocLeft + "\r" + s.LogDocRight + ".md"
		logDocAns, _, _ := w.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost,
			Path:   "/api/v1/issues/" + s.LogDocIssueKey + "/artifacts",
			Body: famKeyedJSON(t, map[string]any{
				"name":    s.LogDocLegacyName,
				"content": "# Log Path\n\nLegacy filename.\n",
				"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
			}),
			Credential: credPersonalPerson,
			UserAgent:  "fam-misc-seed-log-doc",
		})
		if logDocAns.status != http.StatusCreated {
			t.Fatalf("W seed legacy log-path document: status=%d code=%s", logDocAns.status, logDocAns.code())
		}
	})

	// Raw-CR text written straight into storage stands for a version an earlier build stored, which
	// readers must still serve.
	run("free-text/document-text-and-blocks/historical-raw-cr-read/w-seed", func(t *testing.T) {
		histIssue, _ := famKeyedCreateIssue(t, w, proj, "Historical raw-CR doc seed", "")
		histAns, _, _ := w.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost,
			Path:   "/api/v1/issues/" + histIssue + "/artifacts",
			Body: famKeyedJSON(t, map[string]any{
				"name":    "historical-raw-cr.md",
				"content": "Placeholder.\n",
				"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
			}),
			Credential: credPersonalPerson,
			UserAgent:  "fam-misc-seed-hist-doc",
		})
		if histAns.status != http.StatusCreated {
			t.Fatalf("W seed historical doc: status=%d code=%s", histAns.status, histAns.code())
		}
		var histUp famReplayUploaded
		if err := json.Unmarshal(histAns.body, &histUp); err != nil || histUp.Artifact.ID == "" {
			t.Fatalf("W decode historical doc: err=%v", err)
		}
		if _, err := w.Pool.Exec(context.Background(), `UPDATE artifact_versions SET markdown = $2 WHERE artifact_id = $1::uuid AND number = 1`, histUp.Artifact.ID, s.HistoricalDocText); err != nil {
			t.Fatalf("seed historical raw-CR markdown: %v", err)
		}
		s.HistoricalDocID = histUp.Artifact.ID
	})

	famMiscMu.Lock()
	famMiscSeed = s
	famMiscMu.Unlock()
}

func famMiscCanonicalJSONDigest(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("canonicalize json: %v", err)
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal canonical json: %v", err)
	}
	return sha256HexString(string(encoded))
}

func famMiscRunStructuredMember(t *testing.T, h *identifierRefusalsHarness) {
	if h.Inputs.Mode != idRefModeComplete {
		// Production mode runs P alone, with no W to seed a legacy dismissed value.
		t.Run("claim-and-state", func(t *testing.T) {
			head := h.ensureHeadStack(t)
			const proj = "FMSP"
			famKeyedCreateProject(t, head, proj)
			issueKey, _ := famKeyedCreateIssue(t, head, proj, "Production state-stale control", "")
			ans, _, _ := head.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodPut,
				Path:       "/api/v1/me/issues/" + issueKey + "/state",
				Body:       famKeyedJSON(t, map[string]any{"dismissed": []string{"clean-ask-id"}, "seq": 1}),
				Credential: credPersonCookie,
				UserAgent:  h.nextUserAgent("struct-prod-seed"),
			})
			if ans.status != http.StatusOK {
				t.Fatalf("seed state: status=%d code=%s", ans.status, ans.code())
			}
			stale, _, _ := head.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodPut,
				Path:       "/api/v1/me/issues/" + issueKey + "/state",
				Body:       famKeyedJSON(t, map[string]any{"pinned": true, "seq": 1}),
				Credential: credPersonCookie,
				UserAgent:  h.nextUserAgent("struct-prod-stale"),
			})
			if stale.status != http.StatusConflict || stale.code() != "STATE_STALE" {
				t.Fatalf("stale state: status=%d code=%q, want 409 STATE_STALE", stale.status, stale.code())
			}
		})
		return
	}

	upgraded := h.ensureUpgradedFromWarning(t)
	famMiscMu.Lock()
	seed := famMiscSeed
	famMiscMu.Unlock()
	if seed == nil || seed.ClaimIssueKey == "" || seed.StateIssueKey == "" {
		t.Fatal("structured-member W seed did not run")
	}

	t.Run("claim-and-state", func(t *testing.T) {
		// An auxiliary H process backed by a live-holder registry stand-in is used because the
		// native listener refuses lone-CR session registrations (503) and Dispatch treats a 404
		// session holder as gone rather than answering ISSUE_CLAIMED.
		registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
				_, _ = w.Write([]byte(`[]`))
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
				rec, _ := json.Marshal(map[string]any{
					"session_id":   strings.TrimPrefix(r.URL.Path, "/v1/registry/"),
					"title":        "legacy holder",
					"state":        "live",
					"last_seen":    time.Now().UnixMilli(),
					"capabilities": []string{"aside"},
				})
				_, _ = w.Write(rec)
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"not found"}`))
			}
		}))
		defer registry.Close()

		auxH := startDispatchProcessWith(t, upgraded.DatabaseURL, dispatchOptions{
			Binary:     h.Inputs.Head.DispatchBin,
			SigningKey: h.Rig.signingKey,
			Env:        map[string]string{"ENVOY_URL": registry.URL},
		})
		auxH.waitHealthy(t)
		defer func() {
			auxH.Terminate(t)
			auxH.WaitExit(t, "stop structured-member aux H")
		}()

		readAns := auxH.send(t, http.MethodGet, "/api/v1/issues/"+seed.ClaimIssueKey, "", http.Header{"X-Dispatch-User": {idRefPersonEmail}})
		if readAns.status != http.StatusOK {
			t.Fatalf("read legacy claimed issue: status=%d", readAns.status)
		}
		var issueRead struct {
			Claim json.RawMessage `json:"claim"`
		}
		if err := json.Unmarshal(readAns.body, &issueRead); err != nil || len(issueRead.Claim) == 0 {
			t.Fatalf("decode caller claim read: err=%v", err)
		}
		var callerClaim struct {
			Actor struct {
				ID string `json:"id"`
			} `json:"actor"`
		}
		if err := json.Unmarshal(issueRead.Claim, &callerClaim); err != nil || callerClaim.Actor.ID == "" {
			t.Fatalf("decode caller claim actor: err=%v", err)
		}
		callerClaimDigest := famMiscCanonicalJSONDigest(t, issueRead.Claim)

		beforeLog := len(auxH.Output.String())
		claimUA := h.nextUserAgent("struct-claim")
		claimAns := auxH.send(t, http.MethodPost, "/api/v1/issues/"+seed.ClaimIssueKey+"/claim",
			famKeyedJSON(t, map[string]any{"actor": map[string]string{"kind": "session", "id": "fam-misc-contender"}}),
			http.Header{"X-Dispatch-User": {idRefPersonEmail}, "User-Agent": {claimUA}})
		if claimAns.status != http.StatusConflict || claimAns.code() != "ISSUE_CLAIMED" {
			t.Fatalf("ISSUE_CLAIMED: status=%d code=%q, want 409 ISSUE_CLAIMED", claimAns.status, claimAns.code())
		}
		var claimRefusal struct {
			Code  string          `json:"code"`
			Error string          `json:"error"`
			Claim json.RawMessage `json:"claim"`
		}
		if err := json.Unmarshal(claimAns.body, &claimRefusal); err != nil {
			t.Fatalf("decode ISSUE_CLAIMED refusal: %v", err)
		}
		if gotDigest := famMiscCanonicalJSONDigest(t, claimRefusal.Claim); gotDigest != callerClaimDigest {
			t.Errorf("ISSUE_CLAIMED structured claim digest=%s differs from caller read digest=%s", gotDigest, callerClaimDigest)
		}
		if !strings.Contains(claimRefusal.Error, famKeyedValuePlaceholder) {
			t.Errorf("ISSUE_CLAIMED error missing placeholder (sha256=%s)", sha256HexString(claimRefusal.Error))
		}
		var auxLogs []string
		if out := auxH.Output.String(); beforeLog <= len(out) {
			if parsed, err := parseDispatchLogOutput([]byte(out[beforeLog:])); err == nil {
				auxLogs = parsed.AllLines
			}
		}
		if findings := scanIdentifierLeaks(claimAns.body, claimAns.header, auxLogs, identifierLeakScanConfig{
			CaseID: "structured-member/ISSUE_CLAIMED",
			Tokens: []identifierSideTokenPair{{FieldID: "claim.actor.id", Left: seed.ClaimLeft, Right: seed.ClaimRight}},
			StructuredExceptions: []identifierStructuredException{
				{JSONPath: "$.claim.actor.id", CallerReadSHA: sha256HexString(callerClaim.Actor.ID)},
			},
		}); len(findings) != 0 {
			t.Errorf("ISSUE_CLAIMED leaked outside structured exception: %s", formatLeakFindingsSummary(findings))
		}

		stateReadAns, _, _ := upgraded.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodGet,
			Path:       "/api/v1/me/state",
			Credential: credPersonCookie,
			UserAgent:  h.nextUserAgent("struct-state-read"),
		})
		if stateReadAns.status != http.StatusOK {
			t.Fatalf("GET /api/v1/me/state: status=%d", stateReadAns.status)
		}
		var stateMap map[string]json.RawMessage
		if err := json.Unmarshal(stateReadAns.body, &stateMap); err != nil {
			t.Fatalf("decode /api/v1/me/state: %v", err)
		}
		callerStateRaw, ok := stateMap[seed.StateIssueKey]
		if !ok {
			t.Fatalf("caller /api/v1/me/state missing seeded issue %s", seed.StateIssueKey)
		}
		var callerState struct {
			Dismissed []string `json:"dismissed"`
			Seq       int64    `json:"seq"`
		}
		if err := json.Unmarshal(callerStateRaw, &callerState); err != nil || len(callerState.Dismissed) != 1 {
			t.Fatalf("decode caller state for %s: err=%v dismissed=%d", seed.StateIssueKey, err, len(callerState.Dismissed))
		}
		callerStateDigest := famMiscCanonicalJSONDigest(t, callerStateRaw)

		staleAns, _, staleLogs := upgraded.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodPut,
			Path:       "/api/v1/me/issues/" + seed.StateIssueKey + "/state",
			Body:       famKeyedJSON(t, map[string]any{"pinned": true, "seq": callerState.Seq}),
			Credential: credPersonCookie,
			UserAgent:  h.nextUserAgent("struct-state-stale"),
		})
		if staleAns.status != http.StatusConflict || staleAns.code() != "STATE_STALE" {
			t.Fatalf("STATE_STALE: status=%d code=%q, want 409 STATE_STALE", staleAns.status, staleAns.code())
		}
		var staleRefusal struct {
			Code  string          `json:"code"`
			Error string          `json:"error"`
			State json.RawMessage `json:"state"`
		}
		if err := json.Unmarshal(staleAns.body, &staleRefusal); err != nil {
			t.Fatalf("decode STATE_STALE refusal: %v", err)
		}
		if gotDigest := famMiscCanonicalJSONDigest(t, staleRefusal.State); gotDigest != callerStateDigest {
			t.Errorf("STATE_STALE structured state digest=%s differs from caller read digest=%s", gotDigest, callerStateDigest)
		}
		if findings := scanIdentifierLeaks(staleAns.body, staleAns.header, staleLogs, identifierLeakScanConfig{
			CaseID: "structured-member/STATE_STALE",
			Tokens: []identifierSideTokenPair{{FieldID: "state.dismissed[]", Left: seed.StateLeft, Right: seed.StateRight}},
			StructuredExceptions: []identifierStructuredException{
				{JSONPath: "$.state.dismissed[0]", CallerReadSHA: sha256HexString(callerState.Dismissed[0])},
			},
		}); len(findings) != 0 {
			t.Errorf("STATE_STALE leaked outside structured exception: %s", formatLeakFindingsSummary(findings))
		}
	})
}

func famMiscRunStoredIdentifier(t *testing.T, h *identifierRefusalsHarness) {
	if h.Inputs.Mode != idRefModeComplete {
		t.Run("rename-to-a-legacy-slug", func(t *testing.T) {
			head := h.ensureHeadStack(t)
			const proj = "FMSI"
			famKeyedCreateProject(t, head, proj)
			issueKey, _ := famKeyedCreateIssue(t, head, proj, "Production stored-identifier control", "")
			owner := "/api/v1/issues/" + issueKey
			left, right := "FMSIPRODA", "FMSIPRODB"
			// P refuses a lone-CR upload, so the legacy name is written into storage directly.
			docAns, _, _ := head.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost,
				Path:   owner + "/artifacts",
				Body: famKeyedJSON(t, map[string]any{
					"name":    "legacy-holder.md",
					"content": "# Legacy\n",
					"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
				}),
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("stored-prod-doc"),
			})
			if docAns.status != http.StatusCreated {
				t.Fatalf("seed holder doc: status=%d", docAns.status)
			}
			var held famReplayUploaded
			_ = json.Unmarshal(docAns.body, &held)
			if _, err := head.Pool.Exec(context.Background(), `UPDATE artifacts SET name = $2 WHERE id = $1::uuid`, held.Artifact.ID, left+"\r"+right+".md"); err != nil {
				t.Fatalf("seed legacy lone-CR name in DB: %v", err)
			}
			famMiscAssertRenameToLegacySlug(t, h, head, issueKey, held.Artifact.Slug, left, right)
		})
		return
	}

	upgraded := h.ensureUpgradedFromWarning(t)
	famMiscMu.Lock()
	seed := famMiscSeed
	famMiscMu.Unlock()
	if seed == nil || seed.RenameIssueKey == "" || seed.RenameLegacySlug == "" {
		t.Fatal("stored-identifier W seed did not run")
	}
	t.Run("rename-to-a-legacy-slug", func(t *testing.T) {
		famMiscAssertRenameToLegacySlug(t, h, upgraded, seed.RenameIssueKey, seed.RenameLegacySlug, seed.RenameLeft, seed.RenameRight)
	})
}

func famMiscAssertRenameToLegacySlug(t *testing.T, h *identifierRefusalsHarness, stack *identifierRoleStack, issueKey, legacySlug, left, right string) {
	t.Helper()
	otherAns, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost,
		Path:   "/api/v1/issues/" + issueKey + "/artifacts",
		Body: famKeyedJSON(t, map[string]any{
			"name":    fmt.Sprintf("clean-other-%d.md", h.caseCounter.Add(1)),
			"content": "# Other\n",
			"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		}),
		Credential: credPersonalPerson,
		UserAgent:  h.nextUserAgent("stored-rename-other"),
	})
	if otherAns.status != http.StatusCreated {
		t.Fatalf("upload other doc on %s: status=%d code=%s", issueKey, otherAns.status, otherAns.code())
	}
	var other famReplayUploaded
	if err := json.Unmarshal(otherAns.body, &other); err != nil || other.Artifact.ID == "" {
		t.Fatalf("decode other doc: err=%v", err)
	}

	key := fmt.Sprintf("fam-stored-rename-%d", h.caseCounter.Add(1))
	path := "/api/v1/artifacts/" + other.Artifact.ID
	body := famKeyedJSON(t, map[string]any{"name": legacySlug})
	tokens := []identifierSideTokenPair{{FieldID: "stored name", Left: left, Right: right}}

	first, _, firstLogs := stack.sendBuilt(t, identifierBuiltRequest{
		Method:         http.MethodPatch,
		Path:           path,
		Body:           body,
		Credential:     credPersonalPerson,
		IdempotencyKey: key,
		UserAgent:      h.nextUserAgent("stored-rename-first"),
	})
	if first.status != http.StatusConflict || first.code() != "ARTIFACT_NAME_TAKEN" {
		t.Fatalf("first rename: status=%d code=%q, want 409 ARTIFACT_NAME_TAKEN", first.status, first.code())
	}
	if first.header.Get(contracts.IdempotencyKeyHeader) != key {
		t.Errorf("first rename: missing Idempotency-Key echo")
	}
	if rep := first.header.Get(contracts.IdempotencyReplayedHeader); rep != "" {
		t.Errorf("first rename: unexpectedly replayed (%q)", rep)
	}
	rb1, err := parseRefusalBody(first.body)
	if err != nil {
		t.Fatalf("parse first rename refusal: %v", err)
	}
	if !strings.Contains(rb1.Error, famKeyedValuePlaceholder) {
		t.Errorf("first rename error missing placeholder (sha256=%s)", sha256HexString(rb1.Error))
	}
	if findings := scanIdentifierLeaks(first.body, first.header, firstLogs, identifierLeakScanConfig{
		CaseID: "stored-identifier/rename-first",
		Tokens: tokens,
	}); len(findings) != 0 {
		t.Errorf("first rename leaked stored name: %s", formatLeakFindingsSummary(findings))
	}

	login := famKeyedKeyLogin(t, stack.Pool, key)
	beforeRow := famKeyedKeyRowDigest(t, stack.Pool, login, key, true)

	second, _, secondLogs := stack.sendBuilt(t, identifierBuiltRequest{
		Method:         http.MethodPatch,
		Path:           path,
		Body:           body,
		Credential:     credPersonalPerson,
		IdempotencyKey: key,
		UserAgent:      h.nextUserAgent("stored-rename-second"),
	})
	if second.status != http.StatusConflict || second.code() != "ARTIFACT_NAME_TAKEN" {
		t.Fatalf("second rename: status=%d code=%q, want 409 ARTIFACT_NAME_TAKEN", second.status, second.code())
	}
	if second.header.Get(contracts.IdempotencyKeyHeader) != key || second.header.Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Errorf("second rename: missing replay headers (key=%q replayed=%q)",
			second.header.Get(contracts.IdempotencyKeyHeader), second.header.Get(contracts.IdempotencyReplayedHeader))
	}
	rb2, err := parseRefusalBody(second.body)
	if err != nil {
		t.Fatalf("parse second rename refusal: %v", err)
	}
	if !strings.Contains(rb2.Error, famKeyedValuePlaceholder) {
		t.Errorf("second rename error missing placeholder (sha256=%s)", sha256HexString(rb2.Error))
	}
	if findings := scanIdentifierLeaks(second.body, second.header, secondLogs, identifierLeakScanConfig{
		CaseID: "stored-identifier/rename-second",
		Tokens: tokens,
	}); len(findings) != 0 {
		t.Errorf("second rename leaked stored name: %s", formatLeakFindingsSummary(findings))
	}
	if famKeyedKeyRowDigest(t, stack.Pool, login, key, true) != beforeRow {
		t.Errorf("second rename changed held request_keys row")
	}
}

// famMiscRunMixedBuild runs H and migration-compatible B against the same migrated database
// (upgraded.DatabaseURL): W cannot boot on a newer schema, so B serves the warning-only side. An
// entry whose route upgraded cannot serve runs on a pair of its own, H migrating that pair's
// database and B serving it beside H. The harness's long-lived stacks hold most of the Dispatch
// process slots (testlimits.MaxProcessesAtOnce), so the cases run in phases and each phase stops
// the processes it started before the next starts its own: at most two of this family's run
// beside the harness's.
func famMiscRunMixedBuild(t *testing.T, h *identifierRefusalsHarness) {
	upgraded := h.ensureUpgradedFromWarning(t)
	baseOnUpgraded := h.ensureBaseOn(t, upgraded.DatabaseURL)
	const (
		headProject = "FMXH"
		baseProject = "FMXB"
	)
	famKeyedCreateProject(t, upgraded, headProject)
	famKeyedCreateProject(t, baseOnUpgraded, baseProject)
	idRefRegistryMu.Lock()
	builders := make(map[string]registeredEntryBuilder, len(idRefEntryBuilders))
	maps.Copy(builders, idRefEntryBuilders)
	githubEntries := maps.Clone(idRefGitHubEntries)
	idRefRegistryMu.Unlock()
	m := famMiscMixed{h: h, builders: builders, settler: newFamKeyedSettler(t), warningCodes: famKeyedWarningCodes(t)}

	var plain, hooked, grouped, apps, noControl []identifierInventoryEntry
	for _, entry := range h.Inventory.Entries {
		switch {
		case entry.Class != "refuses":
		case entry.Control == nil:
			noControl = append(noControl, entry)
		case githubEntries[entry.ID]:
			apps = append(apps, entry)
		case entry.TestHook:
			hooked = append(hooked, entry)
		case famMiscMixedGroupEntries[entry.ID]:
			grouped = append(grouped, entry)
		default:
			plain = append(plain, entry)
		}
	}

	head := famMiscBuild{name: "H", stack: upgraded, beside: []*identifierRoleStack{baseOnUpgraded}, project: headProject}
	base := famMiscBuild{name: "B", stack: baseOnUpgraded, beside: []*identifierRoleStack{upgraded}, project: baseProject}
	for _, entry := range plain {
		t.Run(entry.ID, func(t *testing.T) { m.runEntry(t, entry, head, base, nil) })
	}
	if len(noControl) > 0 {
		t.Run("no-control", func(t *testing.T) {
			famMiscRunNoControl(t, m, head, base, noControl)
		})
	}
	// No case below reads the upgraded database, so its B gives its slot to the pairs below;
	// ensureBaseOn starts it again for a later family that asks for it.
	baseOnUpgraded.stop(t)

	if len(hooked) > 0 {
		hookHead, hookBase := famMiscMixedHookPair(t, h, headProject, baseProject)
		for _, entry := range hooked {
			t.Run(entry.ID, func(t *testing.T) { m.runEntry(t, entry, hookHead, hookBase, nil) })
		}
		hookBase.stack.stop(t)
		hookHead.stack.stop(t)
	}
	if len(grouped) > 0 {
		groupHead, groupBase, requests := famMiscMixedGroupPair(t, h, builders, headProject, baseProject, grouped)
		for _, entry := range grouped {
			t.Run(entry.ID, func(t *testing.T) {
				seeded, ok := requests[entry.ID]
				if !ok {
					t.Fatalf("mixed-build/%s: no warning-build seed of the session group the request names", entry.ID)
				}
				m.runEntry(t, entry, groupHead, groupBase, &seeded)
			})
		}
		groupBase.stack.stop(t)
		groupHead.stack.stop(t)
	}
	for _, entry := range apps {
		t.Run(entry.ID, func(t *testing.T) {
			// The route, or the seed its builder writes, reads the repository through the GitHub
			// App, which upgraded and its B serve none of (409 SOURCE_ACCESS). Both stacks stop
			// with this subtest.
			appHead := h.startGitHubEntryStack(t, entry.ID, h.Inputs.Head, entry.TestHook)
			appBase := famMiscStartGitHubBaseOn(t, h, entry.ID, appHead.DatabaseURL, entry.TestHook)
			famKeyedCreateProject(t, appHead, headProject)
			famKeyedCreateProject(t, appBase, baseProject)
			m.runEntry(t, entry,
				famMiscBuild{name: "H", stack: appHead, beside: []*identifierRoleStack{appBase}, project: headProject},
				famMiscBuild{name: "B", stack: appBase, beside: []*identifierRoleStack{appHead}, project: baseProject}, nil)
		})
	}
}

// famMiscMixed is what every mixed-build case reads.
type famMiscMixed struct {
	h            *identifierRefusalsHarness
	builders     map[string]registeredEntryBuilder
	settler      *famKeyedSettler
	warningCodes map[string]string
}

// runEntry judges entry's control form on head and on base, which serve one database: H must
// refuse it before its key claim with no effect, and B must answer it as the warning build does.
// seeded is the request both builds are sent, for an entry whose builder can seed its state on that
// database once only; otherwise each build's request is built on it.
func (m famMiscMixed) runEntry(t *testing.T, entry identifierInventoryEntry, head, base famMiscBuild, seeded *identifierBuiltRequest) {
	reg, ok := m.builders[entry.ID]
	if !ok {
		t.Fatalf("no registered builder for mixed-build refuses entry %s (%s %s field=%s branch=%s)",
			entry.ID, entry.Method, entry.Pattern, entry.Field, entry.Branch)
	}
	controlForm := famKeyedControlForm(entry)
	if controlForm == "" || !slices.Contains(reg.Forms, controlForm) {
		t.Fatalf("builder for %s does not register control form %q (registered=%v)", entry.ID, controlForm, reg.Forms)
	}

	// Snapshot H before B writes, so B's intentional write stays outside H's no-effect boundary.
	seq := m.h.caseCounter.Add(1)
	var hReq identifierBuiltRequest
	if seeded != nil {
		hReq = *seeded
	} else {
		hReq = reg.Builder(t, &identifierCaseEnv{Stack: head.stack, Project: head.project, Form: controlForm, Seq: seq}, entry, controlForm)
	}
	hReq.UserAgent = m.h.nextUserAgent("mixed-h-" + entry.ID)
	if entry.Keyed {
		hReq.IdempotencyKey = fmt.Sprintf("fam-mixed-h-%s-%d", entry.ID, seq)
	}
	hAns, hLogs, before, after := famMiscSendSettled(t, m.settler, head, "mixed-build/"+entry.ID+"/head", hReq)
	famKeyedAssertPreClaimRefusal(t, "mixed-build/"+entry.ID+"/head", entry.Status, entry.Code, entry.Field, hReq.SideTokens, hAns, hLogs)
	assertEffectSnapshotEqual(t, "mixed-build/"+entry.ID+"/head", before, after)

	// A seeded request's state is as W wrote it after H's refusal, so B is sent the same request.
	var bReq identifierBuiltRequest
	if seeded != nil {
		bReq = *seeded
	} else {
		bReq = reg.Builder(t, &identifierCaseEnv{Stack: base.stack, Project: base.project, Form: controlForm, Seq: m.h.caseCounter.Add(1)}, entry, controlForm)
	}
	bReq.UserAgent = m.h.nextUserAgent("mixed-b-" + entry.ID)
	bAns, _, bRawLogs := base.stack.sendBuilt(t, bReq)
	if bAns.status != entry.Control.WarningStatus {
		t.Errorf("mixed-build/%s/base: status=%d, want warning status %d", entry.ID, bAns.status, entry.Control.WarningStatus)
	}
	if code := m.warningCodes[entry.ID]; code != "" {
		if bAns.code() != code {
			t.Errorf("mixed-build/%s/base: code=%q, want the warning build's refusal %s", entry.ID, bAns.code(), code)
		}
		t.Logf("mixed-build/%s/base: B refuses the control form %d %s, which is no acceptance", entry.ID, bAns.status, code)
	}
	bLogs, err := parseDispatchLogOutput([]byte(strings.Join(bRawLogs, "\n")))
	if err != nil {
		t.Errorf("mixed-build/%s/base parse logs: %v", entry.ID, err)
	} else {
		assertWarningLogCount(t, "B-mixed", entry.ID, controlForm, bLogs, bReq)
	}
}

// famMiscStartGitHubBaseOn starts migration-compatible B serving the GitHub App on db, the database
// an H App entry stack migrated (startGitHubEntryStack), under that stack's rate-reading window.
func famMiscStartGitHubBaseOn(t *testing.T, h *identifierRefusalsHarness, id, db string, testHook bool) *identifierRoleStack {
	t.Helper()
	started := time.Now()
	s := startIdentifierRoleStackWith(t, h.Inputs.Base.Role, h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: db, GitHub: true, DisableNATS: testHook})
	s.githubWindowStart = started
	t.Cleanup(func() {
		elapsed := time.Since(started)
		t.Logf("App entry group %s role=%s elapsed=%s window=10m", id, s.Role, elapsed.Round(time.Millisecond))
		if elapsed >= 10*time.Minute {
			t.Errorf("App entry group %s role=%s outlasted its rate-reading window: %s", id, s.Role, elapsed)
		}
		s.stop(t)
	})
	return s
}

// famMiscMixedHookPair serves the mixed-build test-hook entries. Their routes answer only where the
// agent stream is the in-memory relay a hook stack runs (DISPATCH_TEST_HOOKS without NATS); a
// NATS-backed H or B answers them 503 STREAM_UNAVAILABLE. H's hook stack migrates a database of its
// own and B's hook stack serves it beside H.
func famMiscMixedHookPair(t *testing.T, h *identifierRefusalsHarness, headProject, baseProject string) (head, base famMiscBuild) {
	t.Helper()
	db := storetest.Empty(t)
	headStack := startIdentifierRoleStackWith(t, h.Inputs.Head.Role+"-mixed-hook", h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: db, DisableNATS: true})
	baseStack := startIdentifierRoleStackWith(t, h.Inputs.Base.Role+"-mixed-hook", h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: db, DisableNATS: true})
	famKeyedCreateProject(t, headStack, headProject)
	famKeyedCreateProject(t, baseStack, baseProject)
	return famMiscBuild{name: "H", stack: headStack, beside: []*identifierRoleStack{baseStack}, project: headProject},
		famMiscBuild{name: "B", stack: baseStack, beside: []*identifierRoleStack{headStack}, project: baseProject}
}

// famMiscMixedGroupEntries are the mixed-build entries whose builder names the session group it
// seeds, and the group's kept session, from the entry and form alone. Built a second time on one
// database, by B beside H or after the keyed family's W seeds of the same entries on upgraded,
// the seed meets the first build's group (409 SESSION_IN_GROUP). The remove entries' group also
// holds the lone-CR member the request names, a row only the warning build writes.
var famMiscMixedGroupEntries = map[string]bool{
	"r11-patch-api-v1-delivery-session-groups-id-name":   true,
	"r11-patch-api-v2-session-groups-id-name":            true,
	"r12-patch-api-v1-delivery-session-groups-id-add":    true,
	"r12-patch-api-v2-session-groups-id-add":             true,
	"r12-patch-api-v1-delivery-session-groups-id-remove": true,
	"r12-patch-api-v2-session-groups-id-remove":          true,
}

// famMiscMixedGroupPair builds each of entries' control-form request once, on W and on a database
// of its own, which writes each group as the warning release wrote it. W then stops, H migrates the
// database and B serves it beside H. The requests are by entry ID.
func famMiscMixedGroupPair(t *testing.T, h *identifierRefusalsHarness, builders map[string]registeredEntryBuilder, headProject, baseProject string, entries []identifierInventoryEntry) (head, base famMiscBuild, requests map[string]identifierBuiltRequest) {
	t.Helper()
	db := storetest.Empty(t)
	w := startIdentifierRoleStackWith(t, h.Inputs.Warning.Role+"-mixed-groups", h.Inputs.Warning, h.Rig, identifierStackOptions{DatabaseURL: db})
	defer w.stop(t)
	requests = map[string]identifierBuiltRequest{}
	for _, entry := range entries {
		reg, ok := builders[entry.ID]
		form := famKeyedControlForm(entry)
		if !ok || form == "" || !slices.Contains(reg.Forms, form) {
			continue
		}
		t.Run(entry.ID+"/w-seed", func(t *testing.T) {
			env := &identifierCaseEnv{Stack: w, Project: headProject, Form: form, Seq: h.caseCounter.Add(1)}
			requests[entry.ID] = reg.Builder(t, env, entry, form)
		})
	}
	w.quiesce(t, "mixed-build group W seeds")
	w.stop(t)
	headStack := startIdentifierRoleStackWith(t, h.Inputs.Head.Role+"-mixed-groups", h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: db})
	baseStack := startIdentifierRoleStackWith(t, h.Inputs.Base.Role+"-mixed-groups", h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: db})
	return famMiscBuild{name: "H", stack: headStack, beside: []*identifierRoleStack{baseStack}, project: headProject},
		famMiscBuild{name: "B", stack: baseStack, beside: []*identifierRoleStack{headStack}, project: baseProject}, requests
}

// famMiscBuild is one process the no-control cases send to, with the processes serving its database
// beside it, whose writers settle before each snapshot, and the project its builders seed in.
type famMiscBuild struct {
	name    string
	stack   *identifierRoleStack
	beside  []*identifierRoleStack
	project string
}

// famMiscRunNoControl drives each refuses entry that has no accepted warning-build form of its own.
// A shadowed entry's lone-CR form is answered first by an earlier entry (answeredBy), so H must
// refuse it with that entry's refusal and no effect; the earlier entry's own accepted form on W and
// the shadowed form on B are the answers those assertions must fail against. An unreachable entry's
// field is never read for the credential its branch names, since the route's scope gate refuses
// that credential first: W, B and H must each answer the gate's refusal with no effect, and a
// credential the gate admits on the same route is the answer those assertions must fail against.
// An entry that is neither has no disposition, and fails.
func famMiscRunNoControl(t *testing.T, m famMiscMixed, head, base famMiscBuild, entries []identifierInventoryEntry) {
	h, builders, settler := m.h, m.builders, m.settler
	w := startIdentifierRoleStackWith(t, h.Inputs.Warning.Role, h.Inputs.Warning, h.Rig, identifierStackOptions{})
	defer w.stop(t)
	const warningProject = "FMXW"
	famKeyedCreateProject(t, w, warningProject)
	builds := map[string]famMiscBuild{
		"W": {name: "W", stack: w, project: warningProject},
		"B": base,
		"H": head,
	}
	for _, entry := range entries {
		t.Run(entry.ID, func(t *testing.T) {
			switch {
			case entry.Unreachable:
				for _, name := range []string{"W", "B", "H"} {
					t.Run(name, func(t *testing.T) {
						famMiscRunGateUnreachable(t, h, settler, builds[name], entry)
					})
				}
			case len(entry.AnsweredBy) > 0:
				for _, form := range slices.Sorted(maps.Keys(entry.AnsweredBy)) {
					t.Run(form, func(t *testing.T) {
						famMiscRunShadowed(t, h, builders, settler, builds, entry, form)
					})
				}
			default:
				t.Errorf("%s has no accepted warning-build form and is neither answered by an earlier entry nor unreachable: %s", entry.ID, entry.NoControl)
			}
		})
	}
}

// famMiscRunShadowed judges one shadowed form of entry. H must answer the request of entry's form
// with the answering entry's pre-claim refusal and no effect. W's control is the answering entry's
// own accepted form, which W must accept and store; B's is the request of entry's form, which B
// accepts under the answering entry's warning. H's assertions must fail against both.
func famMiscRunShadowed(t *testing.T, h *identifierRefusalsHarness, builders map[string]registeredEntryBuilder, settler *famKeyedSettler, builds map[string]famMiscBuild, entry identifierInventoryEntry, form string) {
	target, ok := h.ByID[entry.AnsweredBy[form]]
	if !ok || target.Control == nil {
		t.Fatalf("%s/%s: answeredBy names %q, which has no accepted warning-build form", entry.ID, form, entry.AnsweredBy[form])
	}
	reg, ok := builders[entry.ID]
	if !ok || !slices.Contains(reg.Forms, form) {
		t.Fatalf("%s: no registered builder of form %s", entry.ID, form)
	}
	targetForm := form
	if !slices.Contains(target.Control.Forms, targetForm) {
		targetForm = famKeyedControlForm(target)
	}
	targetReg, ok := builders[target.ID]
	if !ok || !slices.Contains(targetReg.Forms, targetForm) {
		t.Fatalf("%s: no registered builder of its accepted form %s", target.ID, targetForm)
	}
	identifierInventoryNotComparedReason(t, "shadowed-by-entry", fmt.Sprintf(
		"%s form %s is answered first by %s, which H refuses %d %s; the controls are %s/%s accepted on W and this form accepted on B; %s",
		entry.ID, form, target.ID, target.Status, target.Code, target.ID, targetForm, entry.NoControl))
	label := "mixed-build/no-control/" + entry.ID + "/" + form
	words := []string{inventoryFieldWord(target.Field), "lone carriage return", "remove"}

	hb := builds["H"]
	hReq := famMiscBuildRequest(t, h, reg, hb, entry, form, "mixed-shadow-h")
	hAns, hLogs, hBefore, hAfter := famMiscSendSettled(t, settler, hb, label+"/H", hReq)
	for _, failure := range famMiscFailed(famMiscRefusalChecks(label+"/H", target.Status, target.Code, words, true, hReq, hAns, hLogs, hBefore, hAfter)) {
		t.Errorf("H %s/%s: %s", entry.ID, form, failure)
	}
	famMiscAssertLeakControl(t, label+"/H", hReq)

	wb := builds["W"]
	wReq := famMiscBuildRequest(t, h, targetReg, wb, target, targetForm, "mixed-shadow-w")
	wAns, wLogs, wBefore, wAfter := famMiscSendSettled(t, settler, wb, label+"/W", wReq)
	if wAns.status != target.Control.WarningStatus {
		t.Errorf("W control %s/%s: status=%d, want the warning build's acceptance %d", target.ID, targetForm, wAns.status, target.Control.WarningStatus)
	}
	if wReq.AfterWarningWrite != nil {
		wReq.AfterWarningWrite(t, wb.stack, wAns)
	}
	famMiscAssertWarnings(t, "W", target.ID, targetForm, wLogs, wReq)
	famMiscRequireChecksFail(t, "W control "+target.ID+"/"+targetForm,
		famMiscRefusalChecks(label+"/W", target.Status, target.Code, words, false, wReq, wAns, wLogs, wBefore, wAfter), wReq)

	bb := builds["B"]
	bReq := famMiscBuildRequest(t, h, reg, bb, entry, form, "mixed-shadow-b")
	bAns, bLogs, bBefore, bAfter := famMiscSendSettled(t, settler, bb, label+"/B", bReq)
	if bAns.status != target.Control.WarningStatus {
		t.Errorf("B control %s/%s: status=%d, want the warning-only acceptance %d", entry.ID, form, bAns.status, target.Control.WarningStatus)
	}
	famMiscAssertWarnings(t, "B", entry.ID, form, bLogs, bReq)
	famMiscRequireChecksFail(t, "B control "+entry.ID+"/"+form,
		famMiscRefusalChecks(label+"/B", target.Status, target.Code, words, false, bReq, bAns, bLogs, bBefore, bAfter), bReq)
}

// famMiscBuildRequest builds entry's form on b. A keyed entry's request carries a key of its own,
// as a keyed caller's does, so that its answer is judged on the key it names back or not.
func famMiscBuildRequest(t *testing.T, h *identifierRefusalsHarness, reg registeredEntryBuilder, b famMiscBuild, entry identifierInventoryEntry, form, prefix string) identifierBuiltRequest {
	t.Helper()
	seq := h.caseCounter.Add(1)
	req := reg.Builder(t, &identifierCaseEnv{Stack: b.stack, Project: b.project, Form: form, Seq: seq}, entry, form)
	req.UserAgent = h.nextUserAgent(prefix + "-" + entry.ID)
	if entry.Keyed && req.IdempotencyKey == "" {
		req.IdempotencyKey = fmt.Sprintf("%s-%s-%s-%d", prefix, entry.ID, form, seq)
	}
	return req
}

// famMiscRunGateUnreachable observes on one build that a person-scope broker token proving its own
// session never reaches entry's ?session read on an agent-token route: the route needs the person
// and approve scopes, so the scope gate answers 403 OAUTH_SCOPE_REQUIRED for every form of the
// value, before the key claim and with no effect. The control is the same write with a personal
// token holding both scopes, which the gate admits and the route stores.
func famMiscRunGateUnreachable(t *testing.T, h *identifierRefusalsHarness, settler *famKeyedSettler, b famMiscBuild, entry identifierInventoryEntry) {
	if !strings.Contains(entry.Pattern, "/me/agent-tokens") || entry.Field != "?session" || !strings.HasSuffix(entry.Branch, "broker-own-session") {
		t.Fatalf("%s is unreachable (%s), and no case drives its route, field and credential", entry.ID, entry.NoControl)
	}
	identifierInventoryNotComparedReason(t, "unreachable-for-credential", fmt.Sprintf(
		"a person-scope broker token proving its own session: %s %s needs the person and approve scopes, and %s answers 403 OAUTH_SCOPE_REQUIRED before ?session is read",
		entry.Method, entry.Pattern, b.name))
	label := "mixed-build/no-control/" + entry.ID + "/" + b.name
	words := []string{model.ScopeApprove}
	for _, form := range actRowFormsBrokerOwn {
		session, tokens := actRowSessionValue(form, actRowCredBrokerOwn, idRefBrokerSession)
		req := famMiscAgentTokenWrite(t, b.stack, entry, h.caseCounter.Add(1), session)
		req.Credential = credBrokerPerson
		req.SideTokens = tokens
		req.UserAgent = h.nextUserAgent("mixed-gate-" + b.name + "-" + entry.ID + "-" + form)
		ans, logLines, before, after := famMiscSendSettled(t, settler, b, label+"/"+form, req)
		leaks := b.name == "H" && len(tokens) > 0
		for _, failure := range famMiscFailed(famMiscRefusalChecks(label+"/"+form, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", words, leaks, req, ans, logLines, before, after)) {
			t.Errorf("%s %s/%s: %s", b.name, entry.ID, form, failure)
		}
		if leaks {
			famMiscAssertLeakControl(t, label+"/"+form, req)
		}
	}

	approve := actRowEnsurePersonalApproveToken(t, b.stack)
	session, _ := actRowSessionValue("ordinary", actRowCredPersonal, "")
	req := famMiscAgentTokenWrite(t, b.stack, entry, h.caseCounter.Add(1), session)
	req.Credential = credUnauthenticated
	req.Headers = http.Header{"Authorization": {"Bearer " + approve}}
	req.UserAgent = h.nextUserAgent("mixed-gate-control-" + b.name + "-" + entry.ID)
	ans, logLines, before, after := famMiscSendSettled(t, settler, b, label+"/control", req)
	if ans.status != entry.Ordinary.Status {
		t.Errorf("%s control %s: a personal token holding person and approve: status=%d, want the route's %d", b.name, entry.ID, ans.status, entry.Ordinary.Status)
	}
	famMiscRequireChecksFail(t, b.name+" control "+entry.ID,
		famMiscRefusalChecks(label+"/control", http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", words, false, req, ans, logLines, before, after), req)
}

// famMiscAgentTokenWrite is entry's agent-token write on stack with ?session=session: a create of a
// fresh token, or a change to the person scope alone of a token the person minted holding person
// and approve, so that an admitted change writes.
func famMiscAgentTokenWrite(t *testing.T, stack *identifierRoleStack, entry identifierInventoryEntry, seq int64, session string) identifierBuiltRequest {
	t.Helper()
	path := entry.Pattern
	body := map[string]any{"scopes": []string{model.ScopePerson}}
	if strings.Contains(path, "{id}") {
		minted := actRowSendAs(t, stack, credPersonCookie, http.MethodPost, "/api/v1/me/agent-tokens", famKeyedJSON(t, map[string]any{
			"name":   fmt.Sprintf("fam-mixed-gate-target-%d", seq),
			"scopes": []string{model.ScopePerson, model.ScopeApprove},
		}))
		var out struct {
			ID string `json:"id"`
		}
		if minted.status != http.StatusCreated || json.Unmarshal(minted.body, &out) != nil || out.ID == "" {
			t.Fatalf("%s mint the token %s changes: status=%d", stack.Role, entry.ID, minted.status)
		}
		path = strings.ReplaceAll(path, "{id}", out.ID)
	}
	if entry.Method == http.MethodPost {
		body["name"] = fmt.Sprintf("fam-mixed-gate-%d", seq)
	}
	req := identifierBuiltRequest{
		Method:      entry.Method,
		Path:        actRowAppendQueryParam(path, "session", session),
		Body:        famKeyedJSON(t, body),
		ExtraTables: actRowExtraTables(entry.Effects),
	}
	if entry.Keyed {
		req.IdempotencyKey = fmt.Sprintf("fam-mixed-gate-%s-%d", entry.ID, seq)
	}
	return req
}

// famMiscSendSettled sends req on b once every writer of b's database has settled, between two
// snapshots of every table and probe.
func famMiscSendSettled(t *testing.T, settler *famKeyedSettler, b famMiscBuild, label string, req identifierBuiltRequest) (httpAnswer, []string, identifierEffectSnapshot, identifierEffectSnapshot) {
	t.Helper()
	auth := famKeyedBuiltAuthorization(b.stack, req)
	settler.settle(t, label, b.stack, auth, req.ExtraTables, b.beside...)
	if famMiscAwaitSessionReaps(t, label, b.stack) {
		settler.settle(t, label, b.stack, auth, req.ExtraTables, b.beside...)
	}
	before := captureEffectSnapshot(t, context.Background(), b.stack.Pool, b.stack.Probes, req.ExtraTables)
	ans, _, logLines := b.stack.sendBuilt(t, req)
	after := captureEffectSnapshot(t, context.Background(), b.stack.Pool, b.stack.Probes, req.ExtraTables)
	return ans, logLines, before, after
}

// famMiscReapLead bounds what follows a wait for the session reaper before a case's second
// snapshot: the settle that runs again after the wait (quiesce, a listener_ready heartbeat it waits
// out, the decisions step's backfill) and the case's own request.
const famMiscReapLead = 2 * time.Minute

type famMiscReapTiming struct{ horizon, interval time.Duration }

// famMiscReapTimings are the session windows each stack's listener logged at its start, by stack.
var famMiscReapTimings sync.Map

// famMiscAwaitSessionReaps waits until the session reaper of stack's listener owes no reap within
// famMiscReapLead. A session registered once and never refreshed, as each session a case or the
// stack's start registers is, reaches the listener's gone horizon that long after it registered,
// and the reaper's next pass deletes its record and then its consumer, recording the consumer's
// resume floor on notifications.envoy.resume.<session id> before that delete: a publish on the
// stack's notification stream that no request made (session.ReapSessions, cmd/listener's
// sessionDelivery.deleteConsumer, bus.SessionConsumers.Delete). Each session whose record is within
// the lead of the horizon is waited for until it registered again, or until its record and its
// consumer are both gone, which leaves the floor recorded. It answers whether it waited, so the
// caller settles the stack's other writers again.
func famMiscAwaitSessionReaps(t *testing.T, label string, stack *identifierRoleStack) bool {
	t.Helper()
	if stack.Listener == nil || stack.Probes == nil || stack.Probes.NATSJetStream == nil {
		return false
	}
	timing := famMiscListenerReapTiming(t, stack)
	owed := famMiscReapsOwed(t, stack, timing.horizon)
	if len(owed) == 0 {
		return false
	}
	began := time.Now()
	testwait.Until(t, label+": the session reaper of "+stack.Role+"'s listener to make the reaps it owes", func() (string, bool) {
		for id := range owed {
			if !famMiscReapOwed(t, stack, timing.horizon, id) {
				delete(owed, id)
			}
		}
		if len(owed) == 0 {
			if owed = famMiscReapsOwed(t, stack, timing.horizon); len(owed) == 0 {
				return "no reap owed", true
			}
		}
		if waited := time.Since(began); waited > famMiscReapLead+2*timing.interval+30*time.Second {
			t.Fatalf("%s: %s's listener still owes %d session reap(s) after %s, two reaper passes past the lead",
				label, stack.Role, len(owed), waited.Round(time.Second))
		}
		return fmt.Sprintf("%d reap(s) owed", len(owed)), false
	})
	return true
}

// famMiscListenerReapTiming is the gone horizon and the reaper's interval stack's listener runs
// with, as it logs them at its start.
func famMiscListenerReapTiming(t *testing.T, stack *identifierRoleStack) famMiscReapTiming {
	t.Helper()
	if cached, ok := famMiscReapTimings.Load(stack); ok {
		return cached.(famMiscReapTiming)
	}
	for line := range strings.SplitSeq(stack.Listener.Output.String(), "\n") {
		if !strings.Contains(line, "gone_horizon") {
			continue
		}
		fields := parseSlogTextLine(line)
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "{") {
			var record map[string]any
			if json.Unmarshal([]byte(trimmed), &record) != nil {
				continue
			}
			fields = map[string]string{}
			for key, value := range record {
				if s, ok := value.(string); ok {
					fields[key] = s
				}
			}
		}
		horizon, horizonErr := time.ParseDuration(fields["gone_horizon"])
		interval, intervalErr := time.ParseDuration(fields["reap_interval"])
		if horizonErr != nil || intervalErr != nil {
			continue
		}
		timing := famMiscReapTiming{horizon: horizon, interval: interval}
		famMiscReapTimings.Store(stack, timing)
		return timing
	}
	t.Fatalf("%s's listener logged no session windows (gone_horizon, reap_interval) at its start", stack.Role)
	return famMiscReapTiming{}
}

// famMiscReapsOwed is each session of stack's listener the reaper owes a reap (famMiscReapOwed).
func famMiscReapsOwed(t *testing.T, stack *identifierRoleStack, horizon time.Duration) map[string]bool {
	t.Helper()
	kv := famMiscSessionBucket(t, stack)
	if kv == nil {
		return nil
	}
	keys, err := kv.Keys()
	if errors.Is(err, natsgo.ErrNoKeysFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("list %s's session records: %v", stack.Role, err)
	}
	owed := map[string]bool{}
	for _, id := range keys {
		if famMiscReapOwed(t, stack, horizon, id) {
			owed[id] = true
		}
	}
	return owed
}

// famMiscReapOwed reports whether the reaper owes a reap of session id: its record is within
// famMiscReapLead of the gone horizon or past it, or the record is gone while the session's
// consumer stands, which the reaper deletes only once it has recorded the consumer's floor.
func famMiscReapOwed(t *testing.T, stack *identifierRoleStack, horizon time.Duration, id string) bool {
	t.Helper()
	kv := famMiscSessionBucket(t, stack)
	if kv == nil {
		return false
	}
	entry, err := kv.Get(id)
	switch {
	case errors.Is(err, natsgo.ErrKeyNotFound):
		name, ok := bus.SessionConsumerName(id)
		if !ok {
			return false
		}
		_, err := stack.Probes.NATSJetStream.ConsumerInfo(bus.Stream, name)
		if errors.Is(err, natsgo.ErrConsumerNotFound) {
			return false
		}
		if err != nil {
			t.Fatalf("read %s's session consumer: %v", stack.Role, err)
		}
		return true
	case err != nil:
		t.Fatalf("read %s's session record: %v", stack.Role, err)
	}
	var record struct {
		UpdatedAt int64 `json:"updated_at"`
	}
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode %s's session record: %v", stack.Role, err)
	}
	return record.UpdatedAt <= 0 || time.Since(time.UnixMilli(record.UpdatedAt)) >= horizon-famMiscReapLead
}

// famMiscSessionBucket is the session bucket of stack's listener, nil while it holds none.
func famMiscSessionBucket(t *testing.T, stack *identifierRoleStack) natsgo.KeyValue {
	t.Helper()
	kv, err := stack.Probes.NATSJetStream.KeyValue(bus.SessionBucket)
	if errors.Is(err, natsgo.ErrBucketNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("open %s's session bucket: %v", stack.Role, err)
	}
	return kv
}

// famMiscCheck is one assertion on an answer, as data, so that the same assertion can be required
// to hold on one build and to fail against an answer it must reject.
type famMiscCheck struct {
	name   string
	ok     bool
	detail string
}

func famMiscNewCheck(name string, problems []string) famMiscCheck {
	return famMiscCheck{name: name, ok: len(problems) == 0, detail: strings.Join(problems, "; ")}
}

// famMiscRefusalChecks are a refused write's assertions: the refusal (its status, its code and an
// error holding each of words), no key named back or replay marked, no protected identifier in the
// answer or the log where leaks is set, and no effect in any table or probe.
func famMiscRefusalChecks(label string, wantStatus int, wantCode string, words []string, leaks bool, req identifierBuiltRequest, ans httpAnswer, logLines []string, before, after identifierEffectSnapshot) []famMiscCheck {
	var refusal []string
	if ans.status != wantStatus {
		refusal = append(refusal, fmt.Sprintf("status=%d, want %d", ans.status, wantStatus))
	}
	if rb, err := parseRefusalBody(ans.body); err != nil {
		refusal = append(refusal, fmt.Sprintf("answer is not a refusal JSON body: %v", err))
	} else {
		if rb.Code != wantCode {
			refusal = append(refusal, fmt.Sprintf("code=%q, want %q", rb.Code, wantCode))
		}
		low := strings.ToLower(rb.Error)
		for _, word := range words {
			if !strings.Contains(low, strings.ToLower(word)) {
				refusal = append(refusal, fmt.Sprintf("error does not say %q (sha256=%s)", word, sha256HexString(rb.Error)))
			}
		}
	}
	var echo []string
	if ans.header.Get(contracts.IdempotencyKeyHeader) != "" {
		echo = append(echo, "named the key back in "+contracts.IdempotencyKeyHeader)
	}
	if ans.header.Get(contracts.IdempotencyReplayedHeader) != "" {
		echo = append(echo, contracts.IdempotencyReplayedHeader+" is set")
	}
	checks := []famMiscCheck{famMiscNewCheck("refusal", refusal), famMiscNewCheck("no-key-echo", echo)}
	if leaks {
		var leaked []string
		if findings := scanIdentifierLeaks(ans.body, ans.header, logLines, identifierLeakScanConfig{CaseID: label, Tokens: req.SideTokens}); len(findings) != 0 {
			leaked = append(leaked, "layered R4 scanner detected leak: "+formatLeakFindingsSummary(findings))
		}
		checks = append(checks, famMiscNewCheck("no-leak", leaked))
	}
	effects := append(identifierSnapshotTableDiffs(before, after, nil), identifierSnapshotProbeDiffs(before, after, nil)...)
	return append(checks, famMiscNewCheck("no-effects", effects))
}

func famMiscFailed(checks []famMiscCheck) []string {
	var out []string
	for _, c := range checks {
		if !c.ok {
			out = append(out, c.name+": "+c.detail)
		}
	}
	return out
}

// famMiscRequireChecksFail requires the assertions a refusal is judged by to fail against an answer
// that accepted the write: the refusal and the no-effect checks always, and the no-echo check where
// the request carried a key, which an accepted write names back.
func famMiscRequireChecksFail(t *testing.T, label string, checks []famMiscCheck, req identifierBuiltRequest) {
	t.Helper()
	mustFail := []string{"refusal", "no-effects"}
	if req.IdempotencyKey != "" {
		mustFail = append(mustFail, "no-key-echo")
	}
	verdicts := make([]string, 0, len(checks))
	for _, c := range checks {
		verdict := "fail"
		if c.ok {
			verdict = "pass"
			if slices.Contains(mustFail, c.name) {
				t.Errorf("%s: the %s assertion passed against an answer that accepted the write; it must fail there", label, c.name)
			}
		}
		verdicts = append(verdicts, c.name+"="+verdict)
	}
	t.Logf("%s: assertions against the control: %s", label, strings.Join(verdicts, " "))
}

// famMiscAssertLeakControl is the no-leak check's failing control: the request's own path and body
// carry its protected identifier, so the scanner that must find nothing in the answer and the log
// has to find it there.
func famMiscAssertLeakControl(t *testing.T, label string, req identifierBuiltRequest) {
	t.Helper()
	if len(scanIdentifierLeaks([]byte(req.Body), nil, []string{req.Method + " " + req.Path}, identifierLeakScanConfig{CaseID: label, Tokens: req.SideTokens})) == 0 {
		t.Errorf("%s: the scanner finds no protected identifier in the request itself, so the no-leak check has no failing control", label)
	}
}

func famMiscAssertWarnings(t *testing.T, role, id, form string, logLines []string, req identifierBuiltRequest) {
	t.Helper()
	logs, err := parseDispatchLogOutput([]byte(strings.Join(logLines, "\n")))
	if err != nil {
		t.Errorf("%s %s/%s: parse logs: %v", role, id, form, err)
		return
	}
	assertWarningLogCount(t, role, id, form, logs, req)
}

func famMiscRunFreeText(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var stacks []*identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		stacks = append(stacks, h.ensureBaseStack(t))
	}
	stacks = append(stacks, head)

	t.Run("issue-title", func(t *testing.T) {
		const (
			sent = "Free title first\rsecond"
			want = "Free title first\nsecond"
		)
		for _, stack := range stacks {
			t.Run(stack.Role, func(t *testing.T) {
				const proj = "FMFT"
				famKeyedCreateProject(t, stack, proj)
				ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodPost,
					Path:   "/api/v1/issues",
					Body: famKeyedJSON(t, map[string]any{
						"project": proj,
						"title":   sent,
						"force":   true,
						"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
					}),
					Credential: credPersonalPerson,
					UserAgent:  h.nextUserAgent("freetext-title-" + stack.Role),
				})
				if ans.status != http.StatusCreated {
					t.Fatalf("%s create issue with lone-CR title: status=%d code=%s", stack.Role, ans.status, ans.code())
				}
				var out struct {
					Key   string `json:"key"`
					Title string `json:"title"`
				}
				if err := json.Unmarshal(ans.body, &out); err != nil {
					t.Fatalf("decode created issue: %v", err)
				}
				if out.Title != want {
					t.Errorf("%s response title = %q, want %q", stack.Role, out.Title, want)
				}
				var stored string
				if err := stack.Pool.QueryRow(context.Background(), `SELECT title FROM issues WHERE key = $1`, out.Key).Scan(&stored); err != nil {
					t.Fatalf("read stored title: %v", err)
				}
				if stored != want {
					t.Errorf("%s stored title = %q, want %q", stack.Role, stored, want)
				}
			})
		}
	})

	t.Run("result-surface", func(t *testing.T) {
		const (
			sentSurface = "api\rsurface"
			wantSurface = "api\nsurface"
			sentRun     = "go test\r./..."
			wantRun     = "go test\n./..."
			sentControl = "broke it\rand saw fail"
			wantControl = "broke it\nand saw fail"
		)
		for _, stack := range stacks {
			t.Run(stack.Role, func(t *testing.T) {
				const proj = "FMRS"
				famKeyedCreateProject(t, stack, proj)
				issueKey, _ := famKeyedCreateIssue(t, stack, proj, "Free text result surface", "")
				docAns, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodPost,
					Path:   "/api/v1/issues/" + issueKey + "/artifacts",
					Body: famKeyedJSON(t, map[string]any{
						"name":    "verification.md",
						"content": famReplayTwoChecks,
						"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
					}),
					Credential: credPersonalPerson,
					UserAgent:  h.nextUserAgent("freetext-res-verif-" + stack.Role),
				})
				if docAns.status != http.StatusCreated {
					t.Fatalf("%s upload verification.md: status=%d code=%s", stack.Role, docAns.status, docAns.code())
				}
				ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodPost,
					Path:   "/api/v1/issues/" + issueKey + "/results",
					Body: famKeyedJSON(t, map[string]any{
						"check":            "k1",
						"verdict":          "pass",
						"commit":           famReplayResultCommit,
						"surface":          sentSurface,
						"run":              sentRun,
						"negative_control": sentControl,
						"actor":            map[string]string{"kind": "session", "id": idRefSharedAgentSess},
					}),
					Credential: credPersonalPerson,
					UserAgent:  h.nextUserAgent("freetext-res-" + stack.Role),
				})
				if ans.status != http.StatusCreated {
					t.Fatalf("%s record result with lone-CR free text: status=%d code=%s", stack.Role, ans.status, ans.code())
				}
				var rec struct {
					Result struct {
						ID string `json:"id"`
					} `json:"result"`
				}
				if err := json.Unmarshal(ans.body, &rec); err != nil || rec.Result.ID == "" {
					t.Fatalf("decode recorded result: %v", err)
				}
				var surface, run, control string
				if err := stack.Pool.QueryRow(context.Background(), `SELECT surface, run, negative_control FROM check_results WHERE id = $1::uuid`, rec.Result.ID).Scan(&surface, &run, &control); err != nil {
					t.Fatalf("read stored check_results: %v", err)
				}
				if surface != wantSurface || run != wantRun || control != wantControl {
					t.Errorf("%s stored result free text = (%q, %q, %q), want (%q, %q, %q)",
						stack.Role, surface, run, control, wantSurface, wantRun, wantControl)
				}
			})
		}
	})

	t.Run("document-text-and-blocks", func(t *testing.T) {
		const entityDoc = "- a&#13;b\n\n> c&#13;d\n"
		type blockRange struct {
			kind     string
			from, to int
		}
		// The stored entity spelling is longer than the decoded CR it stands for, so these are the
		// stored byte ranges; a reader that cut by decoded text would answer shorter ones.
		topLevel := map[blockRange]bool{{"bullet_list", 0, 9}: false, {"blockquote", 11, 20}: false}
		paragraphs := map[blockRange]bool{{"paragraph", 2, 9}: true, {"paragraph", 13, 20}: true}

		for _, stack := range stacks {
			t.Run(stack.Role+"/entity-ranges", func(t *testing.T) {
				const proj = "FMDC"
				famKeyedCreateProject(t, stack, proj)
				issueKey, _ := famKeyedCreateIssue(t, stack, proj, "Entity ranges doc", "")
				upAns, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodPost,
					Path:   "/api/v1/issues/" + issueKey + "/artifacts",
					Body: famKeyedJSON(t, map[string]any{
						"name":    fmt.Sprintf("entities-%d.md", h.caseCounter.Add(1)),
						"content": entityDoc,
						"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
					}),
					Credential: credPersonalPerson,
					UserAgent:  h.nextUserAgent("freetext-entity-up-" + stack.Role),
				})
				if upAns.status != http.StatusCreated {
					t.Fatalf("%s upload entity doc: status=%d code=%s", stack.Role, upAns.status, upAns.code())
				}
				var up famReplayUploaded
				if err := json.Unmarshal(upAns.body, &up); err != nil || up.Artifact.ID == "" {
					t.Fatalf("decode entity upload: %v", err)
				}
				var stored string
				if err := stack.Pool.QueryRow(context.Background(), `SELECT markdown FROM artifact_versions WHERE artifact_id = $1::uuid AND number = 1`, up.Artifact.ID).Scan(&stored); err != nil {
					t.Fatalf("read stored entity markdown: %v", err)
				}
				if stored != entityDoc {
					t.Errorf("%s stored entity markdown = %q, want %q", stack.Role, stored, entityDoc)
				}
				blocksAns, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
					Method:     http.MethodGet,
					Path:       "/api/v1/artifacts/" + up.Artifact.ID + "/blocks",
					Credential: credPersonalPerson,
					UserAgent:  h.nextUserAgent("freetext-entity-blocks-" + stack.Role),
				})
				if blocksAns.status != http.StatusOK {
					t.Fatalf("%s GET /blocks: status=%d", stack.Role, blocksAns.status)
				}
				var blocks []model.ArtifactBlock
				var wrapped struct {
					Blocks []model.ArtifactBlock `json:"blocks"`
				}
				if err := json.Unmarshal(blocksAns.body, &wrapped); err == nil && len(wrapped.Blocks) > 0 {
					blocks = wrapped.Blocks
				} else if err := json.Unmarshal(blocksAns.body, &blocks); err != nil {
					t.Fatalf("decode /blocks: %v", err)
				}
				for _, b := range blocks {
					r := blockRange{b.Type, b.From, b.To}
					if _, ok := topLevel[r]; ok {
						topLevel[r] = true
						continue
					}
					if b.Type == "paragraph" && !paragraphs[r] {
						t.Errorf("%s entity paragraph range %+v, want one of %+v", stack.Role, r, paragraphs)
					}
					if b.Type == "bullet_list" || b.Type == "blockquote" {
						t.Errorf("%s entity block range %+v, want stored ranges %+v", stack.Role, r, topLevel)
					}
				}
				for r, seen := range topLevel {
					if !seen {
						t.Errorf("%s entity blocks lack stored range %+v", stack.Role, r)
					}
					topLevel[r] = false
				}
			})
		}

		t.Run("historical-raw-cr-read", func(t *testing.T) {
			var docID, wantRaw string
			var stack *identifierRoleStack
			if h.Inputs.Mode == idRefModeComplete {
				stack = h.ensureUpgradedFromWarning(t)
				famMiscMu.Lock()
				seed := famMiscSeed
				famMiscMu.Unlock()
				if seed == nil || seed.HistoricalDocID == "" {
					t.Fatal("historical raw-CR W seed did not run")
				}
				docID, wantRaw = seed.HistoricalDocID, seed.HistoricalDocText
			} else {
				stack = head
				const proj = "FMHR"
				famKeyedCreateProject(t, stack, proj)
				issueKey, _ := famKeyedCreateIssue(t, stack, proj, "Historical raw-CR doc", "")
				upAns, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodPost,
					Path:   "/api/v1/issues/" + issueKey + "/artifacts",
					Body: famKeyedJSON(t, map[string]any{
						"name":    "hist-raw.md",
						"content": "Placeholder.\n",
						"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
					}),
					Credential: credPersonalPerson,
					UserAgent:  h.nextUserAgent("freetext-hist-seed"),
				})
				if upAns.status != http.StatusCreated {
					t.Fatalf("seed historical doc: status=%d", upAns.status)
				}
				var up famReplayUploaded
				_ = json.Unmarshal(upAns.body, &up)
				docID = up.Artifact.ID
				wantRaw = "Historical first\rsecond line\n\n> Quoted\rthird line\n"
				if _, err := stack.Pool.Exec(context.Background(), `UPDATE artifact_versions SET markdown = $2 WHERE artifact_id = $1::uuid AND number = 1`, docID, wantRaw); err != nil {
					t.Fatalf("seed raw-CR markdown: %v", err)
				}
			}

			docRead, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodGet,
				Path:       "/api/v1/artifacts/" + docID,
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("freetext-hist-doc-read"),
			})
			if docRead.status != http.StatusOK {
				t.Fatalf("GET historical raw-CR document: status=%d code=%s", docRead.status, docRead.code())
			}

			verRead, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodGet,
				Path:       "/api/v1/artifacts/" + docID + "/versions/1",
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("freetext-hist-ver-read"),
			})
			if verRead.status != http.StatusOK {
				t.Fatalf("GET historical raw-CR version source: status=%d code=%s", verRead.status, verRead.code())
			}
			var ver struct {
				Markdown string `json:"markdown"`
			}
			if err := json.Unmarshal(verRead.body, &ver); err != nil {
				t.Fatalf("decode version source read: %v", err)
			}
			if !strings.Contains(ver.Markdown, "Historical first") || !strings.Contains(ver.Markdown, "Quoted") {
				t.Errorf("version source read lost document content (sha256=%s)", sha256HexString(ver.Markdown))
			}

			blocksRead, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodGet,
				Path:       "/api/v1/artifacts/" + docID + "/blocks",
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("freetext-hist-blocks-read"),
			})
			if blocksRead.status != http.StatusOK {
				t.Fatalf("GET historical raw-CR blocks: status=%d code=%s", blocksRead.status, blocksRead.code())
			}

			var storedAfter string
			if err := stack.Pool.QueryRow(context.Background(), `SELECT markdown FROM artifact_versions WHERE artifact_id = $1::uuid AND number = 1`, docID).Scan(&storedAfter); err != nil {
				t.Fatalf("re-read stored historical markdown: %v", err)
			}
			if storedAfter != wantRaw {
				t.Errorf("historical raw-CR markdown in DB was rewritten (got sha256=%s want sha256=%s)",
					sha256HexString(storedAfter), sha256HexString(wantRaw))
			}
		})
	})
}

func famMiscRunLogs(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)

	forbidden := []identifierSideTokenPair{
		{FieldID: "logs:refused-write", Left: "FLOGWRA", Right: "FLOGWRB"},
		{FieldID: "logs:legacy-path-read", Left: "FLOGPTHA", Right: "FLOGPTHB"},
		{FieldID: "logs:unmatched-path", Left: "FLOGUNMA", Right: "FLOGUNMB"},
		{FieldID: "keyed:old-path", Left: "FKOPLEFTA", Right: "FKOPRIGHTB"},
		{FieldID: "keyed:recovery-broadcast", Left: "FKBCLEFTA", Right: "FKBCRIGHTB"},
		{FieldID: "keyed:recovery-upload", Left: "FKUPLEFTA", Right: "FKUPRIGHTB"},
		{FieldID: "keyed:recovery-status-change", Left: "FKSCLEFTA", Right: "FKSCRIGHTB"},
		{FieldID: "keyed:recovery-abandoned", Left: "FKABLEFTA", Right: "FKABRIGHTB"},
		{FieldID: "structured-member:claim", Left: "FMSTCLMA", Right: "FMSTCLMB"},
		{FieldID: "structured-member:state", Left: "FMSTDISA", Right: "FMSTDISB"},
		{FieldID: "stored-identifier:rename", Left: "FMSTRENA", Right: "FMSTRENB"},
	}

	t.Run("refusal-build", func(t *testing.T) {
		refUA := h.nextUserAgent("logs-refused-write")
		_, _, _ = head.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost,
			Path:   "/api/v1/issues",
			Body: famKeyedJSON(t, map[string]any{
				"project": idRefProjectKey,
				"title":   "Logs refused write",
				"labels":  []string{"FLOGWRA\rFLOGWRB"},
				"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
			}),
			Credential: credPersonalPerson,
			UserAgent:  refUA,
		})

		unmatchedUA := h.nextUserAgent("logs-unmatched-path")
		unmatchedAns, _, unmatchedLogs := head.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodGet,
			Path:       "/api/v1/no-such-route/" + url.PathEscape("FLOGUNMA\rFLOGUNMB"),
			Credential: credPersonalPerson,
			UserAgent:  unmatchedUA,
		})
		if unmatchedAns.status != http.StatusNotFound {
			t.Errorf("unmatched lone-CR path: status=%d, want 404", unmatchedAns.status)
		}
		if rb, err := parseRefusalBody(unmatchedAns.body); err == nil {
			want := "no route for GET " + famKeyedPathPlaceholder
			if rb.Error != want {
				t.Errorf("unmatched 404 error mismatch (got sha256=%s want sha256=%s)", sha256HexString(rb.Error), sha256HexString(want))
			}
		}
		if parsed, err := parseDispatchLogOutput([]byte(strings.Join(unmatchedLogs, "\n"))); err == nil {
			found := false
			for _, al := range parsed.Access {
				if al.UserAgent == unmatchedUA {
					found = true
					if al.Path != "-" {
						t.Errorf("unmatched lone-CR path access log path sha256=%s, want '-'", sha256HexString(al.Path))
					}
				}
			}
			if !found {
				t.Errorf("no access log line observed for unmatched lone-CR path")
			}
		}

		if h.Inputs.Mode == idRefModeComplete {
			upgraded := h.ensureUpgradedFromWarning(t)
			famMiscMu.Lock()
			seed := famMiscSeed
			famMiscMu.Unlock()
			if seed == nil || seed.LogDocIssueKey == "" {
				t.Fatal("logs legacy-path W seed did not run")
			}
			legacyUA := h.nextUserAgent("logs-legacy-path-read")
			readPath := "/api/v1/issues/" + seed.LogDocIssueKey + "/artifacts/" + url.PathEscape(seed.LogDocLegacyName)
			readAns, _, readLogs := upgraded.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodGet,
				Path:       readPath,
				Credential: credPersonalPerson,
				UserAgent:  legacyUA,
			})
			if readAns.status != http.StatusOK {
				t.Errorf("exact legacy lone-CR path read: status=%d, want 200", readAns.status)
			}
			if parsed, err := parseDispatchLogOutput([]byte(strings.Join(readLogs, "\n"))); err == nil {
				found := false
				for _, al := range parsed.Access {
					if al.UserAgent == legacyUA {
						found = true
						if al.Path != "/api/v1/issues/{key}/artifacts/{slug}" {
							t.Errorf("matched lone-CR path access log path sha256=%s, want route pattern", sha256HexString(al.Path))
						}
					}
				}
				if !found {
					t.Errorf("no access log line observed for exact legacy lone-CR path read")
				}
			}
		}

		scanStack := func(label string, stack *identifierRoleStack) {
			if stack == nil || stack.Process == nil {
				return
			}
			raw := stack.Process.Output.String()
			lines := strings.Split(raw, "\n")
			findings := scanDispatchLogLines(lines, identifierLeakScanConfig{
				CaseID: "logs/refusal-build/" + label,
				Tokens: forbidden,
			})
			t.Logf("scanned %s stderr: %d lines sha256=%s findings=%d", label, len(lines), sha256HexString(raw), len(findings))
			if len(findings) != 0 {
				t.Errorf("%s stderr leaked protected identifier: %s", label, formatLeakFindingsSummary(findings))
			}
		}
		scanStack("head", head)
		if h.Upgraded != nil {
			scanStack("head-upgraded", h.Upgraded)
		}

		// The warning build's access log may hold a synthetic marker, so its stderr stays private.
		if h.Inputs.EvidenceDir != "" {
			if err := os.MkdirAll(h.Inputs.EvidenceDir, 0o755); err != nil {
				t.Fatalf("mkdir evidence dir: %v", err)
			}
			retainPrivate := func(name string, stack *identifierRoleStack) {
				if stack == nil || stack.Process == nil {
					return
				}
				raw := stack.Process.Output.String()
				dest := filepath.Join(h.Inputs.EvidenceDir, "private-"+name+"-stderr.log")
				if err := os.WriteFile(dest, []byte(raw), 0o600); err != nil {
					t.Fatalf("write private %s stderr: %v", name, err)
				}
				t.Logf("retained private %s stderr: %d bytes sha256=%s", name, len(raw), sha256HexString(raw))
			}
			retainPrivate("warning", h.Warning)
			retainPrivate("base", h.Base)
		}
	})

	t.Run("evidence", func(t *testing.T) {
		if h.Inputs.EvidenceDir == "" {
			t.Fatal("EvidenceDir is empty")
		}
		if err := os.MkdirAll(h.Inputs.EvidenceDir, 0o755); err != nil {
			t.Fatalf("mkdir evidence dir: %v", err)
		}
		summary := map[string]any{
			"mode":          h.Inputs.Mode,
			"head_commit":   head.Health.Commit,
			"head_log_sha":  sha256HexString(head.Process.Output.String()),
			"checked_pairs": len(forbidden),
		}
		summaryPath := filepath.Join(h.Inputs.EvidenceDir, "logs-evidence-summary.json")
		if err := os.WriteFile(summaryPath, append([]byte(famKeyedJSON(t, summary)), '\n'), 0o644); err != nil {
			t.Fatalf("write evidence summary: %v", err)
		}

		scannedFiles := 0
		var allFindings []identifierLeakFinding
		if err := filepath.WalkDir(h.Inputs.EvidenceDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if strings.HasPrefix(d.Name(), "private-") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			scannedFiles++
			lines := strings.Split(string(raw), "\n")
			findings := scanDispatchLogLines(lines, identifierLeakScanConfig{
				CaseID: "logs/evidence/" + d.Name(),
				Tokens: forbidden,
			})
			allFindings = append(allFindings, findings...)
			return nil
		}); err != nil {
			t.Fatalf("walk evidence dir: %v", err)
		}
		t.Logf("scanned %d public evidence file(s); findings=%d", scannedFiles, len(allFindings))
		if len(allFindings) != 0 {
			t.Errorf("public evidence leaked protected identifier: %s", formatLeakFindingsSummary(allFindings))
		}
	})
}
