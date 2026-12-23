//go:build e2e

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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

// famMiscMixedBuildFamily is the family whose run ensureUpgradedFromWarning copies the upgraded
// database for, before H boots on it.
const famMiscMixedBuildFamily = "mixed-build"

func init() {
	registerIdentifierWarningSeeder(identifierWarningSeedHook{Name: "famMisc-warning-seeds", Seed: famMiscSeedWarning})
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
		Name:            famMiscMixedBuildFamily,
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
			SideTokens: []identifierSideTokenPair{{FieldID: "actor.id", Left: s.ClaimLeft, Right: s.ClaimRight}},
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
			SideTokens: []identifierSideTokenPair{{FieldID: "dismissed[]", Left: s.StateLeft, Right: s.StateRight}},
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
			SideTokens: []identifierSideTokenPair{{FieldID: "name", Left: s.RenameLeft, Right: s.RenameRight}},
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
			SideTokens: []identifierSideTokenPair{{FieldID: "name", Left: s.LogDocLeft, Right: s.LogDocRight}},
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
		identifierServesDatabase(auxH.url(""), upgraded.DatabaseURL)
		identifierRecordLaunch(upgraded.DatabaseURL, auxH.Output)
		defer func() {
			auxH.Terminate(t)
			auxH.WaitExit(t, "stop structured-member aux H")
			identifierRecordRoutesHit(t, h.Inputs.Head.Role, "structured-member-aux", auxH.Output.String())
			if h.Rig.holdsFill(upgraded.DatabaseURL) {
				if err := identifierFillPassRefusal("structured-member-aux", auxH.Output.String()); err != nil {
					t.Errorf("%v", err)
				}
			}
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
	beforeRow := famKeyedKeyRowDigest(t, stack.Pool, login, key)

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
	if famKeyedKeyRowDigest(t, stack.Pool, login, key) != beforeRow {
		t.Errorf("second rename changed held request_keys row")
	}
}

// famMiscRunMixedBuild runs H and migration-compatible B against the same migrated database
// (upgraded.DatabaseURL): W cannot boot on a newer schema, so B serves the warning-only side, and
// each case compares B's answer there with B-own's, B's on a copy of that database taken before H
// first booted on it, which B alone migrates (famMiscReference, compareWithOwn). An entry whose
// route upgraded cannot serve runs on a pair of its own, H migrating that pair's database and B
// serving it beside H, or for the group and App entries B migrating it first
// (famMiscMixedGroupPair), with B-own on that database's copy. On each database B shares with H
// over NATS, B's process holds the events outbox's publisher hold, so B's captures read the
// notifications of B's own writes on B's own NATS: on the group and App entries' databases B starts
// first, and on upgraded H's process hands the hold over (famMiscHandOutboxTo). The harness's
// long-lived stacks hold most of the Dispatch process slots (testlimits.MaxProcessesAtOnce), so the
// cases run in phases and each phase stops the processes it started before the next starts its own:
// at most three of this family's run beside the harness's. The run takes the entries it holds as
// units of their own (famMiscIsMixedEntry), and the no-control entries where it holds the family's
// own unit.
func famMiscRunMixedBuild(t *testing.T, h *identifierRefusalsHarness) {
	upgraded := h.ensureUpgradedFromWarning(t)
	baseOnUpgraded := h.ensureBaseOn(t, upgraded.DatabaseURL)
	const (
		headProject = "FMXH"
		baseProject = "FMXB"
	)
	settler := newFamKeyedSettler()
	writers := &famMiscWriterLog{}
	writers.setUp(t, upgraded, "H", headProject)
	writers.setUp(t, baseOnUpgraded, "B", baseProject)
	idRefRegistryMu.Lock()
	builders := make(map[string]registeredEntryBuilder, len(idRefEntryBuilders))
	maps.Copy(builders, idRefEntryBuilders)
	githubEntries := maps.Clone(idRefGitHubEntries)
	idRefRegistryMu.Unlock()
	m := famMiscMixed{h: h, builders: builders, settler: settler, warningCodes: famKeyedWarningCodes(t), refusedOnBase: famMiscRefusedOnBaseControls(t, h),
		census: famMiscLoadReadCensus(t, h.Inputs.Base.DispatchCommit), windows: &famMiscWindowLog{}, writers: writers}
	famMiscRequireCountSources(t, m.census.BaseCommit)

	ownUnit := h.Inputs.holds(identifierShardUnit{Kind: identifierUnitFamily, Name: famMiscMixedBuildFamily})
	var plain, hooked, grouped, apps, noControl []identifierInventoryEntry
	for _, entry := range h.Inventory.Entries {
		if !famMiscIsMixedEntry(entry) {
			if entry.Class == entryClassRefuses && ownUnit {
				noControl = append(noControl, entry)
			}
			continue
		}
		if !h.Inputs.holds(identifierShardUnit{Kind: identifierUnitMixed, Name: entry.ID}) {
			continue
		}
		switch {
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
	base := famMiscBuild{name: "B", stack: baseOnUpgraded, beside: []*identifierRoleStack{upgraded}, project: baseProject, holdsOutbox: true}
	famMiscHandOutboxTo(t, baseOnUpgraded, upgraded)
	if len(plain) > 0 {
		if h.upgradedReference == "" {
			t.Fatal("mixed-build: the upgraded database was not copied before H booted on it, so B-own has no database")
		}
		// W's seeding leaves its block index owed on the upgraded database and its copy, since
		// every stack holds the pass's lease idle (holdIdleDuties): a shard's seeding owes some
		// hundreds of documents their windows, which B's window arm takes 20 a pass. B's passes
		// drain it on both before the first case, as B's set-up writes, so each case's own passes
		// drain only what its steps owe.
		m.blockIndexPasses(t, "mixed-build/set-up", base, "")
		own := famMiscOwnOn(t, h, writers, "plain", h.upgradedReference, identifierStackOptions{}, baseProject)
		m.blockIndexPasses(t, "mixed-build/set-up of "+own.stack.Role, own, "")
		for _, entry := range plain {
			t.Run(entry.ID, func(t *testing.T) {
				m.runEntry(t, entry, head, base, own, nil)
				h.Coverage.recordMixed(entry.ID)
			})
		}
		own.stack.stop(t)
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
		hookHead, hookBase, hookOwn := famMiscMixedHookPair(t, h, writers, headProject, baseProject)
		for _, entry := range hooked {
			t.Run(entry.ID, func(t *testing.T) {
				m.runEntry(t, entry, hookHead, hookBase, hookOwn, nil)
				h.Coverage.recordMixed(entry.ID)
			})
		}
		hookOwn.stack.stop(t)
		hookBase.stack.stop(t)
		hookHead.stack.stop(t)
	}
	if len(grouped) > 0 {
		groupHead, groupBase, groupOwn, seeds := famMiscMixedGroupPair(t, h, writers, builders, headProject, baseProject, grouped)
		for _, entry := range grouped {
			t.Run(entry.ID, func(t *testing.T) {
				seeded, ok := seeds[entry.ID]
				if !ok {
					t.Fatalf("mixed-build/%s: no request built on the warning build's database", entry.ID)
				}
				m.runEntry(t, entry, groupHead, groupBase, groupOwn, &seeded)
				h.Coverage.recordMixed(entry.ID)
			})
		}
		groupOwn.stack.stop(t)
		groupBase.stack.stop(t)
		groupHead.stack.stop(t)
	}
	for _, entry := range apps {
		t.Run(entry.ID, func(t *testing.T) {
			// The route, or the seed its builder writes, reads the repository through the GitHub
			// App, which upgraded and its B serve none of (409 SOURCE_ACCESS). Every stack stops
			// with this subtest.
			db := storetest.Empty(h.ownerT(t))
			reference := famMiscReference(t, db, "_ref")
			h.Rig.holdFillOn(db)
			h.Rig.holdFillOn(reference)
			appBase := famMiscStartGitHubOn(t, h, entry.ID, h.Inputs.Base.Role, h.Inputs.Base, db, entry.TestHook)
			if !entry.TestHook {
				famMiscAwaitOutboxHold(t, appBase)
			}
			appHead := famMiscStartGitHubOn(t, h, entry.ID, h.Inputs.Head.Role, h.Inputs.Head, db, entry.TestHook)
			appOwn := famMiscStartGitHubOn(t, h, entry.ID, h.Inputs.Base.Role+"-own", h.Inputs.Base, reference, entry.TestHook)
			writers.setUp(t, appHead, "H", headProject)
			writers.setUp(t, appBase, "B", baseProject)
			writers.setUp(t, appOwn, "B", baseProject)
			m.runEntry(t, entry,
				famMiscBuild{name: "H", stack: appHead, beside: []*identifierRoleStack{appBase}, project: headProject},
				famMiscBuild{name: "B", stack: appBase, beside: []*identifierRoleStack{appHead}, project: baseProject, holdsOutbox: !entry.TestHook, startedFirst: true},
				famMiscBuild{name: "B-own", stack: appOwn, project: baseProject}, nil)
			h.Coverage.recordMixed(entry.ID)
		})
	}
}

// famMiscIsMixedEntry reports whether mixed-build runs entry in a subtest of its own, a unit of its
// own (identifierUnitMixed): one process cannot run every such entry and the family's setup inside
// a shard's time, so the shard rules split them by ID.
func famMiscIsMixedEntry(entry identifierInventoryEntry) bool {
	return entry.Class == entryClassRefuses && entry.Control != nil
}

// famMiscMixed is what every mixed-build case reads: census, the read census the prior-state check
// selects by, windows, the window log a prior computed_build binds through, and writers, each
// database's writer windows, by which the check classes a row by who wrote it.
type famMiscMixed struct {
	h             *identifierRefusalsHarness
	builders      map[string]registeredEntryBuilder
	settler       *famKeyedSettler
	warningCodes  map[string]string
	refusedOnBase map[string]bool
	census        famMiscReadCensus
	windows       *famMiscWindowLog
	writers       *famMiscWriterLog
}

// famMiscWriterWindow is one step of a mixed-build case that wrote to a database: the build that
// ran it (B or H), the entry, the step (builder or request), and the transactions and the time it
// ran in, to the close after the work it started (awaitContinuations). own is the transactions
// the step ran until it returned, empty for a window recorded whole (started).
type famMiscWriterWindow struct {
	build, entry, step string
	xacts, own         identifierXactWindow
	time               identifierTimeWindow
}

// name is the writer as a row's class names it: a case's step, or a step of the family's set-up,
// which names no entry.
func (w famMiscWriterWindow) name() string {
	if w.entry == "" {
		return w.build + " " + w.step
	}
	return w.build + " " + w.step + " of " + w.entry
}

// famMiscWriterLog is, by database URL, the writer windows of the family's set-up and of every
// mixed-build case on that database, in the order they ran. Each window closes once the work its
// step started has committed (awaitContinuations).
type famMiscWriterLog struct {
	mu   sync.Mutex
	byDB map[string][]famMiscWriterWindow
}

func (l *famMiscWriterLog) record(databaseURL string, w famMiscWriterWindow) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byDB == nil {
		l.byDB = map[string][]famMiscWriterWindow{}
	}
	l.byDB[databaseURL] = append(l.byDB[databaseURL], w)
}

func (l *famMiscWriterLog) of(databaseURL string) []famMiscWriterWindow {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.byDB[databaseURL])
}

// wrote runs step, the writer w names, on s's database, and records w with the window of
// transactions and the time step ran in, which closes once the work step started has committed
// (awaitContinuations). Outside another window the window first waits for earlier checks, and it
// names a deferred check's write inside it (famMiscDeferredWindow).
func (l *famMiscWriterLog) wrote(t *testing.T, label string, s *identifierRoleStack, w famMiscWriterWindow, step func()) famMiscWriterWindow {
	t.Helper()
	ctx := context.Background()
	if err := famMiscDeferredWindow(s, t.Name(), t.Logf, t.Errorf, label, func() {
		before, err := identifierReadXact(ctx, s.Pool)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		totals := famMiscReadTermTotals(t, label, s)
		w.time.Start = time.Now()
		step()
		returned, err := identifierReadXact(ctx, s.Pool)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		w.own = identifierXactWindow{Before: before, After: returned}
		w.xacts = w.own
		w.xacts.After, w.time.End = l.awaitContinuations(t, label, s, w.name(), w.own, totals, w.time.Start)
	}); err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	l.record(s.DatabaseURL, w)
	return w
}

// famMiscDeferredWindow runs body, a builder's or set-up step's writer window labelled label on s's
// database, for caseName. Outside another window it first waits for the refresh each earlier
// related check may have started (awaitEarlierTermStats), as a window's readying settle does, since
// such a refresh committing inside the window would be classed as its writer's write. It then reads
// the mark of the checks deferred on the database (identifierMarkDeferredTerms) and names their
// writes inside body (famMiscNameDeferredWrites). It answers what kept it from waiting or reading.
func famMiscDeferredWindow(s *identifierRoleStack, caseName string, logf, errorf func(string, ...any), label string, body func()) error {
	if !identifierSweepHeld(s.DatabaseURL) {
		if err := s.awaitEarlierTermStats(caseName, logf, label); err != nil {
			return err
		}
	}
	terms, err := identifierMarkDeferredTerms(s.DatabaseURL, label)
	if err != nil {
		return fmt.Errorf("read the deferred related checks' term statistics: %w", err)
	}
	return famMiscNameDeferredWrites(terms, errorf, label, body)
}

// famMiscNameDeferredWrites runs body, the rest of the writer window labelled label whose mark terms
// is, and fails the case through errorf naming each deferred check whose refresh wrote since terms
// was read (identifierDeferredTermsMark.writes). It answers what kept it from reading again.
func famMiscNameDeferredWrites(terms *identifierDeferredTermsMark, errorf func(string, ...any), label string, body func()) error {
	body()
	named, err := terms.writes()
	if err != nil {
		return fmt.Errorf("read the deferred related checks' term statistics: %w", err)
	}
	for _, write := range named {
		errorf("%s: %s", label, write)
	}
	return nil
}

// started records, on s's database, the window of s's own start-up writes as build's set-up
// (identifierRoleStack.setupXacts: its sign-in, which writes the person's people row, its token
// mints, the seed project and the listener sessions). It first fails t where s's display tree fill
// was not held from before its launch, or a pass of it ran (famMiscFillRefusal).
func (l *famMiscWriterLog) started(t *testing.T, s *identifierRoleStack, build string) {
	t.Helper()
	var output strings.Builder
	for _, process := range append(slices.Clone(s.relaunched), s.Process) {
		output.WriteString(process.Output.String())
	}
	if err := famMiscFillRefusal(s.Role, s.fillHeld(), output.String()); err != nil {
		t.Fatalf("mixed-build: %v", err)
	}
	l.record(s.DatabaseURL, famMiscWriterWindow{build: build, step: famMiscSignInStep + s.Role, xacts: s.setupXacts, time: s.setupTime})
}

// famMiscFillRefusal is why role, a mixed-build stack whose processes logged output, may not begin
// its set-up, given whether its database's duty holder holds the display tree fill (held): a fill
// no hold kept from running since before the launch, or a pass of it that ran, leaves display trees
// on one side that the other lacks by the hour alone (identifierFillDuty). It answers nil where
// neither holds.
func famMiscFillRefusal(role string, held bool, output string) error {
	if !held {
		return fmt.Errorf("stack %s serves a database whose display tree fill (lease %s) no hold keeps from running since before its launch", role, identifierFillDuty)
	}
	return identifierFillPassRefusal(role, output)
}

// setUp records s's start (started) and creates project there, with its revision row and event,
// recording that window too as build's set-up, so a row either wrote is classed by its writer.
func (l *famMiscWriterLog) setUp(t *testing.T, s *identifierRoleStack, build, project string) {
	t.Helper()
	l.started(t, s, build)
	l.wrote(t, "mixed-build set-up of project "+project, s, famMiscWriterWindow{build: build, step: "set-up of project " + project}, func() {
		famKeyedCreateProject(t, s, project)
	})
}

// famMiscReadTermTotals is identifierReadTermTotals on s's database as a step begins, failing the
// case where it cannot be read.
func famMiscReadTermTotals(t *testing.T, label string, s *identifierRoleStack) map[string]bool {
	t.Helper()
	totals, err := identifierReadTermTotals(context.Background(), s.Pool)
	if err != nil {
		t.Fatalf("%s: read %s's database as the step begins: %v", label, s.Role, err)
	}
	return totals
}

// famMiscDocUpdate is a doc_updates row a continuation wait's window wrote, with its image: the
// document, its version, whether it changed the content, and its update's size and digest.
type famMiscDocUpdate struct {
	artifact, xmin string
	version        int64
	changed        bool
	bytes          int
	sha256         string
}

// famMiscUnsettledDocUpdates is each row of rows whose document had no settlement pending while
// the wait read (settling): the live-edit settlement settles only a document marked pending
// (doc_settlements_pending), so it cannot have written that row.
func famMiscUnsettledDocUpdates(rows []famMiscDocUpdate, settling map[string]bool) []famMiscDocUpdate {
	var unsettled []famMiscDocUpdate
	for _, row := range rows {
		if !settling[row.artifact] {
			unsettled = append(unsettled, row)
		}
	}
	return unsettled
}

// recordClosed records w, a step whose window ran from w.xacts.Before to w.xacts.After as the
// step returned, on s's database, closing its window once the work the step started has committed
// (awaitContinuations). The request's capture waited for earlier checks as it readied, and read
// terms, the writer window's mark, while it held the sweep; its own release named and settled each
// deferred write inside the capture, and the writer window names, through errorf, each in the tail
// after it (famMiscNameDeferredWrites). A mark not read, or not readable, fails the case.
func (l *famMiscWriterLog) recordClosed(t *testing.T, label string, s *identifierRoleStack, w famMiscWriterWindow, totals map[string]bool, terms *identifierWriterTerms, errorf func(string, ...any)) {
	t.Helper()
	if !terms.taken || terms.err != nil {
		t.Fatalf("%s: the writer window's mark of the deferred related checks, read while its capture held the sweep: read=%t, %v", label, terms.taken, terms.err)
	}
	w.own = w.xacts
	if err := famMiscNameDeferredWrites(terms.mark, errorf, label, func() {
		w.xacts.After, w.time.End = l.awaitContinuations(t, label, s, w.name(), w.own, totals, w.time.Start)
	}); err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	l.record(s.DatabaseURL, w)
}

// TestFamMiscStartRefusesAFillNotHeldOrRun holds a mixed-build stack's start check
// (famMiscFillRefusal) to its two failures, and a stop on a database that holds the fill
// (identifierRoleStack.stop) to the second: a stack whose fill is held and whose fill ticks were
// skipped, beside another lease's pass, passes; a fill no hold keeps from running fails naming the
// stack; a fill pass its process logged as run fails naming the stack and the line; and a stack that
// stops on a database that holds the fill fails where its process, or one it relaunched from,
// logged such a pass, and not on a database no family marked.
func TestFamMiscStartRefusesAFillNotHeldOrRun(t *testing.T) {
	t.Parallel()
	const (
		ran     = `time=2026-12-22T12:00:04.909Z level=INFO msg="dispatch duty: leased pass ran" lease=text-tree-fill due=2026-12-22T12:00:03.361053297Z period=2026-12-22T12:00:00Z`
		skipped = `time=2026-12-22T12:00:04.002Z level=INFO msg="dispatch duty: leased pass skipped" lease=text-tree-fill`
		other   = `time=2026-12-22T12:00:04.002Z level=INFO msg="dispatch duty: leased pass ran" lease=block-index due=2026-12-22T12:00:03.5Z period=2026-12-22T12:00:00Z`
	)
	if err := famMiscFillRefusal("B-mixed-plain-own", true, skipped+"\n"+other+"\n"); err != nil {
		t.Fatalf("a held fill whose ticks were skipped, beside another lease's pass, must pass: %v", err)
	}
	err := famMiscFillRefusal("B-mixed-plain-own", false, skipped+"\n")
	if err == nil || !strings.Contains(err.Error(), "stack B-mixed-plain-own serves a database whose display tree fill (lease text-tree-fill) no hold keeps from running") {
		t.Fatalf("a fill not held must fail naming the stack: %v", err)
	}
	t.Logf("must-fail control a fill not held: %v", err)
	err = famMiscFillRefusal("B-mixed-plain-own", true, skipped+"\n"+ran+"\n")
	if err == nil || !strings.Contains(err.Error(), "stack B-mixed-plain-own ran a display tree fill pass on a database that holds the fill: "+ran) {
		t.Fatalf("a fill pass that ran must fail naming the stack and the line: %v", err)
	}
	t.Logf("must-fail control a fill pass that ran: %v", err)
	rig := &identifierSharedRig{}
	rig.holdFillOn("postgres://control/held")
	stopped := func(database string, process *dispatchProcess, relaunched ...*dispatchProcess) int {
		stack := &identifierRoleStack{Role: "H-upgraded", Input: identifierRoleInput{Role: "B"}, Rig: rig, DatabaseURL: database, Process: process, relaunched: relaunched}
		return identifierRunSoftly(t, func(tb testing.TB) { stack.stop(tb) })
	}
	if failures := stopped("postgres://control/held", identifierExitedProcess(skipped, ran)); failures != 1 {
		t.Fatalf("a stop on a database that holds the fill must fail once on its fill pass: failures=%d", failures)
	}
	if failures := stopped("postgres://control/held", identifierExitedProcess(skipped), identifierExitedProcess(ran)); failures != 1 {
		t.Fatalf("a stop on a database that holds the fill must fail once on a fill pass of a process it relaunched from: failures=%d", failures)
	}
	if failures := stopped("postgres://control/unmarked", identifierExitedProcess(skipped, ran)); failures != 0 {
		t.Fatalf("a stop on a database no family marked must not judge its fill: failures=%d", failures)
	}
	t.Logf("must-fail control a fill pass on a held database at the stop, in its process and in one it relaunched from")
}

// TestIdentifierUpgradedDatabaseHoldsTheFillInEveryRun holds the helper that marks the upgraded
// database (holdUpgradedFill) to every run: called in a run that holds no mixed-build family it still
// marks the upgraded database, and in one that took B-own's copy it marks the copy too.
func TestIdentifierUpgradedDatabaseHoldsTheFillInEveryRun(t *testing.T) {
	t.Parallel()
	h := &identifierRefusalsHarness{Rig: &identifierSharedRig{}, UpgradedDB: "postgres://control/upgraded"}
	h.holdUpgradedFill()
	if !h.Rig.holdsFill(h.UpgradedDB) || h.Rig.holdsFill("") {
		t.Fatalf("a run without the mixed-build family must still hold the fill on the upgraded database, and on no copy it did not take: %v", h.Rig.fillHeld)
	}
	h = &identifierRefusalsHarness{Rig: &identifierSharedRig{}, UpgradedDB: "postgres://control/upgraded", upgradedReference: "postgres://control/upgraded_ref"}
	h.holdUpgradedFill()
	if !h.Rig.holdsFill(h.UpgradedDB) || !h.Rig.holdsFill(h.upgradedReference) {
		t.Fatalf("a run that took B-own's copy must hold the fill on the upgraded database and the copy: %v", h.Rig.fillHeld)
	}
	t.Logf("must-fail control the upgraded database's mark in a run without mixed-build: %v", h.Rig.fillHeld)
}

// TestFamMiscDeferredWindowWaitsMarksAndNames holds a mixed-build writer window
// (famMiscDeferredWindow) on a real database: it first waits out an earlier check that started a
// refresh, and inside another window's hold it does not wait; a deferred check's refresh that
// writes inside the window fails the case naming the check, and a write of a project nothing
// deferred does not.
func TestFamMiscDeferredWindowWaitsMarksAndNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Empty(t)
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		t.Fatalf("open the window's database: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `
		create table related_checks (project_key text not null, created_at timestamptz not null, reason text, terms text[], total_ms integer);
		create table search_term_totals (project_key text primary key, refreshed_at timestamptz not null default now());
		insert into related_checks values ('IDWS', now(), null, '{lexeme}', 1)`); err != nil {
		t.Fatalf("seed the related checks: %v", err)
	}
	registration := `time=` + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano) + ` level=INFO msg="dispatch: registered this server process" instance=control` + "\n"
	stack := &identifierRoleStack{Role: "B", Input: identifierRoleInput{Role: "B", DispatchCommit: identifierStoreTestBuild}, Pool: pool, DatabaseURL: database, servingOutput: func(text string) (string, error) {
		if strings.Contains(registration, text) {
			return registration, nil
		}
		return "", nil
	}}
	set, err := identifierDeferredOn(database)
	if err != nil {
		t.Fatal(err)
	}
	set.add([]identifierRelatedCheck{{project: "IDWU", reason: "timeout"}}, "control/earlier", "earlier window")
	commit := func(after time.Duration, project string) chan error {
		committed := make(chan error, 1)
		time.AfterFunc(after, func() {
			_, err := pool.Exec(ctx, `insert into search_term_totals (project_key) values ($1)`, project)
			committed <- err
		})
		return committed
	}
	var named []string
	errorf := func(format string, args ...any) { named = append(named, fmt.Sprintf(format, args...)) }
	committed := commit(300*time.Millisecond, "IDWS")
	began := time.Now()
	err = famMiscDeferredWindow(stack, t.Name(), t.Logf, errorf, "writer window", func() {
		if _, err := pool.Exec(ctx, `insert into search_term_totals (project_key) values ('IDWU'), ('IDWN')`); err != nil {
			t.Fatalf("write the totals rows inside the window: %v", err)
		}
	})
	held := time.Since(began)
	if err := <-committed; err != nil {
		t.Fatalf("commit the earlier check's totals row: %v", err)
	}
	if err != nil || held < 250*time.Millisecond || len(named) != 1 || !strings.Contains(named[0], `writer window: a term-statistics refresh of project IDWU wrote its totals row inside the window "writer window"`) {
		t.Fatalf("a writer window must wait out an earlier started check, then name the deferred check's write inside it and no other: held=%s named=%q, %v", held, named, err)
	}
	t.Logf("must-fail control a deferred write in a writer window: %s", named[0])
	if _, err := pool.Exec(ctx, `insert into related_checks values ('IDWT', now(), null, '{lexeme}', 1)`); err != nil {
		t.Fatalf("seed a started check: %v", err)
	}
	committed = commit(2*time.Second, "IDWT")
	hold, err := identifierTakeSweepHold(t, database, "outer window")
	if err != nil || hold == nil {
		t.Fatalf("take the outer window's hold: hold=%v, %v", hold, err)
	}
	began = time.Now()
	err = famMiscDeferredWindow(stack, t.Name(), t.Logf, errorf, "nested writer window", func() {})
	held = time.Since(began)
	if releaseErr := identifierSweepHolds.release(hold); releaseErr != nil {
		t.Errorf("release the outer window's hold: %v", releaseErr)
	}
	if err := <-committed; err != nil {
		t.Fatalf("commit the started check's totals row: %v", err)
	}
	if err != nil || held > time.Second {
		t.Fatalf("a writer window inside another window's hold must not wait for earlier checks: held=%s, %v", held, err)
	}
}

// TestFamMiscWriterLogWaitsAndNamesThroughTheCapturesMark holds the writer log's two window kinds
// on a database every migration made: a builder's window (wrote) first waits out an earlier check
// that started a refresh; and a request's window (recordClosed) names, from the mark its capture
// read while it held the sweep, a deferred check's write in the tail after the capture's release,
// and not one inside the capture, which that release named and settled.
func TestFamMiscWriterLogWaitsAndNamesThroughTheCapturesMark(t *testing.T) {
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	url := database.Pool.Config().ConnString()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FWWS', 'Started', 'bob'), ('FWWP', 'Gap', 'bob'), ('FWWQ', 'Inside', 'bob');
		insert into issues (key, project_key, number, title, created_by, rank) values ('FWWS-1', 'FWWS', 1, 'Started', '{"kind":"user","id":"bob"}', 'U');
		delete from search_items_queue; delete from search_coverage_deltas;
		insert into related_checks (project_key, source_kind, source_issue_key, actor_kind, actor_id, outcome, search, total_ms)
			values ('FWWS', 'issue', 'FWWS-1', 'user', 'bob', 'found', 'meaning_and_keywords', 1)`); err != nil {
		t.Fatal(err)
	}
	identifierDrainKeptCounts(ctx, t, database)
	registration := `time=` + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano) + ` level=INFO msg="dispatch: registered this server process" instance=control` + "\n"
	stack := &identifierRoleStack{Role: "B", Input: identifierRoleInput{Role: "B", DispatchCommit: identifierStoreTestBuild}, Pool: pool, DatabaseURL: url, servingOutput: func(text string) (string, error) {
		if strings.Contains(registration, text) {
			return registration, nil
		}
		return "", nil
	}}
	totalsRow := func(project string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into search_term_totals (project_key, items, refreshed_at) values ($1, 1, now())`, project); err != nil {
			t.Fatalf("write the totals row of %s: %v", project, err)
		}
	}
	committed := make(chan struct{})
	time.AfterFunc(300*time.Millisecond, func() {
		defer close(committed)
		if _, err := pool.Exec(ctx, `insert into search_term_totals (project_key, items, refreshed_at) values ('FWWS', 1, now())`); err != nil {
			t.Errorf("commit the earlier check's totals row: %v", err)
		}
	})
	l := &famMiscWriterLog{}
	began := time.Now()
	l.wrote(t, "control builder", stack, famMiscWriterWindow{build: "B", entry: "control", step: "builder"}, func() {})
	held := time.Since(began)
	<-committed
	if held < 250*time.Millisecond {
		t.Fatalf("a builder's writer window must first wait out an earlier check that started a refresh: held=%s", held)
	}
	t.Logf("must-fail control a builder's window waited %s for an earlier check", held)
	set, err := identifierDeferredOn(url)
	if err != nil {
		t.Fatal(err)
	}
	set.add([]identifierRelatedCheck{{project: "FWWP", reason: "cancelled"}, {project: "FWWQ", reason: "timeout"}}, "control/earlier", "earlier window")
	totals := famMiscReadTermTotals(t, "control request", stack)
	hold, err := identifierTakeSweepHold(t, url, "control capture")
	if err != nil || hold == nil {
		t.Fatalf("take the capture's hold: hold=%v, %v", hold, err)
	}
	terms := &identifierWriterTerms{label: "control request"}
	terms.read(url)
	opened, err := identifierReadXact(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	totalsRow("FWWQ")
	if err := identifierSweepHolds.release(hold); err == nil || !strings.Contains(err.Error(), "project FWWQ") {
		t.Fatalf("the capture's release must name the deferred write inside the capture: %v", err)
	}
	returned, err := identifierReadXact(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	totalsRow("FWWP")
	var named []string
	errorf := func(format string, args ...any) { named = append(named, fmt.Sprintf(format, args...)) }
	l.recordClosed(t, "control request", stack, famMiscWriterWindow{build: "H", entry: "control", step: "request", xacts: identifierXactWindow{Before: opened, After: returned}, time: identifierTimeWindow{Start: time.Now()}}, totals, terms, errorf)
	if len(named) != 1 || !strings.Contains(named[0], `control request: a term-statistics refresh of project FWWP wrote its totals row inside the window "control request"`) {
		t.Fatalf("a request's writer window must name, from its capture's mark, the deferred write in its tail and not the one its capture's release named: %q", named)
	}
	t.Logf("must-fail control a deferred write after the capture's release: %s", named[0])
}

// awaitContinuations waits, once a step on s's database has returned (window, its transactions up
// to then), until the background work the step started has committed, and answers the snapshot
// the step's window closes at and the time it was taken. It is the closing settle a request's
// window runs (quiesceResult, with the work stepWork reads of the step's window), so the step's
// window holds every kind of work a request's does; work still owed past its bound fails the case
// naming the step and the work.
//
// Each doc_updates row the wait's own window wrote is logged with its image on a
// "continuation-doc-update:" line, and one whose document had no settlement pending while the
// wait read fails the case naming it (famMiscUnsettledDocUpdates). The wait logs, on one
// "continuation-wait:" line, the step, each kind of work it waited for with how long, and the
// whole wait.
func (l *famMiscWriterLog) awaitContinuations(t *testing.T, label string, s *identifierRoleStack, step string, window identifierXactWindow, totals map[string]bool, since time.Time) (string, time.Time) {
	t.Helper()
	ctx := context.Background()
	began := time.Now()
	work, owed, err := s.stepWork(ctx, window, totals, since)
	if err != nil {
		t.Fatalf("%s: the work %s started on %s's database: %v", label, step, s.Role, err)
	}
	work.settling = map[string]bool{}
	waits := identifierSettleWaits{}
	if err := s.quiesceResult(ctx, label, true, 0, waits, nil, false, work); err != nil {
		t.Fatalf("%s: the work %s started on %s's database has not committed: %v", label, step, s.Role, err)
	}
	after, err := identifierReadXact(ctx, s.Pool)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	closed := time.Now()
	t.Logf("continuation-wait: role=%s step=%q waited=%s waits=[%s] refreshes=%d label=%q", s.Role, step, closed.Sub(began).Round(time.Millisecond), waits, len(owed), label)
	settling := work.settling
	rows := l.docUpdatesIn(t, label, s, identifierXactWindow{Before: window.After, After: after})
	for _, row := range rows {
		t.Logf("continuation-doc-update: role=%s step=%q artifact=%s version=%d content_changed=%t bytes=%d sha256=%s xmin=%s pending=%t",
			s.Role, step, row.artifact, row.version, row.changed, row.bytes, row.sha256, row.xmin, settling[row.artifact])
	}
	if unsettled := famMiscUnsettledDocUpdates(rows, settling); len(unsettled) > 0 {
		t.Fatalf("%s: the continuation wait of %s on %s's database took doc_updates rows the live-edit settlement cannot have written, their documents never pending while it read: %+v", label, step, s.Role, unsettled)
	}
	return after, closed
}

// docUpdatesIn is each doc_updates row of s's database whose xmin window ran, with its image.
func (l *famMiscWriterLog) docUpdatesIn(t *testing.T, label string, s *identifierRoleStack, window identifierXactWindow) []famMiscDocUpdate {
	t.Helper()
	before, _, ok := window.bounds()
	if !ok {
		t.Fatalf("%s: the continuation wait's window on %s's database is unread: %+v", label, s.Role, window)
	}
	rows, err := s.Pool.Query(context.Background(), `select artifact_id::text, version, content_changed, octet_length("update"), encode(sha256("update"), 'hex'), xmin::text
		from doc_updates where xmin::text::bigint >= $1`, int64(before.xmin&0xffffffff))
	if err != nil {
		t.Fatalf("%s: read %s's doc_updates: %v", label, s.Role, err)
	}
	var out []famMiscDocUpdate
	for rows.Next() {
		var row famMiscDocUpdate
		if err := rows.Scan(&row.artifact, &row.version, &row.changed, &row.bytes, &row.sha256, &row.xmin); err != nil {
			t.Fatalf("%s: read %s's doc_updates: %v", label, s.Role, err)
		}
		if x, err := strconv.ParseUint(row.xmin, 10, 64); err == nil && window.xid32Own(x, false) {
			out = append(out, row)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: read %s's doc_updates: %v", label, s.Role, err)
	}
	return out
}

// famMiscSeeded is the request W built for both of a group entry's databases, with the window of
// W's build, whose rows the copy holds under the same xmins.
type famMiscSeeded struct {
	req    identifierBuiltRequest
	window identifierXactWindow
}

// idRefRefusedOnBaseControlEnv names, comma-separated, the mixed-build entries whose refused
// request a development run sends to B in place of H, on the database the two serve: B stores the
// row H must not, so the refusal's no-effect checks must fail on it.
const idRefRefusedOnBaseControlEnv = "IDENTIFIER_REFUSALS_REFUSED_ON_B_CONTROL"

// famMiscRefusedOnBaseControls reads idRefRefusedOnBaseControlEnv, which only a run under a
// development selector takes, since a proof run must send every refused request to H.
func famMiscRefusedOnBaseControls(t *testing.T, h *identifierRefusalsHarness) map[string]bool {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv(idRefRefusedOnBaseControlEnv))
	if raw == "" {
		return nil
	}
	if h.Inputs.DevSelector == "" {
		t.Fatalf("%s=%q needs a development selector (%s): a proof run sends every refused request to H", idRefRefusedOnBaseControlEnv, raw, idRefDevSelectorEnv)
	}
	controls := map[string]bool{}
	for id := range strings.SplitSeq(raw, ",") {
		id = strings.TrimSpace(id)
		if _, ok := h.ByID[id]; !ok {
			t.Fatalf("%s names %q, which is no inventory entry", idRefRefusedOnBaseControlEnv, id)
		}
		controls[id] = true
	}
	return controls
}

// runEntry judges entry's control form on head and on base, which serve one database: H must
// refuse it before its key claim with no effect, and B must answer it as the warning build does,
// and as B answers it on own, the copy of that database taken before H booted on it, which only B
// migrated (compareWithOwn). seeded is the request all three are sent, for an entry whose builder
// can seed its state on a database once only, which W did before the copy; otherwise each build's
// request is built on its own stack, base's and own's with one seq, and H's in a project of its own
// (fieldRowOwnProject) so the rows H's builder seeds never meet B's on the database they share.
func (m famMiscMixed) runEntry(t *testing.T, entry identifierInventoryEntry, head, base, own famMiscBuild, seeded *famMiscSeeded) {
	reg, ok := m.builders[entry.ID]
	if !ok {
		t.Fatalf("no registered builder for mixed-build refuses entry %s (%s %s field=%s branch=%s)",
			entry.ID, entry.Method, entry.Pattern, entry.Field, entry.Branch)
	}
	controlForm := famKeyedControlForm(entry)
	if err := famMiscRunningAgain(map[string]int{head.stack.Role: head.stack.Process.Cmd.Process.Pid}); err != nil {
		t.Fatalf("mixed-build/%s/head: H's process must run before its step: %v", entry.ID, err)
	}
	if controlForm == "" || !slices.Contains(reg.Forms, controlForm) {
		t.Fatalf("builder for %s does not register control form %q (registered=%v)", entry.ID, controlForm, reg.Forms)
	}
	identifierInventoryNoWToB(t, "W cannot boot on the database H migrated; B's answer there, beside H, is compared with B's on a copy of that database taken before H booted, which only B migrated (b-on-h-database)")
	sites := m.census.sitesOf(t, entry.Method, entry.Pattern)
	readTables := identifierWithTables(identifierWithTables(famMiscSiteTables(sites), famMiscViewerTables), famMiscCountStateTables)

	// Snapshot H before B writes, so B's intentional write stays outside H's no-effect boundary.
	seq := m.h.caseCounter.Add(1)
	var hReq identifierBuiltRequest
	if seeded != nil {
		hReq = seeded.req
	} else {
		release := fieldRowOwnProject(seq)
		m.writers.wrote(t, "mixed-build/"+entry.ID+"/head seed", head.stack, famMiscWriterWindow{build: "H", entry: entry.ID, step: "builder"}, func() {
			hReq = reg.Builder(t, &identifierCaseEnv{Stack: head.stack, Project: head.project, Form: controlForm, Seq: seq}, entry, controlForm)
		})
		release()
	}
	hReq.UserAgent = m.h.nextUserAgent("mixed-h-" + entry.ID)
	if entry.Keyed {
		hReq.IdempotencyKey = fmt.Sprintf("fam-mixed-h-%s-%d", entry.ID, seq)
	}
	target := head
	if m.refusedOnBase[entry.ID] {
		t.Logf("mixed-build/%s/head: control: the refused request goes to B, so its no-effect checks must fail", entry.ID)
		target = base
	}
	hContinues := famMiscReadTermTotals(t, "mixed-build/"+entry.ID+"/head", target.stack)
	hReq.writerTerms = &identifierWriterTerms{label: "mixed-build/" + entry.ID + "/head"}
	hAns, hLogs, before, after, hWindow := famMiscSendSettled(t, m.settler, target, "mixed-build/"+entry.ID+"/head", hReq)
	m.windows.record(target.stack.DatabaseURL, hWindow, target.serving()...)
	m.writers.recordClosed(t, "mixed-build/"+entry.ID+"/head", target.stack, famMiscWriterWindow{build: target.name, entry: entry.ID, step: "request",
		xacts: identifierXactWindow{Before: before.XactEnd, After: after.XactStart}, time: hWindow}, hContinues, hReq.writerTerms, t.Errorf)
	hWant := identifierExpectedHeadRefusalOn(t, target.stack, hReq, entry.Method, entry.Pattern, entry.Branch, hReq.Path, entry.Status, entry.Code, entry.Field)
	famKeyedAssertHeadRefusal(t, "mixed-build/"+entry.ID+"/head", hWant, hReq, hReq.SideTokens, hAns, hWindow, hLogs)
	assertEffectSnapshotEqual(t, "mixed-build/"+entry.ID+"/head", before, after)

	// A seeded request's state is as W wrote it after H's refusal, so B is sent the same request.
	var bReq identifierBuiltRequest
	var bSeq int64
	var seeds [2]identifierXactWindow
	var tokenUses [2]famMiscTokenUse
	if seeded != nil {
		bReq = seeded.req
		seeds = [2]identifierXactWindow{seeded.window, seeded.window}
	} else {
		bSeq = m.h.caseCounter.Add(1)
		bReq, seeds[1], tokenUses[1] = m.buildIn(t, "mixed-build/"+entry.ID+"/base seed", base, entry.ID, func() identifierBuiltRequest {
			return reg.Builder(t, &identifierCaseEnv{Stack: base.stack, Project: base.project, Form: controlForm, Seq: bSeq}, entry, controlForm)
		})
	}
	bReq.UserAgent = m.h.nextUserAgent("mixed-b-" + entry.ID)
	bReq.ReadTables = identifierWithTables(bReq.ReadTables, readTables)
	bReq.inventoryEffects = &identifierRequestEffectDelta{}
	var sharedPrior identifierEffectSnapshot
	bReq.priorState = &sharedPrior
	m.blockIndexPasses(t, "mixed-build/"+entry.ID+"/base", base, entry.ID)
	m.settler.settle(t, "mixed-build/"+entry.ID+"/base", base.stack, famKeyedBuiltAuthorization(base.stack, bReq), bReq.ExtraTables, base.beside...)
	if base.holdsOutbox {
		famMiscRequireOutboxHold(t, "mixed-build/"+entry.ID+"/base", base.stack)
	}
	bContinues := famMiscReadTermTotals(t, "mixed-build/"+entry.ID+"/base", base.stack)
	bReq.writerTerms = &identifierWriterTerms{label: "mixed-build/" + entry.ID + "/base"}
	bAns, _, bWindow, bRawLogs, bClocks := base.stack.sendBuiltWitnessed(t, bReq)
	m.windows.record(base.stack.DatabaseURL, bReq.inventoryEffects.Window, base.serving()...)
	m.writers.recordClosed(t, "mixed-build/"+entry.ID+"/base", base.stack, famMiscWriterWindow{build: "B", entry: entry.ID, step: "request",
		xacts: bReq.inventoryEffects.Transactions, time: bReq.inventoryEffects.Window}, bContinues, bReq.writerTerms, t.Errorf)
	bPaired := base.stack.sendPairedGETWitnessed(t, "B "+entry.ID, bReq, bAns, bWindow, bClocks)
	if bAns.status != entry.Control.WarningStatus {
		t.Errorf("mixed-build/%s/base: status=%d (code=%q), want warning status %d", entry.ID, bAns.status, bAns.code(), entry.Control.WarningStatus)
	}
	identifierCheckBaseLinkBeforeHandler(t, "mixed-build/"+entry.ID+"/base", hWant, bAns)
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
	// The broker is the rig's, which every stack shares, so own's request is built only once B's
	// answer and effects are in: the build's broker traffic stays outside B's capture.
	var ownReq identifierBuiltRequest
	if seeded != nil {
		ownReq = seeded.req
	} else {
		ownReq, seeds[0], tokenUses[0] = m.buildIn(t, "mixed-build/"+entry.ID+"/base-own seed", own, entry.ID, func() identifierBuiltRequest {
			return reg.Builder(t, &identifierCaseEnv{Stack: own.stack, Project: own.project, Form: controlForm, Seq: bSeq}, entry, controlForm)
		})
	}
	ownReq.ReadTables = identifierWithTables(ownReq.ReadTables, readTables)
	servedFrom := head.stack.startXact
	if base.startedFirst {
		servedFrom = base.stack.startXact
	}
	m.compareWithOwn(t, entry, own, base, servedFrom, ownReq, bReq, famMiscSent{bAns, bWindow, bClocks, bPaired}, sharedPrior, sites, seeds, tokenUses)
}

// buildIn runs build, B's builder's call on b for entry, once every process serving b's database has
// settled, and answers what it built with the window of transactions it ran in until it returned,
// whose rows are the request's seed there (famMiscSelectPriorRows), and what its stamps of its
// tokens' use are judged on (famMiscTokenUseOf); the window's span, to its close after the work the
// builder started, joins m's window log, and the window joins m's writer log as B's builder of
// entry (wrote).
func (m famMiscMixed) buildIn(t *testing.T, label string, b famMiscBuild, entry string, build func() identifierBuiltRequest) (identifierBuiltRequest, identifierXactWindow, famMiscTokenUse) {
	t.Helper()
	for _, s := range b.serving() {
		s.quiesce(t, label)
	}
	var req identifierBuiltRequest
	var tokens famMiscTokenUse
	w := m.writers.wrote(t, label, b.stack, famMiscWriterWindow{build: "B", entry: entry, step: "builder"}, func() {
		tokens = famMiscTokenUseOf(t, label, b.stack, func() { req = build() })
	})
	tokens.step = w.name()
	m.windows.record(b.stack.DatabaseURL, w.time, b.serving()...)
	return req, w.own, tokens
}

// famMiscBlockIndexOwedSQL counts what the block-index reconciliation
// (docs.RunBlockIndexReconciliation) owes on a database, as its tick counts its backlog
// (docs/block_index.go:456-467 at B ccd91893): the documents owed a block index
// (refs.OwedBlockIndexDebts, which binds the marking rule as $1), the rows of block_grammar_owed
// and of refs_grammar_owed, and the comments, messages and asks whose blocks are owed an index;
// and the owners owed their windows, each as the window arm lists them: a document marked so that
// holds a version, a block or a retirement (documentsOwedWindowsQuery, refs/blocks.go:1516-1527 at
// B), and a comment, message or ask marked so that holds a body digest or a placed block
// (itemsOwedWindowsQuery, refs/item_blocks.go:1750-1763 at B). Of the documents it lists apart, as
// their ids, those the window arm cannot window (famMiscUnwindowableDocuments).
var famMiscBlockIndexOwedSQL = `select
	(select count(*) from (` + refs.OwedBlockIndexDebts + `) owed),
	(select count(*) from block_grammar_owed),
	(select count(*) from refs_grammar_owed),
	(select count(*) from comment_block_state where owed_at is not null) +
	(select count(*) from message_block_state where owed_at is not null) +
	(select count(*) from ask_block_state where owed_at is not null),
	(select count(*) from document_block_versions v where v.windows_owed_at is not null
		and (v.version is not null or exists (select from document_blocks b where b.artifact_id = v.artifact_id)
			or exists (select from artifact_retirements r where r.artifact_id = v.artifact_id))),
	(select count(*) from comment_block_state s where s.windows_owed_at is not null
		and (s.body_sha256 is not null or exists (select from comment_blocks b where b.comment_id = s.comment_id and b.position is not null))) +
	(select count(*) from message_block_state s where s.windows_owed_at is not null
		and (s.body_sha256 is not null or exists (select from message_blocks b where b.message_id = s.message_id and b.position is not null))) +
	(select count(*) from ask_block_state s where s.windows_owed_at is not null
		and (s.body_sha256 is not null or exists (select from ask_blocks b where b.ask_id = s.ask_id and b.position is not null))),
	(select coalesce(array_agg(v.artifact_id::text order by v.artifact_id), '{}') from ` + famMiscUnwindowableDocuments + `)`

// famMiscUnwindowableDocuments is the rows, as a FROM item v, of the documents the window arm
// lists and leaves owed on every pass: windowDocument answers false and writes nothing where the
// document holds no version with markdown (latestDocumentText and its no-row answer,
// docs/block_index.go:619-623 and :716-721 at B ccd91893), once the retired path has
// settled a retired document holding neither an indexed version nor a block
// (SettleUnindexedDocumentWindows, refs/blocks.go:1275-1286 at B), so such a document holds one of
// them.
const famMiscUnwindowableDocuments = `document_block_versions v where v.windows_owed_at is not null
	and (v.version is not null or exists (select from document_blocks b where b.artifact_id = v.artifact_id))
	and not exists (select from artifact_versions a where a.artifact_id = v.artifact_id and a.markdown is not null)`

// famMiscBlockIndexDebt is what the block-index reconciliation owes on a database, by its arm
// (famMiscBlockIndexOwedSQL): documentWindows and itemWindows are the owners its window arm windows,
// and unwindowable the documents it lists and cannot window (famMiscUnwindowableDocuments), which
// no pass settles and so owe nothing a pass can pay.
type famMiscBlockIndexDebt struct {
	documents, items, texts, itemBlocks, documentWindows, itemWindows int64
	unwindowable                                                      []string
}

// String names each debt a pass can pay with its count, "" where nothing is owed.
func (d famMiscBlockIndexDebt) String() string {
	var owed []string
	for _, debt := range []struct {
		name  string
		count int64
	}{{"documents owed a block index", d.documents}, {"block_grammar_owed rows", d.items}, {"refs_grammar_owed rows", d.texts},
		{"comments, messages and asks owed their blocks' index", d.itemBlocks}, {"documents owed their windows", d.documentWindows},
		{"comments, messages and asks owed their windows", d.itemWindows}} {
		if debt.count > 0 {
			owed = append(owed, fmt.Sprintf("%s: %d", debt.name, debt.count))
		}
	}
	return strings.Join(owed, "; ")
}

// passes is the most passes of the block-index reconciliation that settle d with nothing new
// owed. Each arm reads one batch a pass: 20 owed documents (blockIndexDocumentBatch,
// docs/block_index.go:38 at B ccd91893), 200 owed items, texts and item blocks each
// (blockIndexItemBatch, :39), and 200 owners owed their windows (blockIndexWindowBatch, :40), of
// which the documents take at most blockIndexDocumentBatch and the comments, messages and asks the
// rest (windowOwners, :499-521 at B), so at least 180. The documents the
// window arm cannot window take their place in its listing too. The documents and window arms read
// after keyset cursors the process keeps from pass to pass and start again from the first row once
// a listing is not full (windowDrift, docs/block_index.go:554-593 at B), so the first pass can stand
// past an owed row and one more reaches it; and a document a pass indexes is owed its windows by
// the next one.
func (d famMiscBlockIndexDebt) passes() int {
	batches := func(n, batch int64) int { return int((n + batch - 1) / batch) }
	return batches(d.documents, 20) + batches(max(d.items, d.texts, d.itemBlocks), 200) +
		batches(d.documentWindows+int64(len(d.unwindowable)), 20) + batches(d.itemWindows, 180) + 2
}

// famMiscBlockIndexOwed reads what the block-index reconciliation owes on pool's database.
func famMiscBlockIndexOwed(ctx context.Context, pool *pgxpool.Pool) (famMiscBlockIndexDebt, error) {
	var d famMiscBlockIndexDebt
	var listed int64
	if err := pool.QueryRow(ctx, famMiscBlockIndexOwedSQL, refs.BlockIndexMarkingRule).Scan(&d.documents, &d.items, &d.texts, &d.itemBlocks, &listed, &d.itemWindows, &d.unwindowable); err != nil {
		return famMiscBlockIndexDebt{}, fmt.Errorf("read what the block index owes: %w", err)
	}
	d.documentWindows = listed - int64(len(d.unwindowable))
	return d, nil
}

// famMiscProcessState is the state /proc/<pid>/stat gives pid's process, "T" where it is stopped.
func famMiscProcessState(pid int) (string, error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) == 0 {
		return "", fmt.Errorf("no state in /proc/%d/stat", pid)
	}
	return fields[0], nil
}

// famMiscHeldOut names each process of procs, by role, that is not stopped
// (famMiscProcessState), and is nil where every one is.
func famMiscHeldOut(procs map[string]int) error {
	var running []string
	for _, role := range slices.Sorted(maps.Keys(procs)) {
		if state, err := famMiscProcessState(procs[role]); err != nil || state != "T" {
			running = append(running, fmt.Sprintf("%s (pid %d, state %s)", role, procs[role], cmp.Or(state, fmt.Sprint(err))))
		}
	}
	if len(running) > 0 {
		return fmt.Errorf("not held out of the block-index pass: %s", strings.Join(running, ", "))
	}
	return nil
}

// famMiscRunningAgain names each process of procs, by role, that is still stopped or whose state
// cannot be read, and is nil where every one runs.
func famMiscRunningAgain(procs map[string]int) error {
	var stopped []string
	for _, role := range slices.Sorted(maps.Keys(procs)) {
		if state, err := famMiscProcessState(procs[role]); err != nil || state == "T" {
			stopped = append(stopped, fmt.Sprintf("%s (pid %d, state %s)", role, procs[role], cmp.Or(state, fmt.Sprint(err))))
		}
	}
	if len(stopped) > 0 {
		return fmt.Errorf("left stopped after the block-index pass: %s", strings.Join(stopped, ", "))
	}
	return nil
}

// famMiscProcessPorts is the local ports of pid's TCP sockets: each socket among its open files
// (/proc/<pid>/fd), found by its inode in its network namespace's TCP tables (/proc/<pid>/net/tcp
// and tcp6), so a database backend whose client_port is one of them is pid's.
func famMiscProcessPorts(pid int) (map[int]bool, error) {
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	fds, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	inodes := map[string]bool{}
	for _, fd := range fds {
		// A file closed between the listing and this read is no socket of pid's.
		link, err := os.Readlink(filepath.Join(dir, fd.Name()))
		if inode, ok := strings.CutPrefix(link, "socket:["); err == nil && ok {
			inodes[strings.TrimSuffix(inode, "]")] = true
		}
	}
	ports := map[int]bool{}
	for _, table := range []string{"tcp", "tcp6"} {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/%s", pid, table))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) < 10 || !inodes[fields[9]] {
				continue
			}
			local := fields[1]
			port, err := strconv.ParseUint(local[strings.LastIndexByte(local, ':')+1:], 16, 16)
			if err != nil {
				return nil, fmt.Errorf("read the local port of %q in /proc/%d/net/%s: %w", local, pid, table, err)
			}
			ports[int(port)] = true
		}
	}
	return ports, nil
}

// famMiscRestingRefusal names, by role, each database backend of a process of procs that is not at
// rest on q's database: one in a statement or a transaction (pg_stat_activity's state other than
// idle), whose locks and session a process stopped there would hold until it runs again; it is nil
// where none is. A backend is a process's where its client_port is a port of the process's
// (famMiscProcessPorts). It answers too how many backends each process has there.
func famMiscRestingRefusal(ctx context.Context, q r4FactReader, procs map[string]int) (map[string]int, error) {
	roleOf := map[int32]string{}
	var ports []int32
	for _, role := range slices.Sorted(maps.Keys(procs)) {
		owned, err := famMiscProcessPorts(procs[role])
		if err != nil {
			return nil, fmt.Errorf("read the sockets of %s (pid %d): %w", role, procs[role], err)
		}
		for port := range owned {
			roleOf[int32(port)] = role
			ports = append(ports, int32(port))
		}
	}
	rows, err := q.Query(ctx, `select pid, client_port, coalesce(state, ''), left(coalesce(query, ''), 160) from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid() and client_port = any($1)`, ports)
	if err != nil {
		return nil, fmt.Errorf("read the database backends of %v: %w", slices.Sorted(maps.Keys(procs)), err)
	}
	defer rows.Close()
	backends := map[string]int{}
	var busy []string
	for rows.Next() {
		var pid, port int32
		var state, query string
		if err := rows.Scan(&pid, &port, &state, &query); err != nil {
			return nil, fmt.Errorf("read a database backend: %w", err)
		}
		backends[roleOf[port]]++
		if state != "idle" {
			busy = append(busy, fmt.Sprintf("%s (backend pid %d, state %q): %s", roleOf[port], pid, state, query))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the database backends: %w", err)
	}
	if len(busy) > 0 {
		slices.Sort(busy)
		return backends, fmt.Errorf("not at rest for the block-index pass: %s", strings.Join(busy, "; "))
	}
	return backends, nil
}

// famMiscRequestsInFlight names each stack of inFlight, by role, with a request the harness sent it
// that has not ended (identifierRoleStack.inFlight), and is nil where none has one.
func famMiscRequestsInFlight(inFlight map[string]*atomic.Int64) error {
	var busy []string
	for _, role := range slices.Sorted(maps.Keys(inFlight)) {
		if n := inFlight[role]; n != nil && n.Load() > 0 {
			busy = append(busy, fmt.Sprintf("%s: %d", role, n.Load()))
		}
	}
	if len(busy) > 0 {
		return fmt.Errorf("requests in flight, so no process is stopped for the block-index pass: %s", strings.Join(busy, ", "))
	}
	return nil
}

// famMiscBlockIndexPassStep is the step of B's writer window over one block-index pass
// (oneBlockIndexPass).
const famMiscBlockIndexPassStep = "block-index pass"

// famMiscRestBound bounds the stops of the processes beside B before a block-index pass until
// none has a database session in a statement or a transaction (oneBlockIndexPass): the passes of
// their loops that open one, the coverage fold's every 10 s among them, end within it.
const famMiscRestBound = 30 * time.Second

// blockIndexPasses runs B's block-index passes on b's database one at a time (oneBlockIndexPass)
// until the reconciliation owes nothing a pass can pay there (famMiscBlockIndexOwed), before the
// settle that readies b for its request, whose capture reads b's prior state, or at the family's
// set-up. It names on a line of its own the documents the window arm lists and cannot window
// (famMiscUnwindowableDocuments), which no pass settles. It fails the case naming the debt where
// the passes the debt before them bounds (famMiscBlockIndexDebt.passes) leave one, and logs how many
// it ran.
func (m famMiscMixed) blockIndexPasses(t *testing.T, label string, b famMiscBuild, entry string) {
	t.Helper()
	ctx := context.Background()
	debt, err := famMiscBlockIndexOwed(ctx, b.stack.Pool)
	if err != nil {
		t.Fatalf("%s: %s: %v", label, b.stack.Role, err)
	}
	if len(debt.unwindowable) > 0 {
		t.Logf("block-index-pass: left owed by B's window arm, no version holding markdown role=%s documents=%d ids=%v label=%q", b.stack.Role, len(debt.unwindowable), debt.unwindowable, label)
	}
	bound := debt.passes()
	for pass := 1; ; pass++ {
		m.oneBlockIndexPass(t, fmt.Sprintf("%s, block-index pass %d", label, pass), b, entry)
		left, err := famMiscBlockIndexOwed(ctx, b.stack.Pool)
		if err != nil {
			t.Fatalf("%s: %s: %v", label, b.stack.Role, err)
		}
		if left.String() == "" {
			t.Logf("block-index-pass: settled role=%s passes=%d bound=%d owed_before=%q unwindowable=%d label=%q", b.stack.Role, pass, bound, debt.String(), len(left.unwindowable), label)
			return
		}
		if pass >= bound {
			t.Fatalf("%s: the block index still owes on %s's database after %d passes of B's, the most its debt before them (%s) needs: %s", label, b.stack.Role, pass, debt, left)
		}
	}
}

// oneBlockIndexPass runs exactly one block-index pass (docs.RunBlockIndexReconciliation) on b's
// database, in B's process, before the settle that readies b for its request, whose capture reads
// b's prior state. The harness holds the pass's lease idle on every database (holdIdleDuties), so
// without it the debts each database owes stand as passes before the hold left them: what W's
// seeding owed on the upgraded database and its copy, until the family's set-up drains it
// (famMiscRunMixedBuild), and on the shared database the rows H's schema queues for B's writes.
// Every other process serving the database, H's beside B on the shared one, is stopped (SIGSTOP),
// only where no request the harness sent it is in flight (famMiscRequestsInFlight), and only at
// rest: a process stopped with one of its database sessions inside a statement or a transaction
// would hold that transaction's locks, such as the coverage counts' transaction lock B's fold
// takes, through the closing wait of the pass's window, so it is continued and stopped again until
// none is (famMiscRestingRefusal), within famMiscRestBound. It is checked stopped before the lease
// is given back and once it is taken again (famMiscHeldOut), so no tick of theirs takes the lease
// and the pass is B's; it is continued (SIGCONT) right after that take and checked running again
// (famMiscRunningAgain), each stop and continue logged with its time. A transaction holding
// refs_grammar_owed, which every tick reads (refs.ListOwed), keeps the pass inside it, holding the
// lease, until the one-pass driver (r4OnePass) has queued the stack's take of the lease again
// behind it. The pass's transactions join m's writer log as B's "block-index pass" of entry on
// that database (famMiscBlockIndexPassStep).
func (m famMiscMixed) oneBlockIndexPass(t *testing.T, label string, b famMiscBuild, entry string) {
	t.Helper()
	ctx := context.Background()
	inFlight := map[string]*atomic.Int64{}
	for _, s := range b.beside {
		inFlight[s.Role] = s.inFlight
	}
	if err := famMiscRequestsInFlight(inFlight); err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	others := map[string]int{}
	signal := func(s *identifierRoleStack, sig syscall.Signal, what string) {
		pid := s.Process.Cmd.Process.Pid
		if err := s.Process.Cmd.Process.Signal(sig); err != nil {
			t.Errorf("%s: %s %s (pid %d) for the block-index pass: %v", label, what, s.Role, pid, err)
		}
		t.Logf("block-index-pass: %s role=%s pid=%d at=%s label=%q", what, s.Role, pid, time.Now().UTC().Format(time.RFC3339Nano), label)
	}
	for _, s := range b.beside {
		others[s.Role] = s.Process.Cmd.Process.Pid
	}
	continued := false
	resume := func() {
		if !continued {
			continued = true
			for _, s := range b.beside {
				signal(s, syscall.SIGCONT, "continued")
			}
		}
	}
	defer resume()
	stops := 0
	r4PreparedPoll(t, label+": the processes beside "+b.stack.Role+" stopped at rest for the block-index pass", famMiscRestBound, func() (string, bool) {
		stops++
		for _, s := range b.beside {
			signal(s, syscall.SIGSTOP, "stopped")
		}
		if err := famMiscHeldOut(others); err != nil {
			return err.Error(), false
		}
		backends, err := famMiscRestingRefusal(ctx, b.stack.Pool, others)
		if err != nil {
			for _, s := range b.beside {
				signal(s, syscall.SIGCONT, "continued to come to rest")
			}
			return err.Error(), false
		}
		t.Logf("block-index-pass: at rest backends=%v stops=%d label=%q", backends, stops, label)
		return "stopped at rest", true
	})
	gate, err := b.stack.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: open the block-index pass's gate: %v", label, err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	if _, err := gate.Exec(ctx, `set local lock_timeout = '10s'`); err != nil {
		t.Fatalf("%s: bound the gate's lock: %v", label, err)
	}
	if _, err := gate.Exec(ctx, `lock table refs_grammar_owed in access exclusive mode`); err != nil {
		t.Fatalf("%s: hold refs_grammar_owed for the block-index pass: %v", label, err)
	}
	pass := newR4OnePass(b.stack, docs.BlockIndexLease)
	leasePID := b.stack.dutyLeaseConn.PgConn().PID()
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		defer func() { _ = gate.Rollback(ctx) }()
		watch, cancel := context.WithTimeout(ctx, r4WindowSettleBound)
		defer cancel()
		var taken bool
		// drive waits for the take again under the same bound and fails the case where no pass
		// came, so a give-up here leaves that failure to it.
		_ = testwait.InHelper("oneBlockIndexPass", "a backend other than the harness's to hold the block-index lease", func() bool {
			if watch.Err() != nil {
				return true
			}
			err := b.stack.Pool.QueryRow(watch, `select exists (select from pg_locks where locktype = 'advisory' and granted and objsubid = 2
				and database = (select oid from pg_database where datname = current_database())
				and classid::bigint = $1 and objid = (hashtext($2)::bigint & 4294967295)::oid and pid <> $3)`,
				int32(r4LeaseNamespace), docs.BlockIndexLease, int32(leasePID)).Scan(&taken)
			return err == nil && taken
		})
		if taken {
			pass.inPass()
		}
	}()
	defer func() { <-watched }()
	m.writers.wrote(t, label, b.stack, famMiscWriterWindow{build: "B", entry: entry, step: famMiscBlockIndexPassStep}, func() { pass.drive(t, label) })
	if err := famMiscHeldOut(others); err != nil {
		t.Fatalf("%s: the block-index pass on %s's database may not be B's: %v", label, b.stack.Role, err)
	}
	resume()
	r4PreparedPoll(t, label+": the processes beside "+b.stack.Role+" running again after the block-index pass", 10*time.Second, func() (string, bool) {
		if err := famMiscRunningAgain(others); err != nil {
			return err.Error(), false
		}
		return "running", true
	})
}

// famMiscSent is one build's answer to a request it was sent, with the request's window, the
// clock values the answer can carry and the paired GET of a HEAD.
type famMiscSent struct {
	ans    httpAnswer
	window identifierTimeWindow
	clocks map[string]identifierClockValue
	paired *identifierObservedAnswer
}

// observed is the answer s gave req, on the route of entry's pattern, as the comparator reads it.
func (sent famMiscSent) observed(s *identifierRoleStack, req identifierBuiltRequest, pattern string) identifierObservedAnswer {
	return identifierObservedAnswer{Method: req.Method, Status: sent.ans.status, Header: sent.ans.header, Body: sent.ans.body, Window: sent.window,
		BuildCommit: s.Health.Commit, BuiltCommit: s.Input.DispatchCommit, PairedGET: sent.paired, HeadVolatileTimestamps: req.HeadVolatileTimestamps,
		Clocks: sent.clocks, Sent: s.sentRequest(req, pattern)}
}

// compareWithOwn sends ownReq, the request built on own's database as sharedReq was on shared's, or
// the one W seeded for both, to own, B on the copy of shared's database that only B migrated, and
// compares the answer with shared's under the B-on-H-database rule, each with its own request's
// effects: the binders refusal-build's B-to-H comparison runs, the case's own, each side's issue
// in its request's path (famMiscBindPathIssueKeys), the token each side's request presented
// (famMiscBindPresentedTokens), and each side's write_recipients rows and fixture tokens, own on
// the left (famMiscBOnHDatabase). Before it compares them it holds the rows the two databases held
// before the two requests, those each request's seed, its own writes and the route's reads (sites)
// name, to each other (famMiscPriorState), the check that the copy matched, and judges them
// (famMiscCompareCase): sharedPrior as sharedReq's capture read shared's, seeds the transactions
// the builder on own and on shared ran until it returned and tokenUses what each builder's stamps
// of its tokens' use are judged on, the writer windows m's log holds on each database, and hStart
// the transaction snapshot as the first process after W's seeding served it.
func (m famMiscMixed) compareWithOwn(t *testing.T, entry identifierInventoryEntry, own, shared famMiscBuild, hStart string, ownReq, sharedReq identifierBuiltRequest, sharedSent famMiscSent, sharedPrior identifierEffectSnapshot, sites []famMiscReadSite, seeds [2]identifierXactWindow, tokenUses [2]famMiscTokenUse) {
	label := "mixed-build/" + entry.ID + "/base-own"
	ownReq.UserAgent = m.h.nextUserAgent("mixed-b-own-" + entry.ID)
	ownReq.inventoryEffects = &identifierRequestEffectDelta{}
	var ownPrior identifierEffectSnapshot
	ownReq.priorState = &ownPrior
	m.blockIndexPasses(t, label, own, entry.ID)
	m.settler.settle(t, label, own.stack, famKeyedBuiltAuthorization(own.stack, ownReq), ownReq.ExtraTables, own.beside...)
	ownContinues := famMiscReadTermTotals(t, label, own.stack)
	ownReq.writerTerms = &identifierWriterTerms{label: label}
	ownAns, _, ownWindow, _, ownClocks := own.stack.sendBuiltWitnessed(t, ownReq)
	m.windows.record(own.stack.DatabaseURL, ownReq.inventoryEffects.Window, own.serving()...)
	m.writers.recordClosed(t, label, own.stack, famMiscWriterWindow{build: "B", entry: entry.ID, step: "request",
		xacts: ownReq.inventoryEffects.Transactions, time: ownReq.inventoryEffects.Window}, ownContinues, ownReq.writerTerms, t.Errorf)
	ownSent := famMiscSent{ownAns, ownWindow, ownClocks, own.stack.sendPairedGETWitnessed(t, label, ownReq, ownAns, ownWindow, ownClocks)}
	stacks, reqs, priors := [2]*identifierRoleStack{own.stack, shared.stack}, [2]identifierBuiltRequest{ownReq, sharedReq}, [2]identifierEffectSnapshot{ownPrior, sharedPrior}
	var headers [2]http.Header
	var credentials [2][]string
	var viewers [2]*famMiscViewer
	var personClause [2]func([]string) (map[string]bool, error)
	resolves := slices.ContainsFunc(sites, func(s famMiscReadSite) bool { return s.Pos == famMiscResolvePos })
	asksPersons := slices.ContainsFunc(sites, func(s famMiscReadSite) bool { return s.Pos == famMiscPersonClausePos })
	for side, s := range stacks {
		headers[side] = famMiscSentHeaders(t, s, reqs[side])
		credentials[side] = famMiscCredentialValues(reqs[side].Credential)
		if p := famMiscViewerParamsOf(reqs[side].Credential); resolves && p.resolved && priors[side].Rows != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			v, err := famMiscReadViewer(ctx, s.Pool, priors[side], p)
			cancel()
			if err != nil {
				t.Errorf("%s: the viewer %s's request resolves on its prior state: %v", label, famMiscPriorSides[side], err)
				continue
			}
			viewers[side] = &v
			if asksPersons {
				pool, prior, viewer := s.Pool, priors[side], famMiscRequestViewer(p, v)
				personClause[side] = func(logins []string) (map[string]bool, error) {
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					return famMiscReadPersonClause(ctx, pool, prior, viewer, logins)
				}
			}
		}
	}
	priorBinder := newIdentifierIDBinder()
	bindFixtureTokenRows(t, own.stack, shared.stack, priorBinder)
	if err := famMiscBindPresentedSecrets(headers[0], headers[1], priorBinder); err != nil {
		t.Errorf("%s: bind the secrets the two requests presented: %v", label, err)
	}
	if err := famMiscBindStackSecrets(own.stack.Creds, shared.stack.Creds, priorBinder); err != nil {
		t.Errorf("%s: bind the tokens the two builders' stacks minted: %v", label, err)
	}
	prior, selection := famMiscPriorState(famMiscPriorCase{
		entry: entry.ID, hStart: hStart, sites: sites, census: m.census.BaseCommit,
		prior: priors, reqs: reqs, headers: headers, credentials: credentials, seeds: seeds, tokenUses: tokenUses, viewers: viewers, personClause: personClause,
		writers:    [2][]famMiscWriterWindow{m.writers.of(own.stack.DatabaseURL), m.writers.of(shared.stack.DatabaseURL)},
		identities: famMiscReadIdentities(t, own.stack), unique: famMiscReadUniqueSchema(t, own.stack),
		factsAt: m.windows.factsAt([2]string{own.stack.DatabaseURL, shared.stack.DatabaseURL}), logf: t.Logf,
	}, priorBinder)
	famMiscCompareCase(t, label, entry.ID, prior, selection, identifierInventoryMixedBuild, func() identifierComparisonResult {
		binder := newIdentifierIDBinder()
		own.stack.quiesce(t, "B-own before comparison "+entry.ID)
		shared.stack.quiesce(t, "B-shared before comparison "+entry.ID)
		famMiscBindPathIssueKeys(t, entry.Pattern, own.stack, shared.stack, ownReq, &sharedReq, ownSent.ans, sharedSent.ans, binder)
		famMiscBindPresentedTokens(t, own.stack, shared.stack, ownReq, sharedReq, binder)
		if sharedReq.AfterComparison != nil {
			left, right := ownSent.ans, sharedSent.ans
			if ownSent.paired != nil && sharedSent.paired != nil {
				left = httpAnswer{status: ownSent.paired.Status, header: ownSent.paired.Header, body: ownSent.paired.Body}
				right = httpAnswer{status: sharedSent.paired.Status, header: sharedSent.paired.Header, body: sharedSent.paired.Body}
			}
			sharedReq.AfterComparison(t, &sharedReq, own.stack, shared.stack, left, right, binder)
		}
		bindWriteRecipientRows(&sharedReq, own.stack, shared.stack, ownSent.ans, sharedSent.ans, ownSent.window, sharedSent.window, binder)
		bindFixtureTokenRows(t, own.stack, shared.stack, binder)
		ownServing := append([]*identifierRoleStack{own.stack}, own.beside...)
		sharedServing := append([]*identifierRoleStack{shared.stack}, shared.beside...)
		ownObs := ownSent.observed(own.stack, ownReq, entry.Pattern)
		ownObs.FactsPasses = famMiscFactsProcesses(ownReq.inventoryEffects.Window, ownServing...)
		sharedObs := sharedSent.observed(shared.stack, sharedReq, entry.Pattern)
		sharedObs.FactsPasses = famMiscFactsProcesses(sharedReq.inventoryEffects.Window, sharedServing...)
		famMiscLogFactsLines(t, label, "B-own", ownReq.inventoryEffects.Window, ownServing)
		famMiscLogFactsLines(t, label, "B-shared", sharedReq.inventoryEffects.Window, sharedServing)
		return famMiscBOnHDatabase(ownObs, sharedObs, ownReq, sharedReq, binder, m.h.effectConfig(t, sharedReq))
	})
}

// famMiscCompareCase judges entry's prior state (famMiscJudgePriorState), then compares its two B
// answers through compare and fails t by name on each difference the comparison leaves, whatever
// rows the judgement left out or failed on: no prior-state row keeps the answers from being
// compared, and no rule yet traces an answer difference to an h-writes row.
func famMiscCompareCase(t famMiscJudgeT, label, entry string, prior *identifierMixedBuildRecord, selection *identifierMixedBuildSelection, record func(identifierInventoryT, identifierMixedBuildRecord), compare func() identifierComparisonResult) {
	famMiscJudgePriorState(t, entry, prior, selection, record)
	if res := compare(); !res.Equal {
		t.Errorf("%s: B-own to B-shared comparison failed:\n  %s", label, strings.Join(res.Differences, "\n  "))
	}
}

// famMiscLogFactsLines logs, for each process of serving, the processes serving one side's
// database, each facts pass and whole read its own log records inside win (famMiscFactsLines), so
// each pass a comparison binds a computed_build through is named with what woke it.
func famMiscLogFactsLines(t *testing.T, label, side string, win identifierTimeWindow, serving []*identifierRoleStack) {
	t.Helper()
	for _, s := range serving {
		for _, line := range famMiscFactsLines(s.Process.Output.String(), win) {
			t.Logf("%s: facts-line side=%s role=%s window=%s..%s %s", label, side, s.Role, win.Start.Format(time.RFC3339Nano), win.End.Format(time.RFC3339Nano), line)
		}
	}
}

// famMiscBOnHDatabase is mixed-build's comparison of B's answer on a database only B migrated with
// B's answer to the same form on the database it serves beside H: each with the request effects
// its own request's capture collected, bound by the case's binder and the shared request's declared
// paths, and by no compatibility rule or R4 permission, since both sides are B.
func famMiscBOnHDatabase(ownObs, sharedObs identifierObservedAnswer, ownReq, sharedReq identifierBuiltRequest, binder *identifierIDBinder, effects identifierEffectConfig) identifierComparisonResult {
	ownObs.RequestEffects, sharedObs.RequestEffects = ownReq.inventoryEffects, sharedReq.inventoryEffects
	return compareIdentifierAnswers(ownObs, sharedObs, identifierComparisonConfig{
		Mode: compareBOnHDatabase, IDBinder: binder, IDPaths: sharedReq.IDPaths, TimestampPaths: sharedReq.TimestampPaths,
		DeriveETag: sharedReq.DeriveETag, Effects: effects,
	})
}

// famMiscBindPathIssueKeys binds the issue key in own's request path to the one in shared's, at
// the {key} slot that follows issues in pattern, where the two differ and each names an issues row
// of its own side's database, and declares each answer member that holds its side's key as that
// pair (famMiscBindIssueKeys). A builder that creates its issue on the stack it builds on draws the
// key from its project's next_number (api/issue_create.go:567-572 at B ccd91893, :570-575 at H),
// and runEntry builds H's request first on the database B shares with H, so in a project H's
// builder also writes to, B's key there is the one after B-own's on the copy.
func famMiscBindPathIssueKeys(t *testing.T, pattern string, own, shared *identifierRoleStack, ownReq identifierBuiltRequest, sharedReq *identifierBuiltRequest, ownAns, sharedAns httpAnswer, binder *identifierIDBinder) {
	t.Helper()
	lKey, lOK := famMiscPathIssueKey(pattern, ownReq.Path)
	rKey, rOK := famMiscPathIssueKey(pattern, sharedReq.Path)
	if !lOK || !rOK || lKey == rKey || !famMiscIssueHeld(t, own, lKey) || !famMiscIssueHeld(t, shared, rKey) {
		return
	}
	if sharedReq.IDPaths == nil {
		sharedReq.IDPaths = map[string]string{}
	}
	if err := famMiscBindIssueKeys(lKey, rKey, ownAns.body, sharedAns.body, binder, sharedReq.IDPaths); err != nil {
		t.Errorf("%s-to-%s: bind the issue each side's request path names: %v", own.Role, shared.Role, err)
	}
}

// famMiscPathIssueKey is the issue key path holds at the {key} slot that follows issues in
// pattern, its route's pattern; false where pattern has no such slot or path does not fit it.
func famMiscPathIssueKey(pattern, path string) (string, bool) {
	want := strings.Split(pattern, "/")
	got := strings.Split(strings.SplitN(path, "?", 2)[0], "/")
	if len(want) != len(got) {
		return "", false
	}
	for i := 1; i < len(want); i++ {
		if want[i] != "{key}" || want[i-1] != "issues" {
			continue
		}
		key, err := url.PathUnescape(got[i])
		return key, err == nil && key != ""
	}
	return "", false
}

// famMiscIssueHeld reports whether s's database holds the issue key.
func famMiscIssueHeld(t *testing.T, s *identifierRoleStack, key string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var held bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM issues WHERE key = $1)`, key).Scan(&held); err != nil {
		t.Fatalf("%s: read whether issue %s is stored: %v", s.Role, key, err)
	}
	return held
}

// famMiscBindIssueKeys binds lKey, the issue the left side's request names, to rKey, the right's,
// as issues.key, and names in idPaths each member of the two answers that holds lKey on the left
// and rKey at the same place on the right. A member that holds any other value on either side is
// left to compare exactly.
func famMiscBindIssueKeys(lKey, rKey string, left, right []byte, binder *identifierIDBinder, idPaths map[string]string) error {
	if err := binder.BindPair(lKey, rKey, "issues.key"); err != nil {
		return err
	}
	l, lErr := decodeStrictJSON(left)
	r, rErr := decodeStrictJSON(right)
	if lErr != nil || rErr != nil {
		return nil
	}
	var walk func(path string, l, r any)
	walk = func(path string, l, r any) {
		switch lv := l.(type) {
		case map[string]any:
			rv, _ := r.(map[string]any)
			for k, child := range lv {
				if rc, ok := rv[k]; ok {
					walk(path+"."+k, child, rc)
				}
			}
		case []any:
			rv, _ := r.([]any)
			for i := range min(len(lv), len(rv)) {
				walk(fmt.Sprintf("%s[%d]", path, i), lv[i], rv[i])
			}
		case string:
			if lv == lKey && r == any(rKey) {
				idPaths[path] = "issues.key"
			}
		}
	}
	walk("$", l, r)
	return nil
}

// famMiscTokenRow is one personal token row of a side's database: its table, its id and its
// token_hash.
type famMiscTokenRow struct {
	Table, ID string
	Hash      []byte
}

// famMiscBindPresentedTokens binds the id of the personal token own's request presented to the id
// of the one shared's presented (famMiscBindPresented), each read from its own side's database.
// Each stack mints its fixture tokens at its start (signInAndMintTokens), so a database two stacks
// serve, and the copy of W's database that B-own migrates, hold one token of each fixture name for
// each stack that started there, which bindFixtureTokenRows leaves unbound; the token a request
// presented is the one whose id its act records as token_id (personalTokenActor,
// api/agent_tokens.go:501 at B ccd91893 and H, the row minted at :196).
func famMiscBindPresentedTokens(t *testing.T, own, shared *identifierRoleStack, ownReq, sharedReq identifierBuiltRequest, binder *identifierIDBinder) {
	t.Helper()
	rows := func(s *identifierRoleStack) []famMiscTokenRow {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		found, err := s.Pool.Query(ctx, `
			SELECT 'agent_tokens', id::text, token_hash FROM agent_tokens WHERE owner = $1
			UNION ALL
			SELECT 'agent_read_tokens', id::text, token_hash FROM agent_read_tokens WHERE owner = $1`, idRefPersonEmail)
		if err != nil {
			t.Fatalf("%s: read the personal tokens: %v", s.Role, err)
		}
		defer found.Close()
		var out []famMiscTokenRow
		for found.Next() {
			var row famMiscTokenRow
			if err := found.Scan(&row.Table, &row.ID, &row.Hash); err != nil {
				t.Fatalf("%s: read a personal token: %v", s.Role, err)
			}
			out = append(out, row)
		}
		if err := found.Err(); err != nil {
			t.Fatalf("%s: read the personal tokens: %v", s.Role, err)
		}
		return out
	}
	if err := famMiscBindPresented(rows(own), famKeyedBuiltAuthorization(own, ownReq), rows(shared), famKeyedBuiltAuthorization(shared, sharedReq), binder); err != nil {
		t.Errorf("%s-to-%s: bind the token each side's request presented: %v", own.Role, shared.Role, err)
	}
}

// famMiscBindPresented binds the id of the row of lRows that the left request's Authorization
// presented to the id of the row of rRows the right's presented (famMiscPresentedToken), where
// each side presented one and both keep it in one table. It binds nothing for a request that
// presented no row of its side's.
func famMiscBindPresented(lRows []famMiscTokenRow, lAuthorization string, rRows []famMiscTokenRow, rAuthorization string, binder *identifierIDBinder) error {
	l, lOK := famMiscPresentedToken(lRows, lAuthorization)
	r, rOK := famMiscPresentedToken(rRows, rAuthorization)
	if !lOK || !rOK || l.Table != r.Table {
		return nil
	}
	return binder.BindPair(l.ID, r.ID, l.Table+".id")
}

// famMiscPresentedToken is the one row of rows whose token_hash is the SHA-256 of the bearer token
// authorization carries, as Dispatch finds a personal token by its hash.
func famMiscPresentedToken(rows []famMiscTokenRow, authorization string) (famMiscTokenRow, bool) {
	bearer, ok := strings.CutPrefix(authorization, "Bearer ")
	if !ok || bearer == "" {
		return famMiscTokenRow{}, false
	}
	sum := sha256.Sum256([]byte(bearer))
	var found []famMiscTokenRow
	for _, row := range rows {
		if bytes.Equal(row.Hash, sum[:]) {
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		return famMiscTokenRow{}, false
	}
	return found[0], true
}

// famMiscFactsProcesses is each process of stacks, the stacks serving one database, with its
// /healthz commit, the commit the harness built it from and the facts passes its own log records
// inside win (famMiscFactsPassesIn). Every B and H process runs the consumer, one pass at a time
// under its lease (legionfacts.Lease, legionfacts/consumer.go:29 at B ccd91893 and H), and a pass
// records the build of the process that ran it as issue_facts_computed.computed_build
// (markComputedWhole, consumer.go:1245, Deps.Build = processBuild(),
// startup_late_background.go:45), so on a database H serves beside B a row B's request owed can
// carry H's build (identifierFactsPassBuild).
func famMiscFactsProcesses(win identifierTimeWindow, stacks ...*identifierRoleStack) []identifierFactsProcess {
	out := make([]identifierFactsProcess, 0, len(stacks))
	for _, s := range stacks {
		out = append(out, identifierFactsProcess{Commit: s.Health.Commit, Built: s.Input.DispatchCommit, Passes: famMiscFactsPassesIn(s.Process.Output.String(), win)})
	}
	return out
}

// famMiscFactsPassesIn counts the passes of the Legion facts consumer that output, a Dispatch
// process's log, records inside win: duty.Exclusive writes `dispatch duty: leased pass ran` with
// the pass's lease as each pass ends (duty/exclusive.go:430 at B ccd91893 and H), its time the
// process's clock as the line is written.
func famMiscFactsPassesIn(output string, win identifierTimeWindow) int {
	passes := 0
	for _, line := range famMiscFactsLines(output, win) {
		if famMiscLogAttrs(line)["msg"] == "dispatch duty: leased pass ran" {
			passes++
		}
	}
	return passes
}

// famMiscFactsLines is each line of output, a Dispatch process's log, inside win that records a
// Legion facts pass or the intake's whole read, whose record wakes the consumer: the lease's line
// as each pass ends (duty/exclusive.go:430 at B ccd91893 and H), the consumer's start and end
// lines of each pass, the end line with the events the pass consumed (legionfacts/consumer.go:438
// and :642), and the whole read's line (legion/whole_read.go:93), logged once its record has
// announced itself on the state channel the consumer wakes on (legion/store.go:303,
// cmd/dispatch/startup_wakes.go:62).
func famMiscFactsLines(output string, win identifierTimeWindow) []string {
	var lines []string
	for line := range strings.Lines(output) {
		attrs := famMiscLogAttrs(line)
		switch attrs["msg"] {
		case "dispatch duty: leased pass ran":
			if attrs["lease"] != "legion-facts" {
				continue
			}
		case "dispatch: Legion facts pass started", "dispatch: Legion facts pass", "legion intake: whole read":
		default:
			continue
		}
		if at, err := time.Parse(time.RFC3339Nano, attrs["time"]); err == nil && identifierInsideWindow(at, win) {
			lines = append(lines, strings.TrimRight(line, "\n"))
		}
	}
	return lines
}

// famMiscLogAttrs is each key=value of a slog text line, its value unquoted.
func famMiscLogAttrs(line string) map[string]string {
	attrs := map[string]string{}
	for _, attr := range logAttribute.FindAllStringSubmatch(line, -1) {
		attrs[attr[1]] = strings.Trim(attr[2], `"`)
	}
	return attrs
}

// TestMixedBuildCountsTheFactsPassesInsideTheWindow holds famMiscFactsPassesIn to counting each
// facts consumer pass a process's log records inside the window, and famMiscFactsLines to naming
// each such pass's lines and the intake's whole read there; and, must-fail, to counting and naming
// no pass that ended before or after the window, no pass of another lease and no skipped pass.
func TestMixedBuildCountsTheFactsPassesInsideTheWindow(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	win := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	at := func(offset time.Duration) string {
		return "time=" + start.Add(offset).Format(time.RFC3339Nano) + " level=INFO "
	}
	line := func(offset time.Duration, msg, lease string) string {
		return at(offset) + `msg="dispatch duty: ` + msg + `" lease=` + lease + "\n"
	}
	inside := at(300*time.Millisecond) + `msg="legion intake: whole read" project=P reason=settings ok=true` + "\n" +
		at(400*time.Millisecond) + `msg="dispatch: Legion facts pass started" started=2026-12-20T12:00:00.4Z` + "\n" +
		at(500*time.Millisecond) + `msg="dispatch: Legion facts pass" started=2026-12-20T12:00:00.4Z took=100ms failed=false events=0 max_event_age=0s events_cursor=7` + "\n" +
		line(time.Second, "leased pass ran", "legion-facts")
	if n, lines := famMiscFactsPassesIn(inside, win), famMiscFactsLines(inside, win); n != 1 || len(lines) != 4 {
		t.Fatalf("a facts pass inside the window counts once and names its three lines beside the whole read, read %d passes and %q", n, lines)
	}
	for _, c := range []struct{ name, output string }{
		{"before-the-window", line(-time.Second, "leased pass ran", "legion-facts")},
		{"after-the-window", line(3*time.Second, "leased pass ran", "legion-facts")},
		{"another-lease", line(time.Second, "leased pass ran", "search-text-versions-fill")},
		{"skipped", line(time.Second, "leased pass skipped", "legion-facts")},
	} {
		if n, lines := famMiscFactsPassesIn(c.output, win), famMiscFactsLines(c.output, win); n != 0 || len(lines) != 0 {
			t.Errorf("%s: must count and name no pass of the window, read %d and %q", c.name, n, lines)
			continue
		}
		t.Logf("must-fail control %s: no facts pass inside the window", c.name)
	}
}

// The classes of a row that one of mixed-build's two databases held before B's requests and the
// other did not, each by its rule (famMiscPriorStateClass, famMiscPriorRecord). An h-writes row is
// left out of the comparison of rows; every other class, and an unread side, is a finding
// (famMiscPriorFinding).
const (
	famMiscPriorWSeeds    = "w-seeds"
	famMiscPriorHWrites   = "h-writes"
	famMiscPriorBSeeds    = "b-seeds"
	famMiscPriorUnclassed = "unclassed"
	famMiscPriorUnread    = "unread"
)

var famMiscPriorSides = [2]string{"B-own", "B-shared"}

// famMiscReadSite is one statement of B's code that reads a table, as the read census names it
// (famMiscReadCensus): the table, the statement's file:line in B's tree, and its rule. A keyed site
// (famMiscReadKeyed) names the key columns its constraints bind to parameters or to another table's
// columns, the Prefix columns it reads by a prefix of a value (an id prefix's range, uuidRange at
// refs/prefix.go:618 at B), and with Match the constants its constraints set other columns to; a matched
// site (famMiscReadMatched) names only such constants; a conflict site (famMiscReadConflict), an
// INSERT's ON CONFLICT with no target, names the value inserted into each column, which the check
// meets on every unique index of the table; and any other read is of the whole table: one the
// census found binding nothing (famMiscReadWhole), or one it could not rebuild and classify
// (famMiscReadUnclassified), which is never taken for keyed.
type famMiscReadSite struct {
	Table    string                                  `json:"table"`
	Pos      string                                  `json:"pos"`
	Rule     string                                  `json:"rule"`
	Keys     []string                                `json:"keys,omitempty"`
	Prefix   []string                                `json:"prefix,omitempty"`
	Match    map[string][]string                     `json:"match,omitempty"`
	Inserted map[string]identifierMixedBuildInserted `json:"inserted,omitempty"`
}

const (
	famMiscReadKeyed        = "keyed"
	famMiscReadMatched      = "matched"
	famMiscReadConflict     = "conflict"
	famMiscReadWhole        = "whole"
	famMiscReadUnclassified = "whole-unclassified"
)

// famMiscReadCensus is testdata/identifier-refusals/mixed-build-reads.json, which
// packages/envoy/cmd/identifier-read-census writes from B's tree: B's commit, every statement site
// it found, and, by route ("PUT /api/v2/asks/{id}/state"), the sites the route's handler can reach.
type famMiscReadCensus struct {
	BaseCommit string            `json:"base_commit"`
	Sites      []famMiscReadSite `json:"sites"`
	Routes     map[string][]int  `json:"routes"`
}

var famMiscReadCensusPath = filepath.Join("testdata", "identifier-refusals", "mixed-build-reads.json")

var famMiscCensusOnce struct {
	sync.Once
	census famMiscReadCensus
	err    error
}

// famMiscLoadReadCensus reads the read census once, and fails t where it does not parse, names a
// site outside its list or a rule it does not know, or was taken at a commit other than base, the
// run's tested main: rows selected by another tree's reads would be a check of another build.
func famMiscLoadReadCensus(t *testing.T, base string) famMiscReadCensus {
	t.Helper()
	famMiscCensusOnce.Do(func() {
		raw, err := os.ReadFile(famMiscReadCensusPath)
		if err == nil {
			err = json.Unmarshal(raw, &famMiscCensusOnce.census)
		}
		if err == nil {
			err = famMiscCensusOnce.census.validate()
		}
		famMiscCensusOnce.err = err
	})
	if famMiscCensusOnce.err != nil {
		t.Fatalf("mixed-build: read census %s: %v", famMiscReadCensusPath, famMiscCensusOnce.err)
	}
	if census := famMiscCensusOnce.census; census.BaseCommit != base {
		t.Fatalf("mixed-build: the read census %s was taken at B %q, not at the run's tested main %q: regenerate it at the tested main (go run ./cmd/identifier-read-census in packages/envoy)",
			famMiscReadCensusPath, census.BaseCommit, base)
	}
	return famMiscCensusOnce.census
}

func (c famMiscReadCensus) validate() error {
	if c.BaseCommit == "" || len(c.Routes) == 0 {
		return errors.New("no base_commit or no routes")
	}
	for i, s := range c.Sites {
		keys, prefix, match, inserted := len(s.Keys) > 0, len(s.Prefix) > 0, len(s.Match) > 0, len(s.Inserted) > 0
		var ok bool
		switch s.Rule {
		case famMiscReadKeyed:
			ok = (keys || prefix) && !inserted
		case famMiscReadMatched:
			ok = !keys && !prefix && match && !inserted
		case famMiscReadConflict:
			ok = !keys && !prefix && !match && inserted
		case famMiscReadWhole, famMiscReadUnclassified:
			ok = !keys && !prefix && !match && !inserted
		}
		for _, consts := range s.Match {
			ok = ok && len(consts) > 0
		}
		switch {
		case s.Table == "" || s.Pos == "":
			return fmt.Errorf("site %d names no table or position", i)
		case !ok:
			return fmt.Errorf("site %d (%s %s) has rule %q with keys %v, match %v and inserted %v", i, s.Table, s.Pos, s.Rule, s.Keys, s.Match, s.Inserted)
		}
	}
	if !slices.ContainsFunc(c.Sites, func(s famMiscReadSite) bool { return s.Pos == famMiscResolvePos }) {
		return fmt.Errorf("no site at %s, access.Resolve's read of VisibleProjectsSQL, whose viewer the check compares: move famMiscResolvePos to where the census finds that read", famMiscResolvePos)
	}
	if !slices.ContainsFunc(c.Sites, func(s famMiscReadSite) bool { return s.Pos == famMiscPersonClausePos }) {
		return fmt.Errorf("no site at %s, access.PersonClause's statement, whose answers the check compares: move famMiscPersonClausePos to where the census finds it", famMiscPersonClausePos)
	}
	for route, ids := range c.Routes {
		for _, id := range ids {
			if id < 0 || id >= len(c.Sites) {
				return fmt.Errorf("route %s names site %d of %d", route, id, len(c.Sites))
			}
		}
	}
	return nil
}

// sitesOf is the read sites of the route method pattern serves, and nil for a route the census
// does not hold, such as a test-hook route the census's walk never reaches, whose reads are unknown,
// so the check holds every table its captures read whole (famMiscPriorState).
func (c famMiscReadCensus) sitesOf(t *testing.T, method, pattern string) []famMiscReadSite {
	t.Helper()
	ids, ok := c.Routes[method+" "+pattern]
	if !ok {
		t.Logf("mixed-build: the read census %s holds no route %s %s, so every table its captures read is held whole", famMiscReadCensusPath, method, pattern)
		return nil
	}
	out := make([]famMiscReadSite, len(ids))
	for i, id := range ids {
		out[i] = c.Sites[id]
	}
	return out
}

// famMiscUnlistedRoute is the position a site of a route the read census does not hold names.
const famMiscUnlistedRoute = "a route the read census does not hold"

// famMiscSiteTables is the tables sites read, which each B request's capture reads beside its
// compared set so its prior state holds them.
func famMiscSiteTables(sites []famMiscReadSite) []string {
	var tables []string
	for _, s := range sites {
		tables = identifierWithTables(tables, []string{s.Table})
	}
	return tables
}

// famMiscSelection is the rows of one side's prior state the check holds, by table and row key,
// each with why it is held: "seed", a row whose xmin committed inside the transactions B's builder
// there ran until it returned; "continuation of <step>", a row the background work of a step
// committed in that step's closed window after the step returned (famMiscContinuationOf); "token
// use of <step>", a token row whose token a request of B's builder there carried (famMiscTokenUse);
// "request", a row the side's own request changed or deleted; or "read <pos>", a row a census site
// of the route reads. A keyed site reads the rows each of whose key columns holds a value of the
// request, of a seed, token use or request row, or of a row a read held already, until a round
// holds no new row (rounds); closure is the values of that last round. whole names each table a
// whole-table site holds whole.
type famMiscSelection struct {
	rows    map[string]map[string][]string
	whole   map[string]bool
	rounds  int
	closure map[string]bool
}

func (s famMiscSelection) holds(table, key string) bool {
	_, ok := s.rows[table][key]
	return ok
}

func (s *famMiscSelection) add(table, key, reason string) bool {
	if s.rows == nil {
		s.rows = map[string]map[string][]string{}
	}
	if s.rows[table] == nil {
		s.rows[table] = map[string][]string{}
	}
	reasons, held := s.rows[table][key]
	if !slices.Contains(reasons, reason) {
		s.rows[table][key] = append(reasons, reason)
	}
	return !held
}

// famMiscPriorTable is table's rows in snap, compared or read only.
func famMiscPriorTable(snap identifierEffectSnapshot, table string) (identifierSnapshotTable, bool) {
	got, ok := snap.Rows[table]
	if !ok {
		got, ok = snap.ReadRows[table]
	}
	return got, ok
}

func famMiscPriorTables(snap identifierEffectSnapshot) []string {
	tables := map[string]bool{}
	for table := range snap.Rows {
		tables[table] = true
	}
	for table := range snap.ReadRows {
		tables[table] = true
	}
	return slices.Sorted(maps.Keys(tables))
}

// famMiscHoldNamedEvents holds, in sel, each events row of snap that a held row names, until a
// round holds no new row: the event a holder column holds the id of (famMiscIdentities.holds:
// source_event and the other famMiscEventIDHolders), and the ask.opened event a held event's
// payload.opened_event_id names where that is not its own id (api/events.go:85, :657 at B
// ccd91893). The named event then pairs, and its id binds, through its own row, compared by value
// like any held row; one that pairs with none is a finding. Each event no other hold holds is held
// for "named by <table>.<column>".
func famMiscHoldNamedEvents(sel *famMiscSelection, snap identifierEffectSnapshot, ids famMiscIdentities) {
	events, ok := famMiscPriorTable(snap, "events")
	if !ok {
		return
	}
	byID := map[string]string{}
	for key, cols := range events.Rows {
		for col := range ids.own["events"] {
			if raw, ok := cols[col]; ok {
				byID[string(raw)] = key
			}
		}
	}
	for {
		took := false
		for _, table := range slices.Sorted(maps.Keys(sel.rows)) {
			got, ok := famMiscPriorTable(snap, table)
			if !ok {
				continue
			}
			for _, key := range slices.Sorted(maps.Keys(sel.rows[table])) {
				cols := got.Rows[key]
				for _, col := range slices.Sorted(maps.Keys(ids.holds[table])) {
					if ids.holds[table][col] != "events" {
						continue
					}
					if named, ok := byID[string(cols[col])]; ok && !sel.holds("events", named) && sel.add("events", named, "named by "+table+"."+col) {
						took = true
					}
				}
				if table != "events" {
					continue
				}
				var payload struct {
					Opened json.RawMessage `json:"opened_event_id"`
				}
				if json.Unmarshal(cols["payload"], &payload) != nil || payload.Opened == nil {
					continue
				}
				if named, ok := byID[string(payload.Opened)]; ok && named != key && !sel.holds("events", named) && sel.add("events", named, "named by events.payload.opened_event_id") {
					took = true
				}
			}
		}
		if !took {
			return
		}
	}
}

// famMiscRowScalars is each column of row whose JSON is a string, a number or a boolean, as its
// text, and each such member of a column holding a JSON object, as column.member, the way the read
// census names a key or a constant in a JSON column.
func famMiscRowScalars(row map[string]json.RawMessage) map[string]string {
	out := make(map[string]string, len(row))
	var put func(name string, v any)
	put = func(name string, v any) {
		switch tv := v.(type) {
		case string:
			out[name] = tv
		case json.Number:
			out[name] = tv.String()
		case bool:
			out[name] = strconv.FormatBool(tv)
		}
	}
	for col, raw := range row {
		v, _ := decodeStrictJSON(raw)
		if object, ok := v.(map[string]any); ok {
			for member, x := range object {
				put(col+"."+member, x)
			}
			continue
		}
		put(col, v)
	}
	return out
}

// famMiscDeltaKey is the key a request-effect delta names a row of a table with primary key pk by
// (identifierRequestEffectsDelta): each key column as col=value, joined by commas.
func famMiscDeltaKey(pk []string, row map[string]json.RawMessage) (string, bool) {
	if len(pk) == 0 {
		return "", false
	}
	parts := make([]string, 0, len(pk))
	for _, col := range pk {
		value, err := decodeStrictJSON(row[col])
		if err != nil {
			return "", false
		}
		parts = append(parts, fmt.Sprintf("%s=%v", col, value))
	}
	return strings.Join(parts, ","), true
}

// famMiscValuesOf adds to values each scalar row holds, in any column and nested JSON: a string, or
// a number as its decimal text.
func famMiscValuesOf(row map[string]json.RawMessage, values map[string]bool) {
	var walk func(v any)
	walk = func(v any) {
		switch tv := v.(type) {
		case map[string]any:
			for _, x := range tv {
				walk(x)
			}
		case []any:
			for _, x := range tv {
				walk(x)
			}
		case string:
			if tv != "" {
				values[tv] = true
			}
		case json.Number:
			values[tv.String()] = true
		}
	}
	for _, raw := range row {
		if v, err := decodeStrictJSON(raw); err == nil {
			walk(v)
		}
	}
}

// famMiscRequestValues is the values a request carries: each segment of its path, each query value,
// each scalar of a JSON body (or each token of any other), each value of every header it sends
// (headers, famMiscSentHeaders), the token an Authorization presents and each cookie's value, each
// also as its SHA-256 the way a row's JSON writes a bytea, which a personal token's row is found by
// (token_hash), and the login of the person the fixtures act for.
func famMiscRequestValues(req identifierBuiltRequest, headers http.Header) []string {
	values := map[string]bool{idRefPersonEmail: true}
	path, query, _ := strings.Cut(req.Path, "?")
	for _, seg := range strings.Split(path, "/") {
		if s, err := url.PathUnescape(seg); err == nil && s != "" {
			values[s] = true
		}
	}
	if q, err := url.ParseQuery(query); err == nil {
		for _, vs := range q {
			for _, v := range vs {
				values[v] = true
			}
		}
	}
	if json.Valid([]byte(req.Body)) {
		famMiscValuesOf(map[string]json.RawMessage{"body": json.RawMessage(req.Body)}, values)
	} else {
		for _, token := range identifierEmbeddedTokens(req.Body) {
			values[token] = true
		}
	}
	for _, vs := range headers {
		for _, v := range vs {
			values[v] = true
		}
	}
	for _, secret := range famMiscSecrets(headers) {
		values[secret], values[`\x`+famMiscSecretHash(secret)] = true, true
	}
	return slices.Sorted(maps.Keys(values))
}

// famMiscSecrets is, by where headers carry it, each secret they present: the token after an
// Authorization's scheme ("authorization") and each cookie's value ("cookie <name>").
func famMiscSecrets(headers http.Header) map[string]string {
	out := map[string]string{}
	if _, token, ok := strings.Cut(headers.Get("Authorization"), " "); ok && token != "" {
		out["authorization"] = token
	}
	for _, c := range (&http.Request{Header: http.Header{"Cookie": headers.Values("Cookie")}}).Cookies() {
		if c.Value != "" {
			out["cookie "+c.Name] = c.Value
		}
	}
	return out
}

// famMiscSecretHash is the hex of secret's SHA-256, as a row's JSON writes the bytea a token's row
// is found by (token_hash) after its \x.
func famMiscSecretHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// famMiscBindPresentedSecrets binds, for each secret both sides' requests present in one place
// (famMiscSecrets), the hash of B-own's to the hash of B-shared's, as the token a row's JSON writes
// (x and the hex), so the row each side's credential is found by pairs: each stack mints secrets of
// its own (signInAndMintTokens).
func famMiscBindPresentedSecrets(own, shared http.Header, binder *identifierIDBinder) error {
	sharedSecrets := famMiscSecrets(shared)
	for where, secret := range famMiscSecrets(own) {
		other, ok := sharedSecrets[where]
		if !ok || other == secret {
			continue
		}
		if err := binder.BindPair("x"+famMiscSecretHash(secret), "x"+famMiscSecretHash(other), "presented "+where+" hash"); err != nil {
			return err
		}
	}
	return nil
}

// famMiscBindStackSecrets binds the hash of each personal token own's stack minted at its start
// (signInAndMintTokens) to the hash of the token of the same name shared's stack minted, as the
// token a row's JSON writes, so the row of each pairs: each stack mints secrets of its own
// (newAgentToken, api/agent_tokens.go:585), and B's builder sends its seeds with them on each side,
// which writes each row's last_used_at. A database holds the token of each name of each stack that
// started there, so the rows of one name do not bind by name (bindFixtureTokenRows).
func famMiscBindStackSecrets(own, shared identifierCredentials, binder *identifierIDBinder) error {
	for _, pair := range [][2]string{{own.PersonalPersonToken, shared.PersonalPersonToken}, {own.PersonalReadToken, shared.PersonalReadToken}} {
		if pair[0] == "" || pair[1] == "" || pair[0] == pair[1] {
			continue
		}
		if err := binder.BindPair("x"+famMiscSecretHash(pair[0]), "x"+famMiscSecretHash(pair[1]), "stack-minted token hash"); err != nil {
			return err
		}
	}
	return nil
}

// famMiscSentHeaders is the headers s sends req with, as sendBuiltWitnessed builds them: its
// credential's, its own over them, and its Idempotency-Key.
func famMiscSentHeaders(t *testing.T, s *identifierRoleStack, req identifierBuiltRequest) http.Header {
	t.Helper()
	h := s.credentialHeaders(t, req.Credential, req.Method, req.Path)
	for k, vals := range req.Headers {
		h[k] = slices.Clone(vals)
	}
	if req.IdempotencyKey != "" {
		h.Set(contracts.IdempotencyKeyHeader, req.IdempotencyKey)
	}
	return h
}

// famMiscServingProcessTables are the serving processes' own registration rows, each table from its
// migration. The family serves B beside H, so the database B shares with H holds H's registrations
// and B-own's copy never does: the prior-state check holds no row of them, and each answer that
// reads them is compared (famMiscBOnHDatabase), so a difference H's live process makes in B's answer
// fails there by name.
var famMiscServingProcessTables = map[string]string{
	"server_processes":                         "0135_server_processes.up.sql:31",
	"server_process_keyword_spec_vectors":      "20261202072449_search_text_versions_spec.up.sql:164",
	"server_process_excerpts_owed_by_document": "20261205112557_reference_excerpt_owed.up.sql:54",
	"server_process_mergeable_barriers":        "20261210080924_server_process_mergeable_barriers.up.sql:12",
	"server_process_rank_lock_order":           "20261217112819_server_process_rank_lock_order.up.sql:19",
	"server_process_version_forms":             "20261222010750_server_processes_version_forms.up.sql:23",
}

// famMiscRegistrationCreate is a migration's first statement that creates a table of the serving
// processes' registry: server_processes, and each table whose rows a process's registration writes
// beside its server_processes row under the same name prefix (processes/processes.go).
var famMiscRegistrationCreate = regexp.MustCompile(`^create table (?:if not exists )?(server_process\w*) \(`)

// famMiscRegistrationTableProblems names each registry table a migration of migrations creates
// that tables does not cite at the line of its first create, or that allowances, the recovery
// start's, does not allow, and each table tables names that no migration creates.
func famMiscRegistrationTableProblems(migrations fs.FS, tables map[string]string, allowances map[string]recoveryStartupAllowance) ([]string, error) {
	names, err := fs.Glob(migrations, "migrations/*.up.sql")
	if err != nil {
		return nil, err
	}
	created := map[string]string{}
	for _, name := range names {
		raw, err := fs.ReadFile(migrations, name)
		if err != nil {
			return nil, err
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if m := famMiscRegistrationCreate.FindStringSubmatch(line); m != nil && created[m[1]] == "" {
				created[m[1]] = strings.TrimPrefix(name, "migrations/") + ":" + strconv.Itoa(i+1)
			}
		}
	}
	if len(created) == 0 {
		return nil, fmt.Errorf("no migration of %d creates a server_process table", len(names))
	}
	var problems []string
	for _, table := range slices.Sorted(maps.Keys(created)) {
		if cite := tables[table]; cite != created[table] {
			problems = append(problems, fmt.Sprintf("registry table %s, created at %s, is cited as %q", table, created[table], cite))
		}
		if _, allowed := allowances[table]; !allowed {
			problems = append(problems, fmt.Sprintf("registry table %s, created at %s, has no recovery start allowance", table, created[table]))
		}
	}
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		if created[table] == "" {
			problems = append(problems, fmt.Sprintf("registry table %s is created by no migration", table))
		}
	}
	return problems, nil
}

// TestFamMiscServingProcessTablesAreTheRegistryTables holds famMiscServingProcessTables and the
// recovery start's allowances to the registry tables the migrations create, with a must-fail
// control for each way they part.
func TestFamMiscServingProcessTablesAreTheRegistryTables(t *testing.T) {
	t.Parallel()
	judge := func(tables map[string]string, allowances map[string]recoveryStartupAllowance) []string {
		t.Helper()
		problems, err := famMiscRegistrationTableProblems(store.Migrations(), tables, allowances)
		if err != nil {
			t.Fatal(err)
		}
		return problems
	}
	for _, problem := range judge(famMiscServingProcessTables, recoveryStartupAllowances) {
		t.Error(problem)
	}
	const table = "server_process_version_forms"
	unlisted := maps.Clone(famMiscServingProcessTables)
	delete(unlisted, table)
	unallowed := maps.Clone(recoveryStartupAllowances)
	delete(unallowed, table)
	miscited := maps.Clone(famMiscServingProcessTables)
	miscited[table] = "20261222010750_server_processes_version_forms.up.sql:22"
	invented := maps.Clone(famMiscServingProcessTables)
	invented["server_process_invented"] = "20261222010750_server_processes_version_forms.up.sql:23"
	for _, control := range []struct {
		name       string
		tables     map[string]string
		allowances map[string]recoveryStartupAllowance
		want       string
	}{
		{"a registry table the list leaves out", unlisted, recoveryStartupAllowances, "registry table " + table + ", created at 20261222010750_server_processes_version_forms.up.sql:23, is cited as \"\""},
		{"a registry table with no recovery allowance", famMiscServingProcessTables, unallowed, "registry table " + table + ", created at 20261222010750_server_processes_version_forms.up.sql:23, has no recovery start allowance"},
		{"a cite of another line", miscited, recoveryStartupAllowances, "is cited as \"20261222010750_server_processes_version_forms.up.sql:22\""},
		{"a table no migration creates", invented, recoveryStartupAllowances, "registry table server_process_invented is created by no migration"},
	} {
		problems := judge(control.tables, control.allowances)
		if len(problems) != 1 || !strings.Contains(problems[0], control.want) {
			t.Errorf("%s must fail naming %q alone, got %q", control.name, control.want, problems)
			continue
		}
		t.Logf("must-fail control %s: %s", control.name, problems[0])
	}
}

// famMiscSelectPriorRows is the rows of snap, one side's prior state, the check holds
// (famMiscSelection), none of famMiscServingProcessTables among them: its seed rows, by seed, the
// transactions B's builder on that side ran until it returned; each row the background work of a
// step of writers committed in that step's closed window after it returned, on every route, which
// no read takes values from; each token row whose token a request of that builder carried
// (famMiscTokenUse.heldFor), stamped or not, so a stamp one side's builder made and the other's did
// not leaves both rows held and paired; the rows its own request's delta changed or deleted; and the
// rows sites read, keyed and conflict sites by the values of requestValues (famMiscRequestValues)
// and of every row held, to a fixpoint, keyed and matched sites by their constants, a conflict site
// on every unique index unique names (famMiscConflictPlan). Each round, a value that parses as a
// uuid joins the values in its canonical spelling too, as B canonicalizes a uuid it reads by
// (postgresUUID, api/project_scope.go:316 at B ccd91893), and a block's address, owner#block, joins them
// as its owner too, as B reads the document of a node's address by split_part(id, '#', 1)
// (StaleSQL, refs/reasoning_nodes.go:188).
func famMiscSelectPriorRows(snap identifierEffectSnapshot, seed identifierXactWindow, writers []famMiscWriterWindow, tokens famMiscTokenUse, delta *identifierRequestEffectDelta, sites []famMiscReadSite, requestValues []string, unique famMiscUniqueSchema) famMiscSelection {
	sel := famMiscSelection{closure: map[string]bool{}}
	values := sel.closure
	for _, v := range requestValues {
		values[v] = true
	}
	held := func(table, key string, row map[string]json.RawMessage, reason string) bool {
		if sel.add(table, key, reason) {
			famMiscValuesOf(row, values)
			return true
		}
		return false
	}
	for _, table := range famMiscPriorTables(snap) {
		if famMiscServingProcessTables[table] != "" {
			continue
		}
		got, _ := famMiscPriorTable(snap, table)
		changed := map[string]bool{}
		if delta != nil {
			for _, r := range delta.Tables[table] {
				if op, _ := r.Columns["operation"].(string); op != "added" {
					changed[r.Key] = true
				}
			}
		}
		for _, key := range slices.Sorted(maps.Keys(got.Rows)) {
			row := got.Rows[key]
			if x, err := strconv.ParseUint(got.XMin[key], 10, 64); err == nil {
				if seed.xid32Own(x, false) {
					held(table, key, row, "seed")
				}
				if w, ok := famMiscContinuationOf(x, writers); ok {
					sel.add(table, key, "continuation of "+w.name())
				}
			}
			if why := tokens.heldFor(table, row); why != "" {
				held(table, key, row, why)
			}
			if dk, ok := famMiscDeltaKey(got.PrimaryKey, row); ok && changed[dk] {
				held(table, key, row, "request")
			}
		}
	}
	plans := make([][][]famMiscConflictColumn, len(sites))
	wholeConflict := make([]bool, len(sites))
	for i, site := range sites {
		if site.Rule == famMiscReadConflict {
			plans[i], wholeConflict[i] = famMiscConflictPlan(site, unique)
		}
	}
	scalars := map[string]map[string]map[string]string{}
	scalarsOf := func(table string, got identifierSnapshotTable) map[string]map[string]string {
		if scalars[table] == nil {
			scalars[table] = make(map[string]map[string]string, len(got.Rows))
			for key, row := range got.Rows {
				scalars[table][key] = famMiscRowScalars(row)
			}
		}
		return scalars[table]
	}
	for {
		sel.rounds++
		took := false
		for v := range maps.Clone(values) {
			if id, err := uuid.Parse(v); err == nil {
				values[id.String()] = true
			}
			if owner, _, block := strings.Cut(v, "#"); block && owner != "" {
				values[owner] = true
			}
		}
		lowered := make(map[string]bool, len(values))
		for v := range values {
			lowered[strings.ToLower(v)] = true
		}
		for i, site := range sites {
			got, ok := famMiscPriorTable(snap, site.Table)
			if !ok || famMiscServingProcessTables[site.Table] != "" {
				continue
			}
			whole := site.Rule == famMiscReadWhole || site.Rule == famMiscReadUnclassified || wholeConflict[i]
			if whole {
				if sel.whole == nil {
					sel.whole = map[string]bool{}
				}
				sel.whole[site.Table] = true
			}
			for _, key := range slices.Sorted(maps.Keys(got.Rows)) {
				if !whole {
					row := scalarsOf(site.Table, got)[key]
					var reads bool
					switch site.Rule {
					case famMiscReadKeyed:
						reads = famMiscKeysHeld(row, site.Keys, values) && famMiscPrefixHeld(row, site.Prefix, lowered) && famMiscMatchHeld(row, site.Match)
					case famMiscReadMatched:
						reads = famMiscMatchHeld(row, site.Match)
					case famMiscReadConflict:
						reads = famMiscConflictHeld(row, plans[i], values)
					}
					if !reads {
						continue
					}
				}
				if held(site.Table, key, got.Rows[key], "read "+site.Pos) {
					took = true
				}
			}
		}
		if !took {
			break
		}
	}
	return sel
}

// famMiscKeysHeld reports whether every one of keys, columns of a row whose scalars are row, holds
// a value of values.
func famMiscKeysHeld(row map[string]string, keys []string, values map[string]bool) bool {
	for _, col := range keys {
		if v, ok := row[col]; !ok || !values[v] {
			return false
		}
	}
	return true
}

// famMiscPrefixHeld reports whether every one of cols, in a row whose scalars are row, starts,
// lowercased, with a value of lowered, the closure's values lowercased: the rows an id prefix's
// range reads (uuidRange lowercases its prefix, refs/prefix.go:618-650 at B).
func famMiscPrefixHeld(row map[string]string, cols []string, lowered map[string]bool) bool {
	for _, col := range cols {
		v, ok := row[col]
		if !ok {
			return false
		}
		v = strings.ToLower(v)
		starts := false
		for n := 1; n <= len(v) && !starts; n++ {
			starts = lowered[v[:n]]
		}
		if !starts {
			return false
		}
	}
	return true
}

// famMiscMatchHeld reports whether every column of match, in a row whose scalars are row, holds one
// of the constants match names for it.
func famMiscMatchHeld(row map[string]string, match map[string][]string) bool {
	for col, consts := range match {
		if v, ok := row[col]; !ok || !slices.Contains(consts, v) {
			return false
		}
	}
	return true
}

// famMiscConflictColumn is one column a unique index meets an inserted row on: the row's value
// must be a value of the closure where the inserted value is bound, or one of consts, the constants
// inserted or defaulted.
type famMiscConflictColumn struct {
	column string
	bound  bool
	consts []string
}

// famMiscConflictPlan is, for site, an INSERT's ON CONFLICT with no target, the columns each unique
// index of its table meets a row on: Postgres refuses or skips the insert on a row any of them
// holds alike. An index on a column the insert leaves to a fresh default (an identity, a sequence,
// a random UUID, the clock) or to NULL meets no row; an index on an expression, or on a column
// inserted or defaulted to a value of unknown kind, makes the read whole.
func famMiscConflictPlan(site famMiscReadSite, unique famMiscUniqueSchema) (plan [][]famMiscConflictColumn, whole bool) {
	for _, index := range unique.indexes[site.Table] {
		if index.expression {
			return nil, true
		}
		var cols []famMiscConflictColumn
		meets := true
		for _, col := range index.columns {
			if v, ok := site.Inserted[col]; ok {
				if v.Unknown {
					return nil, true
				}
				cols = append(cols, famMiscConflictColumn{column: col, bound: v.Bound, consts: v.Const})
				continue
			}
			switch kind := unique.defaults[site.Table][col]; {
			case kind == famMiscDefaultFresh, kind == famMiscDefaultNull && !index.nullsNotDistinct:
				meets = false
			case strings.HasPrefix(kind, "="):
				cols = append(cols, famMiscConflictColumn{column: col, consts: []string{kind[1:]}})
			default:
				return nil, true
			}
		}
		if meets {
			plan = append(plan, cols)
		}
	}
	return plan, false
}

// famMiscConflictHeld reports whether a row whose scalars are row meets one index of plan.
func famMiscConflictHeld(row map[string]string, plan [][]famMiscConflictColumn, values map[string]bool) bool {
	return slices.ContainsFunc(plan, func(cols []famMiscConflictColumn) bool {
		return !slices.ContainsFunc(cols, func(c famMiscConflictColumn) bool {
			v, ok := row[c.column]
			return !ok || !(c.bound && values[v] || slices.Contains(c.consts, v))
		})
	})
}

// famMiscUniqueIndex is one unique index of a table as the catalog names it: its columns, whether
// it indexes an expression, and whether it holds NULLs not distinct.
type famMiscUniqueIndex struct {
	columns                      []string
	expression, nullsNotDistinct bool
}

// famMiscUniqueSchema is, by table, its unique indexes, and by table and column the kind of the
// column's default: famMiscDefaultFresh, famMiscDefaultNull, "=" and a constant, or unknown.
type famMiscUniqueSchema struct {
	indexes  map[string][]famMiscUniqueIndex
	defaults map[string]map[string]string
}

const (
	famMiscDefaultFresh = "fresh"
	famMiscDefaultNull  = "null"
)

// famMiscFreshDefaults begin each default whose every value is new: a sequence, a random UUID, the
// clock.
var famMiscFreshDefaults = []string{"nextval(", "gen_random_uuid()", "uuid_generate_v4()", "now()", "CURRENT_TIMESTAMP", "clock_timestamp()", "statement_timestamp()", "transaction_timestamp()"}

// famMiscDefaultKind is the kind of a column's default, as information_schema writes it (def, nil
// for none): fresh for an identity or a famMiscFreshDefaults one, null for none, "=" and its text
// for a quoted literal of a scalar type, a boolean or a number, and unknown for any other, a
// generated column's among them.
func famMiscDefaultKind(def *string, identity, generated bool) string {
	switch {
	case identity:
		return famMiscDefaultFresh
	case generated:
		return "unknown"
	case def == nil:
		return famMiscDefaultNull
	}
	d := *def
	for _, fresh := range famMiscFreshDefaults {
		if strings.HasPrefix(d, fresh) {
			return famMiscDefaultFresh
		}
	}
	if m := famMiscQuotedDefault.FindStringSubmatch(d); m != nil {
		return "=" + strings.ReplaceAll(m[1], "''", "'")
	}
	if _, err := strconv.ParseFloat(d, 64); err == nil || d == "true" || d == "false" {
		return "=" + d
	}
	return "unknown"
}

var famMiscQuotedDefault = regexp.MustCompile(`^'((?:[^']|'')*)'::[a-z ]+$`)

// famMiscReadUniqueSchema reads famMiscUniqueSchema from s's database's catalog.
func famMiscReadUniqueSchema(t *testing.T, s *identifierRoleStack) famMiscUniqueSchema {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out := famMiscUniqueSchema{indexes: map[string][]famMiscUniqueIndex{}, defaults: map[string]map[string]string{}}
	rows, err := s.Pool.Query(ctx, `
		SELECT c.relname::text, ix.indexprs IS NOT NULL, ix.indnullsnotdistinct,
			array(SELECT a.attname::text FROM unnest(ix.indkey::int2[]) WITH ORDINALITY AS k(attnum, n)
				JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = k.attnum ORDER BY k.n)
		FROM pg_index ix JOIN pg_class c ON c.oid = ix.indrelid
		WHERE ix.indisunique AND c.relnamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatalf("%s: read the unique indexes: %v", s.Role, err)
	}
	for rows.Next() {
		var table string
		var index famMiscUniqueIndex
		if err := rows.Scan(&table, &index.expression, &index.nullsNotDistinct, &index.columns); err != nil {
			t.Fatalf("%s: read a unique index: %v", s.Role, err)
		}
		out.indexes[table] = append(out.indexes[table], index)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: read the unique indexes: %v", s.Role, err)
	}
	cols, err := s.Pool.Query(ctx, `
		SELECT table_name::text, column_name::text, column_default, is_identity = 'YES', is_generated = 'ALWAYS'
		FROM information_schema.columns WHERE table_schema = 'public'`)
	if err != nil {
		t.Fatalf("%s: read the column defaults: %v", s.Role, err)
	}
	for cols.Next() {
		var table, column string
		var def *string
		var identity, generated bool
		if err := cols.Scan(&table, &column, &def, &identity, &generated); err != nil {
			t.Fatalf("%s: read a column default: %v", s.Role, err)
		}
		if out.defaults[table] == nil {
			out.defaults[table] = map[string]string{}
		}
		out.defaults[table][column] = famMiscDefaultKind(def, identity, generated)
	}
	cols.Close()
	if err := cols.Err(); err != nil {
		t.Fatalf("%s: read the column defaults: %v", s.Role, err)
	}
	return out
}

// famMiscIdentities is, by table, each integer identity column (a sequence or identity default),
// each column holding an id of another table's identity, with that table, and each column holding
// a transaction id (xids): a column of type xid or xid8, or one of famMiscTransactionIDColumns.
type famMiscIdentities struct {
	own   map[string]map[string]bool
	holds map[string]map[string]string
	xids  map[string]map[string]bool
}

// famMiscEventIDHolders are the columns that hold an events.id with no foreign key saying so, each
// from its migration (store/migrations at B ccd91893, and delivery_intents' at B d00d0711). A cursor
// column holding an events.id, such as word_records_cursor.event_id, names a position in the
// events' order and no row, and is none.
var famMiscEventIDHolders = map[string]string{
	"answer_agreements.answer_event_id":              "20261206012053_answer_agreements.up.sql:38",
	"comment_fallback_copies.event_id":               "20261101180039_comment_fallback_copies.up.sql:44",
	"search_text_versions.event_id":                  "20261120021308_search_text_versions.up.sql:118",
	"word_questions.event_id":                        "20261119050003_word_questions.up.sql:44",
	"outbox_role_copy_expiries.event_id":             "20261124134448_outbox_role_copy_expiries.up.sql:67",
	"outbox_role_undelivered_notes.event_id":         "20261124134448_outbox_role_copy_expiries.up.sql:92",
	"merge_bot_person_order_journal.answer_event_id": "20261213191810_merge_bot_person_order_journal.up.sql:4",
	"graph_nodes.source_event":                       "20261109013400_graph_store.up.sql:10,46",
	"graph_tuples.source_event":                      "20261109013400_graph_store.up.sql:10,61",
	"priority_nodes.source_event":                    "20261112024320_priority_nodes.up.sql:53",
	"priority_tuples.source_event":                   "20261112024320_priority_nodes.up.sql:66",
	"workflow_nodes.source_event":                    "20261116235202_workflow_nodes.up.sql:43",
	"workflow_tuples.source_event":                   "20261116235202_workflow_nodes.up.sql:56",
	"delivery_intents.event_id":                      "20261222210717_delivery_intents.up.sql:57",
	"delivery_intents.receipt_event_id":              "20261222210717_delivery_intents.up.sql:73",
}

// famMiscTransactionIDColumns are the columns that hold a transaction id as text, each from its
// migration. A transaction id is its database's own counter, which two databases never share, so the
// prior-state image reads none of them, as it reads no timestamp.
var famMiscTransactionIDColumns = map[string]string{
	"artifact_versions.doc_update_row": "20261103085452_artifact_versions_render_stamp.up.sql:14,34",
}

// famMiscMeasuredColumns are the columns that hold a measured duration, each from its migration: a
// clock reading of the writing process, which no request or row sets, so the prior-state image reads
// none of them, as it reads no timestamp.
var famMiscMeasuredColumns = map[string]string{
	"near_copy_checks.read_ms": "20261125005337_near_copy_checks_read_time.up.sql:8,29",
}

// famMiscReadIdentities reads the integer identity columns of s's database, the columns a foreign
// key names as holding one, those of famMiscEventIDHolders the schema has, and its transaction id
// columns. A column with no default has a NULL column_default, under which a LIKE is NULL, so that
// test counts as false: such a column has no sequence default.
func famMiscReadIdentities(t *testing.T, s *identifierRoleStack) famMiscIdentities {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ids := famMiscIdentities{own: map[string]map[string]bool{}, holds: map[string]map[string]string{}, xids: map[string]map[string]bool{}}
	columns := map[string]bool{}
	rows, err := s.Pool.Query(ctx, `
		SELECT table_name, column_name, data_type IN ('smallint', 'integer', 'bigint')
			AND (is_identity = 'YES' OR coalesce(column_default LIKE 'nextval(%', false)),
			udt_name IN ('xid', 'xid8')
		FROM information_schema.columns WHERE table_schema = 'public'`)
	if err != nil {
		t.Fatalf("%s: read the integer identity columns: %v", s.Role, err)
	}
	for rows.Next() {
		var table, column string
		var identity, xid bool
		if err := rows.Scan(&table, &column, &identity, &xid); err != nil {
			t.Fatalf("%s: read an identity column: %v", s.Role, err)
		}
		columns[table+"."+column] = true
		if identity {
			if ids.own[table] == nil {
				ids.own[table] = map[string]bool{}
			}
			ids.own[table][column] = true
		}
		if xid || famMiscTransactionIDColumns[table+"."+column] != "" {
			if ids.xids[table] == nil {
				ids.xids[table] = map[string]bool{}
			}
			ids.xids[table][column] = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: read the integer identity columns: %v", s.Role, err)
	}
	hold := func(table, column, target string) {
		if ids.holds[table] == nil {
			ids.holds[table] = map[string]string{}
		}
		ids.holds[table][column] = target
	}
	fks, err := s.Pool.Query(ctx, `
		SELECT src.relname, sa.attname, dst.relname, da.attname
		FROM pg_constraint c
		JOIN pg_class src ON src.oid = c.conrelid
		JOIN pg_class dst ON dst.oid = c.confrelid
		CROSS JOIN LATERAL unnest(c.conkey, c.confkey) AS k(src_att, dst_att)
		JOIN pg_attribute sa ON sa.attrelid = c.conrelid AND sa.attnum = k.src_att
		JOIN pg_attribute da ON da.attrelid = c.confrelid AND da.attnum = k.dst_att
		WHERE c.contype = 'f' AND src.relnamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatalf("%s: read the foreign keys: %v", s.Role, err)
	}
	for fks.Next() {
		var table, column, target, targetColumn string
		if err := fks.Scan(&table, &column, &target, &targetColumn); err != nil {
			t.Fatalf("%s: read a foreign key: %v", s.Role, err)
		}
		if ids.own[target][targetColumn] {
			hold(table, column, target)
		}
	}
	fks.Close()
	if err := fks.Err(); err != nil {
		t.Fatalf("%s: read the foreign keys: %v", s.Role, err)
	}
	for holder := range famMiscEventIDHolders {
		if columns[holder] && ids.own["events"]["id"] {
			table, column, _ := strings.Cut(holder, ".")
			hold(table, column, "events")
		}
	}
	return ids
}

// TestFamMiscReadIdentitiesClassesColumnsWithNoDefault holds famMiscReadIdentities to a schema whose
// integer columns are a serial, an identity, a column with no default, a column whose default is a
// constant and a foreign key to the serial: the serial and the identity are identities, the
// foreign key holds the serial's table, and the column with no default and the constant one are
// neither, read without a NULL from the catalog.
func TestFamMiscReadIdentitiesClassesColumnsWithNoDefault(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, statement := range []string{
		`create table ctl_events (id bigserial primary key, seq integer not null, note text)`,
		`create table ctl_attempts (id integer generated always as identity primary key, attempt int not null,
			tries smallint not null default 0, event_id bigint references ctl_events (id))`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	ids := famMiscReadIdentities(t, &identifierRoleStack{Role: "control", Pool: pool})
	want := map[string]map[string]bool{"ctl_events": {"id": true}, "ctl_attempts": {"id": true}}
	if !maps.EqualFunc(ids.own, want, func(a, b map[string]bool) bool { return maps.Equal(a, b) }) {
		t.Errorf("identity columns %v, want %v", ids.own, want)
	}
	if holds := ids.holds["ctl_attempts"]; len(holds) != 1 || holds["event_id"] != "ctl_events" {
		t.Errorf("held identities %v, want ctl_attempts.event_id holding ctl_events", ids.holds)
	}
}

// TestFamMiscReadIdentitiesHoldsTheCitedColumns holds famMiscReadIdentities to a schema with the
// columns its lists cite: each source_event of famMiscEventIDHolders and delivery_intents' event_id
// and receipt_event_id hold the events' identity, while its event_seq, an owner's own sequence,
// does not; an xid8 column and artifact_versions.doc_update_row hold a transaction id, and a text
// column and near_copy_checks.read_ms are neither.
func TestFamMiscReadIdentitiesHoldsTheCitedColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	statements := []string{
		`create table events (id bigserial primary key, type text not null)`,
		`create table question_document_revisions (artifact_id uuid not null, weight bigint not null, xid xid8 not null default pg_current_xact_id())`,
		`create table artifact_versions (id uuid primary key, doc_update_row text, markdown text)`,
		`create table near_copy_checks (id uuid primary key, read_ms integer)`,
		`create table delivery_intents (id uuid primary key, event_id bigint, event_seq bigint, receipt_event_id bigint)`,
	}
	sources := []string{"graph_nodes", "graph_tuples", "priority_nodes", "priority_tuples", "workflow_nodes", "workflow_tuples"}
	for _, table := range sources {
		statements = append(statements, `create table `+table+` (id text primary key, source_event bigint not null)`)
	}
	for _, statement := range statements {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	ids := famMiscReadIdentities(t, &identifierRoleStack{Role: "control", Pool: pool})
	for _, table := range sources {
		if ids.holds[table]["source_event"] != "events" {
			t.Errorf("%s.source_event must hold the events' identity (%s): %v", table, famMiscEventIDHolders[table+".source_event"], ids.holds[table])
		}
	}
	if want := map[string]string{"event_id": "events", "receipt_event_id": "events"}; !maps.Equal(ids.holds["delivery_intents"], want) {
		t.Errorf("delivery_intents holds %v, want %v (%s, %s)", ids.holds["delivery_intents"], want,
			famMiscEventIDHolders["delivery_intents.event_id"], famMiscEventIDHolders["delivery_intents.receipt_event_id"])
	}
	want := map[string]map[string]bool{"question_document_revisions": {"xid": true}, "artifact_versions": {"doc_update_row": true}}
	if !maps.EqualFunc(ids.xids, want, func(a, b map[string]bool) bool { return maps.Equal(a, b) }) {
		t.Errorf("transaction id columns %v, want %v", ids.xids, want)
	}
}

// famMiscIntID is an integer a row holds as an identity of space, a table: its own row's (own), or
// another table's that the row's column holds.
type famMiscIntID struct {
	space, value string
	own          bool
}

func (id famMiscIntID) token() string { return "int:" + id.space + ":" + id.value }

// famMiscPriorInput is what famMiscPriorStateDiffs holds two prior states to: the rows of each
// side it holds (famMiscSelection), the integer identities, factsAt, by side, the serving
// processes of the window holding an instant, with each one's legion-facts passes inside it, by
// which a computed_build binds (identifierFactsPassBuild), nil binding none, and writers, by side,
// the writer windows recorded on that side's database (famMiscResolutionAtImage). logf names a
// computed_build that binds to no window or no single passing process.
type famMiscPriorInput struct {
	kept       [2]famMiscSelection
	identities famMiscIdentities
	factsAt    func(side int, at time.Time) ([]identifierFactsProcess, bool)
	writers    [2][]famMiscWriterWindow
	logf       func(format string, args ...any)
}

func famMiscIsUUID(token string) bool { return identifierUUIDPattern.FindString(token) == token }

// famMiscRowValue is the value of row, a row of table on one side whose xmin is xmin, as the
// prior-state check and the binding pass both read it: each column as famMiscPriorValue reads it,
// then each reading of what a writer mints in place of what it minted (a token's prefix, an
// ask.opened event's own id, a resolution's at, a sign-in's secrets), so a row pairs by what its
// builder wrote whichever of the two checks reads it.
func famMiscRowValue(table, xmin string, row map[string]json.RawMessage, identities famMiscIdentities, writers []famMiscWriterWindow) map[string]any {
	value := make(map[string]any, len(row))
	for col, raw := range row {
		value[col] = famMiscPriorValue(table, col, raw, identities)
	}
	famMiscTokenPrefixImage(table, value)
	famMiscOpenedEventImage(table, value)
	famMiscResolutionAtImage(table, value, xmin, writers)
	famMiscSignInImage(table, value, xmin, writers)
	return value
}

// famMiscPriorImage is v, a value of a prior-state row of side, as two rows pair by it: what each
// database or writer generates on its own (a time, an unbound UUID, an integer identity of the
// row's own table) is masked, and what binder has bound is written as its B-shared counterpart, so
// rows pair by what their builders wrote.
func famMiscPriorImage(v any, side int, binder *identifierIDBinder) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, x := range tv {
			out[k] = famMiscPriorImage(x, side, binder)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, x := range tv {
			out[i] = famMiscPriorImage(x, side, binder)
		}
		return out
	case famMiscIntID:
		token := tv.token()
		right, leftBound := binder.leftToRight[token]
		_, rightBound := binder.rightToLeft[token]
		switch {
		case side == 0 && leftBound:
			return right
		case side == 1 && rightBound:
			return token
		case side == 0 && rightBound && !tv.own:
			// B-own's unbound id has the text of a B-shared id bound to another, so its raw value
			// would meet that id's holders.
			return "\x00unbound:" + token
		case !tv.own:
			return token
		}
		return "\x00id:" + tv.space
	case string:
		if famMiscIsTimestamp(tv) {
			return "\x00time"
		}
		var b strings.Builder
		for _, token := range identifierEmbeddedTokens(tv) {
			right, leftBound := binder.leftToRight[token]
			_, rightBound := binder.rightToLeft[token]
			switch {
			case side == 0 && leftBound:
				token = right
			case side == 1 && rightBound:
			case famMiscIsUUID(token):
				token = "\x00uuid"
			}
			b.WriteString(token)
		}
		return b.String()
	}
	return v
}

// famMiscPriorBind binds the UUIDs and the own-table integer identities l and r, the values of a B-own
// and a B-shared row of table that pair, hold at the same places, in order.
func famMiscPriorBind(table string, l, r any, binder *identifierIDBinder) error {
	switch lv := l.(type) {
	case map[string]any:
		rv, _ := r.(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(lv)) {
			if err := famMiscPriorBind(table, lv[k], rv[k], binder); err != nil {
				return err
			}
		}
	case []any:
		rv, _ := r.([]any)
		for i := range min(len(lv), len(rv)) {
			if err := famMiscPriorBind(table, lv[i], rv[i], binder); err != nil {
				return err
			}
		}
	case famMiscIntID:
		if rv, ok := r.(famMiscIntID); ok && lv.own && rv.own && lv.space == rv.space {
			return binder.BindPair(lv.token(), rv.token(), "b-on-h-database prior state "+table+" integer identity")
		}
	case string:
		rs, _ := r.(string)
		lt, rt := identifierEmbeddedTokens(lv), identifierEmbeddedTokens(rs)
		for i := range min(len(lt), len(rt)) {
			if famMiscIsUUID(lt[i]) && famMiscIsUUID(rt[i]) {
				if err := binder.BindPair(lt[i], rt[i], "b-on-h-database prior state "+table); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// famMiscPriorStateDiffs is each row the two sides hold (in.kept) that pairs with no held row of
// the other side's, once binder binds what is generated. Rows pair where their images agree: each
// value with every timestamp masked, each token binder holds replaced by its right-hand
// counterpart and each other UUID masked; request_keys.response read through as the effect
// comparison reads it (famMiscStoredAnswer); a doc_updates.update read as the document its
// artifact's updates build through its version (famMiscDocUpdateImages); an agent token's prefix
// read as the slice of the token its token_hash names (famMiscTokenPrefixImage); an ask.opened
// event's opened_event_id read as the row's own id (famMiscOpenedEventImage); the at of a
// graph_tuples resolution value read as a time its writer minted (famMiscResolutionAtImage); an
// integer identity of the row's own table masked and any other one a column holds written as its
// binding, or as itself where none binds it; and an issue_facts_computed.computed_build written as
// the passes of the one process that ran the window holding its computed_at, where
// identifierFactsPassBuild binds it. Each side's one backlink_counts.storage binds to the other's
// (famMiscBindKeptCountStorage). A pair binds the UUIDs and the own-table integer identities its
// two rows hold, in order, so rows pair first where exactly one row of each side has an image,
// whose bindings can tell apart rows a later image holds alike; once none pairs so, the rows of the
// first table with an image on both sides pair in key order. A pair whose ids binder refuses, as
// not one to one, pairs neither. Once nothing pairs, each unpaired held row whose key maps through
// binder to a row of the other side's that no hold holds (counterpartKey) holds that row, and the
// rows pair again, until no new row is held. A B-own row left unpaired with a B-shared row of its
// table and key that H wrote first, differing only in the ids H's write generated (firstWrite), is
// named derived by that rule.
func famMiscPriorStateDiffs(own, shared identifierEffectSnapshot, in famMiscPriorInput, binder *identifierIDBinder) []famMiscPriorDiff {
	type row struct {
		key, xmin       string
		value           map[string]any
		paired, refused bool
	}
	logf := in.logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	snaps := [2]identifierEffectSnapshot{own, shared}
	rows := [2]map[string][]*row{{}, {}}
	held := map[string]bool{}
	var documents [2]map[string]any
	var documentsRead [2]bool
	load := func(side int, table, key string) {
		got, _ := famMiscPriorTable(snaps[side], table)
		if table == "doc_updates" && !documentsRead[side] {
			documentsRead[side] = true
			documents[side] = famMiscDocUpdateImages(got, func(format string, args ...any) {
				logf("prior state %s doc_updates: "+format, append([]any{famMiscPriorSides[side]}, args...)...)
			})
		}
		value := famMiscRowValue(table, got.XMin[key], got.Rows[key], in.identities, in.writers[side])
		if document, ok := documents[side][key]; ok && table == "doc_updates" {
			value["update"] = document
		}
		if table == "issue_facts_computed" && in.factsAt != nil {
			famMiscBindFactsBuild(side, key, value, in.factsAt, logf)
		}
		rows[side][table] = append(rows[side][table], &row{key: key, xmin: got.XMin[key], value: value})
	}
	for side, snap := range snaps {
		for table := range in.kept[side].rows {
			got, ok := famMiscPriorTable(snap, table)
			if !ok {
				continue
			}
			held[table] = true
			for _, key := range slices.Sorted(maps.Keys(got.Rows)) {
				if in.kept[side].holds(table, key) {
					load(side, table, key)
				}
			}
		}
	}
	var counts [2][]map[string]any
	for side := range 2 {
		for _, r := range rows[side]["backlink_counts"] {
			counts[side] = append(counts[side], r.value)
		}
	}
	famMiscBindKeptCountStorage(counts, binder, logf)
	names := slices.Sorted(maps.Keys(held))
	// pair pairs table's unpaired rows of each image both sides hold, where unique asks for exactly
	// one row of each side, and reports whether it took any.
	pair := func(table string, unique bool) bool {
		groups := [2]map[string][]*row{{}, {}}
		for side := range 2 {
			for _, r := range rows[side][table] {
				if r.paired || r.refused {
					continue
				}
				sig, _ := json.Marshal(famMiscPriorImage(r.value, side, binder))
				groups[side][string(sig)] = append(groups[side][string(sig)], r)
			}
		}
		took := false
		for _, sig := range slices.Sorted(maps.Keys(groups[0])) {
			l, r := groups[0][sig], groups[1][sig]
			if unique && (len(l) != 1 || len(r) != 1) {
				continue
			}
			for i := range min(len(l), len(r)) {
				took = true
				if famMiscPriorBind(table, l[i].value, r[i].value, binder) != nil {
					l[i].refused, r[i].refused = true, true
					continue
				}
				l[i].paired, r[i].paired = true, true
			}
		}
		return took
	}
	pairAll := func() {
		for {
			took := false
			for _, table := range names {
				took = pair(table, true) || took
			}
			if took {
				continue
			}
			for _, table := range names {
				if pair(table, false) {
					took = true
					break
				}
			}
			if !took {
				return
			}
		}
	}
	through := func(token string, side int) (string, bool) {
		if side == 0 {
			right, ok := binder.leftToRight[token]
			return right, ok
		}
		left, ok := binder.rightToLeft[token]
		return left, ok
	}
	// counterpartKey is key, a row's key on side, as binder maps it to the other side: each id it
	// holds that counterpart's, every other token itself; ok false where an id is unbound.
	counterpartKey := func(table, key string, side int) (string, bool) {
		decoded, err := decodeStrictJSON([]byte(key))
		cols, isObject := decoded.(map[string]any)
		if err != nil || !isObject {
			return "", false
		}
		out := make(map[string]any, len(cols))
		for col, v := range cols {
			raw, _ := json.Marshal(v)
			switch tv := famMiscPriorValue(table, col, raw, in.identities).(type) {
			case famMiscIntID:
				counterpart, bound := through(tv.token(), side)
				value, ok := strings.CutPrefix(counterpart, "int:"+tv.space+":")
				if !bound || !ok {
					return "", false
				}
				out[col] = json.Number(value)
			case string:
				var b strings.Builder
				for _, token := range identifierEmbeddedTokens(tv) {
					if counterpart, bound := through(token, side); bound {
						token = counterpart
					} else if famMiscIsUUID(token) {
						return "", false
					}
					b.WriteString(token)
				}
				out[col] = b.String()
			default:
				out[col] = v
			}
		}
		text, _ := json.Marshal(out)
		return string(text), true
	}
	// holdCounterparts holds, on the other side, each row whose key is an unpaired held row's
	// counterpartKey, for "mapped from <side>'s unpaired row", and reports whether it held any.
	holdCounterparts := func() bool {
		took := false
		for _, table := range names {
			for side := range 2 {
				other := 1 - side
				got, ok := famMiscPriorTable(snaps[other], table)
				if !ok {
					continue
				}
				var keys map[string]string
				for _, r := range rows[side][table] {
					if r.paired || r.refused {
						continue
					}
					key, mapped := counterpartKey(table, r.key, side)
					if !mapped {
						continue
					}
					if keys == nil {
						keys = map[string]string{}
						for theirs := range got.Rows {
							if decoded, err := decodeStrictJSON([]byte(theirs)); err == nil {
								text, _ := json.Marshal(decoded)
								keys[string(text)] = theirs
							}
						}
					}
					theirs, ok := keys[key]
					if !ok || in.kept[other].holds(table, theirs) {
						continue
					}
					in.kept[other].add(table, theirs, "mapped from "+famMiscPriorSides[side]+"'s unpaired row")
					load(other, table, theirs)
					took = true
				}
			}
		}
		return took
	}
	pairAll()
	for holdCounterparts() {
		pairAll()
	}
	// namedXMin is the xmin of the B-shared row whose own identity id names, if it holds one.
	namedXMin := func(id famMiscIntID) (string, bool) {
		got, ok := famMiscPriorTable(snaps[1], id.space)
		if !ok {
			return "", false
		}
		for key, cols := range got.Rows {
			for col := range in.identities.own[id.space] {
				if string(cols[col]) == id.value {
					return got.XMin[key], true
				}
			}
		}
		return "", false
	}
	// differing is each column whose images differ between r, a row of side, and o, a row of the
	// other side, but masked.
	differing := func(r, o *row, side int, masked string) []string {
		cols := map[string]bool{}
		for col := range r.value {
			cols[col] = true
		}
		for col := range o.value {
			cols[col] = true
		}
		var differ []string
		for _, col := range slices.Sorted(maps.Keys(cols)) {
			mine, _ := json.Marshal(famMiscPriorImage(r.value[col], side, binder))
			theirs, _ := json.Marshal(famMiscPriorImage(o.value[col], 1-side, binder))
			if col != masked && string(mine) != string(theirs) {
				differ = append(differ, col)
			}
		}
		return differ
	}
	// firstWrite names a B-own row r H wrote first on B-shared as row s: s's xmin committed in a
	// window of H's, r's in B's builder window of that window's entry, and every column but masked
	// whose images differ holds, on s, the id of a row whose xmin committed in a window of H's, a
	// value H's write generated. It is "" for any other pair.
	firstWrite := func(r, s *row, masked string) string {
		hw, hOK := famMiscWriterOf(s.xmin, in.writers[1])
		bw, bOK := famMiscWriterOf(r.xmin, in.writers[0])
		if !hOK || hw.build != "H" || !bOK || bw.build != "B" || bw.step != "builder" || bw.entry != hw.entry {
			return ""
		}
		for _, col := range differing(r, s, 0, masked) {
			id, holds := s.value[col].(famMiscIntID)
			if !holds || id.own {
				return ""
			}
			if xmin, named := namedXMin(id); !named || !famMiscHWrote(xmin, in.writers[1]) {
				return ""
			}
		}
		return "the copy of a row " + hw.name() + " wrote first"
	}
	// sequenceKey is the one column of table's primary key where that column is the table's own
	// sequence, as graph_tuples.seq is, a number each database draws for itself; "" otherwise.
	sequenceKey := func(table string) string {
		got, _ := famMiscPriorTable(snaps[0], table)
		if len(got.PrimaryKey) == 1 && in.identities.own[table][got.PrimaryKey[0]] {
			return got.PrimaryKey[0]
		}
		return ""
	}
	var diffs []famMiscPriorDiff
	for _, table := range names {
		var unpaired [2][]*row
		for side := range 2 {
			for _, r := range rows[side][table] {
				if !r.paired {
					unpaired[side] = append(unpaired[side], r)
				}
			}
		}
		// A B-own row's first write is the B-shared row of its key, or, where the key is only the
		// table's own sequence, the one B-shared row that is its first write with that sequence
		// masked and that is no other B-own row's; a row two such rows match, or whose one match
		// another row matches too, is named ambiguous.
		seq := sequenceKey(table)
		derived, notes := map[*row]string{}, map[*row]string{}
		if seq == "" {
			shared := map[string]*row{}
			for _, s := range unpaired[1] {
				shared[s.key] = s
			}
			for _, r := range unpaired[0] {
				if s := shared[r.key]; s != nil {
					derived[r] = firstWrite(r, s, "")
				}
			}
		} else {
			matches, claims := map[*row][]*row{}, map[*row]int{}
			for _, r := range unpaired[0] {
				for _, s := range unpaired[1] {
					if firstWrite(r, s, seq) != "" {
						matches[r] = append(matches[r], s)
						claims[s]++
					}
				}
			}
			for r, ms := range matches {
				switch {
				case len(ms) > 1:
					notes[r] = fmt.Sprintf("the copy of a row H wrote first, ambiguous: %d B-shared rows match it with %s masked", len(ms), seq)
				case claims[ms[0]] > 1:
					notes[r] = fmt.Sprintf("the copy of a row H wrote first, ambiguous: its one B-shared match with %s masked matches %d B-own rows", seq, claims[ms[0]])
				default:
					derived[r] = firstWrite(r, ms[0], seq)
				}
			}
			// Each row left without a first write names the other side's unpaired rows nearest it
			// with the sequence masked, by their own sequence and the columns that still differ.
			for side := range 2 {
				for _, r := range unpaired[side] {
					if derived[r] != "" || notes[r] != "" {
						continue
					}
					type near struct {
						seq    string
						differ []string
					}
					var nearest []near
					for _, o := range unpaired[1-side] {
						var n string
						if id, ok := o.value[seq].(famMiscIntID); ok {
							n = id.value
						}
						nearest = append(nearest, near{seq: n, differ: differing(r, o, side, seq)})
					}
					slices.SortFunc(nearest, func(a, b near) int {
						return cmp.Or(cmp.Compare(len(a.differ), len(b.differ)), cmp.Compare(a.seq, b.seq))
					})
					var named []string
					for _, n := range nearest[:min(len(nearest), 3)] {
						named = append(named, fmt.Sprintf("%s %s differing in %s", seq, n.seq, strings.Join(n.differ, ", ")))
					}
					notes[r] = fmt.Sprintf("%s's nearest rows with %s masked: %s", famMiscPriorSides[1-side], seq, cmp.Or(strings.Join(named, "; "), "none unpaired"))
				}
			}
		}
		for side := range 2 {
			for _, r := range unpaired[side] {
				d := famMiscPriorDiff{table: table, key: r.key, xmin: r.xmin, side: side, reasons: in.kept[side].rows[table][r.key], derived: derived[r], note: notes[r]}
				if table == "projects" {
					d.project, _ = r.value["key"].(string)
				}
				diffs = append(diffs, d)
			}
		}
	}
	return diffs
}

// famMiscDocFragment is the fragment of a document's Yjs state that docs keeps its tree in
// (fragmentName, docs/tree.go:24).
const famMiscDocFragment = "prosemirror"

// famMiscDocUpdateImages reads each doc_updates row of got as the document its artifact's rows build
// through its version: each element of the tree by its name, attributes and children and each text
// by its runs and their marks (famMiscXMLNodes). A Yjs update carries its writer's client id, a
// random number each document draws (crdt.New, ygo doc.go:1278), so two writers' bytes of one
// document differ while the document does not, and its block ids bind as the UUIDs they are. A row
// whose updates do not decode keeps its bytes, named through logf.
func famMiscDocUpdateImages(got identifierSnapshotTable, logf func(string, ...any)) map[string]any {
	type update struct {
		key     string
		version int64
		bytes   []byte
	}
	byArtifact := map[string][]update{}
	for key, row := range got.Rows {
		var artifact, hexed string
		var version int64
		if json.Unmarshal(row["artifact_id"], &artifact) != nil || json.Unmarshal(row["version"], &version) != nil || json.Unmarshal(row["update"], &hexed) != nil {
			logf("%s holds no artifact_id, version and update to decode", key)
			continue
		}
		raw, err := hex.DecodeString(strings.TrimPrefix(hexed, `\x`))
		if err != nil {
			logf("%s: its update is no hex: %v", key, err)
			continue
		}
		byArtifact[artifact] = append(byArtifact[artifact], update{key, version, raw})
	}
	out := map[string]any{}
	for artifact, updates := range byArtifact {
		slices.SortFunc(updates, func(a, b update) int { return cmp.Compare(a.version, b.version) })
		doc := crdt.New()
		for _, u := range updates {
			if err := crdt.ApplyUpdateV1(doc, u.bytes, nil); err != nil {
				logf("%s: decode artifact %s's updates through version %d: %v", u.key, artifact, u.version, err)
				break
			}
			out[u.key] = map[string]any{"document": famMiscXMLNodes(doc.GetXmlFragment(famMiscDocFragment))}
		}
	}
	return out
}

// famMiscXMLNodes is the children of f: each element as its name, attributes and children, and
// each text as its runs, each with its marks.
func famMiscXMLNodes(f *crdt.YXmlFragment) []any {
	out := []any{}
	f.EachChild(func(_ int, child crdt.XMLNode) bool {
		switch node := child.(type) {
		case *crdt.YXmlElement:
			out = append(out, map[string]any{"element": node.NodeName, "attributes": node.GetAttributeValues(), "children": famMiscXMLNodes(&node.YXmlFragment)})
		case *crdt.YXmlText:
			runs := []any{}
			for _, d := range node.ToDelta() {
				runs = append(runs, map[string]any{"insert": d.Insert, "marks": map[string]any(d.Attributes)})
			}
			out = append(out, map[string]any{"text": runs})
		default:
			out = append(out, fmt.Sprintf("\x00node of type %T", child))
		}
		return true
	})
	return out
}

// famMiscTokenPrefixImage reads the prefix of an agent token row of table as the slice of its token
// that it is (the plaintext's characters after PersonalAgentTokenPrefix, api/agent_tokens.go:185),
// so it is the token the row's token_hash names: each stack mints a token of each fixture name, and
// its prefix differs with its secret as its hash does.
func famMiscTokenPrefixImage(table string, value map[string]any) {
	if table != "agent_tokens" && table != "agent_read_tokens" {
		return
	}
	if hash, ok := value["token_hash"]; ok && value["prefix"] != nil {
		value["prefix"] = map[string]any{"slice of the token of": hash}
	}
}

// famMiscOwnEventID is the image of an ask.opened event's opened_event_id that names its own row.
const famMiscOwnEventID = "\x00the event's own id"

// famMiscOpenedEventImage reads an events row's payload.opened_event_id. Where it is the row's own
// id it is famMiscOwnEventID: B's broker writes an ask.opened event's own id there
// (jsonb_set(payload, '{opened_event_id}', to_jsonb(id)), events/broker.go:326 at B ccd91893), and
// each database numbers its events, so the event pairs, and its id binds, through its integer
// identity alone. In any other event it holds the id of the ask's ask.opened event (api/events.go:85,
// :657 at B ccd91893), which binds only through that event's own pair (famMiscHoldNamedEvents). An
// ask.opened event whose opened_event_id names another event stays as it is.
func famMiscOpenedEventImage(table string, value map[string]any) {
	if table != "events" {
		return
	}
	payload, _ := value["payload"].(map[string]any)
	id, _ := value["id"].(famMiscIntID)
	n, ok := payload["opened_event_id"].(json.Number)
	switch {
	case !ok || !id.own:
	case n.String() == id.value:
		payload["opened_event_id"] = famMiscOwnEventID
	case value["type"] != "ask.opened":
		payload["opened_event_id"] = famMiscIntID{space: "events", value: n.String()}
	}
}

// famMiscResolutionAtImage reads the at of an ask's resolution, as a graph_tuples resolution value
// holds it (ResolutionValue, asks/settle.go:532 at B ccd91893, the JSON of model.AskResolution,
// whose At docs/ask_row.go:153 mints), as a time minted inside its writer's window: where the
// row's xmin committed in a writer window of its side (writers) and the at lies inside that
// window's time, the at member's text is replaced by that writer's name and every other byte of
// the value is kept. An at outside the window, a time in any other member, or a value whose at
// member the text does not hold once, stays as it is.
func famMiscResolutionAtImage(table string, value map[string]any, xmin string, writers []famMiscWriterWindow) {
	text, ok := value["to_id"].(string)
	if table != "graph_tuples" || value["kind"] != "resolution" || !ok {
		return
	}
	var members map[string]json.RawMessage
	var at string
	if json.Unmarshal([]byte(text), &members) != nil || json.Unmarshal(members["at"], &at) != nil {
		return
	}
	minted, err := time.Parse(time.RFC3339Nano, at)
	x, xerr := strconv.ParseUint(xmin, 10, 64)
	quoted, _ := json.Marshal(at)
	member := `"at":` + string(quoted)
	if err != nil || xerr != nil || strings.Count(text, member) != 1 {
		return
	}
	for _, w := range writers {
		if w.xacts.xid32Own(x, false) && !minted.Before(w.time.Start) && !minted.After(w.time.End) {
			value["to_id"] = strings.Replace(text, member, `"at":"\u0000minted in the window of `+w.name()+`"`, 1)
			return
		}
	}
}

// famMiscSignInStep begins the step of a stack's start-up writes (famMiscWriterLog.started), the
// one window of its sign-in.
const famMiscSignInStep = "set-up start of "

// famMiscSignInImage reads the person's people row as the recorded sign-ins wrote it: its
// refresh_token, a secret each sign-in mints at random, as one a recorded sign-in minted, where the
// row's xmin committed no earlier than the latest sign-in window recorded on its side (writers),
// and its signin_epoch as one per recorded sign-in where it equals their number. Every other
// column, and an epoch of another number, is compared as it stands.
func famMiscSignInImage(table string, value map[string]any, xmin string, writers []famMiscWriterWindow) {
	if table != "people" || value["email"] != idRefPersonEmail {
		return
	}
	var signIns int
	var latest identifierXactWindow
	var latestXmax uint64
	for _, w := range writers {
		before, _, ok := w.xacts.bounds()
		if !strings.HasPrefix(w.step, famMiscSignInStep) || !ok {
			continue
		}
		signIns++
		if before.xmax >= latestXmax {
			latest, latestXmax = w.xacts, before.xmax
		}
	}
	x, err := strconv.ParseUint(xmin, 10, 64)
	if signIns == 0 || err != nil || (identifierXactWindow{Before: latest.Before, After: latest.Before}).xid32Own(x, true) {
		return
	}
	if value["refresh_token"] != nil {
		value["refresh_token"] = "\x00a refresh token a recorded sign-in minted"
	}
	if n, ok := value["signin_epoch"].(json.Number); ok && n.String() == strconv.Itoa(signIns) {
		value["signin_epoch"] = "\x00one epoch per recorded sign-in"
	}
}

// famMiscBindKeptCountStorage binds each side's backlink_counts.storage to the other's, values, by
// side, the backlink_counts rows held: a stored count's storage is its database's storage identity
// (keptCountStorage, refs/kept_counts.go:73 at B ccd91893, which store.StorageIdentity hashes over
// each counted relation's oid and file node), one value of each database, so the two databases'
// values pair once. A side holding more than one value binds none, and logf names it.
func famMiscBindKeptCountStorage(values [2][]map[string]any, binder *identifierIDBinder, logf func(string, ...any)) {
	var storages [2][]string
	for side := range 2 {
		seen := map[string]bool{}
		for _, v := range values[side] {
			if s, ok := v["storage"].(string); ok && s != "" && !seen[s] {
				seen[s] = true
				storages[side] = append(storages[side], s)
			}
		}
	}
	if len(storages[0]) != 1 || len(storages[1]) != 1 {
		if len(storages[0])+len(storages[1]) > 0 {
			logf("prior state backlink_counts: storage binds no pair, B-own holds %d values and B-shared %d", len(storages[0]), len(storages[1]))
		}
		return
	}
	if storages[0][0] == storages[1][0] {
		return
	}
	if err := binder.BindPair(storages[0][0], storages[1][0], "backlink_counts.storage"); err != nil {
		logf("prior state backlink_counts: storage binds no pair: %v", err)
	}
}

// famMiscWriterOf is the first of writers whose window holds xmin, the writer
// famMiscPriorStateClass names a row of that xmin by.
func famMiscWriterOf(xmin string, writers []famMiscWriterWindow) (famMiscWriterWindow, bool) {
	x, err := strconv.ParseUint(xmin, 10, 64)
	if err != nil {
		return famMiscWriterWindow{}, false
	}
	for _, w := range writers {
		if w.xacts.xid32Own(x, false) {
			return w, true
		}
	}
	return famMiscWriterWindow{}, false
}

// famMiscHWrote reports whether xmin committed in a window of H's (famMiscWriterOf).
func famMiscHWrote(xmin string, writers []famMiscWriterWindow) bool {
	w, ok := famMiscWriterOf(xmin, writers)
	return ok && w.build == "H"
}

// famMiscBetweenWriters names, for an xmin in no recorded window, the recorded windows of writers
// it committed between: the last that ended before it was assigned and the first that began
// after, each by the low 32 bits of its transaction snapshots' xmax, as a row's xmin holds them.
func famMiscBetweenWriters(xmin string, writers []famMiscWriterWindow) string {
	x, err := strconv.ParseUint(xmin, 10, 64)
	if err != nil {
		return "xmin unread"
	}
	last, next := "none recorded", "none recorded"
	var lastAt, nextAt uint64
	var lastSeen, nextSeen bool
	for _, w := range writers {
		before, after, ok := w.xacts.bounds()
		if !ok {
			continue
		}
		if ended := after.xmax & 0xffffffff; ended <= x && (!lastSeen || ended > lastAt) {
			last, lastAt, lastSeen = w.name(), ended, true
		}
		if began := before.xmax & 0xffffffff; began > x && (!nextSeen || began < nextAt) {
			next, nextAt, nextSeen = w.name(), began, true
		}
	}
	return fmt.Sprintf("committed after %s and before %s", last, next)
}

// famMiscContinuationWriters names, by table, the background work a step starts whose rows
// commit after the step returns, which a step's window waits for (awaitContinuations).
var famMiscContinuationWriters = map[string]string{
	"events":                 "the outbox's publish record",
	"graph_tuples":           "the outbox's delivered_to record or the decisions step's node backfill",
	"graph_nodes":            "the decisions step's node backfill",
	"search_term_stats":      "the term-statistics refresh",
	"search_term_totals":     "the term-statistics refresh",
	"search_coverage_counts": "the coverage fold",
	"doc_updates":            "the live-edit settlement",
}

// famMiscLateContinuation names d, a row in no recorded window, as a continuation that landed
// after its window closed: the work its table's continuation is (famMiscContinuationWriters) and
// the step whose window last began before its transaction was assigned, the one running as it
// began. It is "" for a table no continuation writes and for an xmin before every window.
func famMiscLateContinuation(d famMiscPriorDiff, writers []famMiscWriterWindow) string {
	writer, ok := famMiscContinuationWriters[d.table]
	if !ok {
		return ""
	}
	x, err := strconv.ParseUint(d.xmin, 10, 64)
	if err != nil {
		return ""
	}
	step, at, seen := "", uint64(0), false
	for _, w := range writers {
		before, _, ok := w.xacts.bounds()
		if !ok {
			continue
		}
		if began := before.xmax & 0xffffffff; began <= x && (!seen || began >= at) {
			step, at, seen = w.name(), began, true
		}
	}
	if !seen {
		return ""
	}
	return fmt.Sprintf("a continuation that landed after its window closed: %s, of %s", writer, step)
}

// famMiscContinuationOf is the step of writers whose background work committed x. A window
// recorded whole, as a stack's start-up is (started), keeps no transactions of its own apart, so
// it has none.
func famMiscContinuationOf(x uint64, writers []famMiscWriterWindow) (famMiscWriterWindow, bool) {
	for _, w := range writers {
		if w.own.Before != "" && w.xacts.xid32Own(x, false) && !w.own.xid32Own(x, false) {
			return w, true
		}
	}
	return famMiscWriterWindow{}, false
}

// famMiscCaseSteps: only the steps of entry's case hold continuations in that case, so an earlier
// case's continuation rows are compared in that case and are, in a later one, prior state classed
// by their writer like any other; a set-up step, which no case names, holds none.
func famMiscCaseSteps(writers []famMiscWriterWindow, entry string) []famMiscWriterWindow {
	return slices.DeleteFunc(slices.Clone(writers), func(w famMiscWriterWindow) bool { return w.entry != entry })
}

// famMiscContinuationSeeds is a diff for each row sel holds for seed on side whose xmin a step's
// background work committed there (famMiscContinuationOf), its finding naming that step: whichever
// step it is, B's, H's or W's, the check fails naming it (famMiscPriorRecord).
func famMiscContinuationSeeds(snap identifierEffectSnapshot, sel famMiscSelection, side int, writers []famMiscWriterWindow) []famMiscPriorDiff {
	var diffs []famMiscPriorDiff
	for _, table := range slices.Sorted(maps.Keys(sel.rows)) {
		got, _ := famMiscPriorTable(snap, table)
		for _, key := range slices.Sorted(maps.Keys(sel.rows[table])) {
			reasons := sel.rows[table][key]
			x, err := strconv.ParseUint(got.XMin[key], 10, 64)
			if !slices.Contains(reasons, "seed") || err != nil {
				continue
			}
			if w, ok := famMiscContinuationOf(x, writers); ok {
				diffs = append(diffs, famMiscPriorDiff{table: table, key: key, xmin: got.XMin[key], side: side, reasons: reasons,
					finding: "a continuation of " + w.name() + " counted as seed"})
			}
		}
	}
	return diffs
}

func famMiscWithFinding(diffs []famMiscPriorDiff, d famMiscPriorDiff) []famMiscPriorDiff {
	i := slices.IndexFunc(diffs, func(o famMiscPriorDiff) bool { return o.side == d.side && o.table == d.table && o.key == d.key })
	if i < 0 {
		return append(diffs, d)
	}
	if diffs[i].finding != "" {
		diffs[i].finding += "; "
	}
	diffs[i].finding += d.finding
	return diffs
}

// famMiscTokenTables are the tables of personal tokens whose row a request's authentication stamps
// with its use (lookUpPersonalToken's recordUse, api/agent_tokens.go:550-557 at B ccd91893).
var famMiscTokenTables = []string{"agent_tokens", "agent_read_tokens"}

// famMiscTokenInterval is how much later than a token's last use its next use is stamped:
// recordUse sets last_used_at = now() only where last_used_at < now() - interval '1 minute'
// (agentTokenUse, api/agent_tokens.go:59-63 at B ccd91893).
const famMiscTokenInterval = time.Minute

// famMiscTokenUnstamped is how much later than a token's last use a request may still leave it
// unstamped: a lookup that found the use not due, at most famMiscTokenInterval after it, keeps the
// token for up to identifierIdentityCacheTTL (identity.IdentityCacheTTL, 5 s,
// internal/dispatch/identity/cache.go:24 at B ccd91893 and H), and a request it serves makes no
// lookup and no stamp. A stamp still needs its now() past the last use plus famMiscTokenInterval.
const famMiscTokenUnstamped = famMiscTokenInterval + identifierIdentityCacheTTL

// famMiscUsedTokenRow is a token row as a read of its table found it: its table, id and token_hash
// in hex, its last use, whether it is revoked, and its columns but last_used_at as JSON, which show
// a change of any other.
type famMiscUsedTokenRow struct {
	table, id, hash string
	lastUsed        *time.Time
	revoked         bool
	other           string
}

// famMiscTokenRead is one read of a database's token rows, by table and id, with skew, the
// database's clock less the harness's across the read: at least skew[0], at most skew[1].
type famMiscTokenRead struct {
	rows map[[2]string]famMiscUsedTokenRow
	skew [2]time.Duration
}

// famMiscTokenUse is what a step's stamps of its tokens' use are judged on (famMiscJudgeTokenUse):
// the step, its database's token rows read as it began and as it returned, and each request the
// harness presented to that database in between, with its send and answer times
// (identifierRecordPresentation).
type famMiscTokenUse struct {
	step       string
	start, end famMiscTokenRead
	presented  []identifierPresentation
}

func (u famMiscTokenUse) used() map[[2]string]string {
	carried := map[string]bool{}
	for _, p := range u.presented {
		carried[p.TokenSHA256] = true
	}
	used := map[[2]string]string{}
	for _, read := range []famMiscTokenRead{u.start, u.end} {
		for id, row := range read.rows {
			if carried[row.hash] {
				used[id] = row.hash
			}
		}
	}
	return used
}

func (u famMiscTokenUse) heldFor(table string, row map[string]json.RawMessage) string {
	var id string
	if !slices.Contains(famMiscTokenTables, table) || json.Unmarshal(row["id"], &id) != nil {
		return ""
	}
	if _, ok := u.used()[[2]string{table, id}]; !ok {
		return ""
	}
	return "token use of " + u.step
}

// famMiscTokenUseOf runs step on s and answers what its stamps of its tokens' use are judged on.
func famMiscTokenUseOf(t *testing.T, label string, s *identifierRoleStack, step func()) famMiscTokenUse {
	t.Helper()
	start := famMiscReadTokens(t, label, s)
	mark := identifierPresentedCount(s.DatabaseURL)
	step()
	presented := identifierPresentedSince(s.DatabaseURL, mark)
	return famMiscTokenUse{start: start, end: famMiscReadTokens(t, label, s), presented: presented}
}

// famMiscReadTokens reads the rows of each of famMiscTokenTables s's database has, with the skew of
// its clock: clock_timestamp() read between two readings of the harness's clock, a and b, puts the
// database's clock less the harness's between clock_timestamp() less b and clock_timestamp() less
// a, each a microsecond wider, the resolution of a timestamptz (now() and last_used_at too).
func famMiscReadTokens(t *testing.T, label string, s *identifierRoleStack) famMiscTokenRead {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	read := famMiscTokenRead{rows: map[[2]string]famMiscUsedTokenRow{}}
	a := time.Now()
	var clock time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&clock); err != nil {
		t.Fatalf("%s: read %s's database clock: %v", label, s.Role, err)
	}
	b := time.Now()
	read.skew = [2]time.Duration{clock.Sub(b) - time.Microsecond, clock.Sub(a) + time.Microsecond}
	for _, table := range famMiscTokenTables {
		var present bool
		if err := s.Pool.QueryRow(ctx, `SELECT to_regclass('public.' || $1::text) IS NOT NULL`, table).Scan(&present); err != nil {
			t.Fatalf("%s: find %s on %s's database: %v", label, table, s.Role, err)
		}
		if !present {
			continue
		}
		rows, err := s.Pool.Query(ctx, `SELECT id::text, encode(token_hash, 'hex'), last_used_at, revoked_at IS NOT NULL, (to_jsonb(t) - 'last_used_at')::text FROM `+
			pgx.Identifier{"public", table}.Sanitize()+` t`)
		if err != nil {
			t.Fatalf("%s: read %s on %s's database: %v", label, table, s.Role, err)
		}
		for rows.Next() {
			row := famMiscUsedTokenRow{table: table}
			if err := rows.Scan(&row.id, &row.hash, &row.lastUsed, &row.revoked, &row.other); err != nil {
				rows.Close()
				t.Fatalf("%s: read %s on %s's database: %v", label, table, s.Role, err)
			}
			read.rows[[2]string{table, row.id}] = row
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: read %s on %s's database: %v", label, table, s.Role, err)
		}
	}
	return read
}

// famMiscJudgeTokenUse judges each token row a request of use's step carried the token of (used)
// by recordUse: a request stamps an unrevoked row exactly where its now(), its statement's
// transaction start on the database's clock, less the row's last use at that moment exceeds
// famMiscTokenInterval, and the stamp is that now(). That now() lies in the request's span: its
// send and answer times on the harness's clock (identifierPresentation), each moved by the database
// clock's skew as the step's two reads bound it (famMiscTokenStampFinding). Its other columns are
// as they were. A builder sends its requests one at a time, so two requests carrying one token
// whose spans overlap leave their order unknown, and fail by name.
func famMiscJudgeTokenUse(use famMiscTokenUse) map[[2]string]string {
	lo, hi := min(use.start.skew[0], use.end.skew[0]), max(use.start.skew[1], use.end.skew[1])
	findings := map[[2]string]string{}
	for id, hash := range use.used() {
		start, began := use.start.rows[id]
		end, ended := use.end.rows[id]
		var spans [][2]time.Time
		unanswered, overlapped := false, false
		var lastAnswer time.Time
		for _, p := range use.presented {
			if p.TokenSHA256 != hash {
				continue
			}
			if p.Answered.IsZero() {
				unanswered = true
			}
			if p.At.Before(lastAnswer) {
				overlapped = true
			}
			lastAnswer = p.Answered
			spans = append(spans, [2]time.Time{p.At.Add(lo), p.Answered.Add(hi)})
		}
		var why string
		switch {
		case !ended:
			why = "the row was removed"
		case began && start.other != end.other:
			why = "a column other than last_used_at changed"
		case unanswered:
			why = "a request carrying its token has no answer time recorded"
		case overlapped:
			why = "two requests carrying its token overlapped, so the order of their uses is unknown"
		case !began:
			why = famMiscTokenStampFinding(nil, end.lastUsed, end.revoked, spans)
		default:
			why = famMiscTokenStampFinding(start.lastUsed, end.lastUsed, start.revoked, spans)
		}
		if why != "" {
			findings[id] = fmt.Sprintf("%s (the database's clock less the harness's measured between %s and %s)", why, lo, hi)
		}
	}
	return findings
}

// famMiscTokenValue is an interval of the database's clock a token row's last use may lie in, and
// the request whose stamp it is, -1 for the last use as the step began.
type famMiscTokenValue struct {
	lo, hi time.Time
	by     int
}

// famMiscTokenStampFinding is why a row whose last use was prior as the step began and last as it
// returned breaks recordUse, revoked where it was, under spans, in send order, the requests
// carrying its token on the database's clock; "" where it keeps it. Only the end is read, so it
// follows every history recordUse allows, request by request: a request whose now() can be at most
// the last use plus the interval and the identity cache's time (famMiscTokenUnstamped) may have
// stamped nothing, which leaves the last use, and one whose now() can be past the last use plus the
// interval may have stamped, which makes the last use a value in its span past it. The
// row keeps recordUse where last is a last use some history leaves: prior itself where the step
// stamped nothing.
func famMiscTokenStampFinding(prior, last *time.Time, revoked bool, spans [][2]time.Time) string {
	at := func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
	stamped := last != nil && (prior == nil || !last.Equal(*prior))
	switch {
	case last == nil && prior != nil:
		return "its last use was cleared"
	case revoked && stamped:
		return "a stamp of a revoked token"
	case revoked:
		return ""
	}
	var values []famMiscTokenValue
	if prior != nil {
		values = []famMiscTokenValue{{lo: *prior, hi: *prior, by: -1}}
	}
	before := make([][]famMiscTokenValue, len(spans))
	stampedBy := make([]*famMiscTokenValue, len(spans))
	priorLeft := -1
	for i, span := range spans {
		before[i] = values
		var next []famMiscTokenValue
		stampFrom := span[0]
		if len(values) > 0 {
			least := values[0].lo
			for _, v := range values {
				if !span[0].After(v.hi.Add(famMiscTokenUnstamped)) {
					next = append(next, famMiscTokenValue{lo: famMiscLaterOf(v.lo, span[0].Add(-famMiscTokenUnstamped)), hi: v.hi, by: v.by})
				} else if v.by < 0 && priorLeft < 0 {
					priorLeft = i
				}
				if v.lo.Before(least) {
					least = v.lo
				}
			}
			stampFrom = famMiscLaterOf(span[0], least.Add(famMiscTokenInterval+time.Microsecond))
		}
		if !stampFrom.After(span[1]) {
			stampedBy[i] = &famMiscTokenValue{lo: stampFrom, hi: span[1], by: i}
			next = append(next, *stampedBy[i])
		}
		values = next
	}
	if !stamped {
		if prior == nil && len(spans) > 0 {
			return fmt.Sprintf("no stamp, though a request was sent at %s on a row never used", at(spans[0][0]))
		}
		if priorLeft >= 0 {
			return fmt.Sprintf("no stamp, though a request was sent at %s, surely past its last use plus %s", at(spans[priorLeft][0]), famMiscTokenUnstamped)
		}
		return ""
	}
	holds := func(v famMiscTokenValue) bool { return v.by >= 0 && !last.Before(v.lo) && !last.After(v.hi) }
	if slices.ContainsFunc(values, holds) {
		return ""
	}
	k := slices.IndexFunc(spans, func(span [2]time.Time) bool { return !last.Before(span[0]) && !last.After(span[1]) })
	if k < 0 {
		return fmt.Sprintf("a stamp at %s, outside the span of every request carrying its token", at(*last))
	}
	for i := k; i < len(spans); i++ {
		if stampedBy[i] == nil || !holds(*stampedBy[i]) {
			continue
		}
		for _, span := range spans[i+1:] {
			if span[0].After(last.Add(famMiscTokenUnstamped)) {
				return fmt.Sprintf("no second stamp, though a request was sent at %s, surely past the stamp at %s plus %s", at(span[0]), at(*last), famMiscTokenUnstamped)
			}
		}
	}
	if len(before[k]) == 0 {
		return fmt.Sprintf("a stamp at %s that no history of recordUse leaves", at(*last))
	}
	latest := before[k][0]
	for _, v := range before[k] {
		if v.lo.Before(latest.lo) {
			latest = v
		}
	}
	if latest.by < 0 {
		return fmt.Sprintf("a stamp at %s, not past its last use %s plus %s", at(*last), at(*prior), famMiscTokenInterval)
	}
	return fmt.Sprintf("a second stamp at %s, within %s of the stamp the request sent at %s made", at(*last), famMiscTokenInterval, at(spans[latest.by][0]))
}

func famMiscLaterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// famMiscTokenFindings is a diff for each token row of side whose stamps of use the step broke
// (famMiscJudgeTokenUse), by its key in snap, the side's prior state, where snap holds it, its
// finding naming the step and why.
func famMiscTokenFindings(snap identifierEffectSnapshot, sel famMiscSelection, side int, use famMiscTokenUse) []famMiscPriorDiff {
	findings := famMiscJudgeTokenUse(use)
	var diffs []famMiscPriorDiff
	for _, id := range slices.SortedFunc(maps.Keys(findings), func(a, b [2]string) int { return cmp.Compare(a[0]+"\x00"+a[1], b[0]+"\x00"+b[1]) }) {
		got, _ := famMiscPriorTable(snap, id[0])
		d := famMiscPriorDiff{table: id[0], key: fmt.Sprintf(`{"id":%q}`, id[1]), side: side, finding: "a token use of " + use.step + ": " + findings[id]}
		for key, row := range got.Rows {
			var rowID string
			if json.Unmarshal(row["id"], &rowID) == nil && rowID == id[1] {
				d.key, d.xmin, d.reasons = key, got.XMin[key], sel.rows[id[0]][key]
			}
		}
		diffs = append(diffs, d)
	}
	return diffs
}

// famMiscDocUpdateImage is, for a doc_updates row of snap under key, its image as a log line's
// tail: its document, version, whether it changed the content, and its update's digest; "" for
// a row of any other table or one snap does not hold.
func famMiscDocUpdateImage(snap identifierEffectSnapshot, table, key string) string {
	if table != "doc_updates" {
		return ""
	}
	got, _ := famMiscPriorTable(snap, table)
	row, ok := got.Rows[key]
	if !ok {
		return ""
	}
	return fmt.Sprintf(" image=artifact_id=%s version=%s content_changed=%s update_sha256=%s",
		row["artifact_id"], row["version"], row["content_changed"], sha256HexString(string(row["update"]))[:16])
}

// famMiscCountClass is a class the counts fold keeps a count of: the part of a
// search_coverage_counts key past its kind, model, matched and dead.
type famMiscCountClass struct {
	model         string
	matched, dead bool
}

// famMiscSourceLines is lines from to of file under internal/dispatch/embedqueue at B, as text.
type famMiscSourceLines struct {
	file     string
	from, to int
	text     string
}

// famMiscCountKind is how the counts fold counts a kind it keeps (countsGroups,
// embedqueue/counts.go:175-190 at B ccd91893): the state table whose rows it counts, the rows of
// that table that are the kind's (holds; nil for every row), the class its group's predicate gives
// such a row (ok false for one the predicate leaves out), why a row's class cannot be read where it
// cannot (unsure; nil for a kind whose class always can), the columns of the row that predicate
// reads, and the predicate's source lines at B. An H re-class may change only the columns; the
// state row's key stays its identity, so it is none of them. famMiscCountSourceDrift reads each
// column in the kind's source lines and the lines in B's source.
type famMiscCountKind struct {
	table   string
	holds   func(row map[string]json.RawMessage) bool
	class   func(row map[string]json.RawMessage) (famMiscCountClass, bool)
	unsure  func(row map[string]json.RawMessage) string
	columns []string
	source  []famMiscSourceLines
}

// famMiscCountKinds is every kind the counts fold keeps, by name, all at B ccd91893:
//   - issue: search_coverage_issues rows with text, by model, matched and dead (issueClasses,
//     counts.go:160-161, issueKind, coverage.go:41); its columns are has_text, model, matched and
//     dead beside the key (the table at store/migrations/20261124011834_search_coverage_counts.up.sql:173-181);
//   - the window kinds: each embeddings row of the kind with something to embed, matched where it
//     holds a vector of its current text and then of its model, by dead too (windowClasses,
//     counts.go:148-156; windowKindArray, coverage.go:143; windowCoverageKinds, :94; windowItems,
//     :135-137; somethingToEmbed, queue.go:687-693); its columns are text_snapshot, embedding,
//     embedded_hash, content_hash, model and dead beside the key (kind, id) (the table at
//     store/migrations/0072_embeddings_core.up.sql:32-46);
//   - each kept not-indexed kind: every row of its table in one class (counts.go:180-188,
//     notIndexedKinds, coverage.go:780-789), a count that reads no column (the tables at
//     0037_architecture_projection.up.sql:30-39, 0001_init.up.sql:26-27,
//     20261102122200_check_results.up.sql:52-53 and 20261101144901_handoffs.up.sql:34-35).
var famMiscCountKinds = func() map[string]famMiscCountKind {
	kinds := map[string]famMiscCountKind{
		"issue": {table: "search_coverage_issues", class: famMiscIssueClassOf, columns: []string{"has_text", "matched", "model", "dead"}, source: famMiscIssueSource},
	}
	for _, kind := range []string{"document_block", "comment_block", "message_block", "ask_part"} {
		kinds[kind] = famMiscCountKind{table: "embeddings", holds: famMiscEmbeddingsOf(kind), class: famMiscWindowClassOf(kind), unsure: famMiscWindowTextUnsure,
			columns: []string{"text_snapshot", "embedding", "embedded_hash", "content_hash", "model", "dead"}, source: famMiscWindowSource}
	}
	for kind, table := range map[string]string{"component": "components", "document_version": "artifact_versions", "result": "check_results", "handoff": "handoffs"} {
		kinds[kind] = famMiscCountKind{table: table, class: func(map[string]json.RawMessage) (famMiscCountClass, bool) { return famMiscCountClass{}, true }, source: famMiscNotIndexedSource}
	}
	return kinds
}()

var famMiscIssueSource = []famMiscSourceLines{
	{file: "counts.go", from: 160, to: 161, text: "const issueClasses = `select '` + issueKind + `'::text, model, matched, dead, count(*)\n\tfrom search_coverage_issues where has_text group by model, matched, dead`"},
	{file: "coverage.go", from: 41, to: 41, text: "const issueKind = \"issue\""},
}

var famMiscWindowSource = []famMiscSourceLines{
	{file: "counts.go", from: 148, to: 156, text: "var windowClasses = `\n\tselect (` + windowKindArray + `)[windows.position], windows.model, windows.matched, windows.dead, count(*)\n\tfrom (select array_position(` + windowKindArray + `, kind) as position,\n\t             coalesce(embedding is not null and embedded_hash = content_hash, false) as matched,\n\t             case when embedding is not null and embedded_hash = content_hash then coalesce(model, '') else '' end as model,\n\t             dead\n\t      from embeddings\n\t      where (` + windowEmbedded + `) or (` + windowUnembedded + `)) windows\n\tgroup by windows.position, windows.model, windows.matched, windows.dead`"},
	{file: "coverage.go", from: 94, to: 94, text: "var windowCoverageKinds = []string{\"document_block\", \"comment_block\", \"message_block\", \"ask_part\"}"},
	{file: "coverage.go", from: 135, to: 137, text: "\twindowItems      = \"kind ~ '^(\" + strings.Join(windowCoverageKinds, \"|\") + \")$' and \" + somethingToEmbed(\"text_snapshot\")\n\twindowEmbedded   = windowItems + \" and embedding is not null and embedded_hash = content_hash\"\n\twindowUnembedded = windowItems + \" and (embedding is null or embedded_hash is distinct from content_hash)\""},
	{file: "coverage.go", from: 143, to: 143, text: "var windowKindArray = \"'{\" + strings.Join(windowCoverageKinds, \",\") + \"}'::text[]\""},
	{file: "queue.go", from: 687, to: 693, text: "func somethingToEmbed(expr string) string {\n\treturn expr + \" ~ \" + somethingToEmbedPattern\n}\n\n// somethingToEmbedPattern is the one pattern nothingToEmbed and somethingToEmbed test a text\n// against: a character that is not white space.\nconst somethingToEmbedPattern = `'[^[:space:]]'`"},
}

var famMiscNotIndexedSource = []famMiscSourceLines{
	{file: "counts.go", from: 180, to: 188, text: "\tfor _, kind := range notIndexedKinds {\n\t\tif !kind.kept {\n\t\t\tcontinue\n\t\t}\n\t\tgroups = append(groups, countsGroup{\n\t\t\tkinds:     []string{kind.kind},\n\t\t\tstatement: recountStatement(\"select '\" + kind.kind + \"'::text, ''::text, false, false, \" + kind.items),\n\t\t})\n\t}"},
	{file: "coverage.go", from: 780, to: 789, text: "var notIndexedKinds = []struct {\n\tkind, items string\n\tkept        bool\n}{\n\t{\"component\", \"(select count(*) from components)\", true},\n\t{\"session\", \"coalesce((select jsonb_array_length(sessions) from route_roster), 0)\", false},\n\t{\"document_version\", \"(select count(*) from artifact_versions)\", true},\n\t{\"result\", \"(select count(*) from check_results)\", true},\n\t{\"handoff\", \"(select count(*) from handoffs)\", true},\n}"},
}

// famMiscIssueClassOf is the class issueClasses gives row, a search_coverage_issues row; ok is
// false for a row without text, which holds no class, and for none.
func famMiscIssueClassOf(row map[string]json.RawMessage) (class famMiscCountClass, ok bool) {
	var hasText bool
	if json.Unmarshal(row["has_text"], &hasText) != nil || !hasText {
		return famMiscCountClass{}, false
	}
	if json.Unmarshal(row["model"], &class.model) != nil || json.Unmarshal(row["matched"], &class.matched) != nil || json.Unmarshal(row["dead"], &class.dead) != nil {
		return famMiscCountClass{}, false
	}
	return class, true
}

func famMiscEmbeddingsOf(kind string) func(row map[string]json.RawMessage) bool {
	return func(row map[string]json.RawMessage) bool {
		var k string
		return json.Unmarshal(row["kind"], &k) == nil && k == kind
	}
}

// famMiscWindowClassOf is the class windowClasses gives an embeddings row of kind, ok false for one
// with nothing to embed: matched where it holds a vector and its embedded_hash is its content_hash,
// then of its model, the empty string otherwise, and dead as it is.
func famMiscWindowClassOf(kind string) func(row map[string]json.RawMessage) (famMiscCountClass, bool) {
	return func(row map[string]json.RawMessage) (famMiscCountClass, bool) {
		var text string
		var dead bool
		if !famMiscEmbeddingsOf(kind)(row) || json.Unmarshal(row["text_snapshot"], &text) != nil || json.Unmarshal(row["dead"], &dead) != nil {
			return famMiscCountClass{}, false
		}
		if has, _ := famMiscTextClass(text); !has {
			return famMiscCountClass{}, false
		}
		var embedded, content, model *string
		_ = json.Unmarshal(row["embedded_hash"], &embedded)
		_ = json.Unmarshal(row["content_hash"], &content)
		_ = json.Unmarshal(row["model"], &model)
		vector := len(row["embedding"]) > 0 && string(row["embedding"]) != "null"
		class := famMiscCountClass{matched: vector && embedded != nil && content != nil && *embedded == *content, dead: dead}
		if class.matched && model != nil {
			class.model = *model
		}
		return class, true
	}
}

// famMiscTextClass reads text as somethingToEmbedPattern, [^[:space:]], reads it in the database:
// has is whether text holds a character that is not white space, and unsure whether that depends
// on the database's locale. PostgreSQL's [:space:] is the six ASCII spaces under every locale and
// any other character by the locale (pg_wc_isspace, src/backend/regex/regc_pg_locale.c): none under
// C, White_Space under the builtin provider, iswspace under libc, and under ICU u_isspace, the Z
// categories and the controls U+0009-U+000D, U+001C-U+001F and U+0085 (IS_THAT_CONTROL_SPACE,
// icu4c common/uchar.cpp). U+180E was a space separator before Unicode 6.3, so a locale built from
// older Unicode data may class it as one. So any other character is text under every locale, and a
// text whose other characters are ASCII spaces but which holds one of these characters is unsure.
func famMiscTextClass(text string) (has, unsure bool) {
	for _, r := range text {
		switch {
		case strings.ContainsRune(" \t\n\v\f\r", r):
		case unicode.Is(unicode.White_Space, r) || (r >= '\u001c' && r <= '\u001f') || r == '\u180e':
			unsure = true
		default:
			return true, false
		}
	}
	return false, unsure
}

// famMiscWindowTextUnsure is why the class of an embeddings row cannot be read: its text_snapshot
// has something to embed under some database locales and nothing under others (famMiscTextClass);
// "" where the class can be read.
func famMiscWindowTextUnsure(row map[string]json.RawMessage) string {
	var text string
	if json.Unmarshal(row["text_snapshot"], &text) != nil {
		return ""
	}
	if _, unsure := famMiscTextClass(text); unsure {
		return "has a text whose only characters that are not ASCII spaces are spaces under some database locales, so its class depends on the locale"
	}
	return ""
}

// famMiscCountStateTables are the state tables of famMiscCountKinds, which each B request's capture
// reads, since every capture reads search_coverage_counts (defaultSnapshotTables).
var famMiscCountStateTables = func() []string {
	var tables []string
	for _, kind := range famMiscCountKinds {
		if !slices.Contains(tables, kind.table) {
			tables = append(tables, kind.table)
		}
	}
	slices.Sort(tables)
	return tables
}()

// famMiscCountSourceDrift is why the harness's encoding of kinds no longer holds at B, read file by
// file of internal/dispatch/embedqueue there through read; none where it holds. The harness derives
// each count from its own copy of the predicate, so a predicate B changed, or a column a kind's
// re-class may change that its recorded predicate does not read, would derive a count B does not
// keep: each such range or column is named with its kinds.
func famMiscCountSourceDrift(kinds map[string]famMiscCountKind, read func(file string) (string, error)) []string {
	byLines := map[famMiscSourceLines][]string{}
	var drift []string
	for _, name := range slices.Sorted(maps.Keys(kinds)) {
		var text strings.Builder
		for _, src := range kinds[name].source {
			byLines[src] = append(byLines[src], name)
			text.WriteString(src.text)
		}
		for _, col := range kinds[name].columns {
			if !strings.Contains(text.String(), col) {
				drift = append(drift, fmt.Sprintf("the column %s that kind %s's re-class may change is in none of its predicate's recorded lines", col, name))
			}
		}
	}
	for _, src := range slices.SortedFunc(maps.Keys(byLines), func(a, b famMiscSourceLines) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.from, b.from))
	}) {
		text, err := read(src.file)
		if err != nil {
			drift = append(drift, fmt.Sprintf("embedqueue/%s of kinds %s is unread: %v", src.file, strings.Join(byLines[src], ", "), err))
			continue
		}
		lines := strings.Split(text, "\n")
		if src.to > len(lines) || strings.Join(lines[src.from-1:src.to], "\n") != src.text {
			drift = append(drift, fmt.Sprintf("embedqueue/%s:%d-%d, the predicate of kinds %s, no longer reads as recorded", src.file, src.from, src.to, strings.Join(byLines[src], ", ")))
		}
	}
	return drift
}

// famMiscRequireCountSources fails t where B's source at commit, the read census's, no longer reads
// the predicates famMiscCountKinds encodes (famMiscCountSourceDrift), fetching the commit where the
// checkout lacks it.
func famMiscRequireCountSources(t *testing.T, commit string) {
	t.Helper()
	read := func(file string) (string, error) {
		if exec.Command("git", "cat-file", "-e", commit+"^{commit}").Run() != nil {
			if out, err := exec.Command("git", "fetch", "-q", "--no-tags", "--depth=1", "origin", commit).CombinedOutput(); err != nil {
				return "", fmt.Errorf("fetch %s: %v: %s", commit, err, out)
			}
		}
		out, err := exec.Command("git", "show", commit+":packages/envoy/internal/dispatch/embedqueue/"+file).Output()
		return string(out), err
	}
	if drift := famMiscCountSourceDrift(famMiscCountKinds, read); len(drift) > 0 {
		t.Fatalf("mixed-build: the counts fold at B %s is not the one the harness encodes: %s", commit, strings.Join(drift, "; "))
	}
}

// famMiscStateBinding is a kind's state rows on the two sides (famMiscCountKind), bound to each
// other (famMiscBindStateRows): by side, its rows by key and their xmins, whether both sides read
// its table, the B-own key of the counterpart of each B-shared row that has one, the pairs an H
// re-class bound, B-own's key then B-shared's, and the findings binding left.
type famMiscStateBinding struct {
	kind      famMiscCountKind
	read      bool
	rows      [2]map[string]map[string]json.RawMessage
	xmin      [2]map[string]string
	ownOf     map[string]string
	reclassed [][2]string
	findings  []famMiscPriorDiff
	hWrote    func(key string) bool
}

// expected is the difference, B-shared's items less B-own's, the count of class owes the rows H
// wrote: over each B-shared row in an H window, one where it is of class, less one where its
// B-own counterpart is.
func (s *famMiscStateBinding) expected(class famMiscCountClass) int64 {
	var n int64
	for key, row := range s.rows[1] {
		if !s.hWrote(key) {
			continue
		}
		if c, ok := s.kind.class(row); ok && c == class {
			n++
		}
		if own, ok := s.ownOf[key]; ok {
			if c, ok := s.kind.class(s.rows[0][own]); ok && c == class {
				n--
			}
		}
	}
	return n
}

// famMiscBindStateRows binds the state rows of kind, name, on the two sides through binder by the
// one row value and image the prior-state check pairs rows by (famMiscRowValue, famMiscPriorImage,
// famMiscPriorBind), without joining them to the comparison, so each count is derived from rows
// paired by what B wrote, never from the counts. A row B's block-index pass wrote on B-shared over
// what H wrote is H's (famMiscPassOverH), as the prior-state check classes it. Only an H re-class
// may change a column the kind's predicate reads, and a row binds only where its pairing is one to
// one: a pairing that could be another is not guessed, and each row left unbound, each re-class
// whose ids the binder refuses, each row B-own holds that nothing explains B-shared lacking, and
// each row whose class the database's locale decides (kind.unsure) and that can move a count, one
// H wrote on B-shared or its B-own counterpart, fails by name, held for the count's state rows
// (famMiscCountStateReason).
func famMiscBindStateRows(name string, kind famMiscCountKind, prior [2]identifierEffectSnapshot, writers [2][]famMiscWriterWindow, identities famMiscIdentities, binder *identifierIDBinder) *famMiscStateBinding {
	s := &famMiscStateBinding{kind: kind, ownOf: map[string]string{}}
	for side := range 2 {
		table, ok := famMiscPriorTable(prior[side], kind.table)
		if !ok {
			return s
		}
		s.rows[side], s.xmin[side] = map[string]map[string]json.RawMessage{}, table.XMin
		for key, row := range table.Rows {
			if kind.holds == nil || kind.holds(row) {
				s.rows[side][key] = row
			}
		}
	}
	s.read = true
	overH := func(key string) bool {
		return famMiscPassOverH(prior[1], kind.table, s.rows[1][key], s.xmin[1][key], writers[1])
	}
	s.hWrote = func(key string) bool { return famMiscHWrote(s.xmin[1][key], writers[1]) || overH(key) }
	bWrote := func(side int, key string) bool {
		w, ok := famMiscWriterOf(s.xmin[side][key], writers[side])
		return ok && w.build == "B" && (side == 0 || !overH(key))
	}
	mapped := func(side int, key string) string {
		var b strings.Builder
		for _, token := range identifierEmbeddedTokens(key) {
			if side == 0 {
				token = cmp.Or(binder.leftToRight[token], token)
			} else {
				token = cmp.Or(binder.rightToLeft[token], token)
			}
			b.WriteString(token)
		}
		return b.String()
	}
	bound := func(side int, key string) bool {
		_, ok := s.rows[1-side][mapped(side, key)]
		return ok
	}
	value := func(side int, key string, drop []string) map[string]any {
		v := famMiscRowValue(kind.table, s.xmin[side][key], s.rows[side][key], identities, writers[side])
		for _, col := range drop {
			delete(v, col)
		}
		return v
	}
	image := func(side int, key string, drop []string) string {
		sig, _ := json.Marshal(famMiscPriorImage(value(side, key, drop), side, binder))
		return string(sig)
	}
	article := "a"
	if strings.ContainsRune("aeiou", rune(kind.table[0])) {
		article = "an"
	}
	finding := func(side int, key, why string) {
		s.findings = append(s.findings, famMiscPriorDiff{table: kind.table, key: key, xmin: s.xmin[side][key], side: side,
			reasons: []string{famMiscCountStateReason + name + " count"}, finding: fmt.Sprintf("%s %s state row of the %s count %s", article, kind.table, name, why)})
	}
	unbound := func(side int) []string {
		var keys []string
		for _, key := range slices.Sorted(maps.Keys(s.rows[side])) {
			if bWrote(side, key) && !bound(side, key) {
				keys = append(keys, key)
			}
		}
		return keys
	}
	failed := map[[2]string]bool{}
	groups := [2]map[string][]string{{}, {}}
	for side := range 2 {
		for _, key := range unbound(side) {
			sig := image(side, key, nil)
			groups[side][sig] = append(groups[side][sig], key)
		}
	}
	for _, sig := range slices.Sorted(maps.Keys(groups[0])) {
		own, shared := groups[0][sig], groups[1][sig]
		if len(shared) == 0 {
			continue
		}
		ok := len(own) == len(shared)
		for i := 0; ok && i < min(len(own), len(shared)); i++ {
			ok = famMiscPriorBind(kind.table, value(0, own[i], nil), value(1, shared[i], nil), binder) == nil
		}
		if !ok {
			why := fmt.Sprintf("binds ambiguously: %d B-own and %d B-shared rows B wrote share its image", len(own), len(shared))
			for side, keys := range [2][]string{own, shared} {
				for _, key := range keys {
					finding(side, key, why)
					failed[[2]string{strconv.Itoa(side), key}] = true
				}
			}
		}
	}
	var reclass []string
	for _, key := range slices.Sorted(maps.Keys(s.rows[1])) {
		if len(kind.columns) > 0 && s.hWrote(key) && !bound(1, key) {
			reclass = append(reclass, key)
		}
	}
	matches := func(side int, key string, others []string) []string {
		var out []string
		for _, other := range others {
			if image(side, key, kind.columns) == image(1-side, other, kind.columns) {
				out = append(out, other)
			}
		}
		return out
	}
	ownLeft := slices.DeleteFunc(unbound(0), func(key string) bool { return failed[[2]string{"0", key}] })
	for _, key := range ownLeft {
		candidates := matches(0, key, reclass)
		switch {
		case len(candidates) == 1 && len(matches(1, candidates[0], ownLeft)) == 1:
			if err := famMiscPriorBind(kind.table, value(0, key, kind.columns), value(1, candidates[0], kind.columns), binder); err != nil {
				finding(0, key, "binds to the B-shared row H re-classed, whose ids the binder refuses: "+err.Error())
				failed[[2]string{"0", key}] = true
			} else {
				s.reclassed = append(s.reclassed, [2]string{key, candidates[0]})
			}
		case len(candidates) > 0:
			finding(0, key, fmt.Sprintf("binds ambiguously: it and %d B-shared rows H wrote differ only in the columns its predicate reads, not one to one", len(candidates)))
			failed[[2]string{"0", key}] = true
		}
	}
	for side := range 2 {
		for _, key := range unbound(side) {
			if !failed[[2]string{strconv.Itoa(side), key}] {
				finding(side, key, "binds to no row of "+famMiscPriorSides[1-side])
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(s.rows[0])) {
		if !bWrote(0, key) && !bound(0, key) {
			finding(0, key, "B-own holds and B-shared does not, which no B-shared xmin classes")
		}
	}
	for key := range s.rows[1] {
		if own := mapped(1, key); s.rows[0][own] != nil {
			s.ownOf[key] = own
		}
	}
	if kind.unsure != nil {
		for _, key := range slices.Sorted(maps.Keys(s.rows[1])) {
			if !s.hWrote(key) {
				continue
			}
			if why := kind.unsure(s.rows[1][key]); why != "" {
				finding(1, key, why)
			}
			if own, ok := s.ownOf[key]; ok {
				if why := kind.unsure(s.rows[0][own]); why != "" {
					finding(0, own, why)
				}
			}
		}
	}
	return s
}

// famMiscDeriveCounts names each row of diffs a background pass derives from rows H wrote, which
// famMiscPriorRecord classes h-writes under that name; any other row keeps its class. B's counts
// are what the fold computed and so cannot vouch for themselves: a search_coverage_counts class is
// derived only where B-shared's items less B-own's is what the kind's state rows H wrote owe it
// (famMiscStateBinding.expected), from those rows bound wherever both prior states read their table
// (famMiscBindStateRows), whether or not a count of the kind differs; each finding binding leaves,
// which famMiscDeriveCounts answers, a count whose state rows were not read and a count of a kind
// the harness does not encode fail by name. A held state row H re-classed, or its B-own
// counterpart, is derived as that. A backlink_counts row of B-shared's is derived where it counts an
// ask that is a B-shared asks row whose xmin committed in an H window, with count 0 and no keys or
// deltas: the kept-count worker's row of an ask H wrote (refs/kept_counts.go at B ccd91893).
func famMiscDeriveCounts(diffs []famMiscPriorDiff, prior [2]identifierEffectSnapshot, writers [2][]famMiscWriterWindow, identities famMiscIdentities, binder *identifierIDBinder) []famMiscPriorDiff {
	row := func(side int, table, key string) map[string]json.RawMessage {
		got, _ := famMiscPriorTable(prior[side], table)
		return got.Rows[key]
	}
	coverage := map[string][2]int{}
	for i, d := range diffs {
		if d.table == "search_coverage_counts" {
			p := coverage[d.key]
			p[d.side] = i + 1
			coverage[d.key] = p
		}
	}
	var findings []famMiscPriorDiff
	states := map[string]*famMiscStateBinding{}
	for _, name := range slices.Sorted(maps.Keys(famMiscCountKinds)) {
		kind := famMiscCountKinds[name]
		state := famMiscBindStateRows(name, kind, prior, writers, identities, binder)
		states[name] = state
		findings = append(findings, state.findings...)
		for _, pair := range state.reclassed {
			for i, d := range diffs {
				if d.table == kind.table && d.key == pair[d.side] {
					diffs[i].derived = "an H re-class of a B-written " + kind.table + " row"
				}
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(coverage)) {
		p := coverage[key]
		if p[0] == 0 || p[1] == 0 {
			continue
		}
		var name string
		var items [2]int64
		var class famMiscCountClass
		own, shared := row(0, "search_coverage_counts", key), row(1, "search_coverage_counts", key)
		if json.Unmarshal(shared["kind"], &name) != nil || json.Unmarshal(own["items"], &items[0]) != nil || json.Unmarshal(shared["items"], &items[1]) != nil ||
			json.Unmarshal(shared["model"], &class.model) != nil || json.Unmarshal(shared["matched"], &class.matched) != nil || json.Unmarshal(shared["dead"], &class.dead) != nil {
			continue
		}
		kind, encoded := famMiscCountKinds[name]
		if !encoded {
			why := "a count of kind " + name + ", whose predicate the harness does not encode"
			diffs[p[0]-1].finding, diffs[p[1]-1].finding = why, why
			continue
		}
		state := states[name]
		if !state.read {
			why := fmt.Sprintf("a count of kind %s whose state rows, %s, the prior state did not read", name, kind.table)
			diffs[p[0]-1].finding, diffs[p[1]-1].finding = why, why
			continue
		}
		expected := state.expected(class)
		if items[1]-items[0] != expected {
			continue
		}
		derived := fmt.Sprintf("a count of kind %s of its class, B-shared's %+d being %s rows H wrote", name, expected, kind.table)
		diffs[p[0]-1].derived, diffs[p[1]-1].derived = derived, derived
	}
	asks, _ := famMiscPriorTable(prior[1], "asks")
	for i, d := range diffs {
		if d.table != "backlink_counts" || d.side != 1 {
			continue
		}
		var count struct {
			TargetID   string            `json:"target_id"`
			TargetKind string            `json:"target_kind"`
			Count      int64             `json:"count"`
			Keys       []json.RawMessage `json:"keys"`
			Deltas     []json.RawMessage `json:"deltas"`
		}
		cols := row(1, "backlink_counts", d.key)
		values := map[string]json.RawMessage{}
		for _, col := range []string{"target_id", "target_kind", "count", "keys", "deltas"} {
			values[col] = cols[col]
		}
		raw, _ := json.Marshal(values)
		if json.Unmarshal(raw, &count) != nil || count.TargetKind != "ask" || count.Count != 0 || len(count.Keys) != 0 || len(count.Deltas) != 0 {
			continue
		}
		for key, ask := range asks.Rows {
			var id string
			if json.Unmarshal(ask["id"], &id) == nil && id == count.TargetID && famMiscHWrote(asks.XMin[key], writers[1]) {
				diffs[i].derived = "the kept count of an ask H wrote"
				break
			}
		}
	}
	return findings
}

// famMiscBlockIndexOwners is, by block-index table, the table of the row it indexes and the column
// that holds that row's id: a document's (refs/blocks.go at B ccd91893) and a comment's, message's
// or ask's (refs/item_blocks.go:45-49 at B).
var famMiscBlockIndexOwners = map[string][2]string{
	"document_block_versions": {"artifacts", "artifact_id"},
	"comment_block_state":     {"comments", "comment_id"},
	"message_block_state":     {"messages", "message_id"},
	"ask_block_state":         {"asks", "ask_id"},
}

// famMiscWindowOwners is, by embeddings window kind, the table of the item a window of that kind
// covers the blocks of and the prefix of the item's id in the window's owner key: a window's id
// is "<owner key>#<suffix>", the owner key a document's artifact id or an item's "<kind>/<uuid>"
// (writeWindows, refs/blocks.go:1336-1337 and :1414, ItemKind.WindowOwnerKey,
// refs/item_blocks.go:135-137 at B ccd91893).
var famMiscWindowOwners = map[string][2]string{
	"document_block": {"artifacts", ""},
	"comment_block":  {"comments", "comment/"},
	"message_block":  {"messages", "message/"},
	"ask_part":       {"asks", "ask/"},
}

// famMiscPassOwner is the owner of row, a row of table that B's block-index pass writes: the
// table of the row it indexes and that row's id as JSON. A block-index table's row names its owner
// in a column of its own (famMiscBlockIndexOwners), and an embeddings window in its id
// (famMiscWindowOwners). ok is false for any other row.
func famMiscPassOwner(table string, row map[string]json.RawMessage) (owner string, id json.RawMessage, ok bool) {
	if index, indexes := famMiscBlockIndexOwners[table]; indexes {
		id, ok = row[index[1]]
		return index[0], id, ok
	}
	var kind, window string
	if table != "embeddings" || json.Unmarshal(row["kind"], &kind) != nil || json.Unmarshal(row["id"], &window) != nil {
		return "", nil, false
	}
	items, windows := famMiscWindowOwners[kind]
	key, _, cut := strings.Cut(window, "#")
	itemID, prefixed := strings.CutPrefix(key, items[1])
	if !windows || !cut || !prefixed {
		return "", nil, false
	}
	id, err := json.Marshal(itemID)
	return items[0], id, err == nil
}

// famMiscPassOverH reports whether row, a row of table on B-shared whose xmin committed in B's
// block-index pass window there (famMiscBlockIndexPassStep), indexes an owner (famMiscPassOwner)
// that is a row of prior, the full prior snapshot of B-shared, whose xmin committed in a window of
// H's: such a write is H's, since B's pass writes it over what H wrote.
func famMiscPassOverH(prior identifierEffectSnapshot, table string, row map[string]json.RawMessage, xmin string, writers []famMiscWriterWindow) bool {
	if w, ok := famMiscWriterOf(xmin, writers); !ok || w.build != "B" || w.step != famMiscBlockIndexPassStep {
		return false
	}
	owner, id, ok := famMiscPassOwner(table, row)
	if !ok {
		return false
	}
	owners, _ := famMiscPriorTable(prior, owner)
	for key, cols := range owners.Rows {
		if string(cols["id"]) == string(id) && famMiscHWrote(owners.XMin[key], writers) {
			return true
		}
	}
	return false
}

// famMiscDerivePassRows names each B-shared row of diffs that B's block-index pass wrote over a
// row H wrote (famMiscPassOverH), which famMiscPriorRecord classes h-writes under that name. A row
// whose owner is no such row keeps its class.
func famMiscDerivePassRows(diffs []famMiscPriorDiff, prior [2]identifierEffectSnapshot, writers [2][]famMiscWriterWindow) {
	for i, d := range diffs {
		if d.side != 1 {
			continue
		}
		got, _ := famMiscPriorTable(prior[1], d.table)
		if famMiscPassOverH(prior[1], d.table, got.Rows[d.key], d.xmin, writers[1]) {
			diffs[i].derived = "B's block-index pass over a row H wrote"
		}
	}
}

// famMiscPriorValue is the value of column col of a row of table as the prior-state image reads it:
// request_keys.response read through (famMiscStoredAnswer), search_coverage_issues.inputs read by
// its parts (famMiscCoverageInputs), a transaction id or a measured duration masked where it is not
// null (famMiscIdentities.xids, famMiscMeasuredColumns), and an integer of an identity column or of
// a column holding one as a famMiscIntID.
func famMiscPriorValue(table, col string, raw json.RawMessage, ids famMiscIdentities) any {
	decoded, err := decodeStrictJSON(raw)
	if err != nil {
		decoded = string(raw)
	}
	if decoded != nil && ids.xids[table][col] {
		return "\x00transaction id"
	}
	if decoded != nil && famMiscMeasuredColumns[table+"."+col] != "" {
		return "\x00measured duration"
	}
	if table == "request_keys" && col == "response" {
		decoded = famMiscStoredAnswer(decoded)
	}
	if table == "search_coverage_issues" && col == "inputs" {
		decoded = famMiscCoverageInputs(decoded)
	}
	n, isInt := decoded.(json.Number)
	if !isInt || !identifierDecimalInteger(n.String()) {
		return decoded
	}
	if ids.own[table][col] {
		return famMiscIntID{space: table, value: n.String(), own: true}
	}
	if target := ids.holds[table][col]; target != "" {
		return famMiscIntID{space: target, value: n.String()}
	}
	return decoded
}

// famMiscCoverageInputs is a search_coverage_issues.inputs value read by its parts
// (identifierParseCoverageInputs): the issue's created_at in seconds since the epoch, its
// embeddings row's id and xmin, and its issue source, the id and xmin of its spec's newest version,
// its embedding's content hash and its title, each "-" where there is none, joined by colons
// (search_coverage_issue_inputs and issue_source, 20261124011834_search_coverage_counts.up.sql:200-205
// and :262-263 at B ccd91893). Each database draws its own moments and transaction ids, so the moment
// is read as a moment and each xmin as a transaction id, as every other column holding one is; the
// rest is read as it stands, and a value of any other shape is kept whole.
func famMiscCoverageInputs(v any) any {
	in, ok := identifierParseCoverageInputs(v)
	if !ok {
		return v
	}
	xid := func(part string) string {
		if part == "-" {
			return part
		}
		return "\x00transaction id"
	}
	return map[string]any{"created_at": "\x00time", "embedding": in.embeddingID, "embedding_xmin": xid(in.embeddingXmin),
		"spec_version": in.specID, "spec_version_xmin": xid(in.specXmin), "content_hash": in.contentHash, "title": in.title}
}

// famMiscStoredAnswer is a request_keys.response, the hex text of the bytea a row's JSON writes,
// read as the effect comparison reads it (identifierEffectPayload,
// identifierRequestEffectsDelta): its JSON value, and its raw bytes as their tokens, each JSON
// string decoded so its ids and times mask as any value's do and every other byte kept exactly.
// Bytes that are no JSON are kept as their hex.
func famMiscStoredAnswer(v any) any {
	text, ok := v.(string)
	if !ok || !strings.HasPrefix(text, `\x`) {
		return v
	}
	body, err := hex.DecodeString(text[2:])
	if err != nil {
		return v
	}
	payload := identifierEffectPayload(body)
	value, isJSON := payload["json"]
	if !isJSON {
		return map[string]any{"bytes": text}
	}
	return map[string]any{"json": value, "raw": famMiscRawJSONTokens(body)}
}

// famMiscRawJSONTokens is raw, valid JSON, as its string tokens, decoded, and the runs of bytes
// between them, each marked as kept exactly.
func famMiscRawJSONTokens(raw []byte) []any {
	var out []any
	start := 0
	for i := 0; i < len(raw); i++ {
		if raw[i] != '"' {
			continue
		}
		if i > start {
			out = append(out, "\x00raw:"+string(raw[start:i]))
		}
		end := i + 1
		for end < len(raw) && raw[end] != '"' {
			if raw[end] == '\\' {
				end++
			}
			end++
		}
		var s string
		if err := json.Unmarshal(raw[i:min(end+1, len(raw))], &s); err != nil {
			s = "\x00raw:" + string(raw[i:min(end+1, len(raw))])
		}
		out = append(out, s)
		i, start = end, end+1
	}
	if start < len(raw) {
		out = append(out, "\x00raw:"+string(raw[start:]))
	}
	return out
}

// famMiscBindFactsBuild writes value's computed_build, a row of issue_facts_computed on side, as the
// legion-facts passes of the one process that ran the window holding its computed_at
// (identifierFactsPassBuild), and leaves it as it is, named through logf, where no window holds that
// instant or the binding refuses it.
func famMiscBindFactsBuild(side int, key string, value map[string]any, factsAt func(int, time.Time) ([]identifierFactsProcess, bool), logf func(string, ...any)) {
	build, ok := value["computed_build"]
	if !ok || build == nil {
		return
	}
	text, _ := value["computed_at"].(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		logf("prior state %s issue_facts_computed %s: computed_at %q is no time, so computed_build stays as it is", famMiscPriorSides[side], key, text)
		return
	}
	processes, ok := factsAt(side, at)
	if !ok {
		logf("prior state %s issue_facts_computed %s: no window the family recorded holds computed_at %s, so computed_build stays as it is", famMiscPriorSides[side], key, text)
		return
	}
	passes, err := identifierFactsPassBuild(processes, build)
	if err != nil {
		logf("prior state %s issue_facts_computed %s: computed_build stays as it is: %v", famMiscPriorSides[side], key, err)
		return
	}
	value["computed_build"] = fmt.Sprintf("\x00facts build, %d passes", passes)
}

// famMiscPriorDiff is a row one side's prior state holds that pairs with no row of the other's: its
// table, key and xmin, its side, 0 for B-own and 1 for B-shared, why the check holds it, for a
// projects row its key column, which a VisibleProjectsSQL sees= difference names, for a row a
// background pass derives from rows H wrote (famMiscDeriveCounts), or a B-own row of a row H wrote
// first on B-shared (famMiscPriorStateDiffs), the rule that names it so, and a note its record row
// carries after its writer: on a table keyed by its own sequence, a first write two rows match, or
// the other side's nearest rows with the sequence masked; and finding, why a rule the row breaks
// fails the check whatever its class (famMiscContinuationSeeds, famMiscTokenFindings).
type famMiscPriorDiff struct {
	table, key, xmin string
	side             int
	reasons          []string
	project          string
	derived          string
	note             string
	finding          string
}

// famMiscPriorCase is one case's prior-state check: the entry and hStart, the transaction snapshot
// as the first process after W's seeding served the shared database (famMiscPriorStateClass); the
// route's read sites and the commit of B the census was taken at; and by side, B-own then
// B-shared, the prior state its request's capture read, the request with its request-effect delta,
// the headers it was sent with (famMiscSentHeaders) and the values its credential carries beyond
// them (famMiscCredentialValues), the transactions the builder there ran until it returned
// (seeds: B's, or W's for a seeded request, which the copy keeps), what the builder there stamped
// of its tokens' use is judged on (tokenUses, famMiscTokenUseOf; none for a seeded request), every
// writer window recorded on that side's database so far (writers: each case's B and H builders and
// requests), the viewer B's code computes from its read of VisibleProjectsSQL (famMiscReadViewer),
// nil where that read is none, and how access.PersonClause answers each login it is asked on that
// side's prior state (famMiscReadPersonClause), nil where the route's sites hold no PersonClause or
// no viewer resolves. identities and factsAt are famMiscPriorInput's, and unique names the unique
// indexes a conflict site meets.
type famMiscPriorCase struct {
	entry        string
	hStart       string
	sites        []famMiscReadSite
	census       string
	prior        [2]identifierEffectSnapshot
	reqs         [2]identifierBuiltRequest
	headers      [2]http.Header
	credentials  [2][]string
	seeds        [2]identifierXactWindow
	tokenUses    [2]famMiscTokenUse
	writers      [2][]famMiscWriterWindow
	viewers      [2]*famMiscViewer
	personClause [2]func(logins []string) (map[string]bool, error)
	identities   famMiscIdentities
	unique       famMiscUniqueSchema
	factsAt      func(int, time.Time) ([]identifierFactsProcess, bool)
	logf         func(string, ...any)
}

// famMiscPriorState is c's record of the rows the two databases held differently, nil where the rows
// each side holds (famMiscSelectPriorRows) pair under binder, refusal-build's B-to-H binders, the
// fixture tokens' (bindFixtureTokenRows) and those the rows' own pairing makes
// (famMiscPriorStateDiffs), the two viewers agree (famMiscViewerFlagDiffs, famMiscViewerSeesDiffs)
// and so do PersonClause's answers
// (famMiscPersonClauseDiffs), or where a capture read no prior state; and the selection, which the
// case's record carries either way. With no sites, a route the census does not hold, every table
// either capture read is held whole. Access.Resolve's read of VisibleProjectsSQL selects no row:
// its viewers are compared in its place (ruling 834e1d1c). Neither does PersonClause's statement
// where both sides answer it, whose answers are compared; elsewhere its sites hold its rows.
func famMiscPriorState(c famMiscPriorCase, binder *identifierIDBinder) (*identifierMixedBuildRecord, *identifierMixedBuildSelection) {
	var unread []string
	for side, prior := range c.prior {
		if prior.Rows == nil {
			unread = append(unread, famMiscPriorSides[side])
		}
	}
	if len(unread) > 0 {
		rec := famMiscPriorRecord(c.entry, nil, unread, c.hStart, c.writers)
		return &rec, nil
	}
	sites := c.sites
	if sites == nil {
		for _, table := range identifierWithTables(famMiscPriorTables(c.prior[0]), famMiscPriorTables(c.prior[1])) {
			sites = append(sites, famMiscReadSite{Table: table, Pos: famMiscUnlistedRoute, Rule: famMiscReadUnclassified})
		}
	}
	asksPersons := c.personClause[0] != nil && c.personClause[1] != nil
	sites = slices.DeleteFunc(slices.Clone(sites), func(s famMiscReadSite) bool {
		return s.Pos == famMiscResolvePos || asksPersons && s.Pos == famMiscPersonClausePos
	})
	var kept [2]famMiscSelection
	for side := range 2 {
		values := append(famMiscRequestValues(c.reqs[side], c.headers[side]), c.credentials[side]...)
		kept[side] = famMiscSelectPriorRows(c.prior[side], c.seeds[side], famMiscCaseSteps(c.writers[side], c.entry), c.tokenUses[side], c.reqs[side].inventoryEffects, sites, values, c.unique)
		famMiscHoldNamedEvents(&kept[side], c.prior[side], c.identities)
	}
	diffs := famMiscPriorStateDiffs(c.prior[0], c.prior[1], famMiscPriorInput{kept: kept, identities: c.identities, factsAt: c.factsAt, writers: c.writers, logf: c.logf}, binder)
	findings := famMiscDeriveCounts(diffs, c.prior, c.writers, c.identities, binder)
	famMiscDerivePassRows(diffs, c.prior, c.writers)
	for side := range 2 {
		findings = append(findings, famMiscContinuationSeeds(c.prior[side], kept[side], side, c.writers[side])...)
		findings = append(findings, famMiscTokenFindings(c.prior[side], kept[side], side, c.tokenUses[side])...)
	}
	for _, d := range findings {
		diffs = famMiscWithFinding(diffs, d)
	}
	var seesKept [2]int
	if c.viewers[0] != nil && c.viewers[1] != nil {
		viewers := [2]famMiscViewer{*c.viewers[0], *c.viewers[1]}
		var seesDiffs []famMiscPriorDiff
		seesDiffs, seesKept = famMiscViewerSeesDiffs(viewers, [2]map[string]bool{kept[0].closure, kept[1].closure})
		diffs = append(append(diffs, famMiscViewerFlagDiffs(viewers)...), seesDiffs...)
	}
	if asksPersons {
		diffs = append(diffs, famMiscPersonClauseDiffs(c.personClause, [2]map[string]bool{kept[0].closure, kept[1].closure})...)
	}
	selection := famMiscSelectionRecord(c.census, sites, kept, c.viewers, seesKept)
	if len(diffs) == 0 {
		return nil, selection
	}
	rec := famMiscPriorRecord(c.entry, diffs, nil, c.hStart, c.writers)
	// A row no recorded window holds is named with the recorded writers it committed between, so
	// its writer can be found from the log; a doc_updates row with its image too, which tells a
	// settlement's write from another's.
	if c.logf != nil {
		for _, d := range diffs {
			if class, _ := famMiscPriorStateClass(d, c.hStart, c.writers); class == famMiscPriorUnclassed && d.derived == "" && d.xmin != "" {
				c.logf("prior-state no-writer row: mixed-build/%s: %s[sha256=%s] on %s xmin %s %s%s", c.entry, d.table, sha256HexString(d.key)[:16], famMiscPriorSides[d.side], d.xmin,
					famMiscBetweenWriters(d.xmin, c.writers[d.side]), famMiscDocUpdateImage(c.prior[d.side], d.table, d.key))
			}
		}
	}
	rec.RowsByHold = map[string]int{}
	for _, d := range diffs {
		rec.RowsByHold[famMiscHoldOf(d, sites)]++
	}
	return &rec, selection
}

// The holds famMiscHoldOf names, strongest first.
const (
	famMiscHoldOwn          = "own"
	famMiscHoldTokenUse     = "token use"
	famMiscHoldContinuation = "continuation"
	famMiscHoldCountState   = "count state"
	famMiscHoldKeyed        = "keyed"
	famMiscHoldWhole        = "whole"
	famMiscHoldUnclassified = "unclassified"
)

// famMiscCountStateReason begins the reason of a state row the binding pass holds for the count of
// its kind it derives (famMiscBindStateRows), which the name of that kind and " count" end.
const famMiscCountStateReason = "state rows of the "

// famMiscHoldOf is the strongest of the reads that held d: the request's own seed or writes
// (famMiscHoldOwn), the builder's use of a token (famMiscHoldTokenUse), a step's background work
// (famMiscHoldContinuation), a count's derivation from its kind's state rows
// (famMiscHoldCountState), a keyed, matched or conflict read or the viewer (famMiscHoldKeyed), a
// classified whole-table read (famMiscHoldWhole), or a read the census could not classify, or of a
// route it does not hold (famMiscHoldUnclassified).
func famMiscHoldOf(d famMiscPriorDiff, sites []famMiscReadSite) string {
	rank := map[string]int{famMiscHoldOwn: 7, famMiscHoldTokenUse: 6, famMiscHoldContinuation: 5, famMiscHoldCountState: 4, famMiscHoldKeyed: 3, famMiscHoldWhole: 2, famMiscHoldUnclassified: 1}
	best := famMiscHoldUnclassified
	raise := func(hold string) {
		if rank[hold] > rank[best] {
			best = hold
		}
	}
	if d.table == famMiscViewerTable || d.table == famMiscPersonClauseTable {
		raise(famMiscHoldKeyed)
	}
	for _, reason := range d.reasons {
		switch {
		case reason == "seed" || reason == "request":
			raise(famMiscHoldOwn)
			continue
		case strings.HasPrefix(reason, "token use of "):
			raise(famMiscHoldTokenUse)
			continue
		case strings.HasPrefix(reason, "continuation of "):
			raise(famMiscHoldContinuation)
			continue
		case strings.HasPrefix(reason, famMiscCountStateReason):
			raise(famMiscHoldCountState)
			continue
		}
		for _, s := range sites {
			if s.Table != d.table || "read "+s.Pos != reason {
				continue
			}
			switch s.Rule {
			case famMiscReadKeyed, famMiscReadMatched, famMiscReadConflict:
				raise(famMiscHoldKeyed)
			case famMiscReadWhole:
				raise(famMiscHoldWhole)
			}
		}
	}
	return best
}

// famMiscSelectionRecord is kept as a case's record carries it: the sites, and by side its fixpoint,
// the rows a whole-table read alone held, counted by table, every other held row with why, and its
// viewer with how many of the projects it sees the comparison kept.
func famMiscSelectionRecord(census string, sites []famMiscReadSite, kept [2]famMiscSelection, viewers [2]*famMiscViewer, seesKept [2]int) *identifierMixedBuildSelection {
	sel := &identifierMixedBuildSelection{CensusBase: census}
	whole := map[string]bool{}
	for _, s := range sites {
		sel.Sites = append(sel.Sites, identifierMixedBuildSite{Table: s.Table, Pos: s.Pos, Rule: s.Rule, Keys: s.Keys, Prefix: s.Prefix, Match: s.Match, Inserted: s.Inserted})
		if s.Rule == famMiscReadWhole || s.Rule == famMiscReadUnclassified {
			whole[s.Table+"\x00read "+s.Pos] = true
		}
	}
	for side, k := range kept {
		out := identifierMixedBuildSideSelection{Side: famMiscPriorSides[side], FixpointRounds: k.rounds, FixpointValues: len(k.closure)}
		for _, table := range slices.Sorted(maps.Keys(k.rows)) {
			for _, key := range slices.Sorted(maps.Keys(k.rows[table])) {
				reasons := k.rows[table][key]
				if !slices.ContainsFunc(reasons, func(r string) bool { return !whole[table+"\x00"+r] }) {
					if out.WholeTables == nil {
						out.WholeTables = map[string]int{}
					}
					out.WholeTables[table]++
					continue
				}
				out.Rows = append(out.Rows, identifierMixedBuildRow{Table: table, KeySHA256: sha256HexString(key)[:16], Side: famMiscPriorSides[side], Reasons: reasons})
			}
		}
		if v := viewers[side]; v != nil {
			out.Viewer = &identifierMixedBuildViewer{Restricted: v.Restricted, AnyPrivate: v.AnyPrivate, Held: v.Held, Sees: len(v.Sees), SeesKept: seesKept[side]}
		}
		sel.Sides = append(sel.Sides, out)
	}
	return sel
}

// famMiscResolvePos is access.Resolve's read of access.VisibleProjectsSQL, which every request but
// a credential-less one makes (access/access.go:605 at B ccd91893 and the head), as the read census
// names it. Its rows are held by no site: the prior-state check compares the viewer B's code
// computes from it in their place (ruling 834e1d1c). The census must name it (validate), so a moved
// line fails rather than leaving the read whole.
const famMiscResolvePos = "internal/dispatch/access/access.go:605"

// famMiscViewerTables are the tables VisibleProjectsSQL reads (access.go:71-100,
// store/accessrule/access_rule.go:28-41 at B ccd91893 and the head), which each B request's
// capture reads so its prior state holds them for famMiscReadViewer.
var famMiscViewerTables = []string{"projects", "people", "project_access", "access_group_members"}

// famMiscViewer is what B's code takes from VisibleProjectsSQL (access.Resolve, access.go:605-613):
// every project the caller sees, whether it is a restricted member, whether any project is private,
// and whether its list is held.
type famMiscViewer struct {
	Sees                         []string
	Restricted, AnyPrivate, Held bool
}

// famMiscViewerParams is VisibleProjectsSQL's $1 to $4 as access.Resolve (access.go:592-605,
// visibilityCredentialOf :546-569) reads them from the actor B resolves for a credential: the
// person, whether a broker token, whether an agent credential, and its list; resolved is false for
// a credential Resolve refuses before its read (ErrUnresolvedActor).
type famMiscViewerParams struct {
	person        *string
	broker, agent bool
	listed        []string
	resolved      bool
}

// famMiscViewerParamsOf is the famMiscViewerParams of kind, a request's credential, as B resolves
// its actor (at B ccd91893): a browser's cookie is its person at a browser, Kind "user" with no act
// (internal/dispatch/api/server.go:2184); a personal token acts for its owner as a session with no list
// (api/agent_tokens.go:496-503); a broker token is the session the broker proved for its person, with
// the projects its answer lists (api/broker_token.go:505), which the rig's stub broker answers with
// idRefPersonEmail and no project (newIdentifierSharedRig's broker.Says); the shared agent token
// holds no person (api/server.go:2160-2162); and no credential resolves none.
func famMiscViewerParamsOf(kind identifierCredentialKind) famMiscViewerParams {
	person := idRefPersonEmail
	switch kind {
	case credPersonCookie:
		return famMiscViewerParams{person: &person, resolved: true}
	case credPersonalPerson, credPersonalRead, credPersonalSettings:
		return famMiscViewerParams{person: &person, agent: true, resolved: true}
	case credBrokerPerson:
		return famMiscViewerParams{person: &person, broker: true, agent: true, resolved: true}
	case credSharedAgent:
		return famMiscViewerParams{agent: true, resolved: true}
	}
	return famMiscViewerParams{}
}

// famMiscCredentialValues is the values kind's credential carries beyond its headers: the person it
// acts for, and for a broker token the session and person the rig's stub broker answers for it.
func famMiscCredentialValues(kind identifierCredentialKind) []string {
	switch kind {
	case credPersonCookie, credPersonalPerson, credPersonalRead, credPersonalSettings:
		return []string{idRefPersonEmail}
	case credBrokerPerson:
		return []string{idRefBrokerSession, idRefPersonEmail}
	}
	return nil
}

// famMiscViewerBegin is what famMiscReadViewer needs of a database: a transaction.
type famMiscViewerBegin interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// famMiscPriorTx begins a transaction on db, a side's database, in which the rows prior, that
// side's prior state, holds of each of famMiscViewerTables fill a temporary table of its name, found
// first on the search path, so a statement reads them in place of the live ones; the caller rolls
// it back. Each statement runs in famMiscPriorTxMode, described afresh, since a cached plan would
// name a dropped table.
func famMiscPriorTx(ctx context.Context, db famMiscViewerBegin, prior identifierEffectSnapshot) (pgx.Tx, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (pgx.Tx, error) {
		tx.Rollback(ctx) //nolint:errcheck // the transaction writes only temporary tables
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SET LOCAL search_path = pg_temp, public`, famMiscPriorTxMode); err != nil {
		return fail(err)
	}
	for _, table := range famMiscViewerTables {
		got, ok := famMiscPriorTable(prior, table)
		if !ok {
			return fail(fmt.Errorf("the prior state holds no %s", table))
		}
		rows := make([]map[string]json.RawMessage, 0, len(got.Rows))
		for _, key := range slices.Sorted(maps.Keys(got.Rows)) {
			rows = append(rows, got.Rows[key])
		}
		raw, err := json.Marshal(rows)
		if err != nil {
			return fail(err)
		}
		name := pgx.Identifier{table}.Sanitize()
		if _, err := tx.Exec(ctx, fmt.Sprintf(`CREATE TEMP TABLE %s (LIKE public.%s) ON COMMIT DROP`, name, name), famMiscPriorTxMode); err != nil {
			return fail(fmt.Errorf("copy %s: %w", table, err))
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO pg_temp.%s SELECT * FROM json_populate_recordset(null::pg_temp.%s, $1::json)`, name, name), famMiscPriorTxMode, string(raw)); err != nil {
			return fail(fmt.Errorf("fill %s from the prior state: %w", table, err))
		}
	}
	return tx, nil
}

const famMiscPriorTxMode = pgx.QueryExecModeDescribeExec

// famMiscReadViewer is famMiscViewer as VisibleProjectsSQL answers it with p against prior, a side's
// prior state, on db, that side's database (famMiscPriorTx), its public.projects named as
// pg_temp.projects.
func famMiscReadViewer(ctx context.Context, db famMiscViewerBegin, prior identifierEffectSnapshot, p famMiscViewerParams) (famMiscViewer, error) {
	tx, err := famMiscPriorTx(ctx, db, prior)
	if err != nil {
		return famMiscViewer{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // the transaction writes only temporary tables
	var v famMiscViewer
	var sees []byte
	statement := strings.ReplaceAll(access.VisibleProjectsSQL, "public.projects", "pg_temp.projects")
	if err := tx.QueryRow(ctx, statement, famMiscPriorTxMode, p.person, p.broker, p.agent, p.listed).Scan(&sees, &v.Restricted, &v.AnyPrivate, &v.Held); err != nil {
		return famMiscViewer{}, fmt.Errorf("evaluate VisibleProjectsSQL: %w", err)
	}
	if err := json.Unmarshal(sees, &v.Sees); err != nil {
		return famMiscViewer{}, fmt.Errorf("read the projects it sees: %w", err)
	}
	return v, nil
}

// famMiscViewerTable is the name a viewer difference takes in a record's rows.
const famMiscViewerTable = "VisibleProjectsSQL"

// famMiscPersonClausePos is access.PersonClause's statement (access/access.go:244 at B ccd91893
// and the head), which passes a person, by login, to a viewer, as the read census names it. Its rows
// are held by no site: the prior-state check compares its answers on each side in their place
// (famMiscPersonClauseDiffs). The census must name it (validate), so a moved line fails rather
// than leaving the read whole.
const famMiscPersonClausePos = "internal/dispatch/access/access.go:244"

// famMiscPersonClauseTable is the name a PersonClause difference takes in a record's rows.
const famMiscPersonClauseTable = "PersonClause"

// famMiscRequestViewer is the model.Viewer access.Resolve (access.go:592-613) answers from p and v,
// its read of VisibleProjectsSQL: the person, what it sees, whether it is restricted and so not
// open, whether any project is private, and the list it holds. PersonClause reads no session, so the
// viewer names none.
func famMiscRequestViewer(p famMiscViewerParams, v famMiscViewer) model.Viewer {
	viewer := model.Viewer{Sees: v.Sees, Restricted: v.Restricted, Open: !v.Restricted, AnyPrivate: v.AnyPrivate}
	if p.person != nil {
		viewer.Person = *p.person
	}
	if v.Held {
		viewer.Lists = p.listed
	}
	return viewer
}

// famMiscReadPersonClause is, by login, whether access.PersonClause passes each of logins for
// viewer, bound as B binds it (access.VisibilityArgument), against prior, a side's prior state, on
// db, that side's database (famMiscPriorTx).
func famMiscReadPersonClause(ctx context.Context, db famMiscViewerBegin, prior identifierEffectSnapshot, viewer model.Viewer, logins []string) (map[string]bool, error) {
	tx, err := famMiscPriorTx(ctx, db, prior)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // the transaction writes only temporary tables
	rows, err := tx.Query(ctx, `select asked.login, `+access.PersonClause("asked.login", "$1")+` from unnest($2::text[]) as asked(login)`,
		famMiscPriorTxMode, access.VisibilityArgument(viewer), logins)
	if err != nil {
		return nil, fmt.Errorf("evaluate PersonClause: %w", err)
	}
	defer rows.Close()
	out := make(map[string]bool, len(logins))
	for rows.Next() {
		var login string
		var passes bool
		if err := rows.Scan(&login, &passes); err != nil {
			return nil, fmt.Errorf("read PersonClause's answer: %w", err)
		}
		out[login] = passes
	}
	return out, rows.Err()
}

// famMiscPersonClauseDiffs is each login that the request, its seed rows, its request rows and the
// rows read from them carry on either side (closures, each side's at its fixpoint) and that
// PersonClause, asked on each side (asks), passes on one and not the other, named on the side that
// passes it; an answer a side could not give is a difference named by its error. A login neither
// closure names stays out, as the rows of another person do.
func famMiscPersonClauseDiffs(asks [2]func([]string) (map[string]bool, error), closures [2]map[string]bool) []famMiscPriorDiff {
	union := map[string]bool{}
	maps.Copy(union, closures[0])
	maps.Copy(union, closures[1])
	logins := slices.Sorted(maps.Keys(union))
	reasons := []string{"read " + famMiscPersonClausePos}
	var answers [2]map[string]bool
	var diffs []famMiscPriorDiff
	for side, ask := range asks {
		got, err := ask(logins)
		if err != nil {
			diffs = append(diffs, famMiscPriorDiff{table: famMiscPersonClauseTable, key: "error=" + err.Error(), side: side, reasons: reasons})
			continue
		}
		answers[side] = got
	}
	if len(diffs) > 0 {
		return diffs
	}
	for _, login := range logins {
		if answers[0][login] == answers[1][login] {
			continue
		}
		side := 0
		if answers[1][login] {
			side = 1
		}
		diffs = append(diffs, famMiscPriorDiff{table: famMiscPersonClauseTable, key: "passes=" + login, side: side, reasons: reasons})
	}
	return diffs
}

// famMiscViewerFlagDiffs is each of Restricted, AnyPrivate and Held the two viewers give differently,
// named by its value on each side: B's code takes each exactly.
func famMiscViewerFlagDiffs(viewers [2]famMiscViewer) []famMiscPriorDiff {
	var diffs []famMiscPriorDiff
	for _, flag := range []struct {
		name   string
		values [2]bool
	}{
		{"restricted", [2]bool{viewers[0].Restricted, viewers[1].Restricted}},
		{"any_private", [2]bool{viewers[0].AnyPrivate, viewers[1].AnyPrivate}},
		{"held", [2]bool{viewers[0].Held, viewers[1].Held}},
	} {
		if flag.values[0] == flag.values[1] {
			continue
		}
		for side, value := range flag.values {
			diffs = append(diffs, famMiscPriorDiff{table: famMiscViewerTable, key: fmt.Sprintf("%s=%t", flag.name, value), side: side, reasons: []string{"read " + famMiscResolvePos}})
		}
	}
	return diffs
}

// famMiscViewerSeesDiffs is each project key that the request, its seed rows, its request rows and
// the rows read from them carry on either side (closures, each side's at its fixpoint) and that one
// viewer's Sees holds and the other's does not, named on the side that sees it; and by side how many
// of its Sees the comparison kept. A project neither side's closure names stays out, as the rows of
// another project do.
func famMiscViewerSeesDiffs(viewers [2]famMiscViewer, closures [2]map[string]bool) ([]famMiscPriorDiff, [2]int) {
	kept := func(key string) bool { return closures[0][key] || closures[1][key] }
	sees := [2]map[string]bool{{}, {}}
	all := map[string]bool{}
	var counts [2]int
	for side, v := range viewers {
		for _, key := range v.Sees {
			sees[side][key], all[key] = true, true
			if kept(key) {
				counts[side]++
			}
		}
	}
	var diffs []famMiscPriorDiff
	for _, key := range slices.Sorted(maps.Keys(all)) {
		if !kept(key) || sees[0][key] == sees[1][key] {
			continue
		}
		side := 0
		if sees[1][key] {
			side = 1
		}
		diffs = append(diffs, famMiscPriorDiff{table: famMiscViewerTable, key: "sees=" + key, side: side, reasons: []string{"read " + famMiscResolvePos}})
	}
	return diffs, counts
}

// famMiscWindowLog is, by database, each window the family captured there and the processes serving
// the database then, by which a prior row's computed_build binds to the process whose facts pass
// wrote it (famMiscBindFactsBuild).
type famMiscWindowLog struct {
	mu   sync.Mutex
	byDB map[string][]famMiscLoggedWindow
}

type famMiscLoggedWindow struct {
	win     identifierTimeWindow
	serving []*identifierRoleStack
}

func (l *famMiscWindowLog) record(db string, win identifierTimeWindow, serving ...*identifierRoleStack) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byDB == nil {
		l.byDB = map[string][]famMiscLoggedWindow{}
	}
	l.byDB[db] = append(l.byDB[db], famMiscLoggedWindow{win: win, serving: slices.Clone(serving)})
}

// factsAt is, for dbs by side, the serving processes of the first logged window holding an instant,
// each with the legion-facts passes its own log records inside that window.
func (l *famMiscWindowLog) factsAt(dbs [2]string) func(int, time.Time) ([]identifierFactsProcess, bool) {
	return func(side int, at time.Time) ([]identifierFactsProcess, bool) {
		l.mu.Lock()
		windows := slices.Clone(l.byDB[dbs[side]])
		l.mu.Unlock()
		for _, w := range windows {
			if identifierInsideWindow(at, w.win) {
				return famMiscFactsProcesses(w.win, w.serving...), true
			}
		}
		return nil, false
	}
}

// famMiscIsTimestamp reports whether s is a time as a row's JSON writes a timestamptz or a
// timestamp.
func famMiscIsTimestamp(s string) bool {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999"} {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}

// famMiscPriorStateClass is the class of d by who wrote it, from its xmin and the writer windows
// recorded on its side's database (writers), with the writer it names. A row whose xmin committed
// in a window of B's, a builder or a request of any case, is that case's b-seeds: B wrote it on
// each database, so a row of it that pairs with none is a difference of B's own two builds. One
// whose xmin committed in a window of H's, a builder or a request, is h-writes. One whose xmin
// committed before hStart, the transaction snapshot as the first process after W's seeding (H's,
// or a B that started first) served the shared database, was written by W's seeding, its only
// writer before then, which the copy holds under the same xmin (w-seeds). A row in no recorded
// window is unclassed.
func famMiscPriorStateClass(d famMiscPriorDiff, hStart string, writers [2][]famMiscWriterWindow) (class, writer string) {
	if w, ok := famMiscWriterOf(d.xmin, writers[d.side]); ok {
		if w.build == "H" {
			return famMiscPriorHWrites, w.name()
		}
		return famMiscPriorBSeeds, w.name()
	}
	x, err := strconv.ParseUint(d.xmin, 10, 64)
	if err != nil {
		return famMiscPriorUnclassed, ""
	}
	if (identifierXactWindow{Before: hStart, After: hStart}).xid32Own(x, true) {
		return famMiscPriorWSeeds, "W's seeding"
	}
	return famMiscPriorUnclassed, ""
}

// famMiscPriorFinding reports whether class names a row difference the comparison does not leave
// out: every class but h-writes, w-seeds and an unread side included.
func famMiscPriorFinding(class string) bool {
	return class != famMiscPriorHWrites
}

// famMiscPriorRecord is entry's record, compared, of the rows its two databases held differently
// (diffs), and unread, the sides whose prior state no capture read (class unread): each row classed
// by who wrote it (famMiscPriorStateClass), a row its diff names derived taking h-writes under that
// name, a B-own row of W's seeding taking h-writes where the B-shared row of its table and key is
// h-writes, the copy's state of a row H's side changed, a VisibleProjectsSQL sees= difference
// taking h-writes where it names the key of a B-shared projects row that is h-writes, a project
// H's side wrote, and a row whose diff has a finding unclassed, named by its own writer and class
// and then the finding, whatever its writer (famMiscContinuationSeeds, famMiscTokenFindings,
// famMiscDeriveCounts). The record names the first
// idRefMixedBuildRowsKept rows, findings first, with its writer, its xmin and why the check held
// each, and takes the first of unread, unclassed, b-seeds, w-seeds and h-writes any row has as its
// class, so no row the comparison does not leave out is hidden under a class it does.
func famMiscPriorRecord(entry string, diffs []famMiscPriorDiff, unread []string, hStart string, writers [2][]famMiscWriterWindow) identifierMixedBuildRecord {
	rank := map[string]int{famMiscPriorHWrites: 1, famMiscPriorWSeeds: 2, famMiscPriorBSeeds: 3, famMiscPriorUnclassed: 4, famMiscPriorUnread: 5}
	rec := identifierMixedBuildRecord{Entry: entry, Outcome: idRefMixedBuildCompared, RowsByClass: map[string]int{}, Unread: unread}
	if len(unread) > 0 {
		rec.Class = famMiscPriorUnread
	}
	classes := make([]string, len(diffs))
	wrote := make([]string, len(diffs))
	hWritten := map[[2]string]string{}
	hProjects := map[string]string{}
	for i, d := range diffs {
		classes[i], wrote[i] = famMiscPriorStateClass(d, hStart, writers)
		if d.side == 1 && classes[i] == famMiscPriorHWrites {
			hWritten[[2]string{d.table, d.key}] = wrote[i]
			if d.table == "projects" && d.project != "" {
				hProjects[d.project] = wrote[i]
			}
		}
	}
	for i, d := range diffs {
		project, sees := strings.CutPrefix(d.key, "sees=")
		if d.derived != "" && classes[i] != famMiscPriorHWrites {
			classes[i], wrote[i] = famMiscPriorHWrites, d.derived
		}
		if w, ok := hWritten[[2]string{d.table, d.key}]; ok && d.side == 0 && classes[i] == famMiscPriorWSeeds {
			classes[i], wrote[i] = famMiscPriorHWrites, "the copy's state of a row "+w+" changed"
		}
		if w, ok := hProjects[project]; ok && sees && d.table == famMiscViewerTable && classes[i] == famMiscPriorUnclassed {
			classes[i], wrote[i] = famMiscPriorHWrites, "a project "+w+" wrote"
		}
		if classes[i] == famMiscPriorUnclassed && wrote[i] == "" && d.derived == "" {
			wrote[i] = famMiscLateContinuation(d, writers[d.side])
		}
		if d.finding != "" {
			classes[i], wrote[i] = famMiscPriorUnclassed, cmp.Or(wrote[i], "no recorded writer")+" ("+classes[i]+"); "+d.finding
		}
		rec.RowsByClass[classes[i]]++
		if rank[classes[i]] > rank[rec.Class] {
			rec.Class = classes[i]
		}
	}
	for _, findings := range []bool{true, false} {
		for i, d := range diffs {
			if famMiscPriorFinding(classes[i]) == findings && len(rec.Rows) < idRefMixedBuildRowsKept {
				writer := wrote[i]
				if d.note != "" {
					writer = cmp.Or(writer, "no recorded writer") + "; " + d.note
				}
				rec.Rows = append(rec.Rows, identifierMixedBuildRow{Table: d.table, KeySHA256: sha256HexString(d.key)[:16], Side: famMiscPriorSides[d.side], Class: classes[i],
					Writer: writer, XMin: d.xmin, Reasons: d.reasons})
			}
		}
	}
	return rec
}

// famMiscJudgeT is what famMiscJudgePriorState needs of a test.
type famMiscJudgeT interface {
	identifierInventoryT
	Errorf(format string, args ...any)
	Logf(format string, args ...any)
}

// famMiscJudgePriorState records entry's mixed-build case on t's case through record, compared, with
// selection, the rows its check held, and prior, the rows the two databases held differently (nil
// for none). An h-writes row is left out of the comparison, named in a log line; any other row the
// databases held differently, and a side whose capture read no prior state, fails t by name, in a
// collect run too. Its two B answers are compared either way (famMiscBOnHDatabase).
func famMiscJudgePriorState(t famMiscJudgeT, entry string, prior *identifierMixedBuildRecord, selection *identifierMixedBuildSelection, record func(identifierInventoryT, identifierMixedBuildRecord)) {
	rec := identifierMixedBuildRecord{Entry: entry, Outcome: idRefMixedBuildCompared}
	if prior != nil {
		rec = *prior
	}
	rec.Selection = selection
	record(t, rec)
	if prior == nil {
		return
	}
	named := make([]string, 0, len(rec.Rows))
	for _, row := range rec.Rows {
		named = append(named, fmt.Sprintf("%s[sha256=%s] on %s (%s; %s; xmin %s; held for %s)", row.Table, row.KeySHA256, row.Side, row.Class,
			cmp.Or(row.Writer, "no recorded writer"), cmp.Or(row.XMin, "none"), strings.Join(row.Reasons, ", ")))
	}
	msg := fmt.Sprintf("mixed-build/%s: rows the prior-state check holds differ on the two databases B answers on before B's requests (class %s); rows by class %v, rows by hold %v, sides unread %v, first rows: %s",
		entry, rec.Class, rec.RowsByClass, rec.RowsByHold, rec.Unread, strings.Join(named, "; "))
	if famMiscPriorFinding(rec.Class) {
		t.Errorf("prior-state finding, a difference no class leaves out of the comparison: %s", msg)
		return
	}
	t.Logf("prior-state rows H's side wrote, left out of the comparison of rows and not of answers: %s", msg)
}

// TestMixedBuildHoldsBOnHsDatabaseToBOnItsOwn holds mixed-build's comparison of B's two answers to
// one form, on a database only B migrated and on the database B serves beside H, to passing where
// the two agree and to failing on each difference no binder explains: one byte of the answer, one
// changed row, one probe count and one listener call. Its sides are named B-own and B-shared, under
// a mode of its own.
func TestMixedBuildHoldsBOnHsDatabaseToBOnItsOwn(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	ownWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	sharedWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	type side struct {
		body, title, interest string
		queued                int64
	}
	sent := func(win identifierTimeWindow, s side) identifierBuiltRequest {
		return identifierBuiltRequest{Method: http.MethodPatch, Path: "/api/v1/issues/K-1", inventoryEffects: &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"issues": {{Key: "key=K-1", Columns: map[string]any{
				"operation": "changed",
				"before":    map[string]any{"key": "K-1", "title": "Before"},
				"after":     map[string]any{"key": "K-1", "title": s.title},
			}}}},
			Probes: map[string]int64{"search_items_queue": s.queued},
			Calls: map[string][]map[string]any{"listener": {identifierProbeCall(http.MethodGet, s.interest, http.StatusOK,
				&identifierCapturedRequest{EscapedPath: s.interest, RequestURI: s.interest, Header: map[string]any{}})}},
			Window: win,
		}}
	}
	answer := func(win identifierTimeWindow, body string) identifierObservedAnswer {
		return identifierObservedAnswer{Method: http.MethodPatch, Status: http.StatusOK, Header: http.Header{}, Body: []byte(body), Window: win}
	}
	own := side{body: `{"title":"After"}` + "\n", title: "After", interest: "/v1/interests/K-1", queued: 1}
	compare := func(shared side) identifierComparisonResult {
		return famMiscBOnHDatabase(answer(ownWin, own.body), answer(sharedWin, shared.body), sent(ownWin, own), sent(sharedWin, shared),
			newIdentifierIDBinder(), identifierEffectConfig{})
	}
	res := compare(own)
	if !res.Equal {
		t.Fatalf("B's equal answers whose effects agree must compare equal: %v", res.Differences)
	}
	if res.Mode != compareBOnHDatabase || res.privateAnswers.Roles != [2]string{"B-own", "B-shared"} {
		t.Fatalf("the comparison must run in its own mode and name its sides B-own and B-shared: %s %v", res.Mode, res.privateAnswers.Roles)
	}
	changed := func(change func(*side)) side {
		s := own
		change(&s)
		return s
	}
	for _, c := range []struct {
		name, at string
		shared   side
	}{
		{"one-answer-byte", "$.title", changed(func(s *side) { s.body = `{"title":"Afteq"}` + "\n" })},
		{"one-row", "table:issues[", changed(func(s *side) { s.title = "Changed" })},
		{"one-probe", "effect:search_items_queue mismatch", changed(func(s *side) { s.queued = 2 })},
		{"one-call", "effect:listener-calls[", changed(func(s *side) { s.interest = "/v1/interests/K-2" })},
	} {
		if res := compare(c.shared); res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, c.at) }) {
			t.Errorf("%s: B's answers must fail at %s: %v", c.name, c.at, res.Differences)
		}
	}
}

// TestMixedBuildBindsTheTokenEachSidesRequestPresented holds famMiscBindPresented to binding the
// token each side's request presented, found by its hash among every personal token of its own
// side's database, where the fixture tokens' binding binds none because the shared database holds
// a token of the fixture name for each stack that started there: the row B's request wrote with
// its own token then compares equal, and, must-fail, a row holding the shared database's other
// token of that name, H's, does not, nor does B's own row where the comparison has no such binding.
func TestMixedBuildBindsTheTokenEachSidesRequestPresented(t *testing.T) {
	t.Parallel()
	const (
		wToken    = "0195d1a0-3242-7000-8000-0000000000c0"
		ownToken  = "0195d1a0-3242-7000-8000-0000000000c1"
		baseToken = "0195d1a0-3242-7000-8000-0000000000c2"
		headToken = "0195d1a0-3242-7000-8000-0000000000c3"
	)
	row := func(id, bearer string) famMiscTokenRow {
		sum := sha256.Sum256([]byte(bearer))
		return famMiscTokenRow{Table: "agent_tokens", ID: id, Hash: sum[:]}
	}
	ownRows := []famMiscTokenRow{row(wToken, "dsp_w"), row(ownToken, "dsp_own")}
	sharedRows := []famMiscTokenRow{row(wToken, "dsp_w"), row(headToken, "dsp_head"), row(baseToken, "dsp_base")}
	fixtures := newIdentifierIDBinder()
	identifierBindFixtureTokens(
		map[string][]identifierFixtureTokenRow{"idref-person": {{"agent_tokens", wToken}, {"agent_tokens", ownToken}}},
		map[string][]identifierFixtureTokenRow{"idref-person": {{"agent_tokens", wToken}, {"agent_tokens", headToken}, {"agent_tokens", baseToken}}},
		fixtures)
	if _, ok := fixtures.match(ownToken, baseToken); ok {
		t.Fatal("a fixture name each side holds more than once must bind nothing, the gap this binding fills")
	}
	if err := famMiscBindPresented(ownRows, "Cookie", sharedRows, "Bearer dsp_base", newIdentifierIDBinder()); err != nil {
		t.Fatalf("a side that presented no token must bind nothing and refuse nothing: %v", err)
	}
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ownWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	sharedWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	sent := func(win identifierTimeWindow, token string) identifierBuiltRequest {
		return identifierBuiltRequest{Method: http.MethodPut, Path: "/api/v1/asks/a-1/agreement", inventoryEffects: &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"answer_agreements": {{Key: "login=ada@example.test,answer_event_id=12", Columns: map[string]any{
				"operation": "added",
				"after":     map[string]any{"login": "ada@example.test", "answer_event_id": json.Number("12"), "token_id": token},
			}}}},
			Probes: map[string]int64{},
			Calls:  map[string][]map[string]any{},
			Window: win,
		}}
	}
	answer := func(win identifierTimeWindow) identifierObservedAnswer {
		return identifierObservedAnswer{Method: http.MethodPut, Status: http.StatusNoContent, Header: http.Header{}, Window: win}
	}
	compare := func(sharedToken string, bind bool) identifierComparisonResult {
		binder := newIdentifierIDBinder()
		if bind {
			if err := famMiscBindPresented(ownRows, "Bearer dsp_own", sharedRows, "Bearer dsp_base", binder); err != nil {
				t.Fatal(err)
			}
		}
		return famMiscBOnHDatabase(answer(ownWin), answer(sharedWin), sent(ownWin, ownToken), sent(sharedWin, sharedToken), binder, identifierEffectConfig{})
	}
	if res := compare(baseToken, true); !res.Equal {
		t.Fatalf("the row each side's request wrote with the token it presented must compare equal: %v", res.Differences)
	}
	for _, c := range []struct {
		name  string
		token string
		bind  bool
	}{
		{"the-shared-database's-other-token-of-the-name", headToken, true},
		{"without-the-presented-token-binding", baseToken, false},
	} {
		res := compare(c.token, c.bind)
		at := slices.IndexFunc(res.Differences, func(d string) bool {
			return strings.Contains(d, "answer_agreements") && strings.Contains(d, ".after.token_id")
		})
		if res.Equal || at < 0 {
			t.Errorf("%s: the row must fail at its token_id: %v", c.name, res.Differences)
			continue
		}
		t.Logf("must-fail control %s: %s", c.name, res.Differences[at])
	}
}

// TestMixedBuildBindsEachSidesPathIssue holds famMiscPathIssueKey to the issue at the {key} slot
// that follows issues in a route's pattern, and famMiscBindIssueKeys to binding the issue each
// side's request path names: the answer's member, its successor Link and the rows keyed by the
// issue then compare equal, and, must-fail, an answer naming another issue than its own request's
// does not, nor does an answer naming its own where the comparison has no such binding.
func TestMixedBuildBindsEachSidesPathIssue(t *testing.T) {
	t.Parallel()
	const pattern = "/api/v1/issues/{key}/design-gates"
	if key, ok := famMiscPathIssueKey(pattern, "/api/v1/issues/FAJD8WRB-2/design-gates?session=s"); !ok || key != "FAJD8WRB-2" {
		t.Fatalf("the path's issue is %q (%t), want FAJD8WRB-2", key, ok)
	}
	for _, c := range []struct{ pattern, path string }{
		{"/api/v1/projects/{key}/artifacts", "/api/v1/projects/FAJD8WRB/artifacts"},
		{pattern, "/api/v1/issues/FAJD8WRB-2"},
	} {
		if key, ok := famMiscPathIssueKey(c.pattern, c.path); ok {
			t.Errorf("%s on %s names issue %q, want none", c.path, c.pattern, key)
		}
	}
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ownWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	sharedWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	side := func(win identifierTimeWindow, key, answered string) (identifierObservedAnswer, identifierBuiltRequest) {
		obs := identifierObservedAnswer{Method: http.MethodPut, Status: http.StatusOK, Window: win,
			Header: http.Header{"Link": {`</api/v2/issues/` + key + `>; rel="successor-version"`}},
			Body:   []byte(`{"issue":"` + answered + `","step":"spec"}` + "\n")}
		req := identifierBuiltRequest{Method: http.MethodPut, Path: "/api/v1/issues/" + key + "/design-gates", inventoryEffects: &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"design_gates": {{Key: "issue=" + key + ",step=spec", Columns: map[string]any{
				"operation": "added",
				"after":     map[string]any{"issue": key, "step": "spec", "artifact_id": "doc-1"},
			}}}},
			Probes: map[string]int64{},
			Calls:  map[string][]map[string]any{},
			Window: win,
		}}
		return obs, req
	}
	compare := func(answered string, bind bool) identifierComparisonResult {
		ownObs, ownReq := side(ownWin, "FAJD8WRB-1", "FAJD8WRB-1")
		sharedObs, sharedReq := side(sharedWin, "FAJD8WRB-2", answered)
		lKey, _ := famMiscPathIssueKey(pattern, ownReq.Path)
		rKey, _ := famMiscPathIssueKey(pattern, sharedReq.Path)
		binder := newIdentifierIDBinder()
		sharedReq.IDPaths = map[string]string{}
		if bind {
			if err := famMiscBindIssueKeys(lKey, rKey, ownObs.Body, sharedObs.Body, binder, sharedReq.IDPaths); err != nil {
				t.Fatal(err)
			}
		}
		return famMiscBOnHDatabase(ownObs, sharedObs, ownReq, sharedReq, binder, identifierEffectConfig{})
	}
	if res := compare("FAJD8WRB-2", true); !res.Equal {
		t.Fatalf("answers and rows naming each side's own issue must compare equal: %v", res.Differences)
	}
	for _, c := range []struct {
		name, answered string
		bind           bool
	}{
		{"an-answer-naming-another-issue-than-its-request's", "FAJD8WRB-3", true},
		{"without-the-issue-binding", "FAJD8WRB-2", false},
	} {
		res := compare(c.answered, c.bind)
		at := slices.IndexFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "$.issue ") })
		if res.Equal || at < 0 {
			t.Errorf("%s: the answer must fail at $.issue: %v", c.name, res.Differences)
			continue
		}
		t.Logf("must-fail control %s: %s (all differences: %v)", c.name, res.Differences[at], res.Differences)
	}
}

// TestMixedBuildBSharedCaptureNeedsItsOwnOutboxHold holds famMiscOutboxHeldBy, the check before each
// B-shared capture that reads publishes and the reading famMiscHandOutboxTo hands the plain phase's
// hold over by, to passing where B's process logged its take of the publisher hold and the
// database's live row names that instance, also once B's long-lived process took the hold again
// after losing it, as it does when H's process stops beside it; and to failing by name where,
// must-fail, H's process holds it, where B's logged releasing it, where B's logged no take, where
// the row lapsed and where there is no row.
func TestMixedBuildBSharedCaptureNeedsItsOwnOutboxHold(t *testing.T) {
	t.Parallel()
	const bInstance, hInstance = "0195d1a0-3242-7000-8000-0000000000d1", "0195d1a0-3242-7000-8000-0000000000d2"
	line := func(msg, instance string) string {
		return `time=2026-12-20T11:00:00.000Z level=INFO msg="dispatch outbox: ` + msg + `" instance=` + instance + " token=host:1\n"
	}
	took := line("took the publisher hold", bInstance)
	held := famMiscHoldRow{held: true, live: true, holder: bInstance}
	for name, output := range map[string]string{
		"took":                  took,
		"took-again-after-loss": took + line("lost the publisher hold", bInstance) + took,
	} {
		if err := famMiscOutboxHeldBy(output, held); err != nil {
			t.Fatalf("%s: B's own take of the live hold must pass: %v", name, err)
		}
	}
	for _, c := range []struct {
		name, output string
		row          famMiscHoldRow
		want         string
	}{
		{"h-holds-the-outbox", took, famMiscHoldRow{held: true, live: true, holder: hInstance}, "is held by " + hInstance},
		{"b-released-it", took + line("released the publisher hold", bInstance), held, "losing or releasing"},
		{"b-took-none", "", held, "logged no take"},
		{"lapsed", took, famMiscHoldRow{held: true, holder: bInstance}, "has lapsed"},
		{"no-row", took, famMiscHoldRow{}, "has no row"},
	} {
		err := famMiscOutboxHeldBy(c.output, c.row)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: the check must fail naming %q: %v", c.name, c.want, err)
			continue
		}
		t.Logf("must-fail control %s: %v", c.name, err)
	}
}

// famMiscTestRow is one row of a test's prior state: its snapshot key, xmin and columns.
type famMiscTestRow struct {
	key, xmin string
	cols      map[string]any
}

// famMiscTestTable is one table of a test's prior state: its primary key and rows.
type famMiscTestTable struct {
	pk   []string
	rows []famMiscTestRow
}

// famMiscTestSnapshot is a prior state holding tables, its capture's snapshot ending at xid 1000.
func famMiscTestSnapshot(t *testing.T, tables map[string]famMiscTestTable) identifierEffectSnapshot {
	t.Helper()
	out := identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{}, XactEnd: "1000:1000:"}
	for name, tb := range tables {
		table := identifierSnapshotTable{PrimaryKey: tb.pk, Rows: map[string]map[string]json.RawMessage{}, XMin: map[string]string{}}
		for _, r := range tb.rows {
			cols := map[string]json.RawMessage{}
			for col, v := range r.cols {
				raw, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				cols[col] = raw
			}
			table.Rows[r.key], table.XMin[r.key] = cols, r.xmin
		}
		out.Rows[name] = table
	}
	return out
}

// famMiscTestSite is a site of a test's read census reading table at pos, keyed by keys or, with
// none, whole.
func famMiscTestSite(table, pos string, keys ...string) famMiscReadSite {
	if len(keys) == 0 {
		return famMiscReadSite{Table: table, Pos: pos, Rule: famMiscReadWhole}
	}
	return famMiscReadSite{Table: table, Pos: pos, Rule: famMiscReadKeyed, Keys: keys}
}

// famMiscTestCase is the prior-state check of own and shared, B-own's and B-shared's prior states,
// under sites, hStart at xid 800, and one writer window, H's request on B-shared from xid 801 on
// (famMiscTestHWindow); a test sets the seeds, requests, identities, factsAt or other writers it
// needs.
func famMiscTestCase(own, shared identifierEffectSnapshot, sites ...famMiscReadSite) famMiscPriorCase {
	return famMiscPriorCase{entry: "r01-test", hStart: "800:800:", census: "test", sites: sites, prior: [2]identifierEffectSnapshot{own, shared},
		writers: [2][]famMiscWriterWindow{nil, {famMiscTestHWindow}}}
}

// famMiscTestHWindow is H's request of r01-test on B-shared, every xid from 801 on.
var famMiscTestHWindow = famMiscWriterWindow{build: "H", entry: "r01-test", step: "request", xacts: identifierXactWindow{Before: "801:801:", After: "100000:100000:"}}

// famMiscTestBWriters is c's writer windows with builders, B's builder of entry on each side, ahead
// of those c holds, so a row of B's builder window is B's though H's window holds it too.
func famMiscTestBWriters(c famMiscPriorCase, entry string, builders [2]identifierXactWindow) [2][]famMiscWriterWindow {
	var out [2][]famMiscWriterWindow
	for side := range 2 {
		out[side] = append([]famMiscWriterWindow{{build: "B", entry: entry, step: "builder", xacts: builders[side]}}, c.writers[side]...)
	}
	return out
}

// famMiscRowsEqual compares two record rows, reasons included.
func famMiscRowsEqual(a, b identifierMixedBuildRow) bool {
	return a.Table == b.Table && a.KeySHA256 == b.KeySHA256 && a.Side == b.Side && a.Class == b.Class && slices.Equal(a.Reasons, b.Reasons)
}

// TestMixedBuildPriorStateHoldsTheTwoDatabasesAlike holds the prior-state check of mixed-build's two
// databases to passing where the rows the route reads are alike, generated ids and times apart, and
// to failing on a row one side holds alone, named by its table and key, classed by its writer and
// with why it was held, on a value no binding explains, on an id the binder holds bound to another
// and on a side no capture read; a table no site reads is not read. The read census it selects by
// is refused where it names a site it does not list or a rule it does not know.
func TestMixedBuildPriorStateHoldsTheTwoDatabasesAlike(t *testing.T) {
	t.Parallel()
	const ownID, sharedID = "0195d1a0-3242-7000-8000-0000000000a1", "0195d1a0-3242-7000-8000-0000000000b1"
	issues := famMiscTestSite("issues", "issues.go:1")
	issue := func(key, id, title, created, xmin string) famMiscTestRow {
		return famMiscTestRow{key: "key=" + key, xmin: xmin, cols: map[string]any{"key": key, "primary_artifact_id": id, "title": title, "created_at": created}}
	}
	snap := func(tables map[string][]famMiscTestRow) identifierEffectSnapshot {
		out := map[string]famMiscTestTable{}
		for name, rows := range tables {
			out[name] = famMiscTestTable{pk: []string{"key"}, rows: rows}
		}
		return famMiscTestSnapshot(t, out)
	}
	ownAt, sharedAt := "2026-12-19T12:00:00.000001+00:00", "2026-12-19T12:05:00.000002+00:00"
	own := snap(map[string][]famMiscTestRow{"issues": {issue("FMXB-1", ownID, "Seeded", ownAt, "700")}})
	shared := snap(map[string][]famMiscTestRow{"issues": {issue("FMXB-1", sharedID, "Seeded", sharedAt, "900")}})
	binder := newIdentifierIDBinder()
	if rec, _ := famMiscPriorState(famMiscTestCase(own, shared, issues), binder); rec != nil {
		t.Fatalf("rows alike but for a generated id and a time must leave no row differing: %+v", rec)
	}
	if _, ok := binder.match(ownID, sharedID); !ok {
		t.Fatal("the paired rows' generated ids must be bound")
	}

	seeded := snap(map[string][]famMiscTestRow{
		"issues": {
			issue("FMXB-1", sharedID, "Seeded", sharedAt, "900"),
			issue("WSEED-1", "0195d1a0-3242-7000-8000-0000000000b2", "W's", sharedAt, "700"),
			issue("HROW-1", "0195d1a0-3242-7000-8000-0000000000b3", "H's", sharedAt, "900"),
		},
		"graph_nodes": {issue("OUTSIDE-1", sharedID, "x", sharedAt, "900")},
	})
	rec, _ := famMiscPriorState(famMiscTestCase(own, seeded, issues), newIdentifierIDBinder())
	read := []string{"read issues.go:1"}
	want := []identifierMixedBuildRow{
		{Table: "issues", KeySHA256: sha256HexString("key=WSEED-1")[:16], Side: "B-shared", Class: famMiscPriorWSeeds, Reasons: read},
		{Table: "issues", KeySHA256: sha256HexString("key=HROW-1")[:16], Side: "B-shared", Class: famMiscPriorHWrites, Reasons: read},
	}
	if rec == nil || rec.Outcome != idRefMixedBuildCompared || rec.Class != famMiscPriorWSeeds || !slices.EqualFunc(rec.Rows, want, famMiscRowsEqual) ||
		!maps.Equal(rec.RowsByClass, map[string]int{famMiscPriorWSeeds: 1, famMiscPriorHWrites: 1}) {
		t.Fatalf("a row on one side alone must be recorded, named by its table and key, classed by its writer and held for its read, a w-seeds row the record's class, and a table no site reads must not be read: %+v", rec)
	}

	retitled := snap(map[string][]famMiscTestRow{"issues": {issue("FMXB-1", sharedID, "Changed", sharedAt, "900")}})
	if rec, _ := famMiscPriorState(famMiscTestCase(own, retitled, issues), newIdentifierIDBinder()); rec == nil || len(rec.Rows) != 2 || rec.Class != famMiscPriorHWrites ||
		!maps.Equal(rec.RowsByClass, map[string]int{famMiscPriorHWrites: 2}) {
		t.Fatalf("a value no binding explains must leave both rows unpaired, B-shared's written in H's window and B-own's, W's copy, its counterpart, both h-writes: %+v", rec)
	}
	bound := newIdentifierIDBinder()
	if err := bound.BindPair(ownID, "0195d1a0-3242-7000-8000-0000000000b9", "elsewhere"); err != nil {
		t.Fatal(err)
	}
	if rec, _ := famMiscPriorState(famMiscTestCase(own, shared, issues), bound); rec == nil || len(rec.Rows) != 2 {
		t.Fatalf("an id the binder holds bound to another must keep its rows apart: %+v", rec)
	}
	if rec, sel := famMiscPriorState(famMiscTestCase(identifierEffectSnapshot{}, shared, issues), newIdentifierIDBinder()); rec == nil || rec.Class != famMiscPriorUnread || !slices.Equal(rec.Unread, []string{"B-own"}) || sel != nil {
		t.Fatalf("a side whose prior state no capture read must be recorded unread: %+v", rec)
	}

	resolve := famMiscTestSite("projects", famMiscResolvePos)
	person := famMiscTestSite("people", famMiscPersonClausePos)
	census := famMiscReadCensus{BaseCommit: "7e7470c1", Sites: []famMiscReadSite{issues, famMiscTestSite("asks", "asks.go:2", "id"), resolve, person}, Routes: map[string][]int{"PUT /api/v2/asks/{id}/state": {0, 1, 2}}}
	if err := census.validate(); err != nil {
		t.Fatalf("a census of known rules and listed sites must be taken: %v", err)
	}
	if got := famMiscSiteTables(census.sitesOf(t, http.MethodPut, "/api/v2/asks/{id}/state")); !slices.Equal(got, []string{"issues", "asks", "projects"}) {
		t.Errorf("the route's sites must read issues, asks and projects: %v", got)
	}
	broken := func(sites ...famMiscReadSite) famMiscReadCensus {
		return famMiscReadCensus{BaseCommit: "b", Sites: append(sites, resolve, person), Routes: map[string][]int{"GET /x": {0}}}
	}
	lacking := broken(issues)
	lacking.Routes = map[string][]int{"GET /x": {3}}
	noCommit := broken(issues)
	noCommit.BaseCommit = ""
	for name, census := range map[string]famMiscReadCensus{
		"a site keyed by no column":           broken(famMiscReadSite{Table: "asks", Pos: "a.go:1", Rule: famMiscReadKeyed}),
		"a whole site with keys":              broken(famMiscReadSite{Table: "asks", Pos: "a.go:1", Rule: famMiscReadWhole, Keys: []string{"id"}}),
		"a whole site with constants":         broken(famMiscReadSite{Table: "projects", Pos: "a.go:1", Rule: famMiscReadWhole, Match: map[string][]string{"visibility": {"private"}}}),
		"a matched site with no constant":     broken(famMiscReadSite{Table: "projects", Pos: "a.go:1", Rule: famMiscReadMatched, Match: map[string][]string{"visibility": {}}}),
		"a conflict site inserting nothing":   broken(famMiscReadSite{Table: "request_keys", Pos: "a.go:1", Rule: famMiscReadConflict}),
		"an unknown rule":                     broken(famMiscReadSite{Table: "asks", Pos: "a.go:1", Rule: "guessed"}),
		"a route naming a site it lacks":      lacking,
		"no commit":                           noCommit,
		"a site with no table":                broken(famMiscReadSite{Pos: "a.go:1", Rule: famMiscReadWhole}),
		"no site at access.Resolve's read":    {BaseCommit: "b", Sites: []famMiscReadSite{issues, person}, Routes: map[string][]int{"GET /x": {0}}},
		"no site at PersonClause's statement": {BaseCommit: "b", Sites: []famMiscReadSite{issues, resolve}, Routes: map[string][]int{"GET /x": {0}}},
	} {
		if err := census.validate(); err == nil {
			t.Errorf("a census with %s must be refused", name)
		} else {
			t.Logf("must-fail control %s: %v", name, err)
		}
	}
}

// TestMixedBuildComparesAnswersPastItsPriorRows holds famMiscCompareCase to recording every case
// compared and comparing its two B answers whatever rows its prior-state check found: a case whose
// prior states agree compares; a case with h-writes rows names them as left out of the comparison
// of rows and compares its answers, which pass where they agree and fail by name where they differ,
// since no rule traces that difference to an h-writes row; and a w-seeds row fails the case by name
// while its answers are compared still.
func TestMixedBuildComparesAnswersPastItsPriorRows(t *testing.T) {
	t.Parallel()
	inv, err := newIdentifierDifferenceInventory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	record := func(c identifierInventoryT, rec identifierMixedBuildRecord) { inv.markMixedBuild(inv.bind(c, ""), rec) }
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	windows := [2]identifierTimeWindow{{Start: start, End: start.Add(time.Second)}, {Start: start.Add(time.Minute), End: start.Add(time.Minute + time.Second)}}
	answers := func(bodies [2]string) func() identifierComparisonResult {
		var obs [2]identifierObservedAnswer
		var reqs [2]identifierBuiltRequest
		for side, body := range bodies {
			obs[side] = identifierObservedAnswer{Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{}, Body: []byte(body), Window: windows[side]}
			reqs[side] = identifierBuiltRequest{Method: http.MethodGet, Path: "/api/v1/issues/K-1", inventoryEffects: &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: windows[side]}}
		}
		return func() identifierComparisonResult {
			return famMiscBOnHDatabase(obs[0], obs[1], reqs[0], reqs[1], newIdentifierIDBinder(), identifierEffectConfig{})
		}
	}
	judge := func(entry string, prior *identifierMixedBuildRecord, bodies [2]string) (*famMiscFakeJudgeT, bool) {
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/" + entry}}
		compared := false
		compare := answers(bodies)
		famMiscCompareCase(fake, "mixed-build/"+entry+"/base-own", entry, prior, nil, record, func() identifierComparisonResult {
			compared = true
			return compare()
		})
		fake.end()
		return fake, compared
	}
	prior := func(entry string, diffs ...famMiscPriorDiff) *identifierMixedBuildRecord {
		rec := famMiscPriorRecord(entry, diffs, nil, "800:800:", [2][]famMiscWriterWindow{nil, {famMiscTestHWindow}})
		return &rec
	}
	hWrites := []famMiscPriorDiff{
		{table: "issues", key: "key=FMXW-1", xmin: "700", side: 0, reasons: []string{"read issues.go:1"}},
		{table: "issues", key: "key=FMXW-1", xmin: "900", side: 1, reasons: []string{"read issues.go:1"}},
	}
	same := [2]string{`{"n":1}`, `{"n":1}`}

	if fake, compared := judge("r01-alike", nil, same); !compared || fake.Failed() {
		t.Errorf("a case whose prior states agree must compare its answers, unfailed: %v", fake.errors)
	}
	hRow := "issues[sha256=" + sha256HexString("key=FMXW-1")[:16] + "] on B-shared (h-writes; H request of r01-test; xmin 900; held for read issues.go:1)"
	fake, compared := judge("r01-h-writes", prior("r01-h-writes", hWrites...), same)
	if !compared || fake.Failed() || len(fake.logs) != 1 || !strings.Contains(fake.logs[0], "left out of the comparison of rows and not of answers") || !strings.Contains(fake.logs[0], hRow) {
		t.Errorf("a case with h-writes rows must name them as left out and compare its answers, unfailed where they agree: compared=%t errors=%v logs=%v", compared, fake.errors, fake.logs)
	}
	fake, compared = judge("r01-h-writes-answer", prior("r01-h-writes-answer", hWrites...), [2]string{`{"n":1}`, `{"n":2}`})
	if !compared || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "mixed-build/r01-h-writes-answer/base-own: B-own to B-shared comparison failed") || !strings.Contains(fake.errors[0], "$.n") {
		t.Errorf("an answer difference no rule traces to an h-writes row must fail by name: compared=%t errors=%v", compared, fake.errors)
	}
	wRow := "issues[sha256=" + sha256HexString("key=WSEED-1")[:16] + "] on B-shared (w-seeds; W's seeding; xmin 700; held for seed)"
	fake, compared = judge("r01-w-seeds", prior("r01-w-seeds", famMiscPriorDiff{table: "issues", key: "key=WSEED-1", xmin: "700", side: 1, reasons: []string{"seed"}}), same)
	if !compared || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") || !strings.Contains(fake.errors[0], wRow) {
		t.Errorf("a w-seeds row must fail the case by name, its answers compared still: compared=%t errors=%v", compared, fake.errors)
	}
	sum, err := inv.writeSummary(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"r01-alike": 1, "r01-h-writes": 1, "r01-h-writes-answer": 1, "r01-w-seeds": 1}
	if mb := sum.MixedBuild; mb.CasesCompared != 4 || !maps.Equal(mb.Entries, want) {
		t.Errorf("each case must be recorded compared, by entry: %+v", mb)
	}
}

type famMiscFakeJudgeT struct {
	fakeInventoryT
	errors, logs []string
}

func (f *famMiscFakeJudgeT) Errorf(format string, args ...any) {
	f.failed = true
	f.errors = append(f.errors, fmt.Sprintf(format, args...))
}

func (f *famMiscFakeJudgeT) Logf(format string, args ...any) {
	f.logs = append(f.logs, fmt.Sprintf(format, args...))
}

// TestMixedBuildPriorStatePairsBsTwoSeeds holds the prior-state check to pairing the rows B's two
// builders write from one seq where they differ only by what each database or writer generates on
// its own: a source_event holding each side's own event id (famMiscEventIDHolders), a transaction
// id (famMiscIdentities.xids), a measured duration (famMiscMeasuredColumns), a document's Yjs bytes,
// which carry each writer's random client id (famMiscDocUpdateImages), and a token's prefix
// (famMiscTokenPrefixImage). Each must-fail control takes a reading's input away, or changes the
// document's text, and the rows it holds apart fail the case: as b-seeds, or, a state row of a
// count, as a B-written row the binding pass cannot bind (famMiscBindStateRows).
func TestMixedBuildPriorStatePairsBsTwoSeeds(t *testing.T) {
	t.Parallel()
	const ownToken, sharedToken = "dsp_akfzhoZyOWNSECRET", "dsp_8rOd7sR4SHAREDSECRET"
	uuid := func(n int) string { return fmt.Sprintf("0195d1a0-3242-7000-8000-%012x", n) }
	update := func(blockID, text string) string {
		doc := crdt.New()
		fragment := doc.GetXmlFragment(famMiscDocFragment)
		doc.Transact(func(txn *crdt.Transaction) {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(txn, 0, paragraph)
			paragraph.SetAttribute(txn, "blockId", blockID)
			run := crdt.NewYXmlText()
			paragraph.InsertText(txn, 0, run)
			run.Insert(txn, 0, text, nil)
		})
		return `\x` + hex.EncodeToString(crdt.EncodeStateAsUpdateV1(doc, nil))
	}
	type side struct {
		event, base        int
		xid, token         string
		readMS             int
		document, prefix   string
		documentText, text string
	}
	snap := func(s side) identifierEffectSnapshot {
		row := func(key string, n int, cols map[string]any) famMiscTestRow {
			return famMiscTestRow{key: key, xmin: strconv.Itoa(s.base + n), cols: cols}
		}
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{
			"events":      {pk: []string{"id"}, rows: []famMiscTestRow{row("id="+strconv.Itoa(s.event), 1, map[string]any{"id": s.event, "type": "issue.created"})}},
			"graph_nodes": {pk: []string{"kind", "id"}, rows: []famMiscTestRow{row("kind=issue,id=FMXB-1", 2, map[string]any{"kind": "issue", "id": "FMXB-1", "source_event": s.event})}},
			"question_document_revisions": {pk: []string{"artifact_id"}, rows: []famMiscTestRow{
				row("artifact_id="+s.document, 3, map[string]any{"artifact_id": s.document, "weight": 1, "xid": s.xid})}},
			"artifact_versions": {pk: []string{"id"}, rows: []famMiscTestRow{
				row("id="+uuid(s.base), 4, map[string]any{"id": uuid(s.base), "artifact_id": s.document, "doc_update_row": s.xid, "markdown": s.text + "\n"})}},
			"near_copy_checks": {pk: []string{"id"}, rows: []famMiscTestRow{row("id="+uuid(s.base+1), 5, map[string]any{"id": uuid(s.base + 1), "read_ms": s.readMS})}},
			"doc_updates": {pk: []string{"artifact_id", "version"}, rows: []famMiscTestRow{
				row("artifact_id="+s.document+",version=1", 6, map[string]any{"artifact_id": s.document, "version": 1, "update": update(uuid(s.base+2), s.documentText)})}},
			"agent_tokens": {pk: []string{"id"}, rows: []famMiscTestRow{
				row("id="+uuid(s.base+3), 7, map[string]any{"id": uuid(s.base + 3), "token_hash": `\x` + famMiscSecretHash(s.token), "prefix": s.prefix})}},
		})
	}
	own := side{event: 3, base: 1201, xid: "7687", token: ownToken, readMS: 41, document: uuid(0xa1), prefix: "akfzhoZy", documentText: "alpha beta", text: "alpha beta"}
	shared := side{event: 9, base: 951, xid: "7569", token: sharedToken, readMS: 38, document: uuid(0xb1), prefix: "8rOd7sR4", documentText: "alpha beta", text: "alpha beta"}
	identities := famMiscIdentities{
		own:   map[string]map[string]bool{"events": {"id": true}},
		holds: map[string]map[string]string{"graph_nodes": {"source_event": "events"}},
		xids:  map[string]map[string]bool{"question_document_revisions": {"xid": true}, "artifact_versions": {"doc_update_row": true}},
	}
	builders := [2]identifierXactWindow{{Before: "1201:1201:", After: "1210:1210:"}, {Before: "951:951:", After: "960:960:"}}
	check := func(own, shared side, ids famMiscIdentities) *identifierMixedBuildRecord {
		c := famMiscTestCase(snap(own), snap(shared))
		c.seeds, c.identities = builders, ids
		c.writers = famMiscTestBWriters(c, "r01-test", builders)
		c.headers = [2]http.Header{{"Authorization": {"Bearer " + own.token}}, {"Authorization": {"Bearer " + shared.token}}}
		binder := newIdentifierIDBinder()
		if err := famMiscBindPresentedSecrets(c.headers[0], c.headers[1], binder); err != nil {
			t.Fatal(err)
		}
		rec, _ := famMiscPriorState(c, binder)
		return rec
	}
	if rec := check(own, shared, identities); rec != nil {
		t.Fatalf("B's two seeds alike but for what each database or writer generates must pair: %+v", *rec)
	}
	apart := func(what string, rec *identifierMixedBuildRecord, tables ...string) {
		t.Helper()
		for _, table := range tables {
			for _, sideName := range famMiscPriorSides {
				if rec == nil || !slices.ContainsFunc(rec.Rows, func(r identifierMixedBuildRow) bool {
					return r.Table == table && r.Side == sideName && r.Class == famMiscPriorBSeeds
				}) {
					t.Errorf("%s: %s's row on %s must be b-seeds: %+v", what, table, sideName, rec)
					return
				}
			}
		}
		t.Logf("must-fail control %s: class %s, rows by class %v", what, rec.Class, rec.RowsByClass)
	}
	noHolder := identities
	noHolder.holds = nil
	apart("source_event read as a plain integer", check(own, shared, noHolder), "graph_nodes")
	noXIDs := identities
	noXIDs.xids = nil
	unread := check(own, shared, noXIDs)
	apart("transaction ids read as they are", unread, "question_document_revisions")
	// Without the transaction-id reading the two artifact_versions rows differ in doc_update_row
	// (7687 against 7569), so the binding pass, which binds every document_version state row, names
	// each as a B-written row it cannot bind.
	for side, sideName := range famMiscPriorSides {
		other := famMiscPriorSides[1-side]
		if unread == nil || !slices.ContainsFunc(unread.Rows, func(r identifierMixedBuildRow) bool {
			return r.Table == "artifact_versions" && r.Side == sideName && r.Class == famMiscPriorUnclassed && strings.Contains(r.Writer, "binds to no row of "+other)
		}) {
			t.Errorf("transaction ids read as they are: artifact_versions's row on %s must be named a state row that binds to no row of %s: %+v", sideName, other, unread)
		}
	}
	edited := shared
	edited.documentText = "alpha beta!"
	apart("a document whose text differs", check(own, edited, identities), "doc_updates")
}

// TestMixedBuildPriorStatePairsTheStacksMintedTokens holds the prior-state check to pairing the
// person token each builder's stack minted at its start, which B's two seeds wrote the
// last_used_at of and the two requests did not present, once famMiscBindStackSecrets binds the two
// stacks' secrets; with no binding, or with the person token bound to the other stack's read
// token, the two rows pair with none and fail the case as b-seeds.
func TestMixedBuildPriorStatePairsTheStacksMintedTokens(t *testing.T) {
	t.Parallel()
	own := identifierCredentials{PersonalPersonToken: "dsp_ownPERSONsecret", PersonalReadToken: "dsp_ownREADsecret"}
	shared := identifierCredentials{PersonalPersonToken: "dsp_sharedPERSONsecret", PersonalReadToken: "dsp_sharedREADsecret"}
	snap := func(id, secret string, xmin int) identifierEffectSnapshot {
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{"agent_tokens": {pk: []string{"id"}, rows: []famMiscTestRow{{
			key: "id=" + id, xmin: strconv.Itoa(xmin), cols: map[string]any{
				"id": id, "name": "idref-person", "owner": idRefPersonEmail, "scopes": []string{"person"},
				"token_hash": `\x` + famMiscSecretHash(secret), "prefix": secret[4:12], "last_used_at": "2026-12-19T12:00:00.000001+00:00",
			}}}}})
	}
	builders := [2]identifierXactWindow{{Before: "1201:1201:", After: "1210:1210:"}, {Before: "951:951:", After: "960:960:"}}
	check := func(bound *[2]identifierCredentials) *identifierMixedBuildRecord {
		c := famMiscTestCase(snap("0195d1a0-3242-7000-8000-0000000000a1", own.PersonalPersonToken, 1203), snap("0195d1a0-3242-7000-8000-0000000000b1", shared.PersonalPersonToken, 953))
		c.seeds = builders
		c.writers = famMiscTestBWriters(c, "r01-test", builders)
		binder := newIdentifierIDBinder()
		if bound != nil {
			if err := famMiscBindStackSecrets(bound[0], bound[1], binder); err != nil {
				t.Fatal(err)
			}
		}
		rec, _ := famMiscPriorState(c, binder)
		return rec
	}
	if rec := check(&[2]identifierCredentials{own, shared}); rec != nil {
		t.Fatalf("the person tokens the two stacks minted must pair once their secrets bind: %+v", *rec)
	}
	crossed := identifierCredentials{PersonalPersonToken: shared.PersonalReadToken, PersonalReadToken: shared.PersonalPersonToken}
	for what, rec := range map[string]*identifierMixedBuildRecord{"no binding": check(nil), "the person token bound to the read token": check(&[2]identifierCredentials{own, crossed})} {
		if rec == nil || rec.Class != famMiscPriorBSeeds || rec.RowsByClass[famMiscPriorBSeeds] != 2 {
			t.Errorf("%s: the two stacks' person token rows must pair with none and be b-seeds: %+v", what, rec)
			continue
		}
		t.Logf("must-fail control %s: class %s, rows by class %v", what, rec.Class, rec.RowsByClass)
	}
}

// TestMixedBuildPriorStateClassesRowsByWriterAndBindsWhatTheyMint holds the prior-state check to
// classing a row by the writer window its xmin committed in, and to the three readings of what the
// writers mint. A row an earlier case's B request wrote is that case's b-seeds on either side, though
// a window of H's holds the xid too, and where the two sides' rows differ both fail the case naming
// that writer; a row in no recorded window fails naming its table and xmin. An ask.opened event
// whose opened_event_id is its own id pairs, with the graph row its id is the source_event of, and
// one naming another event fails. A resolution's at minted inside its writer's window pairs, while
// the same at outside that window, or a time in another member, fails. backlink_counts rows that
// differ only in each database's one storage pair, and a side holding two storages fails.
func TestMixedBuildPriorStateClassesRowsByWriterAndBindsWhatTheyMint(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 21, 17, 0, 0, 0, time.UTC)
	window := func(from, to int, at time.Time) famMiscWriterWindow {
		return famMiscWriterWindow{build: "B", entry: "r01-earlier", step: "request",
			xacts: identifierXactWindow{Before: fmt.Sprintf("%d:%d:", from, from), After: fmt.Sprintf("%d:%d:", to, to)},
			time:  identifierTimeWindow{Start: at, End: at.Add(time.Second)}}
	}
	writers := [2][]famMiscWriterWindow{{window(1101, 1110, start)}, {window(901, 910, start.Add(time.Minute)), famMiscTestHWindow}}
	ids := famMiscIdentities{own: map[string]map[string]bool{"events": {"id": true}}, holds: map[string]map[string]string{"graph_nodes": {"source_event": "events"}}}
	type rows = map[string][]famMiscTestRow
	snap := func(tables rows) identifierEffectSnapshot {
		out := map[string]famMiscTestTable{}
		for name, rs := range tables {
			out[name] = famMiscTestTable{pk: []string{"key"}, rows: rs}
		}
		return famMiscTestSnapshot(t, out)
	}
	judge := func(own, shared rows) (*identifierMixedBuildRecord, *famMiscFakeJudgeT) {
		var sites []famMiscReadSite
		for _, table := range slices.Sorted(maps.Keys(own)) {
			sites = append(sites, famMiscTestSite(table, table+".go:1"))
		}
		c := famMiscTestCase(snap(own), snap(shared), sites...)
		c.writers, c.identities = writers, ids
		rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-test"}}
		famMiscJudgePriorState(fake, "r01-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return rec, fake
	}
	pairs := func(what string, own, shared rows) {
		t.Helper()
		if rec, fake := judge(own, shared); rec != nil || fake.Failed() {
			t.Errorf("%s must pair: %+v errors=%v", what, rec, fake.errors)
		}
	}
	failsNaming := func(what string, own, shared rows, named ...string) {
		t.Helper()
		_, fake := judge(own, shared)
		if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") {
			t.Errorf("%s must fail the case as a finding: errors=%v logs=%v", what, fake.errors, fake.logs)
			return
		}
		for _, n := range named {
			if !strings.Contains(fake.errors[0], n) {
				t.Errorf("%s must fail naming %q: %s", what, n, fake.errors[0])
			}
		}
		t.Logf("must-fail control %s: %s", what, fake.errors[0])
	}
	row := func(key, xmin string, cols map[string]any) famMiscTestRow {
		return famMiscTestRow{key: key, xmin: xmin, cols: cols}
	}
	on := func(table, key, side string) string {
		return table + "[sha256=" + sha256HexString(key)[:16] + "] on " + side
	}

	issue := func(title, xmin string) rows {
		return rows{"issues": {row("key=FMXB-1", xmin, map[string]any{"key": "FMXB-1", "title": title})}}
	}
	pairs("rows an earlier case's B request wrote alike on both databases", issue("B's", "1105"), issue("B's", "905"))
	failsNaming("rows an earlier case's B request wrote that differ", issue("B's", "1105"), issue("B's, retitled", "905"),
		on("issues", "key=FMXB-1", "B-own")+" (b-seeds; B request of r01-earlier; xmin 1105;", on("issues", "key=FMXB-1", "B-shared")+" (b-seeds; B request of r01-earlier; xmin 905;")
	failsNaming("a row in no recorded window", issue("B's", "1105"), rows{"issues": {row("key=FMXB-1", "905", map[string]any{"key": "FMXB-1", "title": "B's"}), row("key=FMXB-2", "800", map[string]any{"key": "FMXB-2", "title": "no one's"})}},
		on("issues", "key=FMXB-2", "B-shared")+" (unclassed; no recorded writer; xmin 800;")

	opened := func(id, opened int, xmin string) rows {
		return rows{
			"events":      {row(fmt.Sprintf("id=%d", id), xmin, map[string]any{"id": id, "type": "ask.opened", "payload": map[string]any{"opened_event_id": opened, "question": "Ship today?"}})},
			"graph_nodes": {row("kind=ask,id=A1", xmin, map[string]any{"kind": "ask", "id": "A1", "source_event": id})},
		}
	}
	pairs("ask.opened events whose opened_event_id is their own id, and the node each is the source of", opened(74, 74, "1105"), opened(78, 78, "905"))
	failsNaming("an opened_event_id that names another event", opened(74, 73, "1105"), opened(78, 78, "905"), on("events", "id=74", "B-own")+" (b-seeds;")

	resolution := func(reason string, at time.Time, xmin string) rows {
		value := `{"kind":"resolved","reason":"` + reason + `","actor":{"kind":"session","id":"S1"},"at":"` + at.Format(time.RFC3339Nano) + `"}`
		return rows{"graph_tuples": {row("seq="+xmin, xmin, map[string]any{"kind": "resolution", "from_id": "A1", "to_id": value})}}
	}
	ownAt, sharedAt := start.Add(500*time.Millisecond), start.Add(time.Minute+500*time.Millisecond)
	pairs("resolutions whose at each side's writer minted inside its window", resolution("Settled.", ownAt, "1105"), resolution("Settled.", sharedAt, "905"))
	failsNaming("a resolution whose at lies outside its writer's window", resolution("Settled.", ownAt, "1105"), resolution("Settled.", start.Add(2*time.Minute), "905"),
		on("graph_tuples", "seq=905", "B-shared")+" (b-seeds; B request of r01-earlier; xmin 905;")
	failsNaming("a time in another member of the resolution", resolution("Settled at "+ownAt.Format(time.RFC3339Nano), ownAt, "1105"), resolution("Settled at "+sharedAt.Format(time.RFC3339Nano), sharedAt, "905"),
		on("graph_tuples", "seq=1105", "B-own")+" (b-seeds;")

	counts := func(xmin string, storages ...string) rows {
		var out []famMiscTestRow
		for i, s := range storages {
			out = append(out, row(fmt.Sprintf("target_id=T%d", i), xmin, map[string]any{"target_id": fmt.Sprintf("T%d", i), "count": 0, "storage": s}))
		}
		return rows{"backlink_counts": out}
	}
	const ownStorage, sharedStorage, otherStorage = "4fba43ac9dceff02fd7e27667fad7f8a", "e39d3c808e21a4c87057f817011358b3", "0123456789abcdef0123456789abcdef"
	pairs("counts that differ only in each database's one storage", counts("1105", ownStorage, ownStorage), counts("905", sharedStorage, sharedStorage))
	failsNaming("counts of a side that holds two storages", counts("1105", ownStorage, ownStorage), counts("905", sharedStorage, otherStorage), on("backlink_counts", "target_id=T0", "B-own")+" (b-seeds;")
}

// TestMixedBuildPriorStateReadsNamedEventsDerivedCountsAndSignIns holds the prior-state check to
// the rulings on what its writers leave behind. An event a held graph row's source_event names is
// held, so it pairs and binds, and one that differs fails by name. A later event's opened_event_id
// binds through the ask.opened event it names, and one naming another event fails. A coverage count
// of artifact_versions may differ by exactly the rows H wrote of that table, and a count off by one
// more, or of another kind, fails by name. A kept count B-shared alone holds is left out for an ask
// H wrote with count 0, and fails by name with any other count. The person's people row pairs on
// each side's refresh token and an epoch of one per recorded sign-in, and fails by name with another
// epoch or another column.
func TestMixedBuildPriorStateReadsNamedEventsDerivedCountsAndSignIns(t *testing.T) {
	t.Parallel()
	ids := famMiscIdentities{own: map[string]map[string]bool{"events": {"id": true}}, holds: map[string]map[string]string{"graph_nodes": {"source_event": "events"}}}
	builders := [2]identifierXactWindow{{Before: "1201:1201:", After: "1210:1210:"}, {Before: "951:951:", After: "960:960:"}}
	type rows = map[string][]famMiscTestRow
	snap := func(tables rows) identifierEffectSnapshot {
		out := map[string]famMiscTestTable{}
		for name, rs := range tables {
			out[name] = famMiscTestTable{pk: []string{"key"}, rows: rs}
		}
		return famMiscTestSnapshot(t, out)
	}
	judge := func(own, shared rows, writers *[2][]famMiscWriterWindow, sites ...string) *famMiscFakeJudgeT {
		var read []famMiscReadSite
		for _, table := range sites {
			read = append(read, famMiscTestSite(table, table+".go:1"))
		}
		c := famMiscTestCase(snap(own), snap(shared), read...)
		c.identities = ids
		c.writers = famMiscTestBWriters(c, "r01-test", builders)
		if writers != nil {
			c.writers = *writers
		}
		rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-test"}}
		famMiscJudgePriorState(fake, "r01-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return fake
	}
	passes := func(what string, fake *famMiscFakeJudgeT) {
		t.Helper()
		if fake.Failed() {
			t.Errorf("%s must not fail the case: %v", what, fake.errors)
		}
	}
	failsNaming := func(what string, fake *famMiscFakeJudgeT, named string) {
		t.Helper()
		if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") || !strings.Contains(fake.errors[0], named) {
			t.Errorf("%s must fail the case naming %q: errors=%v logs=%v", what, named, fake.errors, fake.logs)
			return
		}
		t.Logf("must-fail control %s: %s", what, fake.errors[0])
	}
	row := func(key, xmin string, cols map[string]any) famMiscTestRow {
		return famMiscTestRow{key: key, xmin: xmin, cols: cols}
	}
	on := func(table, key, side string) string {
		return table + "[sha256=" + sha256HexString(key)[:16] + "] on " + side
	}

	named := func(event int, eventType, xmin string) rows {
		return rows{
			"graph_nodes": {row("kind=session,id=S1", xmin, map[string]any{"kind": "session", "id": "S1", "source_event": 88 - 3*(event%2)})},
			"events":      {row(fmt.Sprintf("id=%d", 88-3*(event%2)), xmin, map[string]any{"id": 88 - 3*(event%2), "type": eventType})},
		}
	}
	passes("a graph row whose source_event names an event no read holds", judge(named(0, "session.registered", "1202"), named(1, "session.registered", "952"), nil, "graph_nodes"))
	failsNaming("an event a held row names that differs", judge(named(0, "session.registered", "1202"), named(1, "session.renamed", "952"), nil, "graph_nodes"),
		on("events", "id=88", "B-own")+" (b-seeds;")

	asks := func(opened, later, names int, xmin string) rows {
		return rows{"events": {
			row(fmt.Sprintf("id=%d", opened), xmin, map[string]any{"id": opened, "type": "ask.opened", "payload": map[string]any{"opened_event_id": opened}}),
			row(fmt.Sprintf("id=%d", later), xmin, map[string]any{"id": later, "type": "ask.resolved", "payload": map[string]any{"opened_event_id": names}}),
		}}
	}
	passes("a later event whose opened_event_id names its ask.opened event", judge(asks(80, 81, 80, "1202"), asks(88, 89, 88, "952"), nil, "events"))
	failsNaming("a later event whose opened_event_id names another event", judge(asks(80, 81, 70, "1202"), asks(88, 89, 88, "952"), nil, "events"),
		on("events", "id=81", "B-own")+" (b-seeds;")

	coverage := func(kind string, items int, xmin string, versions ...string) rows {
		var out []famMiscTestRow
		for i, v := range versions {
			out = append(out, row(fmt.Sprintf("id=V%d", i), v, map[string]any{"id": fmt.Sprintf("0195d1a0-3242-7000-8000-%012x", i), "markdown": "x"}))
		}
		return rows{"artifact_versions": out, "issues": out, "search_coverage_counts": {row("kind="+kind, xmin, map[string]any{"kind": kind, "model": "", "matched": false, "dead": false, "items": items})}}
	}
	passes("a document_version count that differs by the one artifact_versions row H wrote", judge(coverage("document_version", 2, "1300", "700", "1202"), coverage("document_version", 3, "800", "700", "952", "900"), nil, "search_coverage_counts"))
	failsNaming("a document_version count off by one more than the rows H wrote", judge(coverage("document_version", 2, "1300", "700", "1202"), coverage("document_version", 4, "800", "700", "952", "900"), nil, "search_coverage_counts"),
		on("search_coverage_counts", "kind=document_version", "B-shared")+" (unclassed;")
	failsNaming("a count of a kind no rule derives", judge(coverage("ask", 2, "1300", "700", "1202"), coverage("ask", 3, "800", "700", "952", "900"), nil, "search_coverage_counts"),
		on("search_coverage_counts", "kind=ask", "B-shared")+" (unclassed;")

	kept := func(count int) rows {
		return rows{
			"asks":            {row("id=A9", "900", map[string]any{"id": "0195d1a0-3242-7000-8000-0000000000a9"})},
			"backlink_counts": {row("target=A9", "800", map[string]any{"target_id": "0195d1a0-3242-7000-8000-0000000000a9", "target_kind": "ask", "count": count, "keys": []any{}, "deltas": []any{}})},
		}
	}
	passes("a kept count of an ask H wrote, with count 0", judge(rows{"asks": nil, "backlink_counts": nil}, kept(0), nil, "backlink_counts"))
	failsNaming("a kept count of an ask H wrote, with count 1", judge(rows{"asks": nil, "backlink_counts": nil}, kept(1), nil, "backlink_counts"), on("backlink_counts", "target=A9", "B-shared")+" (unclassed;")

	signIn := func(role string, from, to int) famMiscWriterWindow {
		return famMiscWriterWindow{build: role[:1], step: famMiscSignInStep + role, xacts: identifierXactWindow{Before: fmt.Sprintf("%d:%d:", from, from), After: fmt.Sprintf("%d:%d:", to, to)}}
	}
	signIns := [2][]famMiscWriterWindow{{signIn("B-own", 1101, 1110)}, {signIn("H-upgraded", 901, 905), signIn("B-on-1", 905, 910)}}
	people := func(token string, epoch int, kind, xmin string) rows {
		return rows{"people": {row("email="+idRefPersonEmail, xmin, map[string]any{"email": idRefPersonEmail, "refresh_token": token, "signin_epoch": epoch, "member_kind": kind})}}
	}
	passes("the person's row as each side's sign-ins wrote it", judge(people("v1:own", 1, "full", "1105"), people("v1:shared", 2, "full", "907"), &signIns, "people"))
	failsNaming("an epoch that is not one per recorded sign-in", judge(people("v1:own", 1, "full", "1105"), people("v1:shared", 3, "full", "907"), &signIns, "people"),
		on("people", "email="+idRefPersonEmail, "B-shared")+" (b-seeds; B set-up start of B-on-1; xmin 907;")
	failsNaming("another column of the person's row", judge(people("v1:own", 1, "full", "1105"), people("v1:shared", 2, "restricted", "907"), &signIns, "people"),
		on("people", "email="+idRefPersonEmail, "B-own")+" (b-seeds; B set-up start of B-own; xmin 1105;")
}

// TestMixedBuildPriorStatePairsFirstWritesAndHeldCounterparts holds the prior-state check to the
// rulings on rows one side holds alone. A B-own row B's builder wrote, whose B-shared row of the
// same table and key H's request of that entry wrote first, is h-writes where the two differ only
// in the event id H's write generated, and fails by name where another column differs too. A
// B-shared seed row whose key maps through the ask id the asks rows bind holds its B-own
// counterpart, which pairs where its value agrees and fails by name where it differs.
func TestMixedBuildPriorStatePairsFirstWritesAndHeldCounterparts(t *testing.T) {
	t.Parallel()
	ids := famMiscIdentities{own: map[string]map[string]bool{"events": {"id": true}}, holds: map[string]map[string]string{"graph_nodes": {"source_event": "events"}}}
	builders := [2]identifierXactWindow{{Before: "1201:1201:", After: "1210:1210:"}, {Before: "951:951:", After: "960:960:"}}
	type rows = map[string][]famMiscTestRow
	snap := func(tables rows) identifierEffectSnapshot {
		out := map[string]famMiscTestTable{}
		for name, rs := range tables {
			out[name] = famMiscTestTable{pk: []string{"id"}, rows: rs}
		}
		return famMiscTestSnapshot(t, out)
	}
	judge := func(own, shared rows, sites ...string) *famMiscFakeJudgeT {
		var read []famMiscReadSite
		for _, table := range sites {
			read = append(read, famMiscTestSite(table, table+".go:1"))
		}
		c := famMiscTestCase(snap(own), snap(shared), read...)
		c.identities, c.seeds = ids, builders
		c.writers = famMiscTestBWriters(c, "r01-test", builders)
		rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-test"}}
		famMiscJudgePriorState(fake, "r01-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return fake
	}
	passes := func(what string, fake *famMiscFakeJudgeT) {
		t.Helper()
		if fake.Failed() {
			t.Errorf("%s must not fail the case: %v", what, fake.errors)
		}
	}
	failsNaming := func(what string, fake *famMiscFakeJudgeT, named string) {
		t.Helper()
		if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") || !strings.Contains(fake.errors[0], named) {
			t.Errorf("%s must fail the case naming %q: errors=%v logs=%v", what, named, fake.errors, fake.logs)
			return
		}
		t.Logf("must-fail control %s: %s", what, fake.errors[0])
	}
	row := func(key, xmin string, cols map[string]any) famMiscTestRow {
		return famMiscTestRow{key: key, xmin: xmin, cols: cols}
	}
	on := func(table, key, side string) string {
		return table + "[sha256=" + sha256HexString(key)[:16] + "] on " + side
	}

	event := func(id int, project, xmin string) famMiscTestRow {
		return row(fmt.Sprintf(`{"id":%d}`, id), xmin, map[string]any{"id": id, "type": "ask.opened", "project": project})
	}
	session := func(sourceEvent int, name, xmin string) famMiscTestRow {
		return row(`{"id":"S1"}`, xmin, map[string]any{"id": "S1", "kind": "session", "name": name, "source_event": sourceEvent})
	}
	firstWrite := func(ownName string) *famMiscFakeJudgeT {
		own := rows{"events": {event(74, "PB", "1204")}, "graph_nodes": {session(74, ownName, "1205")}}
		shared := rows{"events": {event(75, "PH", "899"), event(78, "PB", "955")}, "graph_nodes": {session(75, "ada", "900")}}
		return judge(own, shared, "events", "graph_nodes")
	}
	passes("a session node H's request wrote first, differing in the event id H's write generated", firstWrite("ada"))
	failsNaming("the same pair with another column changed", firstWrite("bob"),
		on("graph_nodes", `{"id":"S1"}`, "B-own")+" (b-seeds; B builder of r01-test; xmin 1205;")

	const ownAsk, sharedAsk = "0195d1a0-3242-7000-8000-0000000000b1", "0195d1a0-3242-7000-8000-0000000000b2"
	text := func(ask, body, xmin string) famMiscTestRow {
		return row(`{"id":"`+ask+`","kind":"ask"}`, xmin, map[string]any{"id": ask, "kind": "ask", "body": body})
	}
	counterpart := func(ownBody string) *famMiscFakeJudgeT {
		own := rows{"asks": {row(`{"id":"`+ownAsk+`"}`, "1205", map[string]any{"id": ownAsk, "title": "q"})}, "search_text_versions": {text(ownAsk, ownBody, "1300")}}
		shared := rows{"asks": {row(`{"id":"`+sharedAsk+`"}`, "955", map[string]any{"id": sharedAsk, "title": "q"})}, "search_text_versions": {text(sharedAsk, "q", "956")}}
		return judge(own, shared, "asks")
	}
	passes("a seed row's counterpart its key maps to through the bound ask id", counterpart("q"))
	failsNaming("a mapped row that differs in value", counterpart("r"),
		on("search_text_versions", `{"id":"`+ownAsk+`","kind":"ask"}`, "B-own")+" (unclassed; no recorded writer; xmin 1300; held for mapped from B-shared's unpaired row)")
}

// TestFamMiscBlockIndexPassLeavesNoOwedRowToThePriorStates holds the block-index pass the
// mixed-build family runs before each B side's settle (oneBlockIndexPass) to the fact it ends on,
// on two migrated databases standing for B-own and B-shared. Without the pass, a refs_grammar_owed
// row one of them still owes is named with its count (famMiscBlockIndexOwed), and prior states read
// then differ by that row, which the prior-state check fails by name. Once the row is drained, as
// the pass drains it, nothing is owed and the two prior states agree. Owners owed their windows
// are counted at the window arm's batches, 20 documents and 180 comments, messages and asks a pass
// (famMiscBlockIndexDebt.passes), and a document holding no version with markdown, which the arm
// lists and cannot window, is left out of the debt and named apart, while one holding such a
// version stays owed.
func TestFamMiscBlockIndexPassLeavesNoOwedRowToThePriorStates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	open := func() *pgxpool.Pool {
		pool, err := pgxpool.New(ctx, storetest.Open(t).Pool.Config().ConnString())
		if err != nil {
			t.Fatalf("open a migrated database: %v", err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	pools := [2]*pgxpool.Pool{open(), open()}
	for side, pool := range pools {
		if owed, err := famMiscBlockIndexOwed(ctx, pool); err != nil || owed.String() != "" {
			t.Fatalf("a migrated %s database must owe the block index nothing: owed=%q err=%v", famMiscPriorSides[side], owed, err)
		}
	}
	judge := func() *famMiscFakeJudgeT {
		var snaps [2]identifierEffectSnapshot
		for side, pool := range pools {
			snap, err := captureSchemaRows(ctx, pool)
			if err != nil {
				t.Fatalf("read the %s prior state: %v", famMiscPriorSides[side], err)
			}
			snaps[side] = snap
		}
		c := famMiscTestCase(snaps[0], snaps[1], famMiscTestSite("refs_grammar_owed", "internal/dispatch/refs/refs.go:323"))
		c.writers = [2][]famMiscWriterWindow{}
		rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r07-test"}}
		famMiscJudgePriorState(fake, "r07-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return fake
	}
	document := uuid.NewString()
	if _, err := pools[1].Exec(ctx, `insert into refs_grammar_owed (kind, id) values ('comment', $1::uuid)`, document); err != nil {
		t.Fatalf("owe a grammar row on B-shared: %v", err)
	}
	if owed, err := famMiscBlockIndexOwed(ctx, pools[1]); err != nil || owed.String() != "refs_grammar_owed rows: 1" {
		t.Fatalf("a grammar row owed must be named with its count: owed=%q err=%v", owed, err)
	}
	if fake := judge(); !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") || !strings.Contains(fake.errors[0], "refs_grammar_owed[sha256=") || !strings.Contains(fake.errors[0], "] on B-shared (") {
		t.Errorf("prior states read while B-shared owes a grammar row must fail the case naming refs_grammar_owed on B-shared: errors=%v logs=%v", fake.errors, fake.logs)
	} else {
		t.Logf("must-fail control prior states read with no pass while the block index owes: %s", fake.errors[0])
	}
	if _, err := pools[1].Exec(ctx, `delete from refs_grammar_owed where kind = 'comment' and id = $1::uuid`, document); err != nil {
		t.Fatalf("drain the grammar row on B-shared: %v", err)
	}
	if owed, err := famMiscBlockIndexOwed(ctx, pools[1]); err != nil || owed.String() != "" {
		t.Fatalf("a drained database must owe the block index nothing: owed=%q err=%v", owed, err)
	}
	if fake := judge(); fake.Failed() {
		t.Errorf("prior states read once nothing is owed must agree: %v", fake.errors)
	}

	// The window arm windows 20 documents a pass and the comments, messages and asks at least 180,
	// and lists the documents it cannot window, those holding no version with markdown, in among
	// them. Each owed row is written with the foreign keys off, as a document or an ask no route
	// wrote.
	owe := func(what, statement string, args ...any) {
		t.Helper()
		tx, err := pools[1].Begin(ctx)
		if err != nil {
			t.Fatalf("open a transaction on B-shared: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			t.Fatalf("hold B-shared's foreign keys off: %v", err)
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("owe %s on B-shared: %v", what, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s: %v", what, err)
		}
	}
	oweDocuments := func(n int) {
		t.Helper()
		owe("documents' windows", `with owed as (
				insert into document_block_versions (artifact_id, version, windows_owed_at)
				select gen_random_uuid(), 1, now() from generate_series(1, $1) returning artifact_id)
			insert into artifact_versions (artifact_id, number, markdown)
			select artifact_id, 1, '# Owed' from owed`, n)
	}
	oweDocuments(1)
	owed, err := famMiscBlockIndexOwed(ctx, pools[1])
	if err != nil || owed.String() != "documents owed their windows: 1" || len(owed.unwindowable) != 0 || owed.passes() != 3 {
		t.Fatalf("a document with a version holding markdown owed its windows must be named and bound to 3 passes: owed=%q unwindowable=%v passes=%d err=%v", owed, owed.unwindowable, owed.passes(), err)
	}
	unwindowable := uuid.NewString()
	owe("a document's windows with no version", `insert into document_block_versions (artifact_id, version, windows_owed_at) values ($1::uuid, 1, now())`, unwindowable)
	owed, err = famMiscBlockIndexOwed(ctx, pools[1])
	if err != nil || owed.String() != "documents owed their windows: 1" || !slices.Equal(owed.unwindowable, []string{unwindowable}) {
		t.Fatalf("a document holding no version with markdown must be left out of the debt and named apart, and one holding such a version still owed: owed=%q unwindowable=%v err=%v", owed, owed.unwindowable, err)
	}
	t.Logf("must-fail control a document the window arm cannot window, left out and named: %v; the other still owed: %s", owed.unwindowable, owed)
	oweDocuments(20)
	owe("asks' windows", `insert into ask_block_state (ask_id, revision, next_block, body_sha256, windows_owed_at)
		select gen_random_uuid(), 1, 1, 'owed', now() from generate_series(1, 181)`)
	owed, err = famMiscBlockIndexOwed(ctx, pools[1])
	if err != nil || owed.String() != "documents owed their windows: 21; comments, messages and asks owed their windows: 181" || owed.passes() != 6 {
		t.Fatalf("22 documents listed for their windows, 21 of them owed, and 181 asks owed theirs must be bound to 2 passes of 20 documents, 2 of 180 asks and 2 more: owed=%q passes=%d err=%v", owed, owed.passes(), err)
	}
	t.Logf("must-fail control a windows debt counted at the window arm's batches: %s, bound %d passes", owed, owed.passes())
}

// TestFamMiscHeldOutNamesAProcessNotStopped holds the checks that keep H's process out of the
// block-index pass on the shared database and running after it to a real process. One that runs is
// named not held out (famMiscHeldOut, which oneBlockIndexPass reads before the lease is given back
// and once it is taken again), so a pass it could have taken fails the case by name; stopped with
// SIGSTOP it is held out, and then named left stopped (famMiscRunningAgain, which the pass reads
// after its SIGCONT and the next H step reads before it starts), so a process left stopped fails
// the case by name; continued with SIGCONT it runs again.
func TestFamMiscHeldOutNamesAProcessNotStopped(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start a process: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGCONT)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	procs := map[string]int{"H-upgraded": cmd.Process.Pid}
	err := famMiscHeldOut(procs)
	if want := fmt.Sprintf("not held out of the block-index pass: H-upgraded (pid %d, state ", cmd.Process.Pid); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("a running process must be named not held out (%q): %v", want, err)
	}
	t.Logf("must-fail control a process left running beside the pass: %v", err)
	if err := famMiscRunningAgain(procs); err != nil {
		t.Fatalf("a running process must not be named left stopped: %v", err)
	}
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatalf("stop the process: %v", err)
	}
	r4PreparedPoll(t, "the stopped process held out", 10*time.Second, func() (string, bool) {
		if err := famMiscHeldOut(procs); err != nil {
			return err.Error(), false
		}
		return "held out", true
	})
	err = famMiscRunningAgain(procs)
	if want := fmt.Sprintf("left stopped after the block-index pass: H-upgraded (pid %d, state T)", cmd.Process.Pid); err == nil || err.Error() != want {
		t.Fatalf("a stopped process must be named left stopped (%q): %v", want, err)
	}
	t.Logf("must-fail control a process left stopped before its next step: %v", err)
	if err := cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatalf("continue the process: %v", err)
	}
	r4PreparedPoll(t, "the continued process running again", 10*time.Second, func() (string, bool) {
		if err := famMiscRunningAgain(procs); err != nil {
			return err.Error(), false
		}
		return "running", true
	})
}

// TestFamMiscRestingRefusalNamesASessionInATransaction holds the stop of H's process before a
// block-index pass to its database sessions at rest (famMiscRestingRefusal), with this test's
// process standing for H on a real database. While a session of the process holds the coverage
// counts' transaction lock, which B's fold takes, in an open transaction, the process is named not
// at rest with that session's backend, state and statement, so oneBlockIndexPass continues it and
// stops it again rather than run the pass and its closing wait behind that lock; once the
// transaction commits, the same session is found idle and the process is at rest.
func TestFamMiscRestingRefusalNamesASessionInATransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := storetest.Open(t).Pool.Config().ConnString()
	open := func() *pgxpool.Pool {
		pool, err := pgxpool.New(ctx, url)
		if err != nil {
			t.Fatalf("open a migrated database: %v", err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	reader, standIn := open(), open()
	procs := map[string]int{"H-upgraded": os.Getpid()}
	tx, err := standIn.Begin(ctx)
	if err != nil {
		t.Fatalf("open the stand-in's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var backend int32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatalf("read the stand-in's backend: %v", err)
	}
	const lock = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`
	if _, err := tx.Exec(ctx, lock); err != nil {
		t.Fatalf("take the coverage counts' lock: %v", err)
	}
	_, err = famMiscRestingRefusal(ctx, reader, procs)
	if want := fmt.Sprintf(`H-upgraded (backend pid %d, state "idle in transaction"): %s`, backend, lock); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("a session holding the coverage counts' lock in a transaction must be named not at rest (%q): %v", want, err)
	}
	t.Logf("must-fail control a process stopped inside a transaction: %v", err)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the stand-in's transaction: %v", err)
	}
	backends, err := famMiscRestingRefusal(ctx, reader, procs)
	if err != nil || backends["H-upgraded"] == 0 {
		t.Fatalf("a process whose sessions are idle must be at rest, its idle session found: backends=%v err=%v", backends, err)
	}
}

// TestFamMiscStopRefusesARequestInFlight holds the block-index pass's stop of H's process to the
// requests the harness sends a stack (identifierRoleStack.countRequests): while a request sent on
// the stack's client has not ended, famMiscRequestsInFlight names the stack with its count, so no
// stop is attempted and the case fails by name; once the answer's body is closed it names none.
func TestFamMiscStopRefusesARequestInFlight(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	// Cleanups run last registered first, so a check that fails before the handler is released
	// releases it ahead of server.Close, which waits for the handler to return.
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	stack := &identifierRoleStack{Role: "H-upgraded"}
	client := &http.Client{}
	stack.countRequests(client)
	inFlight := map[string]*atomic.Int64{stack.Role: stack.inFlight}
	if err := famMiscRequestsInFlight(inFlight); err != nil {
		t.Fatalf("a stack with no request sent must have none in flight: %v", err)
	}
	ended := make(chan error, 1)
	go func() {
		resp, err := client.Get(server.URL)
		if err == nil {
			err = resp.Body.Close()
		}
		ended <- err
	}()
	r4PreparedPoll(t, "the request counted in flight", 10*time.Second, func() (string, bool) {
		return fmt.Sprint(stack.inFlight.Load()), stack.inFlight.Load() == 1
	})
	err := famMiscRequestsInFlight(inFlight)
	if want := "requests in flight, so no process is stopped for the block-index pass: H-upgraded: 1"; err == nil || err.Error() != want {
		t.Fatalf("a request in flight must be named (%q): %v", want, err)
	}
	t.Logf("must-fail control a stop attempted while a request is in flight: %v", err)
	unblock()
	if err := <-ended; err != nil {
		t.Fatalf("the request: %v", err)
	}
	if err := famMiscRequestsInFlight(inFlight); err != nil {
		t.Fatalf("a request whose answer's body is closed must not be in flight: %v", err)
	}
}

// TestMixedBuildPriorStatePairsFirstWritesBySequence holds ruling (1)'s first write on a table keyed
// only by its own sequence, graph_tuples.seq, which each database draws for itself: a B-own tuple of
// B's builder pairs as h-writes with the one B-shared tuple of H's window that matches it with the
// sequence masked, differing in the event id H's write generated, whatever the two sequences are. The
// same pair with another column changed fails by name, naming B-shared's nearest rows by their own
// sequence and the columns that differ, and two B-shared tuples that match fail as ambiguous by name.
func TestMixedBuildPriorStatePairsFirstWritesBySequence(t *testing.T) {
	t.Parallel()
	ids := famMiscIdentities{own: map[string]map[string]bool{"events": {"id": true}, "graph_tuples": {"seq": true}}, holds: map[string]map[string]string{"graph_tuples": {"source_event": "events"}}}
	builders := [2]identifierXactWindow{{Before: "1201:1201:", After: "1210:1210:"}, {Before: "951:951:", After: "960:960:"}}
	pks := map[string][]string{"events": {"id"}, "graph_tuples": {"seq"}}
	type rows = map[string][]famMiscTestRow
	judge := func(own, shared rows) *famMiscFakeJudgeT {
		snap := func(tables rows) identifierEffectSnapshot {
			out := map[string]famMiscTestTable{}
			for name, rs := range tables {
				out[name] = famMiscTestTable{pk: pks[name], rows: rs}
			}
			return famMiscTestSnapshot(t, out)
		}
		c := famMiscTestCase(snap(own), snap(shared), famMiscTestSite("events", "events.go:1"), famMiscTestSite("graph_tuples", "graph_tuples.go:1"))
		c.identities, c.seeds = ids, builders
		c.writers = famMiscTestBWriters(c, "r01-test", builders)
		rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-test"}}
		famMiscJudgePriorState(fake, "r01-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return fake
	}
	row := func(key, xmin string, cols map[string]any) famMiscTestRow {
		return famMiscTestRow{key: key, xmin: xmin, cols: cols}
	}
	event := func(id int, project, xmin string) famMiscTestRow {
		return row(fmt.Sprintf(`{"id":%d}`, id), xmin, map[string]any{"id": id, "type": "ask.opened", "project": project})
	}
	tuple := func(seq, sourceEvent int, to, xmin string) famMiscTestRow {
		return row(fmt.Sprintf(`{"seq":%d}`, seq), xmin, map[string]any{"seq": seq, "from_id": "S1", "kind": "state", "to_id": to, "source_event": sourceEvent})
	}
	own := func(to string) rows {
		return rows{"events": {event(74, "PB", "1204")}, "graph_tuples": {tuple(1202, 74, to, "1205")}}
	}
	shared := func(tuples ...famMiscTestRow) rows {
		return rows{"events": {event(75, "PH", "899"), event(78, "PB", "955")}, "graph_tuples": tuples}
	}
	on := `graph_tuples[sha256=` + sha256HexString(`{"seq":1202}`)[:16] + `] on B-own (b-seeds; B builder of r01-test; `

	if fake := judge(own("live"), shared(tuple(1144, 75, "live", "900"))); fake.Failed() {
		t.Errorf("a tuple H's request wrote first, drawn another sequence on each database, must pair as h-writes: %v", fake.errors)
	}
	for _, c := range []struct {
		what  string
		own   rows
		other rows
		named string
	}{
		{"the same pair with another column changed", own("dead"), shared(tuple(1144, 75, "live", "900")),
			on + "B-shared's nearest rows with seq masked: seq 1144 differing in source_event, to_id; xmin 1205;"},
		{"two B-shared tuples that match it", own("live"), shared(tuple(1144, 75, "live", "900"), tuple(1146, 75, "live", "901")),
			on + "the copy of a row H wrote first, ambiguous: 2 B-shared rows match it with seq masked; xmin 1205;"},
	} {
		fake := judge(c.own, c.other)
		if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") || !strings.Contains(fake.errors[0], c.named) {
			t.Errorf("%s must fail the case naming %q: errors=%v logs=%v", c.what, c.named, fake.errors, fake.logs)
			continue
		}
		t.Logf("must-fail control %s: %s", c.what, fake.errors[0])
	}
}

// TestMixedBuildPriorStateClassesBlockIndexPassRows holds the prior-state check to the class of
// the rows B's block-index pass writes on B-shared: a document_block_versions row written in B's
// pass window whose artifact is a B-shared row of H's window is h-writes, named so, and the same
// row whose artifact B's builder wrote, or with no artifact row at all, fails by name. A row in no
// recorded window names the recorded writers it committed between (famMiscBetweenWriters).
func TestMixedBuildPriorStateClassesBlockIndexPassRows(t *testing.T) {
	t.Parallel()
	builders := [2]identifierXactWindow{{Before: "1201:1201:", After: "1210:1210:"}, {Before: "951:951:", After: "960:960:"}}
	pass := famMiscWriterWindow{build: "B", entry: "r01-test", step: famMiscBlockIndexPassStep, xacts: identifierXactWindow{Before: "970:970:", After: "975:975:"}}
	type rows = map[string][]famMiscTestRow
	judge := func(shared rows) *famMiscFakeJudgeT {
		snap := func(tables rows) identifierEffectSnapshot {
			out := map[string]famMiscTestTable{}
			for name, rs := range tables {
				out[name] = famMiscTestTable{pk: []string{"id"}, rows: rs}
			}
			return famMiscTestSnapshot(t, out)
		}
		c := famMiscTestCase(snap(rows{"document_block_versions": nil, "artifacts": nil}), snap(shared), famMiscTestSite("document_block_versions", "block_index.go:1"))
		c.writers = famMiscTestBWriters(c, "r01-test", builders)
		c.writers[1] = append([]famMiscWriterWindow{pass}, c.writers[1]...)
		rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-test"}}
		famMiscJudgePriorState(fake, "r01-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return fake
	}
	const indexKey = `{"artifact_id":"A1"}`
	index := famMiscTestRow{key: indexKey, xmin: "972", cols: map[string]any{"artifact_id": "A1", "version": 1}}
	artifact := func(xmin string) famMiscTestRow {
		return famMiscTestRow{key: `{"id":"A1"}`, xmin: xmin, cols: map[string]any{"id": "A1"}}
	}
	if fake := judge(rows{"document_block_versions": {index}, "artifacts": {artifact("900")}}); fake.Failed() || len(fake.logs) != 1 || !strings.Contains(fake.logs[0], "B's block-index pass over a row H wrote") {
		t.Errorf("a pass row over an artifact H's request wrote must be left out as h-writes, named: errors=%v logs=%v", fake.errors, fake.logs)
	}
	named := "document_block_versions[sha256=" + sha256HexString(indexKey)[:16] + "] on B-shared (b-seeds; B block-index pass of r01-test; xmin 972;"
	for _, c := range []struct {
		what   string
		shared rows
	}{
		{"a pass row over an artifact B's builder wrote", rows{"document_block_versions": {index}, "artifacts": {artifact("955")}}},
		{"a pass row with no artifact row", rows{"document_block_versions": {index}, "artifacts": nil}},
	} {
		fake := judge(c.shared)
		if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") || !strings.Contains(fake.errors[0], named) {
			t.Errorf("%s must fail the case naming %q: errors=%v logs=%v", c.what, named, fake.errors, fake.logs)
			continue
		}
		t.Logf("must-fail control %s: %s", c.what, fake.errors[0])
	}

	writers := []famMiscWriterWindow{
		{build: "B", entry: "r01-test", step: "builder", xacts: identifierXactWindow{Before: "851:851:", After: "860:860:"}},
		{build: "H", entry: "r01-test", step: "request", xacts: identifierXactWindow{Before: "950:950:", After: "960:960:"}},
	}
	for xmin, want := range map[string]string{
		"905":  "committed after B builder of r01-test and before H request of r01-test",
		"800":  "committed after none recorded and before B builder of r01-test",
		"1000": "committed after H request of r01-test and before none recorded",
	} {
		if got := famMiscBetweenWriters(xmin, writers); got != want {
			t.Errorf("an xmin %s in no recorded window must name %q, got %q", xmin, want, got)
		}
	}
}

// TestFamMiscCountsDeriveFromBsPassWindowsOverHsItems holds the count-state binding to the class of
// B's block-index pass windows (famMiscPassOverH): an embeddings window B's pass wrote on B-shared
// over an artifact, a comment, a message or an ask H wrote is H's, since B's pass writes it over
// what H wrote, so it moves its kind's count as an H write and binds to no B-own row unnamed; the
// same window over an artifact B's builder wrote is B's, and fails naming it as a state row that
// binds to no row of B-own.
func TestFamMiscCountsDeriveFromBsPassWindowsOverHsItems(t *testing.T) {
	t.Parallel()
	builders := [2]identifierXactWindow{{Before: "1201:1201:", After: "1210:1210:"}, {Before: "951:951:", After: "960:960:"}}
	pass := famMiscWriterWindow{build: "B", entry: "r01-test", step: famMiscBlockIndexPassStep, xacts: identifierXactWindow{Before: "970:970:", After: "975:975:"}}
	judge := func(kind, owner, window string, ownerRow famMiscTestRow) *famMiscFakeJudgeT {
		count := func(side int) famMiscTestRow {
			return famMiscTestRow{key: "kind=" + kind + ",model=,matched=false,dead=false", xmin: []string{"1300", "990"}[side],
				cols: map[string]any{"kind": kind, "model": "", "matched": false, "dead": false, "items": side}}
		}
		windowRow := famMiscTestRow{key: fmt.Sprintf(`{"id":%q,"kind":%q}`, window, kind), xmin: "972", cols: map[string]any{"kind": kind, "id": window,
			"text_snapshot": "a block", "content_hash": "h1", "embedded_hash": nil, "embedding": nil, "model": nil, "dead": false, "attempt_count": 0}}
		snap := func(side int, rows map[string][]famMiscTestRow) identifierEffectSnapshot {
			tables := map[string]famMiscTestTable{"search_coverage_counts": {pk: []string{"key"}, rows: []famMiscTestRow{count(side)}}}
			for name, rs := range rows {
				tables[name] = famMiscTestTable{pk: []string{"key"}, rows: rs}
			}
			return famMiscTestSnapshot(t, tables)
		}
		c := famMiscTestCase(snap(0, map[string][]famMiscTestRow{"embeddings": nil, owner: nil}),
			snap(1, map[string][]famMiscTestRow{"embeddings": {windowRow}, owner: {ownerRow}}), famMiscTestSite("search_coverage_counts", "counts.go:1"))
		c.writers = famMiscTestBWriters(c, "r01-test", builders)
		c.writers[1] = append([]famMiscWriterWindow{pass}, c.writers[1]...)
		c.seeds = builders
		rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-test"}}
		famMiscJudgePriorState(fake, "r01-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return fake
	}
	item := func(id, xmin string) famMiscTestRow {
		return famMiscTestRow{key: fmt.Sprintf(`{"id":%q}`, id), xmin: xmin, cols: map[string]any{"id": id}}
	}
	for _, c := range []struct{ kind, owner, window, id string }{
		{"document_block", "artifacts", "A1#b1", "A1"},
		{"comment_block", "comments", "comment/C1#b1", "C1"},
		{"message_block", "messages", "message/M1#b1", "M1"},
		{"ask_part", "asks", "ask/Q1#p1", "Q1"},
	} {
		if fake := judge(c.kind, c.owner, c.window, item(c.id, "900")); fake.Failed() {
			t.Errorf("a %s window B's pass wrote over a row H wrote must count as H's write: errors=%v", c.kind, fake.errors)
		}
	}
	fake := judge("document_block", "artifacts", "A1#b1", item("A1", "955"))
	named := fmt.Sprintf(`embeddings[sha256=%s] on B-shared (`, sha256HexString(`{"id":"A1#b1","kind":"document_block"}`)[:16])
	if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], named) || !strings.Contains(fake.errors[0], "binds to no row of B-own") {
		t.Fatalf("a window B's pass wrote over a row B's builder wrote must fail naming it: errors=%v", fake.errors)
	}
	t.Logf("must-fail control a pass window over B's own row: %s", fake.errors[0])
}

// TestFamMiscCoverageInputsReadByTheirParts holds the prior-state image of a
// search_coverage_issues.inputs value (famMiscCoverageInputs): the inputs B's builder writes for one
// issue on each database, which differ in the issue's moment and in each xmin they name, its
// embeddings row's and its spec version's, read alike, while inputs that differ in the issue's
// content hash, its title, whether it has an embeddings row or whether it has a spec version do
// not, and a value of another shape is kept whole.
func TestFamMiscCoverageInputsReadByTheirParts(t *testing.T) {
	t.Parallel()
	image := func(inputs string) string {
		raw, err := json.Marshal(inputs)
		if err != nil {
			t.Fatal(err)
		}
		sig, _ := json.Marshal(famMiscPriorImage(famMiscPriorValue("search_coverage_issues", "inputs", raw, famMiscIdentities{}), 0, newIdentifierIDBinder()))
		return string(sig)
	}
	own := "1766392200.123456:FMXB-1:8288:-:-:h1:Seeded issue: one"
	if shared := "1766392260.654321:FMXB-1:7924:-:-:h1:Seeded issue: one"; image(own) != image(shared) {
		t.Errorf("inputs that differ in the issue's moment and its embeddings row's xmin must read alike: %s, %s", image(own), image(shared))
	}
	const spec = "5f0c2a8e-6b1d-4c3e-9a7f-0d2b4e6f8a1c"
	specOwn := "1766392200.123456:FMXB-1:8288:" + spec + ":8301:h1:Seeded issue: one"
	if specShared := "1766392260.654321:FMXB-1:7924:" + spec + ":7930:h1:Seeded issue: one"; image(specOwn) != image(specShared) {
		t.Errorf("inputs that differ in their spec version's xmin must read alike: %s, %s", image(specOwn), image(specShared))
	}
	for _, other := range []string{
		"1766392200.123456:FMXB-1:8288:-:-:h2:Seeded issue: one",
		"1766392200.123456:FMXB-1:8288:-:-:h1:Seeded issue: two",
		"1766392200.123456:-:-:-:-:-:Seeded issue: one",
		specOwn,
	} {
		if image(own) == image(other) {
			t.Errorf("inputs %q must read apart from %q", other, own)
		}
	}
	if whole := image("no parts here"); whole != `"no parts here"` {
		t.Errorf("a value of another shape must be kept whole: %s", whole)
	}
}

// TestFamMiscLateContinuationNamesItsStepAndWriter holds a step's window to the work it started
// (awaitContinuations): a term-statistics refresh H's builder started, which committed after the
// builder's window closed without the wait, is unclassed and fails the case naming the refresh
// and the builder; the same row inside the window closed after the wait is H's builder's, left out
// as h-writes. A row of a table no continuation writes, in no window, is named by no continuation.
func TestFamMiscLateContinuationNamesItsStepAndWriter(t *testing.T) {
	t.Parallel()
	refresh := famMiscPriorDiff{table: "search_term_stats", key: `{"lexeme":"alpha","project_key":"AR1"}`, xmin: "962", side: 1, reasons: []string{"read terms.go:1"}}
	window := func(after string) [2][]famMiscWriterWindow {
		return [2][]famMiscWriterWindow{nil, {
			{build: "H", entry: "r01-test", step: "builder", xacts: identifierXactWindow{Before: "950:950:", After: after}},
			{build: "H", entry: "r01-test", step: "request", xacts: identifierXactWindow{Before: "970:970:", After: "980:980:"}},
		}}
	}
	rec := famMiscPriorRecord("r01-test", []famMiscPriorDiff{refresh}, nil, "900:900:", window("960:960:"))
	want := "a continuation that landed after its window closed: the term-statistics refresh, of H builder of r01-test"
	if rec.Class != famMiscPriorUnclassed || len(rec.Rows) != 1 || rec.Rows[0].Writer != want {
		t.Errorf("a refresh that committed after the builder's window closed must be unclassed, named %q: %+v", want, rec)
	} else {
		t.Logf("must-fail control a continuation that landed after its window closed: %+v", rec.Rows[0])
	}
	rec = famMiscPriorRecord("r01-test", []famMiscPriorDiff{refresh}, nil, "900:900:", window("965:965:"))
	if rec.Class != famMiscPriorHWrites || len(rec.Rows) != 1 || rec.Rows[0].Writer != "H builder of r01-test" {
		t.Errorf("a refresh inside the window closed after the wait must be h-writes of H's builder: %+v", rec)
	}
	other := famMiscPriorDiff{table: "issues", key: "key=FMXB-9", xmin: "962", side: 1, reasons: []string{"read issues.go:1"}}
	if rec := famMiscPriorRecord("r01-test", []famMiscPriorDiff{other}, nil, "900:900:", window("960:960:")); rec.Class != famMiscPriorUnclassed || len(rec.Rows) != 1 || rec.Rows[0].Writer != "" {
		t.Errorf("a row of a table no continuation writes must be named by none: %+v", rec)
	}
}

// TestFamMiscTermStatsOwedFollowsTheCheckReasons holds the term-statistics wait to the reason each
// related check records (identifierRelatedCheckStarts): on a project with no totals row as the step
// began, one the step created among them, a check that reached the refresh's start is waited for
// and one that returned before it adds no wait; a project that held its totals row adds none; a
// search_failed check that recorded its pick's terms started its refresh, and one that recorded
// none does not show it, nor does a timeout or cancelled check, terms or not, since only
// search_failed is split by the site it records; such a check of the writer's own fails the step by
// name, and an earlier case's is deferred, neither waited for nor failed (identifierChecksOwed); a
// reason no class names fails by name; and a failure line ends the wait of its own project only
// where it was logged since the check began (identifierTermStatsFailedSince).
func TestFamMiscTermStatsOwedFollowsTheCheckReasons(t *testing.T) {
	t.Parallel()
	totals := map[string]bool{"R": true}
	check := func(project, reason string) identifierRelatedCheck {
		return identifierRelatedCheck{project: project, reason: reason}
	}
	for _, reason := range []string{"", "keywords_only_requested", "no_embedder", "meaning_failed", "meaning_timeout", "embed_failed"} {
		if owed, err := identifierTermStatsOwed(totals, []identifierRelatedCheck{check("Q", reason), check("R", reason)}); err != nil || !slices.Equal(owed, []string{"Q"}) {
			t.Errorf("a check with reason %q reached the refresh's start, so its project without totals must be waited for and no other: owed=%v err=%v", reason, owed, err)
		}
	}
	for _, reason := range []string{"blank_text", "project_unresolved", "too_many_blocks", "already_exists"} {
		if owed, err := identifierTermStatsOwed(totals, []identifierRelatedCheck{check("Q", reason)}); err != nil || len(owed) != 0 {
			t.Errorf("a check with reason %q returned before the refresh's start, so it must add no wait: owed=%v err=%v", reason, owed, err)
		}
	}
	unclear := []identifierRelatedCheck{check("Q", "search_failed"), check("Q", "timeout"), check("Q", "cancelled"), {project: "Q", reason: "timeout", picked: true}}
	for _, c := range unclear {
		_, err := identifierTermStatsOwed(totals, []identifierRelatedCheck{check("P", ""), c})
		if err == nil || !strings.Contains(err.Error(), "project Q whose record (reason "+c.reason+") does not show whether it started a term-statistics refresh") {
			t.Errorf("an own check with reason %q (terms recorded: %t) on a project without totals must fail the step by name: %v", c.reason, c.picked, err)
			continue
		}
		t.Logf("must-fail control an own check with reason %s (terms recorded: %t): %v", c.reason, c.picked, err)
		if owed, deferred, err := identifierChecksOwed([]identifierRelatedCheck{c}, false); err != nil || len(owed) != 0 || len(deferred) != 1 {
			t.Errorf("an earlier case's check with reason %q must be deferred, neither waited for nor failed by name: owed=%v deferred=%v err=%v", c.reason, owed, deferred, err)
		}
		c.project = "R"
		if owed, err := identifierTermStatsOwed(totals, []identifierRelatedCheck{c}); err != nil || len(owed) != 0 {
			t.Errorf("a check with reason %q on a project that held its totals starts no refresh: owed=%v err=%v", c.reason, owed, err)
		}
	}
	picked := identifierRelatedCheck{project: "Q", reason: "search_failed", picked: true}
	if owed, err := identifierTermStatsOwed(totals, []identifierRelatedCheck{picked}); err != nil || !slices.Equal(owed, []string{"Q"}) {
		t.Errorf("a search_failed check that recorded its pick's terms started its refresh, so its project must be waited for: owed=%v err=%v", owed, err)
	}
	if _, err := identifierTermStatsOwed(totals, []identifierRelatedCheck{check("Q", "a_reason_no_build_writes")}); err == nil || !strings.Contains(err.Error(), "which no class of the term-statistics wait names") {
		t.Errorf("a reason no class names must fail the step by name: %v", err)
	}
	at := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	output := `time=2026-12-22T00:00:00Z level=WARN msg="dispatch: refresh the search term statistics of a project the related-item check found without them" project=Q error="boom"` + "\n"
	if !identifierTermStatsFailedSince(output, "Q", at) || identifierTermStatsFailedSince(output, "P", at) {
		t.Errorf("the refresh's failure line must end the wait of its own project alone")
	}
	if identifierTermStatsFailedSince(output, "Q", at.Add(time.Millisecond)) {
		t.Errorf("a failure line logged before the check began is an earlier refresh's and must not end the wait")
	}
}

// TestFamMiscUnsettledDocUpdatesNamesARowNoSettlementWrote holds a continuation wait's doc_updates
// rows to the live-edit settlement: a row of a document marked pending while the wait read is the
// settlement's, and one of a document never pending is named.
func TestFamMiscUnsettledDocUpdatesNamesARowNoSettlementWrote(t *testing.T) {
	t.Parallel()
	rows := []famMiscDocUpdate{{artifact: "A", xmin: "961", version: 2}, {artifact: "B", xmin: "962", version: 5}}
	if got := famMiscUnsettledDocUpdates(rows, map[string]bool{"A": true, "B": true}); len(got) != 0 {
		t.Errorf("rows of documents pending while the wait read are the settlement's: %+v", got)
	}
	got := famMiscUnsettledDocUpdates(rows, map[string]bool{"A": true})
	if len(got) != 1 || got[0].artifact != "B" {
		t.Errorf("a row of a document never pending must be named: %+v", got)
		return
	}
	t.Logf("must-fail control a doc_updates row no settlement wrote: %+v", got[0])
}

// famMiscTestClosedBuilders is B's builder of r01-test on each side, B-own then B-shared, each
// window closed after the builder's background work (xacts) past the transactions it ran until it
// returned (own).
var famMiscTestClosedBuilders = [2]famMiscWriterWindow{
	{build: "B", entry: "r01-test", step: "builder", xacts: identifierXactWindow{Before: "1201:1201:", After: "1310:1310:"}, own: identifierXactWindow{Before: "1201:1201:", After: "1210:1210:"}},
	{build: "B", entry: "r01-test", step: "builder", xacts: identifierXactWindow{Before: "951:951:", After: "1000:1000:"}, own: identifierXactWindow{Before: "951:951:", After: "960:960:"}},
}

// famMiscJudgeClosedBuilders judges r01-test's prior state of own and shared, with B's builders'
// windows closed after their background work (famMiscTestClosedBuilders) ahead of H's on B-shared,
// and seeds as each builder's seed on its side.
func famMiscJudgeClosedBuilders(t *testing.T, own, shared identifierEffectSnapshot, seeds [2]identifierXactWindow, sites ...famMiscReadSite) *famMiscFakeJudgeT {
	t.Helper()
	c := famMiscTestCase(own, shared, sites...)
	c.writers = [2][]famMiscWriterWindow{{famMiscTestClosedBuilders[0]}, append([]famMiscWriterWindow{famMiscTestClosedBuilders[1]}, c.writers[1]...)}
	c.seeds = seeds
	rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
	fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-test"}}
	famMiscJudgePriorState(fake, "r01-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
	fake.end()
	return fake
}

// TestFamMiscBuilderContinuationRowsCompareUnderTheClassRules holds a row a builder's background
// work commits inside its closed window, which is no seed of the builder's, to the class and
// derived-count rules on a route that reads none of its table: the coverage fold's count, written
// after the builder returned, that differs by exactly the rows H wrote is left out as the derived
// count, and one that differs by more fails the case naming it as the builder's write; an issues
// row, of a table no derived rule names, that differs at all fails it too, and one alike passes.
func TestFamMiscBuilderContinuationRowsCompareUnderTheClassRules(t *testing.T) {
	t.Parallel()
	coverage := func(items int, xmin string, versions ...string) identifierEffectSnapshot {
		var out []famMiscTestRow
		for i, v := range versions {
			out = append(out, famMiscTestRow{key: fmt.Sprintf("id=V%d", i), xmin: v, cols: map[string]any{"id": fmt.Sprintf("0195d1a0-3242-7000-8000-%012x", i), "markdown": "x"}})
		}
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{
			"artifact_versions":      {pk: []string{"key"}, rows: out},
			"search_coverage_counts": {pk: []string{"key"}, rows: []famMiscTestRow{{key: "kind=document_version", xmin: xmin, cols: map[string]any{"kind": "document_version", "model": "", "matched": false, "dead": false, "items": items}}}},
		})
	}
	seeds := [2]identifierXactWindow{famMiscTestClosedBuilders[0].own, famMiscTestClosedBuilders[1].own}
	elsewhere := famMiscTestSite("projects", "projects.go:1")
	if fake := famMiscJudgeClosedBuilders(t, coverage(2, "1300", "700", "1202"), coverage(3, "990", "700", "952", "900"), seeds, elsewhere); fake.Failed() {
		t.Errorf("a fold's count that differs by exactly the row H wrote must be left out as the derived count: %v", fake.errors)
	}
	fake := famMiscJudgeClosedBuilders(t, coverage(2, "1300", "700", "1202"), coverage(4, "990", "700", "952", "900"), seeds, elsewhere)
	named := "search_coverage_counts[sha256=" + sha256HexString("kind=document_version")[:16] + "] on B-shared (b-seeds; B builder of r01-test; xmin 990; held for continuation of B builder of r01-test)"
	if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") || !strings.Contains(fake.errors[0], named) {
		t.Errorf("a fold's count no route reads that differs by more than the rows H wrote must fail the case naming %q: errors=%v logs=%v", named, fake.errors, fake.logs)
		return
	}
	t.Logf("must-fail control a continuation row on a table no route reads, beyond the derived count: %s", fake.errors[0])
	issue := func(xmin, title string) identifierEffectSnapshot {
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{"issues": {pk: []string{"key"}, rows: []famMiscTestRow{{key: "key=FMXB-1", xmin: xmin, cols: map[string]any{"key": "FMXB-1", "title": title}}}}})
	}
	if fake := famMiscJudgeClosedBuilders(t, issue("1300", "t"), issue("990", "t"), seeds, elsewhere); fake.Failed() {
		t.Errorf("a continuation row alike on both sides must pass: %v", fake.errors)
	}
	fake = famMiscJudgeClosedBuilders(t, issue("1300", "t"), issue("990", "u"), seeds, elsewhere)
	named = "issues[sha256=" + sha256HexString("key=FMXB-1")[:16] + "] on B-own (b-seeds; B builder of r01-test; xmin 1300; held for continuation of B builder of r01-test)"
	if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") || !strings.Contains(fake.errors[0], named) {
		t.Errorf("a continuation row of a table no derived rule names that differs must fail the case naming %q: errors=%v logs=%v", named, fake.errors, fake.logs)
		return
	}
	t.Logf("must-fail control a continuation row with no derived rule that differs: %s", fake.errors[0])
}

// TestFamMiscContinuationRowCountedAsSeedFailsByName holds a step's seed to the transactions it
// ran until it returned: a row its background work committed inside its closed window is no seed,
// and where a seed spans that work, the row it holds for seed fails the case naming it as a
// continuation of the step counted as seed (famMiscContinuationSeeds) beside its own writer and
// class, whichever step it is: B's builder, H's, whose rows are h-writes, or W's. A row that also
// pairs with none is named once, with both.
func TestFamMiscContinuationRowCountedAsSeedFailsByName(t *testing.T) {
	t.Parallel()
	issue := func(xmin, title string) identifierEffectSnapshot {
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{"issues": {pk: []string{"key"}, rows: []famMiscTestRow{{key: "key=FMXB-1", xmin: xmin, cols: map[string]any{"key": "FMXB-1", "title": title}}}}})
	}
	own := [2]identifierXactWindow{famMiscTestClosedBuilders[0].own, famMiscTestClosedBuilders[1].own}
	if fake := famMiscJudgeClosedBuilders(t, issue("1300", "t"), issue("990", "t"), own); fake.Failed() {
		t.Errorf("a row the builder's background work wrote is no seed of its: %v", fake.errors)
	}
	judge := func(step famMiscWriterWindow, sharedTitle string) *famMiscFakeJudgeT {
		c := famMiscTestCase(issue("1300", "t"), issue("990", sharedTitle))
		c.writers = [2][]famMiscWriterWindow{{step}, append([]famMiscWriterWindow{famMiscTestClosedBuilders[1]}, c.writers[1]...)}
		c.seeds = [2]identifierXactWindow{step.xacts, famMiscTestClosedBuilders[1].own}
		rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-test"}}
		famMiscJudgePriorState(fake, "r01-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return fake
	}
	named := func(step famMiscWriterWindow, class string) string {
		return "issues[sha256=" + sha256HexString("key=FMXB-1")[:16] + "] on B-own (unclassed; " + step.name() + " (" + class + "); a continuation of " + step.name() +
			" counted as seed; xmin 1300; held for seed, continuation of " + step.name() + ", read " + famMiscUnlistedRoute + ")"
	}
	for _, c := range []struct {
		step  famMiscWriterWindow
		class string
	}{
		{famMiscTestClosedBuilders[0], famMiscPriorBSeeds},
		{famMiscWriterWindow{build: "H", entry: "r01-test", step: "builder", xacts: famMiscTestClosedBuilders[0].xacts, own: famMiscTestClosedBuilders[0].own}, famMiscPriorHWrites},
		{famMiscWriterWindow{build: "W", entry: "r01-test", step: "seed", xacts: famMiscTestClosedBuilders[0].xacts, own: famMiscTestClosedBuilders[0].own}, famMiscPriorBSeeds},
	} {
		fake := judge(c.step, "t")
		if want := named(c.step, c.class); !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") || !strings.Contains(fake.errors[0], want) {
			t.Errorf("a continuation row of %s counted as seed must fail the case naming %q: errors=%v logs=%v", c.step.name(), want, fake.errors, fake.logs)
			continue
		}
		t.Logf("must-fail control a continuation row of %s counted as seed: %s", c.step.name(), fake.errors[0])
	}
	fake := judge(famMiscTestClosedBuilders[0], "u")
	want := named(famMiscTestClosedBuilders[0], famMiscPriorBSeeds)
	if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], want) || strings.Count(fake.errors[0], "on B-own (") != 1 {
		t.Errorf("a row that pairs with none and is a continuation counted as seed must be named once, naming %q: errors=%v logs=%v", want, fake.errors, fake.logs)
		return
	}
	t.Logf("must-fail control an unpaired continuation row counted as seed: %s", fake.errors[0])
}

// TestFamMiscContinuationsAreHeldInTheirOwnCaseOnly holds the continuation hold to the case whose
// steps ran the work (famMiscCaseSteps): an earlier case's continuation row that differs fails by
// name in that case, and a later case on the same databases neither holds it nor names that step
// as a continuation. A window of the case recorded whole, keeping no transactions of its own
// apart, holds none, and a set-up step's background rows, which no case names, are prior state
// classed by their writer, held as no continuation.
func TestFamMiscContinuationsAreHeldInTheirOwnCaseOnly(t *testing.T) {
	t.Parallel()
	issue := func(xmin, title string) identifierEffectSnapshot {
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{"issues": {pk: []string{"key"}, rows: []famMiscTestRow{{key: "key=FMXB-E", xmin: xmin, cols: map[string]any{"key": "FMXB-E", "title": title}}}}})
	}
	earlier := [2]famMiscWriterWindow{
		{build: "B", entry: "r01-earlier", step: "builder", xacts: identifierXactWindow{Before: "1101:1101:", After: "1150:1150:"}, own: identifierXactWindow{Before: "1101:1101:", After: "1110:1110:"}},
		{build: "B", entry: "r01-earlier", step: "builder", xacts: identifierXactWindow{Before: "901:901:", After: "950:950:"}, own: identifierXactWindow{Before: "901:901:", After: "910:910:"}},
	}
	judge := func(entry string, seeds [2]identifierXactWindow, ownStep famMiscWriterWindow) *famMiscFakeJudgeT {
		c := famMiscTestCase(issue("1140", "t"), issue("940", "u"), famMiscTestSite("projects", "projects.go:1"))
		c.entry = entry
		c.writers = [2][]famMiscWriterWindow{{earlier[0], ownStep}, append([]famMiscWriterWindow{earlier[1], famMiscTestClosedBuilders[1]}, c.writers[1]...)}
		c.seeds = seeds
		rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/" + entry}}
		famMiscJudgePriorState(fake, entry, rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return fake
	}
	fake := judge("r01-earlier", [2]identifierXactWindow{earlier[0].own, earlier[1].own}, famMiscTestClosedBuilders[0])
	named := "issues[sha256=" + sha256HexString("key=FMXB-E")[:16] + "] on B-own (b-seeds; B builder of r01-earlier; xmin 1140; held for continuation of B builder of r01-earlier)"
	if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], named) {
		t.Errorf("an earlier case's continuation row that differs must fail its own case naming %q: errors=%v logs=%v", named, fake.errors, fake.logs)
	} else {
		t.Logf("must-fail control a continuation row that differs, in its own case: %s", fake.errors[0])
	}
	fake = judge("r01-test", [2]identifierXactWindow{famMiscTestClosedBuilders[0].own, famMiscTestClosedBuilders[1].own}, famMiscTestClosedBuilders[0])
	if fake.Failed() || slices.ContainsFunc(append(slices.Clone(fake.errors), fake.logs...), func(s string) bool { return strings.Contains(s, "continuation of B builder of r01-earlier") }) {
		t.Errorf("a later case must not hold an earlier case's continuation row: errors=%v logs=%v", fake.errors, fake.logs)
	}
	whole := famMiscWriterWindow{build: "B", entry: "r01-test", step: "builder", xacts: identifierXactWindow{Before: "1101:1101:", After: "1150:1150:"}}
	if fake := judge("r01-test", [2]identifierXactWindow{famMiscTestClosedBuilders[0].own, famMiscTestClosedBuilders[1].own}, whole); fake.Failed() {
		t.Errorf("a window recorded whole must hold no continuation: errors=%v logs=%v", fake.errors, fake.logs)
	}
	earlier = [2]famMiscWriterWindow{
		{build: "B", step: "set-up of project FMXB", xacts: earlier[0].xacts, own: earlier[0].own},
		{build: "B", step: "set-up of project FMXB", xacts: earlier[1].xacts, own: earlier[1].own},
	}
	fake = judge("r01-test", [2]identifierXactWindow{famMiscTestClosedBuilders[0].own, famMiscTestClosedBuilders[1].own}, famMiscTestClosedBuilders[0])
	if fake.Failed() || slices.ContainsFunc(append(slices.Clone(fake.errors), fake.logs...), func(s string) bool { return strings.Contains(s, "continuation of B set-up of project FMXB") }) {
		t.Errorf("a set-up step's background rows must be held as no continuation: errors=%v logs=%v", fake.errors, fake.logs)
	}
}

// TestFamMiscIssueCountsDeriveFromTheIssuesHWrote holds a search_coverage_counts row of kind issue
// to the derived-count rule as issueClasses counts it (famMiscIssueClassOf): it is left out where
// B-shared's items less B-own's is, over each issue whose B-shared state row H wrote, one where that
// row is of the count's class less one where B-own's row of the issue is, so an issue H's write
// moved between classes passes on both counts; and fails the case by name where the difference is
// one beyond that, where an issue H wrote of another class (matched, model or dead) or with no text
// is counted, where the issue's move was not H's, for a kind with no rule, where the prior state
// read no issue state rows, and for an issue state row B-own holds and B-shared does not, whether
// or not a count of the kind differs.
func TestFamMiscIssueCountsDeriveFromTheIssuesHWrote(t *testing.T) {
	t.Parallel()
	type issue struct {
		key, xmin string
		matched   bool
		cols      map[string]any
	}
	type count struct {
		kind    string
		matched bool
		items   int
	}
	countKey := func(c count) string { return fmt.Sprintf("kind=%s,model=m,matched=%t,dead=false", c.kind, c.matched) }
	counts := func(countXMin string, counts []count) []famMiscTestRow {
		var rows []famMiscTestRow
		for _, c := range counts {
			rows = append(rows, famMiscTestRow{key: countKey(c), xmin: countXMin, cols: map[string]any{"kind": c.kind, "model": "m", "matched": c.matched, "dead": false, "items": c.items}})
		}
		return rows
	}
	snap := func(countXMin string, cs []count, issues []issue) identifierEffectSnapshot {
		var issueRows []famMiscTestRow
		for _, i := range issues {
			cols := map[string]any{"key": i.key, "has_text": true, "model": "m", "matched": i.matched, "dead": false}
			maps.Copy(cols, i.cols)
			issueRows = append(issueRows, famMiscTestRow{key: "key=" + i.key, xmin: i.xmin, cols: cols})
		}
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{
			"search_coverage_counts": {pk: []string{"key"}, rows: counts(countXMin, cs)},
			"search_coverage_issues": {pk: []string{"key"}, rows: issueRows},
		})
	}
	seeds := [2]identifierXactWindow{famMiscTestClosedBuilders[0].own, famMiscTestClosedBuilders[1].own}
	site := famMiscTestSite("search_coverage_counts", "counts.go:1")
	judge := func(own, shared identifierEffectSnapshot) *famMiscFakeJudgeT {
		return famMiscJudgeClosedBuilders(t, own, shared, seeds, site)
	}
	failsNaming := func(what string, fake *famMiscFakeJudgeT, named string) {
		t.Helper()
		if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") || !strings.Contains(fake.errors[0], named) {
			t.Errorf("%s must fail the case naming %q: errors=%v logs=%v", what, named, fake.errors, fake.logs)
			return
		}
		t.Logf("must-fail control %s: %s", what, fake.errors[0])
	}
	countNamed := func(c count) string {
		return fmt.Sprintf("search_coverage_counts[sha256=%s] on B-shared (b-seeds; B builder of r01-test; xmin 990; held for continuation of B builder of r01-test, read counts.go:1)", sha256HexString(countKey(c))[:16])
	}
	base := []issue{{"K1", "700", true, nil}, {"K2", "700", true, nil}}
	own := snap("1300", []count{{"issue", true, 2}}, base)
	hWrote := func(cols map[string]any) []issue { return append(slices.Clone(base), issue{"K3", "900", true, cols}) }
	if fake := judge(own, snap("990", []count{{"issue", true, 3}}, hWrote(nil))); fake.Failed() {
		t.Errorf("an issue count one more by the issue H wrote of its class must be left out as derived: %v", fake.errors)
	}
	failsNaming("an issue count one beyond the issues H wrote of its class", judge(own, snap("990", []count{{"issue", true, 4}}, hWrote(nil))), countNamed(count{"issue", true, 4}))
	for what, cols := range map[string]map[string]any{
		"not matched": {"matched": false}, "of another model": {"model": "n"}, "dead": {"dead": true}, "with no text": {"has_text": false},
	} {
		failsNaming("an issue count one more by an issue H wrote "+what, judge(own, snap("990", []count{{"issue", true, 3}}, hWrote(cols))), countNamed(count{"issue", true, 3}))
	}
	failsNaming("a count of a kind whose predicate the harness does not encode", judge(snap("1300", []count{{"ask", true, 2}}, base), snap("990", []count{{"ask", true, 3}}, hWrote(nil))),
		fmt.Sprintf("search_coverage_counts[sha256=%s] on B-shared (unclassed; B builder of r01-test (b-seeds); a count of kind ask, whose predicate the harness does not encode; xmin 990;",
			sha256HexString(countKey(count{"ask", true, 3}))[:16]))
	movedOwn := snap("1300", []count{{"issue", false, 2}, {"issue", true, 1}}, []issue{{"K1", "700", false, nil}, {"K2", "700", true, nil}, {"K3", "700", false, nil}})
	moved := func(xmin string) identifierEffectSnapshot {
		return snap("990", []count{{"issue", false, 1}, {"issue", true, 2}}, []issue{{"K1", "700", false, nil}, {"K2", "700", true, nil}, {"K3", xmin, true, nil}})
	}
	if fake := judge(movedOwn, moved("900")); fake.Failed() {
		t.Errorf("an issue H's write moved between classes must leave both counts out as derived: %v", fake.errors)
	}
	failsNaming("an issue moved between classes by a write not H's", judge(movedOwn, moved("700")), countNamed(count{"issue", true, 2}))
	unread := func(countXMin string, cs []count) identifierEffectSnapshot {
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{"search_coverage_counts": {pk: []string{"key"}, rows: counts(countXMin, cs)}})
	}
	failsNaming("an issue count whose issue state rows the prior state did not read", judge(unread("1300", []count{{"issue", true, 2}}), unread("990", []count{{"issue", true, 3}})),
		fmt.Sprintf("search_coverage_counts[sha256=%s] on B-shared (unclassed; B builder of r01-test (b-seeds); a count of kind issue whose state rows, search_coverage_issues, the prior state did not read; xmin 990;",
			sha256HexString(countKey(count{"issue", true, 3}))[:16]))
	ownOnly := snap("1300", []count{{"issue", true, 2}}, append(slices.Clone(base), issue{"K9", "700", true, map[string]any{"has_text": false}}))
	failsNaming("an issue state row B-own holds and B-shared does not", judge(ownOnly, snap("990", []count{{"issue", true, 3}}, hWrote(nil))),
		"search_coverage_issues[sha256="+sha256HexString("key=K9")[:16]+"] on B-own (unclassed; W's seeding (w-seeds); a search_coverage_issues state row of the issue count B-own holds and B-shared does not")
	failsNaming("an issue state row B-own holds and B-shared does not, where no count differs", judge(ownOnly, snap("990", []count{{"issue", true, 2}}, base)),
		"search_coverage_issues[sha256="+sha256HexString("key=K9")[:16]+"] on B-own (unclassed; W's seeding (w-seeds); a search_coverage_issues state row of the issue count B-own holds and B-shared does not")
}

// TestFamMiscCountsDeriveFromEachKindsStateRows holds every kind the counts fold keeps to one rule
// (famMiscCountKinds): a window kind's counts derive from its embeddings rows, a block B wrote whose
// counterpart an H embedding pass matched binding to it (an H re-class) so both counts pass and the
// held B-written row is derived as that; and they fail by name where the re-class also changed a
// column the predicate does not read, where two rows H wrote could each be the counterpart, where
// rows B wrote share an image in groups of unequal size, and where a row H wrote has no text or is
// dead. A not-indexed kind's count fails by name where a row of its table B-own holds is missing
// on B-shared and where its table was not read. The predicates' recorded source lines are read
// again, and a changed or unread line is named.
func TestFamMiscCountsDeriveFromEachKindsStateRows(t *testing.T) {
	t.Parallel()
	type block struct {
		xmin, id string
		cols     map[string]any
	}
	blockKey := func(id string) string { return fmt.Sprintf(`{"id":%q,"kind":"document_block"}`, id) }
	type count struct {
		model           string
		matched, dead   bool
		ownItems, items int
	}
	countKey := func(c count) string {
		return fmt.Sprintf("kind=document_block,model=%s,matched=%t,dead=%t", c.model, c.matched, c.dead)
	}
	snap := func(side int, counts []count, blocks []block) identifierEffectSnapshot {
		var countRows, blockRows []famMiscTestRow
		for _, c := range counts {
			items := []int{c.ownItems, c.items}[side]
			countRows = append(countRows, famMiscTestRow{key: countKey(c), xmin: []string{"1300", "990"}[side],
				cols: map[string]any{"kind": "document_block", "model": c.model, "matched": c.matched, "dead": c.dead, "items": items}})
		}
		for _, b := range blocks {
			cols := map[string]any{"kind": "document_block", "id": b.id, "text_snapshot": "a block", "content_hash": "h1", "embedded_hash": nil, "embedding": nil,
				"model": nil, "dead": false, "attempt_count": 0}
			maps.Copy(cols, b.cols)
			blockRows = append(blockRows, famMiscTestRow{key: blockKey(b.id), xmin: b.xmin, cols: cols})
		}
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{
			"search_coverage_counts": {pk: []string{"key"}, rows: countRows},
			"embeddings":             {pk: []string{"key"}, rows: blockRows},
		})
	}
	matched := map[string]any{"embedded_hash": "h1", "embedding": []float64{0.5}, "model": "m"}
	ids := func(n int) string { return fmt.Sprintf("0195d1a0-3242-7000-8000-%012x#1", n) }
	seeds := [2]identifierXactWindow{famMiscTestClosedBuilders[0].own, famMiscTestClosedBuilders[1].own}
	site := famMiscTestSite("search_coverage_counts", "counts.go:1")
	judge := func(counts []count, own, shared []block) *famMiscFakeJudgeT {
		return famMiscJudgeClosedBuilders(t, snap(0, counts, own), snap(1, counts, shared), seeds, site)
	}
	judgeEarlier := func(counts []count, own, shared []block) *famMiscFakeJudgeT {
		c := famMiscTestCase(snap(0, counts, own), snap(1, counts, shared), site)
		earlier := func(from, to int) famMiscWriterWindow {
			return famMiscWriterWindow{build: "B", entry: "r01-earlier", step: "builder", xacts: identifierXactWindow{Before: fmt.Sprintf("%d:%d:", from, from), After: fmt.Sprintf("%d:%d:", to, to)},
				own: identifierXactWindow{Before: fmt.Sprintf("%d:%d:", from, from), After: fmt.Sprintf("%d:%d:", from+9, from+9)}}
		}
		c.writers = [2][]famMiscWriterWindow{{earlier(1101, 1150), famMiscTestClosedBuilders[0]}, append([]famMiscWriterWindow{earlier(901, 950), famMiscTestClosedBuilders[1]}, c.writers[1]...)}
		c.seeds = seeds
		rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-test"}}
		famMiscJudgePriorState(fake, "r01-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return fake
	}
	failsNaming := func(what string, fake *famMiscFakeJudgeT, named string) {
		t.Helper()
		if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") || !strings.Contains(fake.errors[0], named) {
			t.Errorf("%s must fail the case naming %q: errors=%v logs=%v", what, named, fake.errors, fake.logs)
			return
		}
		t.Logf("must-fail control %s: %s", what, fake.errors[0])
	}
	flipped := []count{{"", false, false, 1, 0}, {"m", true, false, 0, 1}}
	ownBlock := block{"1205", ids(0xa), nil}
	hBlock := func(id int, cols map[string]any) block {
		c := maps.Clone(matched)
		maps.Copy(c, cols)
		return block{"900", ids(id), c}
	}
	fake := judge(flipped, []block{ownBlock}, []block{hBlock(0xb, nil)})
	if fake.Failed() || !slices.ContainsFunc(fake.logs, func(l string) bool { return strings.Contains(l, "an H re-class of a B-written embeddings row") }) {
		t.Errorf("an H embedding pass that matched a block B wrote must bind it and pass on both counts, the held row derived as a re-class: errors=%v logs=%v", fake.errors, fake.logs)
	}
	named := func(id, writer string) string {
		return "embeddings[sha256=" + sha256HexString(blockKey(id))[:16] + "] on B-own (unclassed; " + writer + " (b-seeds); an embeddings state row of the document_block count "
	}
	ownNamed := named(ids(0xa), "B builder of r01-test")
	failsNaming("a re-class that also changed a column the predicate does not read",
		judge(flipped, []block{ownBlock}, []block{hBlock(0xb, map[string]any{"attempt_count": 1})}), ownNamed+"binds to no row of B-shared")
	failsNaming("a re-class two rows H wrote could each be",
		judge(flipped, []block{ownBlock}, []block{hBlock(0xb, nil), hBlock(0xc, nil)}), ownNamed+"binds ambiguously")
	failsNaming("rows B wrote sharing an image in groups of unequal size",
		judgeEarlier([]count{{"", false, false, 2, 1}}, []block{{"1105", ids(0xa), nil}, {"1106", ids(0xd), nil}}, []block{{"905", ids(0xe), nil}}),
		named(ids(0xa), "B builder of r01-earlier")+"binds ambiguously: 2 B-own and 1 B-shared rows B wrote share its image")
	countNamed := func(c count) string {
		return fmt.Sprintf("search_coverage_counts[sha256=%s] on B-shared (b-seeds; B builder of r01-test; xmin 990;", sha256HexString(countKey(c))[:16])
	}
	failsNaming("a count one more by a block H wrote with no text",
		judge([]count{{"", false, false, 0, 1}}, nil, []block{{"900", ids(0xf), map[string]any{"text_snapshot": "  "}}}), countNamed(count{"", false, false, 0, 1}))
	failsNaming("a count one more by a block H wrote of another class",
		judge([]count{{"", false, false, 0, 1}}, nil, []block{{"900", ids(0xf), map[string]any{"dead": true}}}), countNamed(count{"", false, false, 0, 1}))
	if fake := judge([]count{{"", false, false, 0, 1}}, nil, []block{{"900", ids(0xf), nil}}); fake.Failed() {
		t.Errorf("a count one more by a block H wrote of its class must be derived: %v", fake.errors)
	}
	versions := func(items int, rows ...famMiscTestRow) identifierEffectSnapshot {
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{
			"artifact_versions":      {pk: []string{"key"}, rows: rows},
			"search_coverage_counts": {pk: []string{"key"}, rows: []famMiscTestRow{{key: "kind=document_version", xmin: "1300", cols: map[string]any{"kind": "document_version", "model": "", "matched": false, "dead": false, "items": items}}}},
		})
	}
	version := func(key, xmin string) famMiscTestRow {
		return famMiscTestRow{key: key, xmin: xmin, cols: map[string]any{"id": key, "markdown": "x"}}
	}
	failsNaming("a version B-own holds and B-shared does not", famMiscJudgeClosedBuilders(t, versions(2, version("id=V0", "700"), version("id=V9", "700")), versions(1, version("id=V0", "700")), seeds, site),
		"artifact_versions[sha256="+sha256HexString("id=V9")[:16]+"] on B-own (unclassed; W's seeding (w-seeds); an artifact_versions state row of the document_version count B-own holds and B-shared does not")
	noVersions := func(items int) identifierEffectSnapshot {
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{"search_coverage_counts": {pk: []string{"key"}, rows: []famMiscTestRow{{key: "kind=document_version", xmin: "1300", cols: map[string]any{"kind": "document_version", "model": "", "matched": false, "dead": false, "items": items}}}}})
	}
	failsNaming("a version count whose table the prior state did not read", famMiscJudgeClosedBuilders(t, noVersions(1), noVersions(2), seeds, site),
		"a count of kind document_version whose state rows, artifact_versions, the prior state did not read")
	files := map[string][]string{}
	for _, kind := range famMiscCountKinds {
		for _, src := range kind.source {
			lines := files[src.file]
			for len(lines) < src.to {
				lines = append(lines, "")
			}
			copy(lines[src.from-1:], strings.Split(src.text, "\n"))
			files[src.file] = lines
		}
	}
	read := func(changed string) func(string) (string, error) {
		return func(file string) (string, error) {
			if file == changed {
				return "", errors.New("no such file")
			}
			return strings.Join(files[file], "\n"), nil
		}
	}
	if drift := famMiscCountSourceDrift(famMiscCountKinds, read("")); len(drift) != 0 {
		t.Errorf("the recorded source lines must read as recorded: %v", drift)
	}
	if drift := famMiscCountSourceDrift(famMiscCountKinds, read("queue.go")); len(drift) != 1 || !strings.Contains(drift[0], "embedqueue/queue.go of kinds ask_part, comment_block, document_block, message_block is unread") {
		t.Errorf("an unread source file must be named with its kinds: %v", drift)
	}
	for _, c := range []struct {
		file  string
		line  int
		named string
	}{
		{"coverage.go", 143, "embedqueue/coverage.go:143-143, the predicate of kinds ask_part, comment_block, document_block, message_block, no longer reads as recorded"},
		{"coverage.go", 41, "embedqueue/coverage.go:41-41, the predicate of kinds issue, no longer reads as recorded"},
		{"counts.go", 160, "embedqueue/counts.go:160-161, the predicate of kinds issue, no longer reads as recorded"},
	} {
		was := files[c.file][c.line-1]
		files[c.file][c.line-1] = was + " // changed"
		if drift := famMiscCountSourceDrift(famMiscCountKinds, read("")); len(drift) != 1 || !strings.Contains(drift[0], c.named) {
			t.Errorf("a changed predicate line must be named with its kinds, %q: %v", c.named, drift)
		} else {
			t.Logf("must-fail control a changed predicate line: %s", drift[0])
		}
		files[c.file][c.line-1] = was
	}
	widened := maps.Clone(famMiscCountKinds)
	blockKind := widened["document_block"]
	blockKind.columns = append(slices.Clone(blockKind.columns), "attempt_count")
	widened["document_block"] = blockKind
	if drift := famMiscCountSourceDrift(widened, read("")); len(drift) != 1 || !strings.Contains(drift[0], "the column attempt_count that kind document_block's re-class may change is in none of its predicate's recorded lines") {
		t.Errorf("a re-class column no recorded predicate line reads must be named: %v", drift)
	} else {
		t.Logf("must-fail control a re-class column the predicate does not read: %s", drift[0])
	}
}

// TestFamMiscCountsDeriveForEveryKind holds each kind the counts fold keeps to the one rule on its
// own state table (famMiscCountKinds): a count one more by a row of its class H wrote is derived,
// and a count one beyond that, and a row B-own holds that B-shared lacks where no count differs,
// held as a count's state row, fail by name. For each window kind it holds the rest of the window
// rule: a count one more by a row H wrote of another matched or model class, or by a row whose class
// moved with no H write, a count whose embeddings rows were not read, and rows B wrote on each side
// that bind to nothing where no count differs fail by name. For document_block it also holds the
// locale rule (famMiscTextClass), a row whose text the locale classes failing by name where it can
// move a count, a row H wrote or the B-own counterpart of a row H re-classed, and passing where it
// cannot, and the re-class binding: a re-class whose ids the binder refuses, and one whose B-own id
// the binder bound to another row, fail by name.
func TestFamMiscCountsDeriveForEveryKind(t *testing.T) {
	t.Parallel()
	type state struct {
		key, xmin string
		cols      map[string]any
	}
	type count struct {
		kind            string
		model           string
		matched         bool
		ownItems, items int
	}
	countKey := func(c count) string {
		return fmt.Sprintf("kind=%s,model=%s,matched=%t,dead=false", c.kind, c.model, c.matched)
	}
	snap := func(side int, table string, counts []count, rows []state) identifierEffectSnapshot {
		var countRows, stateRows []famMiscTestRow
		for _, c := range counts {
			countRows = append(countRows, famMiscTestRow{key: countKey(c), xmin: []string{"1300", "990"}[side],
				cols: map[string]any{"kind": c.kind, "model": c.model, "matched": c.matched, "dead": false, "items": []int{c.ownItems, c.items}[side]}})
		}
		for _, r := range rows {
			stateRows = append(stateRows, famMiscTestRow{key: r.key, xmin: r.xmin, cols: r.cols})
		}
		tables := map[string]famMiscTestTable{"search_coverage_counts": {pk: []string{"key"}, rows: countRows}}
		if table != "" {
			tables[table] = famMiscTestTable{pk: []string{"key"}, rows: stateRows}
		}
		return famMiscTestSnapshot(t, tables)
	}
	seeds := [2]identifierXactWindow{famMiscTestClosedBuilders[0].own, famMiscTestClosedBuilders[1].own}
	judgeWith := func(binder *identifierIDBinder, table string, counts []count, own, shared []state) *famMiscFakeJudgeT {
		c := famMiscTestCase(snap(0, table, counts, own), snap(1, table, counts, shared), famMiscTestSite("search_coverage_counts", "counts.go:1"))
		c.writers = [2][]famMiscWriterWindow{{famMiscTestClosedBuilders[0]}, append([]famMiscWriterWindow{famMiscTestClosedBuilders[1]}, c.writers[1]...)}
		c.seeds = seeds
		rec, sel := famMiscPriorState(c, binder)
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-test"}}
		famMiscJudgePriorState(fake, "r01-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return fake
	}
	judge := func(table string, counts []count, own, shared []state) *famMiscFakeJudgeT {
		return judgeWith(newIdentifierIDBinder(), table, counts, own, shared)
	}
	passes := func(what string, fake *famMiscFakeJudgeT) {
		t.Helper()
		if fake.Failed() {
			t.Errorf("%s must pass: errors=%v", what, fake.errors)
		}
	}
	failsNaming := func(what string, fake *famMiscFakeJudgeT, named ...string) {
		t.Helper()
		if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") {
			t.Errorf("%s must fail the case once, by its prior-state finding: errors=%v logs=%v", what, fake.errors, fake.logs)
			return
		}
		for _, n := range named {
			if !strings.Contains(fake.errors[0], n) {
				t.Errorf("%s must fail the case naming %q: %s", what, n, fake.errors[0])
				return
			}
		}
		t.Logf("must-fail control %s: %s", what, fake.errors[0])
	}
	countNamed := func(c count) string {
		return "search_coverage_counts[sha256=" + sha256HexString(countKey(c))[:16] + "] on B-shared ("
	}
	rowNamed := func(table, key, side string) string {
		return table + "[sha256=" + sha256HexString(key)[:16] + "] on " + side + " ("
	}
	ids := func(n int) string { return fmt.Sprintf("0195d1a0-3242-7000-8000-%012x#1", n) }
	window := func(kind string, id int, xmin string, cols map[string]any) state {
		c := map[string]any{"kind": kind, "id": ids(id), "text_snapshot": "a block", "content_hash": "h1", "embedded_hash": nil, "embedding": nil,
			"model": nil, "dead": false, "attempt_count": 0}
		maps.Copy(c, cols)
		return state{key: fmt.Sprintf(`{"id":%q,"kind":%q}`, ids(id), kind), xmin: xmin, cols: c}
	}
	matched := map[string]any{"embedded_hash": "h1", "embedding": []float64{0.5}, "model": "m"}
	for _, kind := range []string{"document_block", "comment_block", "message_block", "ask_part"} {
		h := window(kind, 0xb, "900", matched)
		passes(kind+": a count one more by a row of its class H wrote", judge("embeddings", []count{{kind, "m", true, 0, 1}}, nil, []state{h}))
		failsNaming(kind+": a count one beyond the row of its class H wrote", judge("embeddings", []count{{kind, "m", true, 0, 2}}, nil, []state{h}), countNamed(count{kind, "m", true, 0, 2}))
		ownOnly := window(kind, 0x9, "700", nil)
		failsNaming(kind+": a row B-own holds and B-shared lacks, where no count differs", judge("embeddings", nil, []state{ownOnly}, nil),
			rowNamed("embeddings", ownOnly.key, "B-own")+"unclassed; W's seeding (w-seeds); an embeddings state row of the "+kind+" count B-own holds and B-shared does not",
			famMiscHoldCountState+":1")
		unmatched := window(kind, 0xb, "900", map[string]any{"embedded_hash": "h0", "embedding": []float64{0.5}, "model": "m"})
		failsNaming(kind+": a count one more by a row H wrote of another matched class", judge("embeddings", []count{{kind, "m", true, 0, 1}}, nil, []state{unmatched}),
			countNamed(count{kind, "m", true, 0, 1}))
		otherModel := window(kind, 0xb, "900", map[string]any{"embedded_hash": "h1", "embedding": []float64{0.5}, "model": "n"})
		failsNaming(kind+": a count one more by a row H wrote of another model", judge("embeddings", []count{{kind, "m", true, 0, 1}}, nil, []state{otherModel}),
			countNamed(count{kind, "m", true, 0, 1}))
		moved := []count{{kind, "", false, 1, 0}, {kind, "m", true, 0, 1}}
		failsNaming(kind+": a row whose class moved with no H write", judge("embeddings", moved, []state{window(kind, 0xc, "700", nil)}, []state{window(kind, 0xc, "700", matched)}),
			countNamed(moved[1]))
		failsNaming(kind+": a count whose embeddings rows were not read", judge("", []count{{kind, "m", true, 0, 1}}, nil, nil),
			"a count of kind "+kind+" whose state rows, embeddings, the prior state did not read")
		ownB, sharedB := window(kind, 0xe, "1205", map[string]any{"text_snapshot": "B-own's text"}), window(kind, 0xf, "955", map[string]any{"text_snapshot": "B-shared's text"})
		failsNaming(kind+": rows B wrote on each side that bind to nothing, where no count differs", judge("embeddings", nil, []state{ownB}, []state{sharedB}),
			rowNamed("embeddings", ownB.key, "B-own"), "an embeddings state row of the "+kind+" count binds to no row of B-shared",
			rowNamed("embeddings", sharedB.key, "B-shared"), "an embeddings state row of the "+kind+" count binds to no row of B-own")
	}
	for _, c := range []struct {
		text        string
		has, unsure bool
	}{
		{"a block", true, false},
		{" \t\n\v\f\r", false, false},
		{" \u00a0 ", false, true},
		{"\u001c", false, true},
		{"\u001f\u0085", false, true},
		{"\u180e", false, true},
		{"\u200b", true, false},
		{"\u001ca", true, false},
	} {
		if has, unsure := famMiscTextClass(c.text); has != c.has || unsure != c.unsure {
			t.Errorf("famMiscTextClass(%q) = %t, %t, want %t, %t", c.text, has, unsure, c.has, c.unsure)
		}
	}
	unsure := window("document_block", 0xd, "900", map[string]any{"text_snapshot": " \u3000 "})
	failsNaming("a row H wrote whose text the database's locale classes", judge("embeddings", nil, nil, []state{unsure}),
		rowNamed("embeddings", unsure.key, "B-shared"), "has a text whose only characters that are not ASCII spaces are spaces under some database locales")
	icu := window("document_block", 0xd, "900", map[string]any{"text_snapshot": "\u001c"})
	failsNaming("a row H wrote whose text is a control ICU classes as space", judge("embeddings", nil, nil, []state{icu}),
		rowNamed("embeddings", icu.key, "B-shared"), "has a text whose only characters that are not ASCII spaces are spaces under some database locales")
	alike := window("document_block", 0xd, "700", map[string]any{"text_snapshot": " \u3000 "})
	passes("a row whose text the locale classes, alike on both sides and written by neither builder", judge("embeddings", nil, []state{alike}, []state{alike}))
	ownUnsure := window("document_block", 0xa, "1205", map[string]any{"text_snapshot": " \u3000 "})
	failsNaming("the B-own counterpart of a row H re-classed, whose text the database's locale classes",
		judge("embeddings", []count{{"document_block", "m", true, 0, 1}}, []state{ownUnsure}, []state{window("document_block", 0xb, "900", matched)}),
		rowNamed("embeddings", ownUnsure.key, "B-own"), "has a text whose only characters that are not ASCII spaces are spaces under some database locales")
	ownBlock := window("document_block", 0xa, "1205", nil)
	flipped := []count{{"document_block", "", false, 1, 0}, {"document_block", "m", true, 0, 1}}
	passes("a re-class the binder binds", judge("embeddings", flipped, []state{ownBlock}, []state{window("document_block", 0xb, "900", matched)}))
	uuid := func(n int) string { return strings.TrimSuffix(ids(n), "#1") }
	ownSourced := window("document_block", 0xa, "1205", map[string]any{"source": uuid(0xa)})
	sharedSourced := window("document_block", 0xb, "900", map[string]any{"embedded_hash": "h1", "embedding": []float64{0.5}, "model": "m", "source": uuid(0xc)})
	failsNaming("a re-class whose ids the binder refuses", judge("embeddings", flipped, []state{ownSourced}, []state{sharedSourced}),
		rowNamed("embeddings", ownSourced.key, "B-own")+"unclassed; B builder of r01-test (b-seeds); an embeddings state row of the document_block count binds to the B-shared row H re-classed, whose ids the binder refuses")
	boundElsewhere := newIdentifierIDBinder()
	if err := boundElsewhere.BindPair(uuid(0xa), uuid(0x99), "the test's prior binding"); err != nil {
		t.Fatal(err)
	}
	failsNaming("a re-class whose B-own id the binder bound to another row", judgeWith(boundElsewhere, "embeddings", flipped, []state{ownBlock}, []state{window("document_block", 0xb, "900", matched)}),
		countNamed(flipped[0]), rowNamed("embeddings", ownBlock.key, "B-own")+"unclassed; B builder of r01-test (b-seeds); an embeddings state row of the document_block count binds to no row of B-shared")
	for kind, table := range map[string]string{"component": "components", "document_version": "artifact_versions", "result": "check_results", "handoff": "handoffs"} {
		row := func(id, xmin string) state { return state{key: "id=" + id, xmin: xmin, cols: map[string]any{"id": id}} }
		article := "a "
		if strings.ContainsRune("aeiou", rune(table[0])) {
			article = "an "
		}
		both := []state{row("V0", "700")}
		withH := []state{row("V0", "700"), row("V1", "900")}
		passes(kind+": a count one more by a row H wrote", judge(table, []count{{kind, "", false, 1, 2}}, both, withH))
		failsNaming(kind+": a count one beyond the row H wrote", judge(table, []count{{kind, "", false, 1, 3}}, both, withH), countNamed(count{kind, "", false, 1, 3}))
		failsNaming(kind+": a row B-own holds and B-shared lacks, where no count differs", judge(table, nil, []state{row("V0", "700"), row("V9", "700")}, both),
			rowNamed(table, "id=V9", "B-own")+"unclassed; W's seeding (w-seeds); "+article+table+" state row of the "+kind+" count B-own holds and B-shared does not")
	}
}

// TestFamMiscTokenUseFollowsRecordUse holds a builder's stamps of its tokens' use to recordUse
// (famMiscJudgeTokenUse), each request judged against the latest stamp: a stamp past the last use
// plus the interval inside its request's span, no stamp where no request was surely past it plus
// the identity cache's time (famMiscTokenUnstamped), either outcome for a request whose span holds
// the last use plus the interval, or lies in the cache's time past it, and a chain of stamps each
// past the one before plus the interval pass; a stamp not past the last use plus the interval, no
// stamp though a request was sent surely past it and the cache's time, a stamp outside every
// request's span, a second stamp within the interval of the one before, no second stamp though a
// request was sent surely past the first plus the interval and the cache's time, and a change of
// another column each fail by name, on the prior state too, naming the row, why and the measured
// skew. A stamp one side's builder made and the other's did not leaves both rows held and paired.
func TestFamMiscTokenUseFollowsRecordUse(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	ptr := func(v time.Time) *time.Time { return &v }
	span := func(send, answer int) [2]int { return [2]int{send, answer} }
	spans := func(ms ...[2]int) [][2]time.Time {
		var out [][2]time.Time
		for _, s := range ms {
			out = append(out, [2]time.Time{at(s[0]), at(s[1])})
		}
		return out
	}
	cases := []struct {
		what  string
		last  time.Time
		other string
		spans [][2]int
		want  string
	}{
		{"a stamp past the last use plus the interval", at(61100), "", [][2]int{span(61000, 61200)}, ""},
		{"no stamp where no request was surely past the interval", t0, "", [][2]int{span(30000, 30200)}, ""},
		{"a stamp by a request whose span holds the interval's end", at(60100), "", [][2]int{span(59900, 60300)}, ""},
		{"no stamp by a request whose span holds the interval's end", t0, "", [][2]int{span(59900, 60300)}, ""},
		{"one stamp, the later request within the interval", at(61100), "", [][2]int{span(61000, 61200), span(62000, 62200)}, ""},
		{"a stamp, none within its interval, then a stamp past it", at(125100), "", [][2]int{span(61000, 61200), span(100000, 100200), span(125000, 125200)}, ""},
		{"a second stamp just past the first's earliest value plus the interval", at(121100), "", [][2]int{span(61000, 61200), span(121000, 121200)}, ""},
		{"a stamp not past the last use plus the interval", at(59200), "", [][2]int{span(59000, 59500)}, "not past its last use"},
		{"no stamp, the request sent surely past the interval and the identity cache's time", t0, "", [][2]int{span(66000, 66200)}, "no stamp, though a request was sent"},
		{"a stamp outside the request's span", at(65000), "", [][2]int{span(61000, 61200)}, "outside the span of every request"},
		{"a second stamp within the interval of the one before", at(67100), "", [][2]int{span(66000, 66200), span(67000, 67200)}, "a second stamp at"},
		{"no second stamp though a request was sent surely past the first plus the interval and the cache's time", at(61100), "", [][2]int{span(61000, 61200), span(127000, 127200)}, "no second stamp"},
		{"no second stamp though a request sent within the first stamp's span past its earliest value had to stamp", at(61100), "", [][2]int{span(61000, 61200), span(126150, 126300)}, "no second stamp"},
		{"a column other than last_used_at changed", at(61100), `{"name":"renamed"}`, [][2]int{span(61000, 61200)}, "a column other than last_used_at changed"},
	}
	for _, c := range cases {
		if c.other != "" {
			continue
		}
		got := famMiscTokenStampFinding(ptr(t0), ptr(c.last), false, spans(c.spans...))
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: finding %q, want %q", c.what, got, c.want)
		}
	}
	minute := t0.Add(famMiscTokenInterval)
	band := t0.Add(famMiscTokenUnstamped)
	for _, c := range []struct {
		what      string
		last      time.Time
		send, ans time.Time
		want      string
	}{
		{"a stamp exactly the interval past the last use", minute, minute.Add(-time.Millisecond), minute.Add(time.Millisecond), "not past its last use"},
		{"a stamp a microsecond more than the interval past the last use", minute.Add(time.Microsecond), minute.Add(-time.Millisecond), minute.Add(time.Millisecond), ""},
		{"no stamp, the request sent exactly the interval past the last use", t0, minute, minute.Add(time.Millisecond), ""},
		{"no stamp, the request sent a microsecond more than the interval past the last use, inside the identity cache's time", t0, minute.Add(time.Microsecond), minute.Add(time.Millisecond), ""},
		{"no stamp, the request sent exactly the interval and the identity cache's time past the last use", t0, band, band.Add(time.Millisecond), ""},
		{"no stamp, the request sent a microsecond more than the interval and the identity cache's time past the last use", t0, band.Add(time.Microsecond), band.Add(time.Millisecond), "no stamp, though a request was sent"},
	} {
		got := famMiscTokenStampFinding(ptr(t0), ptr(c.last), false, [][2]time.Time{{c.send, c.ans}})
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: finding %q, want %q", c.what, got, c.want)
		}
	}
	token := func(id, secret string, xmin int, last time.Time) identifierEffectSnapshot {
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{"agent_tokens": {pk: []string{"id"}, rows: []famMiscTestRow{{
			key: "id=" + id, xmin: strconv.Itoa(xmin), cols: map[string]any{
				"id": id, "name": "idref-person", "owner": idRefPersonEmail, "scopes": []string{"person"},
				"token_hash": `\x` + famMiscSecretHash(secret), "prefix": secret[4:12], "last_used_at": last.Format(time.RFC3339Nano),
			}}}}})
	}
	creds := [2]identifierCredentials{{PersonalPersonToken: "dsp_ownPERSONsecret"}, {PersonalPersonToken: "dsp_sharedPERSONsecret"}}
	ids := [2]string{"0195d1a0-3242-7000-8000-0000000000a1", "0195d1a0-3242-7000-8000-0000000000b1"}
	builderUse := func(side int, end time.Time, endOther string, sent ...[2]int) famMiscTokenUse {
		h := famMiscSecretHash(creds[side].PersonalPersonToken)
		row := func(last time.Time, other string) famMiscTokenRead {
			return famMiscTokenRead{rows: map[[2]string]famMiscUsedTokenRow{{"agent_tokens", ids[side]}: {table: "agent_tokens", id: ids[side], hash: h, lastUsed: ptr(last), other: other}},
				skew: [2]time.Duration{-time.Microsecond, time.Microsecond}}
		}
		u := famMiscTokenUse{step: "B builder of r01-test", start: row(t0, "{}"), end: row(end, cmp.Or(endOther, "{}"))}
		for _, s := range sent {
			u.presented = append(u.presented, identifierPresentation{TokenSHA256: h, At: at(s[0]), Answered: at(s[1])})
		}
		return u
	}
	check := func(own famMiscTokenUse, held bool) *famMiscFakeJudgeT {
		c := famMiscTestCase(token(ids[0], creds[0].PersonalPersonToken, 1203, at(61100)), token(ids[1], creds[1].PersonalPersonToken, 700, t0),
			famMiscTestSite("projects", "projects.go:1"))
		c.seeds = [2]identifierXactWindow{{Before: "1201:1201:", After: "1210:1210:"}, {Before: "951:951:", After: "960:960:"}}
		c.writers = famMiscTestBWriters(c, "r01-test", c.seeds)
		if held {
			c.tokenUses = [2]famMiscTokenUse{own, builderUse(1, t0, "", span(30000, 30200))}
		}
		binder := newIdentifierIDBinder()
		if err := famMiscBindStackSecrets(creds[0], creds[1], binder); err != nil {
			t.Fatal(err)
		}
		rec, sel := famMiscPriorState(c, binder)
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-test"}}
		famMiscJudgePriorState(fake, "r01-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return fake
	}
	if fake := check(builderUse(0, at(61100), "", span(61000, 61200)), false); !fake.Failed() {
		t.Errorf("with no token use held, B-own's stamped row must pair with none: %v", fake.logs)
	}
	edge := at(61200).Add(time.Microsecond)
	tokenID := [2]string{"agent_tokens", ids[0]}
	if got := famMiscJudgeTokenUse(builderUse(0, edge, "", span(61000, 61200))); len(got) != 0 {
		t.Errorf("a stamp at the answer moved by the skew's upper bound lies in the request's span: %v", got)
	}
	if got := famMiscJudgeTokenUse(builderUse(0, edge.Add(time.Microsecond), "", span(61000, 61200))); !strings.Contains(got[tokenID], "outside the span of every request") {
		t.Errorf("a stamp a microsecond past the answer moved by the skew's upper bound must fail by name: %v", got)
	}
	low := at(61000).Add(-time.Microsecond)
	if got := famMiscJudgeTokenUse(builderUse(0, low, "", span(61000, 61200))); len(got) != 0 {
		t.Errorf("a stamp at the send moved by the skew's lower bound lies in the request's span: %v", got)
	}
	if got := famMiscJudgeTokenUse(builderUse(0, low.Add(-time.Microsecond), "", span(61000, 61200))); !strings.Contains(got[tokenID], "outside the span of every request") {
		t.Errorf("a stamp a microsecond before the send moved by the skew's lower bound must fail by name: %v", got)
	}
	if got := famMiscJudgeTokenUse(builderUse(0, at(61100), "", span(61000, 61200), span(61100, 61300))); !strings.Contains(got[tokenID], "two requests carrying its token overlapped") {
		t.Errorf("two requests carrying one token that overlap must fail by name: %v", got)
	} else {
		t.Logf("must-fail control overlapping requests: %s", got[tokenID])
	}
	named := "agent_tokens[sha256=" + sha256HexString("id=" + ids[0])[:16] + "] on B-own (unclassed; B builder of r01-test (b-seeds); a token use of B builder of r01-test: "
	for _, c := range cases {
		fake := check(builderUse(0, c.last, c.other, c.spans...), true)
		if c.want == "" {
			if fake.Failed() {
				t.Errorf("%s: a stamp recordUse allows must leave both rows held and paired: %v", c.what, fake.errors)
			}
			continue
		}
		if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], named) || !strings.Contains(fake.errors[0], c.want) ||
			!strings.Contains(fake.errors[0], "the database's clock less the harness's measured between -1µs and 1µs") {
			t.Errorf("%s must fail the case naming %q, why (%q) and the skew: errors=%v logs=%v", c.what, named, c.want, fake.errors, fake.logs)
			continue
		}
		t.Logf("must-fail control %s, on the prior state: %s", c.what, fake.errors[0])
	}
}

// TestMixedBuildPriorStateFindingsFailByName holds the prior-state check's classes to their rules
// and its findings to failing by name: B's own two seed rows that pair with none are b-seeds of
// B's builder, a B-own row in no recorded window is unclassed, and each fails the case naming its
// table, key, class, writer and xmin; a row H's side changed is h-writes on both sides, named as
// left out of the comparison of rows and not failed; a VisibleProjectsSQL sees= difference is
// h-writes where B-shared's projects row of its key is h-writes, and fails by name where no h-writes
// projects row names its key; and the serving processes' own registration rows leave the check,
// while a table of another name holding the same rows does not.
func TestMixedBuildPriorStateFindingsFailByName(t *testing.T) {
	t.Parallel()
	issues := famMiscTestSite("issues", "issues.go:1")
	issue := func(key, title, xmin string) famMiscTestRow {
		return famMiscTestRow{key: "key=" + key, xmin: xmin, cols: map[string]any{"key": key, "title": title}}
	}
	process := func(instance, xmin string) famMiscTestRow {
		return famMiscTestRow{key: "instance=" + instance, xmin: xmin, cols: map[string]any{"instance": instance, "build_commit": instance + "-build"}}
	}
	snap := func(issueRows []famMiscTestRow, processTable string, processRows ...famMiscTestRow) identifierEffectSnapshot {
		tables := map[string]famMiscTestTable{"issues": {pk: []string{"key"}, rows: issueRows}}
		if processTable != "" {
			tables[processTable] = famMiscTestTable{pk: []string{"instance"}, rows: processRows}
		}
		return famMiscTestSnapshot(t, tables)
	}
	builders := [2]identifierXactWindow{{Before: "1201:1201:", After: "1210:1210:"}, {Before: "951:951:", After: "960:960:"}}
	judge := func(own, shared identifierEffectSnapshot, sites ...famMiscReadSite) (*identifierMixedBuildRecord, *famMiscFakeJudgeT) {
		c := famMiscTestCase(own, shared, sites...)
		c.seeds = builders
		c.writers = famMiscTestBWriters(c, "r01-test", builders)
		rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-finding"}}
		famMiscJudgePriorState(fake, "r01-finding", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return rec, fake
	}
	failsNaming := func(what string, fake *famMiscFakeJudgeT, named ...string) {
		t.Helper()
		if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") {
			t.Errorf("%s must fail the case as a finding: errors=%v logs=%v", what, fake.errors, fake.logs)
			return
		}
		for _, n := range named {
			if !strings.Contains(fake.errors[0], n) {
				t.Errorf("%s must fail naming %q: %s", what, n, fake.errors[0])
			}
		}
	}
	key := func(k string) string { return sha256HexString("key=" + k)[:16] }

	_, fake := judge(snap([]famMiscTestRow{issue("FMXB-1", "B's seed", "1202")}, ""), snap([]famMiscTestRow{issue("FMXB-1", "B's seed, retitled", "952")}, ""), issues)
	failsNaming("B's two seed rows that pair with none", fake,
		"issues[sha256="+key("FMXB-1")+"] on B-own (b-seeds; B builder of r01-test; xmin 1202; held for seed",
		"issues[sha256="+key("FMXB-1")+"] on B-shared (b-seeds; B builder of r01-test; xmin 952; held for seed")

	_, fake = judge(snap([]famMiscTestRow{issue("FMXB-1", "B's seed", "1202"), issue("FMXB-9", "B-own's alone", "1100")}, ""), snap([]famMiscTestRow{issue("FMXB-1", "B's seed", "952")}, ""), issues)
	failsNaming("a B-own row in no recorded window", fake, "issues[sha256="+key("FMXB-9")+"] on B-own (unclassed; no recorded writer; xmin 1100; held for read issues.go:1)")

	rec, fake := judge(snap([]famMiscTestRow{issue("FMXW-1", "W's", "700")}, ""), snap([]famMiscTestRow{issue("FMXW-1", "W's, retitled by H", "900")}, ""), issues)
	if rec == nil || rec.Class != famMiscPriorHWrites || !maps.Equal(rec.RowsByClass, map[string]int{famMiscPriorHWrites: 2}) || fake.Failed() || len(fake.logs) != 1 ||
		!strings.Contains(fake.logs[0], "left out of the comparison of rows and not of answers") {
		t.Errorf("a row H's side changed must be h-writes on both sides, named as left out and not failed: %+v errors=%v logs=%v", rec, fake.errors, fake.logs)
	}

	project := func(key, xmin string) famMiscTestRow {
		return famMiscTestRow{key: "key=" + key, xmin: xmin, cols: map[string]any{"key": key, "visibility": "public"}}
	}
	sees := func(own, shared map[string]famMiscTestTable, sites ...famMiscReadSite) (*identifierMixedBuildRecord, *famMiscFakeJudgeT) {
		c := famMiscTestCase(famMiscTestSnapshot(t, own), famMiscTestSnapshot(t, shared), append(sites, famMiscTestSite("projects", famMiscResolvePos))...)
		c.viewers = [2]*famMiscViewer{{Sees: []string{"FMXB"}}, {Sees: []string{"FMXB", "FMXH"}}}
		rec, sel := famMiscPriorState(c, newIdentifierIDBinder())
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-sees"}}
		famMiscJudgePriorState(fake, "r01-sees", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
		fake.end()
		return rec, fake
	}
	seesH := "VisibleProjectsSQL[sha256=" + sha256HexString("sees=FMXH")[:16] + "] on B-shared"
	rec, fake = sees(map[string]famMiscTestTable{"projects": {pk: []string{"key"}, rows: []famMiscTestRow{project("FMXB", "700")}}},
		map[string]famMiscTestTable{"projects": {pk: []string{"key"}, rows: []famMiscTestRow{project("FMXB", "700"), project("FMXH", "900")}}},
		famMiscTestSite("projects", "projects.go:1"))
	if rec == nil || !maps.Equal(rec.RowsByClass, map[string]int{famMiscPriorHWrites: 2}) || fake.Failed() || len(fake.logs) != 1 || !strings.Contains(fake.logs[0], seesH+" (h-writes;") {
		t.Errorf("a sees= difference whose projects row is h-writes must be h-writes, left out: %+v errors=%v logs=%v", rec, fake.errors, fake.logs)
	}
	issueOf := famMiscTestRow{key: "key=FMXH-1", xmin: "900", cols: map[string]any{"key": "FMXH-1", "project_key": "FMXH"}}
	_, fake = sees(map[string]famMiscTestTable{"projects": {pk: []string{"key"}, rows: []famMiscTestRow{project("FMXB", "700")}}, "issues": {pk: []string{"key"}}},
		map[string]famMiscTestTable{"projects": {pk: []string{"key"}, rows: []famMiscTestRow{project("FMXB", "700")}}, "issues": {pk: []string{"key"}, rows: []famMiscTestRow{issueOf}}},
		issues)
	failsNaming("a sees= difference whose key names no h-writes projects row", fake, seesH+" (unclassed; no recorded writer; xmin none; held for read "+famMiscResolvePos+")")

	alike := []famMiscTestRow{issue("FMXB-1", "B's seed", "1202")}
	sharedAlike := []famMiscTestRow{issue("FMXB-1", "B's seed", "952")}
	for table := range famMiscServingProcessTables {
		rec, fake = judge(snap(alike, table, process("b-own", "1203")), snap(sharedAlike, table, process("b", "953"), process("h", "900")), issues, famMiscTestSite(table, "processes.go:287"))
		if rec != nil || fake.Failed() {
			t.Errorf("%s's rows, the serving processes' own registrations, must leave the check: %+v %v", table, rec, fake.errors)
		}
	}
	rec, _ = judge(snap(alike, "server_registrations", process("b-own", "1203")), snap(sharedAlike, "server_registrations", process("b", "953"), process("h", "900")), issues, famMiscTestSite("server_registrations", "processes.go:287"))
	if rec == nil {
		t.Error("a table no rule names must stay in the check, even holding the same rows")
	} else {
		t.Logf("must-fail control a table of another name: class %s, rows by class %v", rec.Class, rec.RowsByClass)
	}
}

// famMiscStartGitHubOn starts input as role, serving the GitHub App on db, under an App entry
// stack's rate-reading window, and stops it as t ends: for an App entry, B and then H on the
// database B migrates, and B-own on its copy (famMiscReference).
func famMiscStartGitHubOn(t *testing.T, h *identifierRefusalsHarness, id, role string, input identifierRoleInput, db string, testHook bool) *identifierRoleStack {
	t.Helper()
	started := time.Now()
	s := startIdentifierRoleStackWith(t, role, input, h.Rig, identifierStackOptions{DatabaseURL: db, GitHub: true, DisableNATS: testHook})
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

// famMiscOwnOn starts B with opts on reference, the copy of a phase's shared database that B alone
// migrates (famMiscReference): the side of the phase's cases that compareWithOwn sends to. It
// creates there the project its builders seed in, recording that set-up on writers.
func famMiscOwnOn(t *testing.T, h *identifierRefusalsHarness, writers *famMiscWriterLog, phase, reference string, opts identifierStackOptions, project string) famMiscBuild {
	t.Helper()
	opts.DatabaseURL = reference
	s := startIdentifierRoleStackWith(t, h.Inputs.Base.Role+"-mixed-"+phase+"-own", h.Inputs.Base, h.Rig, opts)
	writers.setUp(t, s, "B", project)
	return famMiscBuild{name: "B-own", stack: s, project: project}
}

// famMiscReference copies source, the database a phase's H and B serve, for B alone to migrate, and
// answers the copy's URL: source's name with suffix. The copy is a file copy on source's server,
// taken once W has stopped and before any other build served source (famMiscReferenceRefusal), so it
// holds W's rows with their ids, a request built for source means the same there, and B alone
// migrates it. Like every test database it runs with JIT off; t's end drops it with force. A copy
// Postgres refuses fails t, naming the sessions still connected to source where that is why
// (famMiscReferenceFailure).
func famMiscReference(t *testing.T, source, suffix string) string {
	t.Helper()
	server, err := url.Parse(source)
	if err != nil {
		// url.Parse's error quotes the URL, which carries a credential.
		t.Fatal("mixed-build: the URL of the database to copy does not parse")
	}
	from := strings.TrimPrefix(server.Path, "/")
	r4WindowStacksMu.Lock()
	stacks := slices.Collect(maps.Values(r4WindowStacks))
	r4WindowStacksMu.Unlock()
	if err := famMiscReferenceRefusal(from, source, stacks); err != nil {
		t.Fatal(err)
	}
	name := from + suffix
	ctx := context.Background()
	admin := famMiscAdmin(t, *server)
	defer func() { _ = admin.Close(ctx) }()
	if _, err := admin.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+" template "+pgx.Identifier{from}.Sanitize()+" strategy file_copy"); err != nil {
		t.Fatal(famMiscReferenceFailure(from, err, func() ([]famMiscSession, error) { return famMiscSessionsOn(ctx, admin, from) }))
	}
	t.Cleanup(func() {
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		admin := famMiscAdmin(t, *server)
		defer func() { _ = admin.Close(ctx) }()
		if _, err := admin.Exec(ctx, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)"); err != nil {
			t.Errorf("mixed-build: drop the copy %s: %v", name, err)
		}
	})
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		t.Fatalf("mixed-build: turn JIT off on the copy %s: %v", name, err)
	}
	return testdb.WithConnectDeadline(t, testdb.DatabaseURL(*server, name))
}

// famMiscAdmin is a connection, as server's login, to server's postgres database: a database is
// created and dropped from another one.
func famMiscAdmin(t *testing.T, server url.URL) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), testdb.WithConnectDeadline(t, testdb.DatabaseURL(server, "postgres")))
	if err != nil {
		t.Fatalf("mixed-build: connect to the postgres database on %s: %v", server.Host, err)
	}
	return conn
}

// famMiscReferenceRefusal is why B-own's copy of source, the database sourceURL names, may not be
// taken, given stacks, every registered stack (registerR4WindowStack), each of which stays
// registered once stopped: a stack of a build other than W has served source, so the copy would
// hold that build's writes, or a W stack still runs there, so W's seeding may not be done. It names
// each such stack, and is nil where only stopped W stacks served source.
func famMiscReferenceRefusal(source, sourceURL string, stacks []*identifierRoleStack) error {
	var problems []string
	for _, s := range stacks {
		switch {
		case s.DatabaseURL != sourceURL:
		case s.Input.Role != "W":
			problems = append(problems, fmt.Sprintf("stack %s of build %s has served it", s.Role, s.Input.Role))
		case !s.stopped:
			problems = append(problems, fmt.Sprintf("W stack %s still runs on it", s.Role))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	slices.Sort(problems)
	return fmt.Errorf("mixed-build: refusing to copy %s for B-own: %s", source, strings.Join(problems, "; "))
}

// famMiscObjectInUse is SQLSTATE 55006, object_in_use, which Postgres answers a copy with where a
// session other than the copier's is still connected to its source 5 s after the copy began.
const famMiscObjectInUse = "55006"

// famMiscSession is one session connected to a database, as pg_stat_activity shows it.
type famMiscSession struct {
	PID             int32
	ApplicationName string
	State           string
	BackendStart    string
}

// famMiscSessionsOn is each session connected to database, read on conn, a connection to another.
func famMiscSessionsOn(ctx context.Context, conn *pgx.Conn, database string) ([]famMiscSession, error) {
	rows, err := conn.Query(ctx, `select pid, coalesce(application_name, ''), coalesce(state, ''), coalesce(backend_start::text, '')
		from pg_stat_activity where datname = $1 order by pid`, database)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[famMiscSession])
}

// famMiscReferenceFailure is the failure of B-own's copy of source, which Postgres refused with err.
// Where err is object_in_use, it names each session that sessions reads as connected to source, by
// pid, application_name, state and backend_start: by then the harness has closed every connection
// it opened there, so each one named is a connection to find in the code.
func famMiscReferenceFailure(source string, err error, sessions func() ([]famMiscSession, error)) error {
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != famMiscObjectInUse {
		return fmt.Errorf("mixed-build: copy %s for B-own: %w", source, err)
	}
	connected, readErr := sessions()
	if readErr != nil {
		return fmt.Errorf("mixed-build: copy %s for B-own: a session is still connected to it (%w), and pg_stat_activity could not be read: %v", source, err, readErr)
	}
	named := make([]string, 0, len(connected))
	for _, s := range connected {
		named = append(named, fmt.Sprintf("pid=%d application_name=%q state=%q backend_start=%s", s.PID, s.ApplicationName, s.State, s.BackendStart))
	}
	if len(named) == 0 {
		named = append(named, "none left by the time pg_stat_activity was read")
	}
	return fmt.Errorf("mixed-build: copy %s for B-own: sessions still connected to it: %s (%w)", source, strings.Join(named, "; "), err)
}

// TestMixedBuildReferenceIsRefusedOnceAnotherBuildServedItsSource holds B-own's copy to being taken
// only where stopped W stacks alone served its source: a stack of another build there, as H's once
// it booted, and a W stack still running there each refuse it, naming the stack; a stack on another
// database does not.
func TestMixedBuildReferenceIsRefusedOnceAnotherBuildServedItsSource(t *testing.T) {
	t.Parallel()
	const source, sourceURL, otherURL = "dispatch_test_0a", "postgres://x@db/dispatch_test_0a", "postgres://x@db/dispatch_test_0b"
	stack := func(role, build, databaseURL string, stopped bool) *identifierRoleStack {
		return &identifierRoleStack{Role: role, Input: identifierRoleInput{Role: build}, DatabaseURL: databaseURL, stopped: stopped}
	}
	seeding := stack("W", "W", sourceURL, true)
	elsewhere := stack("H", "H", otherURL, false)
	if err := famMiscReferenceRefusal(source, sourceURL, []*identifierRoleStack{seeding, elsewhere}); err != nil {
		t.Fatalf("a source only a stopped W served must be copied: %v", err)
	}
	for _, c := range []struct {
		name, names string
		late        *identifierRoleStack
	}{
		{"h-booted", "stack H-upgraded of build H has served it", stack("H-upgraded", "H", sourceURL, false)},
		{"h-stopped", "stack H-mixed-hook of build H has served it", stack("H-mixed-hook", "H", sourceURL, true)},
		{"b-served", "stack B-on-1 of build B has served it", stack("B-on-1", "B", sourceURL, true)},
		{"w-running", "W stack W-mixed-groups still runs on it", stack("W-mixed-groups", "W", sourceURL, false)},
	} {
		err := famMiscReferenceRefusal(source, sourceURL, []*identifierRoleStack{seeding, elsewhere, c.late})
		if err == nil || !strings.Contains(err.Error(), c.names) || !strings.Contains(err.Error(), source) {
			t.Errorf("%s: the copy must be refused naming the source and %q: %v", c.name, c.names, err)
		}
	}
}

// TestMixedBuildReferenceFailsNamingTheSourcesConnections holds a copy Postgres refuses as
// object_in_use to failing with the source's name and each session still connected to it, by pid,
// application_name, state and backend_start; any other refusal fails with its error alone, reading
// no session.
func TestMixedBuildReferenceFailsNamingTheSourcesConnections(t *testing.T) {
	t.Parallel()
	const source = "dispatch_test_0a"
	connected := []famMiscSession{
		{PID: 4242, ApplicationName: "", State: "idle", BackendStart: "2026-12-19 12:00:00.000001+00"},
		{PID: 4243, ApplicationName: "envoy-dispatch", State: "idle in transaction", BackendStart: "2026-12-19 12:00:01.000002+00"},
	}
	reads := 0
	sessions := func() ([]famMiscSession, error) {
		reads++
		return connected, nil
	}
	inUse := fmt.Errorf("create the copy: %w", &pgconn.PgError{Code: famMiscObjectInUse, Message: `source database "dispatch_test_0a" is being accessed by other users`})
	err := famMiscReferenceFailure(source, inUse, sessions)
	for _, want := range []string{source, famMiscObjectInUse,
		`pid=4242 application_name="" state="idle" backend_start=2026-12-19 12:00:00.000001+00`,
		`pid=4243 application_name="envoy-dispatch" state="idle in transaction" backend_start=2026-12-19 12:00:01.000002+00`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("a copy refused while sessions are connected to its source must fail naming %q: %v", want, err)
		}
	}
	if reads != 1 {
		t.Errorf("object_in_use read the source's sessions %d times, want once", reads)
	}
	if err := famMiscReferenceFailure(source, inUse, func() ([]famMiscSession, error) { return nil, errors.New("read refused") }); !strings.Contains(err.Error(), "read refused") || !strings.Contains(err.Error(), source) {
		t.Errorf("a session read that fails must be named beside the refusal: %v", err)
	}
	exists := &pgconn.PgError{Code: "42P04", Message: `database "dispatch_test_0a_ref" already exists`}
	if err := famMiscReferenceFailure(source, exists, sessions); !errors.Is(err, exists) || strings.Contains(err.Error(), "pid=") || reads != 1 {
		t.Errorf("another refusal must fail with its own error and read no session (reads %d): %v", reads, err)
	}
}

// TestMixedBuildPriorStateKeepsACopysEqualRowsComparable holds the prior-state check to passing B's
// two databases where, as a copy holds them, the rows the route reads hold W's rows with the same
// ids and xmins on both, beside a row each B wrote with an id of its own, so the case is recorded
// compared and unfailed; and to failing it by name, as w-seeds, where B-own lacks one of W's rows,
// still recording it compared, since its answers are compared either way.
func TestMixedBuildPriorStateKeepsACopysEqualRowsComparable(t *testing.T) {
	t.Parallel()
	issues := famMiscTestSite("issues", "issues.go:1")
	type held struct{ key, id, xmin, at string }
	snap := func(rows ...held) identifierEffectSnapshot {
		table := famMiscTestTable{pk: []string{"key"}}
		for _, r := range rows {
			table.rows = append(table.rows, famMiscTestRow{key: "key=" + r.key, xmin: r.xmin, cols: map[string]any{"key": r.key, "id": r.id, "created_at": r.at}})
		}
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{"issues": table})
	}
	const seededAt = "2026-12-19T12:00:00.000001+00:00"
	wClaim := held{"FMSC-1", "0195d1a0-3242-7000-8000-0000000000c1", "700", seededAt}
	wState := held{"FMSC-2", "0195d1a0-3242-7000-8000-0000000000c2", "701", seededAt}
	ownProject := held{"FMXB-1", "0195d1a0-3242-7000-8000-0000000000a1", "1200", "2026-12-19T12:05:00.000001+00:00"}
	sharedProject := held{"FMXB-1", "0195d1a0-3242-7000-8000-0000000000b1", "950", "2026-12-19T12:06:00.000002+00:00"}
	shared := snap(wClaim, wState, sharedProject)
	judge := func(own identifierEffectSnapshot) (*famMiscFakeJudgeT, []identifierMixedBuildRecord) {
		prior, selection := famMiscPriorState(famMiscTestCase(own, shared, issues), newIdentifierIDBinder())
		var recorded []identifierMixedBuildRecord
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r07-copy"}}
		famMiscJudgePriorState(fake, "r07-copy", prior, selection, func(_ identifierInventoryT, rec identifierMixedBuildRecord) { recorded = append(recorded, rec) })
		return fake, recorded
	}
	if fake, recorded := judge(snap(wClaim, wState, ownProject)); fake.Failed() || len(recorded) != 1 || recorded[0].Outcome != idRefMixedBuildCompared || recorded[0].Selection == nil || len(recorded[0].Rows) != 0 {
		t.Fatalf("W's rows held alike, ids and xmins included, must record the case compared, with the rows it held and none differing, unfailed: errors=%v recorded=%+v", fake.errors, recorded)
	}
	fake, recorded := judge(snap(wClaim, ownProject))
	want := []identifierMixedBuildRow{{Table: "issues", KeySHA256: sha256HexString("key=FMSC-2")[:16], Side: "B-shared", Class: famMiscPriorWSeeds, Reasons: []string{"read issues.go:1"}}}
	if !fake.Failed() || len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "prior-state finding") || len(recorded) != 1 || recorded[0].Outcome != idRefMixedBuildCompared ||
		recorded[0].Class != famMiscPriorWSeeds || !slices.EqualFunc(recorded[0].Rows, want, famMiscRowsEqual) {
		t.Fatalf("a W row the copy lacks must fail the case by name as w-seeds, naming the row, and record it compared: errors=%v recorded=%+v", fake.errors, recorded)
	}
}

// TestMixedBuildPriorStateFollowsTheRuling holds each rule of the prior-state check (ruling
// d98ab83b) to its control, the check run with the rule and without it: (d) the rows held, B's seed
// by the transactions its builder ran until it returned, the rows its request's delta names, keyed
// reads to a fixpoint of the request's values, its credential's included, and whole reads, an
// unclassified one among them; (a) request_keys.response read through; (b) integer identities
// bound by pairs alone; and (c) a computed_build bound to the one process whose facts pass wrote it.
// Each must-fail control logs its record's rows.
func TestMixedBuildPriorStateFollowsTheRuling(t *testing.T) {
	t.Parallel()
	uuid := func(n int) string { return fmt.Sprintf("0195d1a0-3242-7000-8000-%012x", n) }
	check := func(c famMiscPriorCase, binder *identifierIDBinder) (*identifierMixedBuildRecord, *identifierMixedBuildSelection) {
		if binder == nil {
			binder = newIdentifierIDBinder()
		}
		return famMiscPriorState(c, binder)
	}
	// comparable is a check that leaves no row differing, and notComparable one that records the
	// rows that differ, which the comparison leaves out or fails on (famMiscJudgePriorState).
	comparable := func(t *testing.T, what string, rec *identifierMixedBuildRecord) {
		t.Helper()
		if rec != nil {
			t.Errorf("%s must leave no row differing: %+v", what, *rec)
		}
	}
	notComparable := func(t *testing.T, what string, rec *identifierMixedBuildRecord, want ...identifierMixedBuildRow) {
		t.Helper()
		if rec == nil {
			t.Errorf("%s must record the rows that differ", what)
			return
		}
		for _, w := range want {
			if !slices.ContainsFunc(rec.Rows, func(r identifierMixedBuildRow) bool { return famMiscRowsEqual(r, w) }) {
				t.Errorf("%s must name %+v: %+v", what, w, rec.Rows)
			}
		}
		t.Logf("must-fail control %s: class %s, rows by class %v, rows %+v", what, rec.Class, rec.RowsByClass, rec.Rows)
	}
	row := func(table, key, side, class string, reasons ...string) identifierMixedBuildRow {
		return identifierMixedBuildRow{Table: table, KeySHA256: sha256HexString(key)[:16], Side: side, Class: class, Reasons: reasons}
	}

	t.Run("d-rows-held", func(t *testing.T) {
		t.Parallel()
		issue := func(key, project, title, xmin string) famMiscTestRow {
			return famMiscTestRow{key: "key=" + key, xmin: xmin, cols: map[string]any{"key": key, "project_key": project, "title": title}}
		}
		artifact := func(id, issueKey, name, xmin string) famMiscTestRow {
			return famMiscTestRow{key: "id=" + id, xmin: xmin, cols: map[string]any{"id": id, "issue_key": issueKey, "name": name}}
		}
		token := func(id, secret, revoked, xmin string) famMiscTestRow {
			return famMiscTestRow{key: "id=" + id, xmin: xmin, cols: map[string]any{"id": id, "token_hash": `\x` + famMiscSecretHash(secret), "revoked": revoked}}
		}
		type state struct {
			issues, artifacts, tokens, sessions, labels, nodes []famMiscTestRow
		}
		snap := func(s state) identifierEffectSnapshot {
			return famMiscTestSnapshot(t, map[string]famMiscTestTable{
				"issues":         {pk: []string{"key"}, rows: s.issues},
				"artifacts":      {pk: []string{"id"}, rows: s.artifacts},
				"agent_tokens":   {pk: []string{"id"}, rows: s.tokens},
				"issue_sessions": {pk: []string{"issue_key"}, rows: s.sessions},
				"labels":         {pk: []string{"key"}, rows: s.labels},
				"graph_nodes":    {pk: []string{"kind", "id"}, rows: s.nodes},
			})
		}
		own := state{
			issues:    []famMiscTestRow{issue("FMXB-1", "FMXB", "B's", "1200")},
			artifacts: []famMiscTestRow{artifact(uuid(0xa1), "FMXB-1", "doc", "1201")},
			tokens:    []famMiscTestRow{token(uuid(0xa5), "tok-own", "no", "1100")},
			sessions:  []famMiscTestRow{{key: "issue_key=FMXB-1", xmin: "1205", cols: map[string]any{"issue_key": "FMXB-1", "session_id": "s-own"}}},
			labels:    []famMiscTestRow{{key: "key=L1", xmin: "1101", cols: map[string]any{"key": "L1", "name": "x"}}},
		}
		shared := state{
			issues:    []famMiscTestRow{issue("FMXB-1", "FMXB", "B's", "950"), issue("FMXH-1", "FMXH", "H's", "900")},
			artifacts: []famMiscTestRow{artifact(uuid(0xb1), "FMXB-1", "doc", "951"), artifact(uuid(0xb2), "FMXH-1", "H's doc", "901")},
			tokens:    []famMiscTestRow{token(uuid(0xb5), "tok-shared", "no", "940"), token(uuid(0xb6), "tok-h", "no", "890")},
			sessions:  []famMiscTestRow{{key: "issue_key=FMXB-1", xmin: "955", cols: map[string]any{"issue_key": "FMXB-1", "session_id": "s-shared"}}},
			labels:    []famMiscTestRow{{key: "key=L1", xmin: "941", cols: map[string]any{"key": "L1", "name": "y"}}},
			nodes:     []famMiscTestRow{{key: "kind=issue,id=FMXH-1", xmin: "902", cols: map[string]any{"kind": "issue", "id": "FMXH-1"}}},
		}
		keyed := []famMiscReadSite{
			famMiscTestSite("artifacts", "artifacts.go:20", "issue_key"),
			famMiscTestSite("issues", "issues.go:10", "project_key"),
			famMiscTestSite("agent_tokens", "tokens.go:3", "token_hash"),
		}
		req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/projects/FMXB/issues"}
		headers := [2]http.Header{{"Authorization": {"Bearer tok-own"}}, {"Authorization": {"Bearer tok-shared"}}}
		run := func(own, shared state, sites []famMiscReadSite, mutate func(*famMiscPriorCase)) (*identifierMixedBuildRecord, *identifierMixedBuildSelection) {
			c := famMiscTestCase(snap(own), snap(shared), sites...)
			c.reqs, c.headers = [2]identifierBuiltRequest{req, req}, headers
			if mutate != nil {
				mutate(&c)
			}
			binder := newIdentifierIDBinder()
			if err := famMiscBindPresentedSecrets(c.headers[0], c.headers[1], binder); err != nil {
				t.Fatal(err)
			}
			return check(c, binder)
		}

		rec, sel := run(own, shared, keyed, nil)
		comparable(t, "keyed reads that hold B's project's rows, H's project's rows and token apart", rec)
		if sel == nil || len(sel.Sides) != 2 || sel.Sides[0].FixpointRounds != 3 || len(sel.Sides[1].Rows) != 3 {
			t.Errorf("the keyed reads must hold B-shared's issue, artifact and presented token, the artifact only in the second round, and stop in the third: %+v", sel)
		}
		rec, _ = run(own, shared, []famMiscReadSite{famMiscTestSite("artifacts", "artifacts.go:20"), famMiscTestSite("issues", "issues.go:10"), famMiscTestSite("agent_tokens", "tokens.go:3")}, nil)
		notComparable(t, "the same reads taken whole", rec, row("issues", "key=FMXH-1", "B-shared", famMiscPriorHWrites, "read issues.go:10"))

		hBuilt := shared
		hBuilt.issues = append(slices.Clone(shared.issues), issue("FMXB-2", "FMXB", "H's builder", "900"))
		rec, sel = run(own, hBuilt, keyed, nil)
		notComparable(t, "an H builder row in B's project", rec, row("issues", "key=FMXB-2", "B-shared", famMiscPriorHWrites, "read issues.go:10"))
		if rec != nil {
			fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r01-test"}}
			famMiscJudgePriorState(fake, "r01-test", rec, sel, func(identifierInventoryT, identifierMixedBuildRecord) {})
			if named := "issues[sha256=" + sha256HexString("key=FMXB-2")[:16] + "] on B-shared (h-writes; H request of r01-test; xmin 900; held for read issues.go:10)"; fake.Failed() || len(fake.logs) != 1 || !strings.Contains(fake.logs[0], named) {
				t.Errorf("an H builder row in B's project must be named as left out of the comparison of rows, unfailed, %q: errors=%v logs=%v", named, fake.errors, fake.logs)
			}
		}

		changed := shared
		changed.issues = []famMiscTestRow{issue("FMXB-1", "FMXB", "B's, retitled by H", "900"), issue("FMXH-1", "FMXH", "H's", "900")}
		rec, _ = run(own, changed, keyed, nil)
		notComparable(t, "a read row changed on B-shared before the request, B-own's in no recorded window", rec,
			row("issues", "key=FMXB-1", "B-own", famMiscPriorUnclassed, "read issues.go:10"), row("issues", "key=FMXB-1", "B-shared", famMiscPriorHWrites, "read issues.go:10"))

		revoked := shared
		revoked.tokens = []famMiscTestRow{token(uuid(0xb5), "tok-shared", "yes", "960"), token(uuid(0xb6), "tok-h", "no", "890")}
		rec, _ = run(own, revoked, keyed, nil)
		notComparable(t, "the presented token's row changed on B-shared", rec, row("agent_tokens", "id="+uuid(0xb5), "B-shared", famMiscPriorHWrites, "read tokens.go:3"))
		rec, _ = run(own, revoked, keyed, func(c *famMiscPriorCase) { c.headers = [2]http.Header{} })
		comparable(t, "the same change with the credential's values left out of the request's", rec)

		seeds := func(c *famMiscPriorCase) {
			c.seeds = [2]identifierXactWindow{{Before: "1201:1201:", After: "1210:1210:"}, {Before: "951:951:", After: "960:960:"}}
			c.writers = famMiscTestBWriters(*c, "r01-test", c.seeds)
		}
		rec, _ = run(own, shared, keyed, seeds)
		notComparable(t, "seed rows that differ", rec, row("issue_sessions", "issue_key=FMXB-1", "B-own", famMiscPriorBSeeds, "seed"), row("issue_sessions", "issue_key=FMXB-1", "B-shared", famMiscPriorBSeeds, "seed"))
		rec, _ = run(own, shared, keyed, nil)
		comparable(t, "the same rows with no builder window", rec)

		deltas := func(c *famMiscPriorCase) {
			for side := range 2 {
				c.reqs[side].inventoryEffects = &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{"labels": {{Key: "key=L1", Columns: map[string]any{"operation": "changed"}}}}}
			}
		}
		rec, _ = run(own, shared, keyed, deltas)
		notComparable(t, "rows the request changed that differ", rec, row("labels", "key=L1", "B-shared", famMiscPriorHWrites, "request"))

		unclassified := append(slices.Clone(keyed), famMiscReadSite{Table: "graph_nodes", Pos: "graph.go:5", Rule: famMiscReadUnclassified})
		rec, sel = run(own, shared, unclassified, nil)
		notComparable(t, "a site the census could not classify", rec, row("graph_nodes", "kind=issue,id=FMXH-1", "B-shared", famMiscPriorHWrites, "read graph.go:5"))
		if sel == nil || len(sel.Sides) != 2 || sel.Sides[1].WholeTables["graph_nodes"] != 1 {
			t.Errorf("a site the census could not classify must be held whole and counted so: %+v", sel)
		}
		rec, _ = run(own, shared, nil, nil)
		notComparable(t, "a route the read census does not hold", rec, row("issues", "key=FMXH-1", "B-shared", famMiscPriorHWrites, "read "+famMiscUnlistedRoute))
	})

	t.Run("b-integer-identities", func(t *testing.T) {
		t.Parallel()
		ids := famMiscIdentities{own: map[string]map[string]bool{"events": {"id": true}}, holds: map[string]map[string]string{"answer_agreements": {"answer_event_id": "events"}}}
		event := func(id int, typ, xmin string) famMiscTestRow {
			return famMiscTestRow{key: fmt.Sprintf("id=%d", id), xmin: xmin, cols: map[string]any{"id": id, "type": typ}}
		}
		agreement := func(eventID int, xmin string) famMiscTestRow {
			return famMiscTestRow{key: fmt.Sprintf("answer_event_id=%d", eventID), xmin: xmin, cols: map[string]any{"login": idRefPersonEmail, "answer_event_id": eventID}}
		}
		snap := func(events, agreements []famMiscTestRow) identifierEffectSnapshot {
			return famMiscTestSnapshot(t, map[string]famMiscTestTable{"events": {pk: []string{"id"}, rows: events}, "answer_agreements": {pk: []string{"answer_event_id"}, rows: agreements}})
		}
		sites := []famMiscReadSite{famMiscTestSite("events", "events.go:1"), famMiscTestSite("answer_agreements", "answers.go:2")}
		own := snap([]famMiscTestRow{event(1, "ask.answered", "1100"), event(2, "ask.answered", "1101")}, []famMiscTestRow{agreement(1, "1102")})
		shared := snap([]famMiscTestRow{event(7, "ask.answered", "950"), event(8, "ask.answered", "951")}, []famMiscTestRow{agreement(7, "952")})
		withIDs := func(c famMiscPriorCase) famMiscPriorCase { c.identities = ids; return c }

		binder := newIdentifierIDBinder()
		rec, _ := check(withIDs(famMiscTestCase(own, shared, sites...)), binder)
		comparable(t, "events alike but for their ids, and a holder of the paired event", rec)
		if _, ok := binder.match("int:events:1", "int:events:7"); !ok {
			t.Errorf("the paired events' ids must be bound")
		}
		rec, _ = check(famMiscTestCase(own, shared, sites...), nil)
		notComparable(t, "the same rows with no integer identities", rec, row("events", "id=1", "B-own", famMiscPriorUnclassed, "read events.go:1"))

		elsewhere := newIdentifierIDBinder()
		if err := elsewhere.BindPair("int:events:1", "int:events:9", "elsewhere"); err != nil {
			t.Fatal(err)
		}
		rec, _ = check(withIDs(famMiscTestCase(own, shared, sites...)), elsewhere)
		notComparable(t, "an id bound to another row", rec, row("events", "id=1", "B-own", famMiscPriorUnclassed, "read events.go:1"))

		edited := snap([]famMiscTestRow{event(7, "ask.answered", "950"), event(8, "ask.edited", "951")}, []famMiscTestRow{agreement(7, "952")})
		rec, _ = check(withIDs(famMiscTestCase(own, edited, sites...)), nil)
		notComparable(t, "two rows that differ in content", rec, row("events", "id=8", "B-shared", famMiscPriorHWrites, "read events.go:1"))

		ownHolder := snap([]famMiscTestRow{event(3, "ask.answered", "1100")}, []famMiscTestRow{agreement(3, "1102")})
		sharedHolder := snap([]famMiscTestRow{event(9, "ask.answered", "950")}, []famMiscTestRow{agreement(9, "952")})
		rec, _ = check(withIDs(famMiscTestCase(ownHolder, sharedHolder, sites[1])), nil)
		comparable(t, "a holder whose event no site reads, that event held as the holder names it", rec)
		editedHolder := snap([]famMiscTestRow{event(9, "ask.edited", "950")}, []famMiscTestRow{agreement(9, "952")})
		rec, _ = check(withIDs(famMiscTestCase(ownHolder, editedHolder, sites[1])), nil)
		notComparable(t, "a holder of a held event that differs", rec, row("events", "id=9", "B-shared", famMiscPriorHWrites, "named by answer_agreements.answer_event_id"))
		rec, _ = check(withIDs(famMiscTestCase(ownHolder, sharedHolder, sites...)), nil)
		comparable(t, "the same holders with their events held and paired", rec)
	})

	t.Run("b-intent-event-ids", func(t *testing.T) {
		t.Parallel()
		// The holders famMiscReadIdentities reads from famMiscEventIDHolders on a schema with
		// delivery_intents, as TestFamMiscReadIdentitiesHoldsTheCitedColumns holds them.
		ids := famMiscIdentities{own: map[string]map[string]bool{"events": {"id": true}}, holds: map[string]map[string]string{}}
		for holder := range famMiscEventIDHolders {
			if table, column, _ := strings.Cut(holder, "."); table == "delivery_intents" {
				if ids.holds[table] == nil {
					ids.holds[table] = map[string]string{}
				}
				ids.holds[table][column] = "events"
			}
		}
		event := func(id int, typ, xmin string) famMiscTestRow {
			return famMiscTestRow{key: fmt.Sprintf("id=%d", id), xmin: xmin, cols: map[string]any{"id": id, "type": typ}}
		}
		intent := func(eventID, receipt int, xmin string) famMiscTestRow {
			return famMiscTestRow{key: "id=" + uuid(0xd1), xmin: xmin, cols: map[string]any{
				"id": uuid(0xd1), "post_kind": "message", "attempt": 1, "state": "failed", "event_id": eventID, "receipt_event_id": receipt,
			}}
		}
		snap := func(events []famMiscTestRow, intents ...famMiscTestRow) identifierEffectSnapshot {
			return famMiscTestSnapshot(t, map[string]famMiscTestTable{"events": {pk: []string{"id"}, rows: events}, "delivery_intents": {pk: []string{"id"}, rows: intents}})
		}
		sites := []famMiscReadSite{famMiscTestSite("events", "events.go:1"), famMiscTestSite("delivery_intents", "intents.go:2")}
		ownEvents := []famMiscTestRow{event(1, "message.created", "1100"), event(2, "message.delivery", "1101")}
		sharedEvents := []famMiscTestRow{event(7, "message.created", "950"), event(8, "message.delivery", "951")}
		withIDs := func(c famMiscPriorCase) famMiscPriorCase { c.identities = ids; return c }
		own := snap(ownEvents, intent(1, 2, "1102"))

		rec, _ := check(withIDs(famMiscTestCase(own, snap(sharedEvents, intent(7, 8, "952")), sites...)), nil)
		comparable(t, "an intent naming each stack's own write and receipt events", rec)
		rec, _ = check(withIDs(famMiscTestCase(own, snap(sharedEvents, intent(7, 7, "952")), sites...)), nil)
		notComparable(t, "an intent whose receipt is the event the other stack's write event binds", rec,
			row("delivery_intents", "id="+uuid(0xd1), "B-shared", famMiscPriorHWrites, "read intents.go:2"))
	})

	t.Run("a-stored-answer", func(t *testing.T) {
		t.Parallel()
		answer := func(id, at, title string) string {
			return `\x` + hex.EncodeToString(fmt.Appendf(nil, `{"id":%q,"created_at":%q,"title":%q}`, id, at, title))
		}
		snap := func(table, response, xmin string) identifierEffectSnapshot {
			return famMiscTestSnapshot(t, map[string]famMiscTestTable{table: {pk: []string{"login", "idempotency_key"}, rows: []famMiscTestRow{
				{key: "login=ada,idempotency_key=k1", xmin: xmin, cols: map[string]any{"login": idRefPersonEmail, "idempotency_key": "k1", "response": response}},
			}}})
		}
		ownAnswer, sharedAnswer := answer(uuid(0xa1), "2026-12-19T12:00:00.000001Z", "x"), answer(uuid(0xb1), "2026-12-19T12:05:00.000002Z", "x")
		rec, _ := check(famMiscTestCase(snap("request_keys", ownAnswer, "1100"), snap("request_keys", sharedAnswer, "950"), famMiscTestSite("request_keys", "keys.go:1")), nil)
		comparable(t, "stored answers alike but for a generated id and a time", rec)
		rec, _ = check(famMiscTestCase(snap("request_keys_copy", ownAnswer, "1100"), snap("request_keys_copy", sharedAnswer, "950"), famMiscTestSite("request_keys_copy", "keys.go:1")), nil)
		notComparable(t, "the same answers not read through", rec, row("request_keys_copy", "login=ada,idempotency_key=k1", "B-shared", famMiscPriorHWrites, "read keys.go:1"))
		other := answer(uuid(0xb1), "2026-12-19T12:05:00.000002Z", "y")
		rec, _ = check(famMiscTestCase(snap("request_keys", ownAnswer, "1100"), snap("request_keys", other, "950"), famMiscTestSite("request_keys", "keys.go:1")), nil)
		notComparable(t, "stored answers that differ in a byte", rec, row("request_keys", "login=ada,idempotency_key=k1", "B-shared", famMiscPriorHWrites, "read keys.go:1"))
	})

	t.Run("c-computed-build", func(t *testing.T) {
		t.Parallel()
		facts := func(at, build, xmin string) identifierEffectSnapshot {
			return famMiscTestSnapshot(t, map[string]famMiscTestTable{"issue_facts_computed": {pk: []string{"project_key"}, rows: []famMiscTestRow{
				{key: "project_key=FMXB", xmin: xmin, cols: map[string]any{"project_key": "FMXB", "computed_at": at, "computed_rows": 3, "computed_build": build}},
			}}})
		}
		own, shared := facts("2026-12-19T12:00:01.000001Z", "bbbb", "1150"), facts("2026-12-19T12:05:01.000001Z", "hhhh", "960")
		site := famMiscTestSite("issue_facts_computed", "facts.go:1")
		processes := func(sharedPasses int, window bool) func(int, time.Time) ([]identifierFactsProcess, bool) {
			return func(side int, _ time.Time) ([]identifierFactsProcess, bool) {
				if side == 0 {
					return []identifierFactsProcess{{Commit: "bbbb", Built: "bbbb", Passes: 1}}, true
				}
				return []identifierFactsProcess{{Commit: "hhhh", Built: "hhhh", Passes: sharedPasses}, {Commit: "bbbb", Built: "bbbb"}}, window
			}
		}
		withFacts := func(f func(int, time.Time) ([]identifierFactsProcess, bool), logs *[]string) famMiscPriorCase {
			c := famMiscTestCase(own, shared, site)
			c.factsAt = f
			c.logf = func(format string, args ...any) { *logs = append(*logs, fmt.Sprintf(format, args...)) }
			return c
		}
		var logs []string
		rec, _ := check(withFacts(processes(1, true), &logs), nil)
		comparable(t, "builds each written by the one process that ran its window's single pass", rec)
		rec, _ = check(famMiscTestCase(own, shared, site), nil)
		notComparable(t, "the same builds bound to no facts pass", rec, row("issue_facts_computed", "project_key=FMXB", "B-shared", famMiscPriorHWrites, "read facts.go:1"))
		rec, _ = check(withFacts(processes(2, true), &logs), nil)
		notComparable(t, "a pass count that differs", rec, row("issue_facts_computed", "project_key=FMXB", "B-shared", famMiscPriorHWrites, "read facts.go:1"))
		logs = nil
		rec, _ = check(withFacts(processes(1, false), &logs), nil)
		notComparable(t, "a build no logged window holds", rec, row("issue_facts_computed", "project_key=FMXB", "B-shared", famMiscPriorHWrites, "read facts.go:1"))
		var named []string
		for _, line := range logs {
			if strings.Contains(line, "no window the family recorded holds computed_at") {
				named = append(named, line)
			}
		}
		if len(named) != 1 {
			t.Errorf("a build no logged window holds must be named once: %v", logs)
		}
	})

	t.Run("1-constant-predicate", func(t *testing.T) {
		t.Parallel()
		project := func(key, visibility, name, xmin string) famMiscTestRow {
			return famMiscTestRow{key: "key=" + key, xmin: xmin, cols: map[string]any{"key": key, "visibility": visibility, "name": name}}
		}
		snap := func(rows ...famMiscTestRow) identifierEffectSnapshot {
			return famMiscTestSnapshot(t, map[string]famMiscTestTable{"projects": {pk: []string{"key"}, rows: rows}})
		}
		private := famMiscReadSite{Table: "projects", Pos: "visible.go:5", Rule: famMiscReadMatched, Match: map[string][]string{"visibility": {"private"}}}
		own := snap(project("FMXB", "public", "B", "1100"), project("FMXQ", "private", "Q", "700"))
		shared := snap(project("FMXB", "public", "B", "950"), project("FMXH", "public", "H", "900"), project("FMXQ", "private", "Q", "700"))
		rec, _ := check(famMiscTestCase(own, shared, private), nil)
		comparable(t, "a read of the private projects where only a public one differs", rec)
		rec, _ = check(famMiscTestCase(own, shared, famMiscTestSite("projects", "visible.go:5")), nil)
		notComparable(t, "the same read taken whole", rec, row("projects", "key=FMXH", "B-shared", famMiscPriorHWrites, "read visible.go:5"))
		changed := snap(project("FMXB", "public", "B", "950"), project("FMXH", "public", "H", "900"), project("FMXQ", "private", "Q, renamed", "905"))
		rec, _ = check(famMiscTestCase(own, changed, private), nil)
		notComparable(t, "a private project changed on B-shared before the request", rec, row("projects", "key=FMXQ", "B-shared", famMiscPriorHWrites, "read visible.go:5"))
	})

	t.Run("2-target-less-conflict", func(t *testing.T) {
		t.Parallel()
		key := func(digest, method, xmin string) famMiscTestRow {
			return famMiscTestRow{key: "login=ada,idempotency_key=k-other", xmin: xmin, cols: map[string]any{"login": idRefPersonEmail, "idempotency_key": "k-other", "request_digest": digest, "method": method}}
		}
		snap := func(rows ...famMiscTestRow) identifierEffectSnapshot {
			return famMiscTestSnapshot(t, map[string]famMiscTestTable{"request_keys": {pk: []string{"login", "idempotency_key"}, rows: rows}})
		}
		insert := famMiscReadSite{Table: "request_keys", Pos: "keys.go:1168", Rule: famMiscReadConflict, Inserted: map[string]identifierMixedBuildInserted{
			"login": {Bound: true}, "idempotency_key": {Bound: true}, "request_digest": {Bound: true}, "method": {Const: []string{"POST"}},
		}}
		primary := famMiscUniqueIndex{columns: []string{"login", "idempotency_key"}}
		secondary := famMiscUniqueIndex{columns: []string{"request_digest"}}
		req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues", Body: `{"digest":"d1"}`, IdempotencyKey: "k-mine"}
		run := func(own, shared identifierEffectSnapshot, site famMiscReadSite, indexes ...famMiscUniqueIndex) *identifierMixedBuildRecord {
			c := famMiscTestCase(own, shared, site)
			c.reqs = [2]identifierBuiltRequest{req, req}
			c.unique = famMiscUniqueSchema{indexes: map[string][]famMiscUniqueIndex{"request_keys": indexes}}
			rec, _ := check(c, nil)
			return rec
		}
		own, shared := snap(key("d1", "POST", "1100")), snap(key("d1", "PUT", "950"))
		notComparable(t, "a row that collides on a secondary unique index, not the key, and differs", run(own, shared, insert, primary, secondary),
			row("request_keys", "login=ada,idempotency_key=k-other", "B-shared", famMiscPriorHWrites, "read keys.go:1168"))
		comparable(t, "the same rows with the key's index alone", run(own, shared, insert, primary))
		comparable(t, "a colliding row alike on both sides", run(own, snap(key("d1", "POST", "950")), insert, primary, secondary))
		unknown := insert
		unknown.Inserted = maps.Clone(insert.Inserted)
		unknown.Inserted["request_digest"] = identifierMixedBuildInserted{Unknown: true}
		notComparable(t, "an index on a column inserted as an expression", run(own, shared, unknown, primary, secondary),
			row("request_keys", "login=ada,idempotency_key=k-other", "B-shared", famMiscPriorHWrites, "read keys.go:1168"))
	})

	t.Run("d-id-prefix-and-canonical-id", func(t *testing.T) {
		t.Parallel()
		ask := func(id, question, xmin string) famMiscTestRow {
			return famMiscTestRow{key: "id=" + id, xmin: xmin, cols: map[string]any{"id": id, "question": question}}
		}
		asks := func(rows ...famMiscTestRow) identifierEffectSnapshot {
			return famMiscTestSnapshot(t, map[string]famMiscTestTable{"asks": {pk: []string{"id"}, rows: rows}})
		}
		prefixed := famMiscReadSite{Table: "asks", Pos: "prefix.go:291", Rule: famMiscReadKeyed, Prefix: []string{"id"}}
		run := func(path string, own, shared identifierEffectSnapshot, site famMiscReadSite) *identifierMixedBuildRecord {
			c := famMiscTestCase(own, shared, site)
			req := identifierBuiltRequest{Method: http.MethodPost, Path: path}
			c.reqs = [2]identifierBuiltRequest{req, req}
			rec, _ := check(c, nil)
			return rec
		}
		own := asks(ask(uuid(0xa1), "Q", "1100"))
		shared := asks(ask(uuid(0xb1), "Q", "950"), ask("0195d1a1-3242-7000-8000-0000000000b2", "H's", "900"))
		const prefix = "/api/v1/asks/0195D1A0-3242/answers"
		comparable(t, "the asks an id prefix the request writes names, alike, beside another ask the shared database holds", run(prefix, own, shared, prefixed))
		whole := run(prefix, own, shared, famMiscTestSite("asks", "prefix.go:291"))
		notComparable(t, "the same read taken whole", whole, row("asks", "id=0195d1a1-3242-7000-8000-0000000000b2", "B-shared", famMiscPriorHWrites, "read prefix.go:291"))
		unclassified := run(prefix, own, shared, famMiscReadSite{Table: "asks", Pos: "prefix.go:291", Rule: famMiscReadUnclassified})
		changed := asks(ask(uuid(0xb1), "Q, changed", "950"), ask("0195d1a1-3242-7000-8000-0000000000b2", "H's", "900"))
		keyed := run(prefix, own, changed, prefixed)
		notComparable(t, "an ask the prefix names, changed on B-shared", keyed, row("asks", "id="+uuid(0xb1), "B-shared", famMiscPriorHWrites, "read prefix.go:291"))
		for _, c := range []struct {
			name string
			rec  *identifierMixedBuildRecord
			want map[string]int
		}{
			{"a classified whole read", whole, map[string]int{famMiscHoldWhole: 1}},
			{"a read the census could not classify", unclassified, map[string]int{famMiscHoldUnclassified: 1}},
			{"a keyed read", keyed, map[string]int{famMiscHoldKeyed: 2}},
		} {
			if c.rec == nil || !maps.Equal(c.rec.RowsByHold, c.want) {
				t.Errorf("rows held by %s must be counted so: %+v", c.name, c.rec)
			}
		}

		doc := func(name, xmin string) identifierEffectSnapshot {
			return famMiscTestSnapshot(t, map[string]famMiscTestTable{"artifacts": {pk: []string{"id"}, rows: []famMiscTestRow{{key: "id=" + uuid(0xc1), xmin: xmin, cols: map[string]any{"id": uuid(0xc1), "name": name}}}}})
		}
		byID := famMiscTestSite("artifacts", "id_prefix.go:321", "id")
		spelled := "/api/v1/artifacts/" + strings.ToUpper(strings.ReplaceAll(uuid(0xc1), "-", ""))
		notComparable(t, "a document the request names by its id in another spelling, changed on B-shared", run(spelled, doc("handbook", "700"), doc("handbook, renamed", "905"), byID),
			row("artifacts", "id="+uuid(0xc1), "B-shared", famMiscPriorHWrites, "read id_prefix.go:321"))
		comparable(t, "the same change where the request names no document", run("/api/v1/artifacts/handbook", doc("handbook", "700"), doc("handbook, renamed", "905"), byID))
	})

	t.Run("e-part-of-walk", func(t *testing.T) {
		t.Parallel()
		tuple := func(id int, fromKind, fromID, toKind, toID, xmin string) famMiscTestRow {
			return famMiscTestRow{key: "id=" + strconv.Itoa(id), xmin: xmin, cols: map[string]any{"id": id, "from_kind": fromKind, "from_id": fromID, "kind": "part_of", "to_kind": toKind, "to_id": toID}}
		}
		snap := func(xmin, lensArtifact, docName string, extra ...famMiscTestRow) identifierEffectSnapshot {
			return famMiscTestSnapshot(t, map[string]famMiscTestTable{
				"graph_tuples": {pk: []string{"id"}, rows: append([]famMiscTestRow{
					tuple(1, "finding", "n0", "lens", "n1", xmin),
					tuple(2, "lens", "n1", "lens", "n2", xmin),
					tuple(3, "lens", "n2", "block", "doc#b1", xmin),
				}, extra...)},
				"graph_nodes": {pk: []string{"kind", "id"}, rows: []famMiscTestRow{
					{key: "kind=lens,id=n2", xmin: xmin, cols: map[string]any{"kind": "lens", "id": "n2", "attributes": map[string]any{"artifact_id": lensArtifact}}},
				}},
				"artifacts": {pk: []string{"id"}, rows: []famMiscTestRow{
					{key: "id=A", xmin: xmin, cols: map[string]any{"id": "A", "ref_key": "doc", "name": docName}},
				}},
			})
		}
		sites := []famMiscReadSite{
			{Table: "graph_tuples", Pos: "reasoning_nodes.go:132", Rule: famMiscReadKeyed, Keys: []string{"from_id"}},
			{Table: "graph_nodes", Pos: "reasoning_nodes.go:178", Rule: famMiscReadKeyed, Keys: []string{"id"}, Match: map[string][]string{"kind": {"lens"}}},
			{Table: "artifacts", Pos: "reasoning_nodes.go:178", Rule: famMiscReadKeyed, Keys: []string{"ref_key"}},
		}
		run := func(path string, own, shared identifierEffectSnapshot) *identifierMixedBuildRecord {
			c := famMiscTestCase(own, shared, sites...)
			req := identifierBuiltRequest{Method: http.MethodPost, Path: path}
			c.reqs = [2]identifierBuiltRequest{req, req}
			rec, _ := check(c, nil)
			return rec
		}
		const start = "/api/v1/findings/n0/settle"
		own := snap("1100", "A", "handbook")
		comparable(t, "a walk alike on both sides, beside a tuple out of a node it never reaches that the shared database holds",
			run(start, own, snap("950", "A", "handbook", tuple(9, "lens", "elsewhere", "lens", "n9", "900"))))
		notComparable(t, "a lens two steps into the walk, changed on B-shared", run(start, own, snap("950", "B", "handbook")),
			row("graph_nodes", "kind=lens,id=n2", "B-shared", famMiscPriorHWrites, "read reasoning_nodes.go:178"))
		notComparable(t, "the document of the foot's address, owner#block, changed on B-shared", run(start, own, snap("950", "A", "handbook, renamed")),
			row("artifacts", "id=A", "B-shared", famMiscPriorHWrites, "read reasoning_nodes.go:178"))
		comparable(t, "the same lens changed where the request carries no node of the walk", run("/api/v1/findings/n7/settle", own, snap("950", "B", "handbook")))
	})
}

// TestMixedBuildPriorStateComparesTheResolvedViewer holds the prior-state check's reading of
// access.Resolve's VisibleProjectsSQL (ruling 834e1d1c) to comparing the two viewers B's code
// computes in place of the read's rows: a project the shared database alone holds that the request
// carries no key of leaves the case comparable, and the case fails by name where AnyPrivate or held
// differs, or where the request's own project is missing from one side's Sees. Without the Sees
// comparison the own project's difference would go unseen.
func TestMixedBuildPriorStateComparesTheResolvedViewer(t *testing.T) {
	t.Parallel()
	project := func(key, xmin string) famMiscTestRow {
		return famMiscTestRow{key: "key=" + key, xmin: xmin, cols: map[string]any{"key": key, "visibility": "public"}}
	}
	snap := func(rows ...famMiscTestRow) identifierEffectSnapshot {
		return famMiscTestSnapshot(t, map[string]famMiscTestTable{"projects": {pk: []string{"key"}, rows: rows}})
	}
	own, shared := snap(project("FMXB", "1100")), snap(project("FMXB", "950"), project("FMXH", "900"))
	req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/projects/FMXB/issues"}
	run := func(ownViewer, sharedViewer famMiscViewer) (*identifierMixedBuildRecord, *identifierMixedBuildSelection) {
		c := famMiscTestCase(own, shared, famMiscTestSite("projects", famMiscResolvePos))
		c.reqs = [2]identifierBuiltRequest{req, req}
		c.viewers = [2]*famMiscViewer{&ownViewer, &sharedViewer}
		return famMiscPriorState(c, newIdentifierIDBinder())
	}
	named := func(t *testing.T, what string, rec *identifierMixedBuildRecord, key, side string) {
		t.Helper()
		want := identifierMixedBuildRow{Table: famMiscViewerTable, KeySHA256: sha256HexString(key)[:16], Side: side, Class: famMiscPriorUnclassed, Reasons: []string{"read " + famMiscResolvePos}}
		if rec == nil || !slices.ContainsFunc(rec.Rows, func(r identifierMixedBuildRow) bool { return famMiscRowsEqual(r, want) }) {
			t.Errorf("%s must record a difference naming %s on %s: %+v", what, key, side, rec)
			return
		}
		t.Logf("must-fail control %s: rows %+v", what, rec.Rows)
	}
	rec, sel := run(famMiscViewer{Sees: []string{"FMXB"}}, famMiscViewer{Sees: []string{"FMXB", "FMXH"}})
	if rec != nil {
		t.Errorf("viewers alike but for a project the request carries no key of, with its row on the shared database alone, must leave no row differing: %+v", *rec)
	}
	if sel == nil || sel.Sides[0].Viewer == nil || sel.Sides[0].Viewer.SeesKept != 1 || sel.Sides[1].Viewer.Sees != 2 || sel.Sides[1].Viewer.SeesKept != 1 {
		t.Errorf("each side's record must carry its viewer and the one project the comparison kept: %+v", sel)
	}
	rec, _ = run(famMiscViewer{Sees: []string{"FMXB"}}, famMiscViewer{Sees: []string{"FMXB"}, AnyPrivate: true})
	named(t, "AnyPrivate differing", rec, "any_private=true", "B-shared")
	rec, _ = run(famMiscViewer{Sees: []string{"FMXB"}, Held: true}, famMiscViewer{Sees: []string{"FMXB"}})
	named(t, "held differing", rec, "held=true", "B-own")
	missing := [2]famMiscViewer{{Sees: []string{"FMXB"}}, {Sees: []string{"FMXH"}}}
	rec, _ = run(missing[0], missing[1])
	named(t, "the request's own project missing from B-shared's Sees", rec, "sees=FMXB", "B-own")
	if flags := famMiscViewerFlagDiffs(missing); len(flags) != 0 {
		t.Errorf("the flags alone must not see the own project's difference: %+v", flags)
	} else {
		t.Logf("must-fail control the Sees comparison removed: with Restricted, AnyPrivate and held alone the case would be compared while its own project is missing from B-shared's Sees")
	}
}

// TestMixedBuildPriorStateComparesPersonClauseAnswers holds the prior-state check's reading of
// access.PersonClause to comparing its answers on each side, for the logins the closure carries, in
// place of its rows: the request's own person passing on one side alone fails by name, a person no
// closure names leaves the case comparable, and a side that cannot answer fails naming its error.
// Without the comparison its sites alone would hold rows that are alike, and the case would be
// compared.
func TestMixedBuildPriorStateComparesPersonClauseAnswers(t *testing.T) {
	t.Parallel()
	person := func(email string) famMiscTestRow {
		return famMiscTestRow{key: "email=" + email, xmin: "700", cols: map[string]any{"email": email, "member_kind": "full"}}
	}
	snap := famMiscTestSnapshot(t, map[string]famMiscTestTable{"people": {pk: []string{"email"}, rows: []famMiscTestRow{person(idRefPersonEmail)}}})
	req := identifierBuiltRequest{Method: http.MethodGet, Path: "/api/v1/people"}
	answers := func(passes map[string]bool, err error) func([]string) (map[string]bool, error) {
		return func([]string) (map[string]bool, error) { return passes, err }
	}
	run := func(own, shared func([]string) (map[string]bool, error)) *identifierMixedBuildRecord {
		c := famMiscTestCase(snap, snap, famMiscTestSite("people", famMiscPersonClausePos))
		c.reqs = [2]identifierBuiltRequest{req, req}
		if own != nil && shared != nil {
			c.personClause = [2]func([]string) (map[string]bool, error){own, shared}
		}
		rec, _ := famMiscPriorState(c, newIdentifierIDBinder())
		return rec
	}
	named := func(t *testing.T, what string, rec *identifierMixedBuildRecord, key, side string) {
		t.Helper()
		want := identifierMixedBuildRow{Table: famMiscPersonClauseTable, KeySHA256: sha256HexString(key)[:16], Side: side, Class: famMiscPriorUnclassed, Reasons: []string{"read " + famMiscPersonClausePos}}
		if rec == nil || !slices.ContainsFunc(rec.Rows, func(r identifierMixedBuildRow) bool { return famMiscRowsEqual(r, want) }) {
			t.Errorf("%s must record a difference naming %s on %s: %+v", what, key, side, rec)
			return
		}
		t.Logf("must-fail control %s: rows %+v", what, rec.Rows)
	}
	const other = "zed@example.test"
	if rec := run(answers(map[string]bool{idRefPersonEmail: true, other: true}, nil), answers(map[string]bool{idRefPersonEmail: true}, nil)); rec != nil {
		t.Errorf("answers alike for every login the closure carries, apart for a person no closure names, must leave no row differing: %+v", *rec)
	}
	differing := [2]func([]string) (map[string]bool, error){answers(map[string]bool{idRefPersonEmail: true}, nil), answers(map[string]bool{}, nil)}
	named(t, "the request's own person missing from B-shared's answers", run(differing[0], differing[1]), "passes="+idRefPersonEmail, "B-own")
	failed := errors.New("evaluate PersonClause: relation \"projects\" does not exist")
	named(t, "a side that cannot answer", run(differing[0], answers(nil, failed)), "error="+failed.Error(), "B-shared")
	if rec := run(nil, nil); rec != nil {
		t.Errorf("with no answers to compare, its sites hold rows alike: %+v", *rec)
	} else {
		t.Logf("must-fail control the PersonClause comparison removed: the case would be compared while the request's own person passes on B-own alone")
	}
}

// TestMixedBuildReadsTheViewerFromThePriorState holds famMiscReadViewer to answering
// VisibleProjectsSQL over a side's prior state, not its live tables: a project the prior state
// lacks is not seen, a private project counts in AnyPrivate and is seen only where the credential
// lists it, which holds the list; and a prior state lacking one of the tables it reads fails by
// name. It holds famMiscReadPersonClause alike: for a restricted viewer, PersonClause passes its
// own person and a full member who sees a project it sees, no one else, and not a member the prior
// state lacks.
func TestMixedBuildReadsTheViewerFromThePriorState(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := context.Background()
	const member, nobody = "zed@example.test", "nobody@example.test"
	if _, err := st.Pool.Exec(ctx, `INSERT INTO people (email, member_kind) VALUES ($1, 'full')`, member); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, `INSERT INTO projects (key, name, default_assignee) VALUES ('FMXB', 'B', $1), ('FMXP', 'P', $1)`, idRefPersonEmail); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, `UPDATE projects SET visibility = 'private' WHERE key = 'FMXP'`); err != nil {
		t.Fatal(err)
	}
	prior := identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{}}
	for _, table := range famMiscViewerTables {
		rows, err := st.Pool.Query(ctx, fmt.Sprintf(`SELECT row_to_json(t)::text FROM %s t`, pgx.Identifier{table}.Sanitize()))
		if err != nil {
			t.Fatal(err)
		}
		snap := identifierSnapshotTable{Rows: map[string]map[string]json.RawMessage{}}
		for rows.Next() {
			var text string
			var row map[string]json.RawMessage
			if err := rows.Scan(&text); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(text), &row); err != nil {
				t.Fatal(err)
			}
			snap.Rows[strconv.Itoa(len(snap.Rows))] = row
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		prior.Rows[table] = snap
	}
	broker := func(listed ...string) famMiscViewerParams {
		person := idRefPersonEmail
		return famMiscViewerParams{person: &person, broker: true, agent: true, listed: listed, resolved: true}
	}
	v, err := famMiscReadViewer(ctx, st.Pool, prior, broker())
	if err != nil || !slices.Contains(v.Sees, "FMXB") || slices.Contains(v.Sees, "FMXP") || !v.AnyPrivate || v.Restricted || v.Held {
		t.Errorf("a broker token listing nothing must see the public project and not the private one, with AnyPrivate and no held list: %+v %v", v, err)
	}
	if v, err := famMiscReadViewer(ctx, st.Pool, prior, broker("FMXP")); err != nil || !slices.Contains(v.Sees, "FMXP") || !v.Held {
		t.Errorf("a broker token listing the private project its person owns must see it and hold its list: %+v %v", v, err)
	}
	lacking := identifierEffectSnapshot{Rows: maps.Clone(prior.Rows)}
	projects := identifierSnapshotTable{Rows: map[string]map[string]json.RawMessage{}}
	for key, row := range prior.Rows["projects"].Rows {
		if string(row["key"]) != `"FMXB"` {
			projects.Rows[key] = row
		}
	}
	lacking.Rows["projects"] = projects
	if v, err := famMiscReadViewer(ctx, st.Pool, lacking, broker()); err != nil || slices.Contains(v.Sees, "FMXB") {
		t.Errorf("a project the prior state lacks must not be seen, though the live table holds it: %+v %v", v, err)
	}
	restricted := famMiscRequestViewer(broker(), famMiscViewer{Sees: []string{"FMXB"}, Restricted: true})
	asked := []string{idRefPersonEmail, member, nobody}
	if got, err := famMiscReadPersonClause(ctx, st.Pool, prior, restricted, asked); err != nil || !got[idRefPersonEmail] || !got[member] || got[nobody] {
		t.Errorf("PersonClause for a restricted viewer must pass its own person and a full member who sees the public project it sees, and no one else: %v %v", got, err)
	}
	withoutMember := identifierEffectSnapshot{Rows: maps.Clone(prior.Rows)}
	people := identifierSnapshotTable{Rows: map[string]map[string]json.RawMessage{}}
	for key, row := range prior.Rows["people"].Rows {
		if string(row["email"]) != `"`+member+`"` {
			people.Rows[key] = row
		}
	}
	withoutMember.Rows["people"] = people
	if got, err := famMiscReadPersonClause(ctx, st.Pool, withoutMember, restricted, asked); err != nil || got[member] {
		t.Errorf("a full member the prior state lacks must not pass, though the live table holds them: %v %v", got, err)
	}
	delete(lacking.Rows, "people")
	if _, err := famMiscReadViewer(ctx, st.Pool, lacking, broker()); err == nil || !strings.Contains(err.Error(), "people") {
		t.Errorf("a prior state lacking a table the read reads must fail naming it: %v", err)
	} else {
		t.Logf("must-fail control a prior state lacking people: %v", err)
	}
}

// TestMixedBuildHeadBuildsInAProjectOfItsOwn holds the field-row builders' project to the one every
// build of an entry and form shares, B's, B-own's and the keyed W seeds', except for a seq
// fieldRowOwnProject names, mixed-build's H request, which takes a project of its own until it is
// released, under parallel cases.
func TestMixedBuildHeadBuildsInAProjectOfItsOwn(t *testing.T) {
	t.Parallel()
	const tag, form = "r09-post-api-v1-projects-key-artifacts-name-json", "interior"
	base := fieldRowIsolatedProjectKey(tag, form, 1_000_001)
	if other := fieldRowIsolatedProjectKey(tag, form, 1_000_002); other != base {
		t.Fatalf("two builds of one entry and form must share a project: %s, %s", base, other)
	}
	var wg sync.WaitGroup
	keys := make([]string, 8)
	for i := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			seq := int64(2_000_000 + i)
			release := fieldRowOwnProject(seq)
			defer release()
			keys[i] = fieldRowIsolatedProjectKey(tag, form, seq)
		}()
	}
	wg.Wait()
	seen := map[string]bool{base: true}
	for i, key := range keys {
		if seen[key] {
			t.Errorf("H's build of seq %d must take a project of its own, not %s", 2_000_000+i, key)
		}
		seen[key] = true
	}
	if after := fieldRowIsolatedProjectKey(tag, form, 2_000_000); after != base {
		t.Errorf("a released seq must build in the shared project again: %s, want %s", after, base)
	}
}

// famMiscMixedHookPair serves the mixed-build test-hook entries. Their routes answer only where the
// agent stream is the in-memory relay a hook stack runs (DISPATCH_TEST_HOOKS without NATS); a
// NATS-backed H or B answers them 503 STREAM_UNAVAILABLE. H's hook stack migrates a database of its
// own and B's hook stack serves it beside H; own is a B hook stack on that database's copy, taken
// before H booted on it (famMiscReference).
func famMiscMixedHookPair(t *testing.T, h *identifierRefusalsHarness, writers *famMiscWriterLog, headProject, baseProject string) (head, base, own famMiscBuild) {
	t.Helper()
	db := storetest.Empty(t)
	reference := famMiscReference(t, db, "_ref")
	h.Rig.holdFillOn(db)
	h.Rig.holdFillOn(reference)
	headStack := startIdentifierRoleStackWith(t, h.Inputs.Head.Role+"-mixed-hook", h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: db, DisableNATS: true})
	baseStack := startIdentifierRoleStackWith(t, h.Inputs.Base.Role+"-mixed-hook", h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: db, DisableNATS: true})
	writers.setUp(t, headStack, "H", headProject)
	writers.setUp(t, baseStack, "B", baseProject)
	return famMiscBuild{name: "H", stack: headStack, beside: []*identifierRoleStack{baseStack}, project: headProject},
		famMiscBuild{name: "B", stack: baseStack, beside: []*identifierRoleStack{headStack}, project: baseProject},
		famMiscOwnOn(t, h, writers, "hook", reference, identifierStackOptions{DisableNATS: true}, baseProject)
}

// famMiscMixedGroupEntries are the mixed-build entries whose builder names the rows it seeds, or
// the rows its request writes, from the entry and form alone: a session group and its kept
// session, a created group's sessions, an external link's URL. Built a second time on one
// database, by B beside H or after the keyed family's W seeds of the same entries on upgraded,
// the request meets the first build's rows (409 SESSION_IN_GROUP or EXTERNAL_LINK_TAKEN). The
// remove entries' group also holds the lone-CR member the request names, a legacy row as the
// warning release stored it.
var famMiscMixedGroupEntries = map[string]bool{
	"r07-patch-api-v1-issues-key-external-links-url":       true,
	"r07-patch-api-v2-issues-key-external-links-url-plain": true,
	"r11-post-api-v1-delivery-session-groups-name":         true,
	"r11-post-api-v2-session-groups-name":                  true,
	"r11-patch-api-v1-delivery-session-groups-id-name":     true,
	"r11-patch-api-v2-session-groups-id-name":              true,
	"r12-post-api-v1-delivery-session-groups-sessions":     true,
	"r12-post-api-v2-session-groups-sessions":              true,
	"r12-patch-api-v1-delivery-session-groups-id-add":      true,
	"r12-patch-api-v2-session-groups-id-add":               true,
	"r12-patch-api-v1-delivery-session-groups-id-remove":   true,
	"r12-patch-api-v2-session-groups-id-remove":            true,
}

// famMiscMixedGroupPair builds each of entries' control-form request on W, once, on a database of
// its own, the entries in their order: W writes the rows each builder seeds as the warning release
// wrote them, and stops before any other process starts. The database is then copied
// (famMiscReference): B starts first on the database, migrates it and takes its events outbox's
// publisher hold (famMiscAwaitOutboxHold), so B's process publishes the events of B's requests to
// B's own NATS as B-own's does on the copy, and H then serves the database beside B; B alone
// migrates the copy and answers there as own. The copy holds W's rows with their ids and xmins, so
// each request, by entry ID, serves both databases, with the window of W's build as its seed on
// both.
func famMiscMixedGroupPair(t *testing.T, h *identifierRefusalsHarness, writers *famMiscWriterLog, builders map[string]registeredEntryBuilder, headProject, baseProject string, entries []identifierInventoryEntry) (head, base, own famMiscBuild, seeds map[string]famMiscSeeded) {
	t.Helper()
	db := storetest.Empty(t)
	h.Rig.holdFillOn(db)
	seeds = func() map[string]famMiscSeeded {
		w := startIdentifierRoleStackWith(t, h.Inputs.Warning.Role+"-mixed-groups", h.Inputs.Warning, h.Rig, identifierStackOptions{DatabaseURL: db})
		defer w.stop(t)
		built := map[string]famMiscSeeded{}
		for _, entry := range entries {
			reg, ok := builders[entry.ID]
			form := famKeyedControlForm(entry)
			if !ok || form == "" || !slices.Contains(reg.Forms, form) {
				continue
			}
			seq := h.caseCounter.Add(1)
			t.Run(entry.ID+"/w-seed", func(t *testing.T) {
				w.quiesce(t, "mixed-build group W before "+entry.ID)
				ctx := context.Background()
				before, err := identifierReadXact(ctx, w.Pool)
				if err != nil {
					t.Fatalf("mixed-build/%s/w-seed: %v", entry.ID, err)
				}
				req := reg.Builder(t, &identifierCaseEnv{Stack: w, Project: headProject, Form: form, Seq: seq}, entry, form)
				after, err := identifierReadXact(ctx, w.Pool)
				if err != nil {
					t.Fatalf("mixed-build/%s/w-seed: %v", entry.ID, err)
				}
				built[entry.ID] = famMiscSeeded{req: req, window: identifierXactWindow{Before: before, After: after}}
			})
		}
		w.quiesce(t, "mixed-build group W seeds")
		return built
	}()
	reference := famMiscReference(t, db, "_ref")
	h.Rig.holdFillOn(reference)
	baseStack := startIdentifierRoleStackWith(t, h.Inputs.Base.Role+"-mixed-groups", h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: db})
	famMiscAwaitOutboxHold(t, baseStack)
	headStack := startIdentifierRoleStackWith(t, h.Inputs.Head.Role+"-mixed-groups", h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: db})
	ownStack := startIdentifierRoleStackWith(t, h.Inputs.Base.Role+"-mixed-groups-own", h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: reference})
	writers.started(t, baseStack, "B")
	writers.started(t, headStack, "H")
	writers.started(t, ownStack, "B")
	return famMiscBuild{name: "H", stack: headStack, beside: []*identifierRoleStack{baseStack}, project: headProject},
		famMiscBuild{name: "B", stack: baseStack, beside: []*identifierRoleStack{headStack}, project: baseProject, holdsOutbox: true, startedFirst: true},
		famMiscBuild{name: "B-own", stack: ownStack, project: baseProject}, seeds
}

// famMiscOutboxHold is the events outbox's publisher hold (outbox/lease.go:22 at B ccd91893 and
// H): of the processes serving one database, its holder alone publishes the database's events, to
// its own NATS.
const famMiscOutboxHold = "dispatch-outbox"

// famMiscOutboxTakeBound is how long a process started alone on its database may take to hold
// famMiscOutboxHold: five times the hold's 6 s TTL (identifierOwnHolds), within which a hold the
// stopped W left behind lapses and the new process's outbox takes it.
const famMiscOutboxTakeBound = 30 * time.Second

// famMiscHoldRow is a database's row of famMiscOutboxHold: whether it has one, its holder, and
// whether its expiry is still ahead on the database's clock.
type famMiscHoldRow struct {
	held, live bool
	holder     string
}

// famMiscReadOutboxHold reads s's database's row of famMiscOutboxHold.
func famMiscReadOutboxHold(t *testing.T, s *identifierRoleStack) famMiscHoldRow {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var row famMiscHoldRow
	err := s.Pool.QueryRow(ctx, `SELECT holder::text, expires_at > now() FROM duty_holds WHERE name = $1`, famMiscOutboxHold).Scan(&row.holder, &row.live)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return famMiscHoldRow{}
	case err != nil:
		t.Fatalf("%s: read the publisher hold %s: %v", s.Role, famMiscOutboxHold, err)
	}
	row.held = true
	return row
}

// famMiscOutboxHeldBy is nil where output, a Dispatch process's log, records the process's take of
// famMiscOutboxHold ("dispatch outbox: took the publisher hold", outbox/lease.go:501 at B ccd91893
// and H, naming the instance the take writes as the hold's holder, :402) with no later loss or
// release of it (:516, :520), and row, the database's hold, is live under that instance; otherwise
// it names what does not hold.
func famMiscOutboxHeldBy(output string, row famMiscHoldRow) error {
	var instance string
	holding := false
	for line := range strings.Lines(output) {
		takes := strings.Contains(line, `msg="dispatch outbox: took the publisher hold"`)
		if !takes && !strings.Contains(line, `msg="dispatch outbox: lost the publisher hold"`) && !strings.Contains(line, `msg="dispatch outbox: released the publisher hold"`) {
			continue
		}
		for _, attr := range logAttribute.FindAllStringSubmatch(line, -1) {
			if attr[1] == "instance" {
				instance = strings.Trim(attr[2], `"`)
			}
		}
		holding = takes
	}
	switch {
	case instance == "":
		return fmt.Errorf("the process logged no take of the publisher hold %s", famMiscOutboxHold)
	case !holding:
		return fmt.Errorf("the process, instance %s, logged losing or releasing the publisher hold %s after its last take", instance, famMiscOutboxHold)
	case !row.held:
		return fmt.Errorf("the database has no row of the publisher hold %s", famMiscOutboxHold)
	case row.holder != instance:
		return fmt.Errorf("the publisher hold %s is held by %s, not by the process, whose instance %s logged its take", famMiscOutboxHold, row.holder, instance)
	case !row.live:
		return fmt.Errorf("the publisher hold %s of the process, instance %s, has lapsed", famMiscOutboxHold, instance)
	}
	return nil
}

// famMiscAwaitOutboxHold waits, up to famMiscOutboxTakeBound, until s's process holds its
// database's famMiscOutboxHold (famMiscOutboxHeldBy), and fails naming the last reading.
func famMiscAwaitOutboxHold(t *testing.T, s *identifierRoleStack) {
	t.Helper()
	r4PreparedPoll(t, s.Role+"'s process to hold the publisher hold "+famMiscOutboxHold, famMiscOutboxTakeBound, func() (string, bool) {
		if err := famMiscOutboxHeldBy(s.Process.Output.String(), famMiscReadOutboxHold(t, s)); err != nil {
			return err.Error(), false
		}
		return "held", true
	})
}

// famMiscRequireOutboxHold fails the case, named by label, unless s's process still holds its
// database's famMiscOutboxHold, read just before the capture of s's request.
func famMiscRequireOutboxHold(t *testing.T, label string, s *identifierRoleStack) {
	t.Helper()
	if err := famMiscOutboxHeldBy(s.Process.Output.String(), famMiscReadOutboxHold(t, s)); err != nil {
		t.Fatalf("%s: %s publishes its own requests' events only while its process holds the events outbox: %v", label, s.Role, err)
	}
}

// famMiscHandOutboxTo leaves base's process holding its database's famMiscOutboxHold where head's
// process, which started there first, holds it: head's process then stops by its own shutdown,
// which releases the hold (outbox/lease.go:520 at B ccd91893 and H) and wakes base's standby, and
// head's build starts again on the same database, without the GitHub App as the upgraded stack
// serves, only once base's process holds it (famMiscAwaitOutboxHold), so head's new process stands
// by. The stack keeps everything but its process (identifierRoleStack.relaunch).
func famMiscHandOutboxTo(t *testing.T, base, head *identifierRoleStack) {
	t.Helper()
	if famMiscOutboxHeldBy(base.Process.Output.String(), famMiscReadOutboxHold(t, base)) == nil {
		return
	}
	head.relaunch(t, false, func(*dispatchProcess) { famMiscAwaitOutboxHold(t, base) })
}

// famMiscBuild is one process the no-control cases send to, with the processes serving its database
// beside it, whose writers settle before each snapshot, and the project its builders seed in.
// holdsOutbox marks a B that shares its database with H and has NATS: its process holds the events
// outbox's publisher hold, so it publishes its own requests' events to its own NATS, and each
// capture of its requests requires that it still does (famMiscRequireOutboxHold). startedFirst marks
// a B that started on that database before H (famMiscMixedGroupPair, the App entries' stacks), so
// its start, not H's, is the first there after W's seeding.
type famMiscBuild struct {
	name         string
	stack        *identifierRoleStack
	beside       []*identifierRoleStack
	project      string
	holdsOutbox  bool
	startedFirst bool
}

// serving is every process serving b's database: b's own and those beside it.
func (b famMiscBuild) serving() []*identifierRoleStack {
	return append([]*identifierRoleStack{b.stack}, b.beside...)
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
	db := storetest.Empty(t)
	h.Rig.holdFillOn(db)
	w := startIdentifierRoleStackWith(t, h.Inputs.Warning.Role, h.Inputs.Warning, h.Rig, identifierStackOptions{DatabaseURL: db})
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
	hAns, hLogs, hBefore, hAfter, hWindow := famMiscSendSettled(t, settler, hb, label+"/H", hReq)
	for _, failure := range famMiscFailed(famMiscRefusalChecks(label+"/H", target.Status, target.Code, words, true, hReq, hAns, hLogs, hBefore, hAfter)) {
		t.Errorf("H %s/%s: %s", entry.ID, form, failure)
	}
	assertIdentifierHeadRefusal(t, label+"/H",
		identifierExpectedHeadRefusalOn(t, hb.stack, hReq, entry.Method, entry.Pattern, entry.Branch, hReq.Path, target.Status, target.Code, target.Field), hReq.Method, hAns, hWindow)
	famMiscAssertLeakControl(t, label+"/H", hReq)

	wb := builds["W"]
	wReq := famMiscBuildRequest(t, h, targetReg, wb, target, targetForm, "mixed-shadow-w")
	wAns, wLogs, wBefore, wAfter, _ := famMiscSendSettled(t, settler, wb, label+"/W", wReq)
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
	bAns, bLogs, bBefore, bAfter, _ := famMiscSendSettled(t, settler, bb, label+"/B", bReq)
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
		if len(tokens) == 0 && r4StringHoldsLoneCR(session) && strings.Trim(session, "\r") != "" {
			req.UnprotectedLoneCR = actRowOwnSessionLoneCR(t, b.stack, false, session)
		}
		ans, logLines, before, after, _ := famMiscSendSettled(t, settler, b, label+"/"+form, req)
		enforcing := b.name == "H"
		for _, failure := range famMiscFailed(famMiscRefusalChecks(label+"/"+form, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", words, enforcing, req, ans, logLines, before, after)) {
			t.Errorf("%s %s/%s: %s", b.name, entry.ID, form, failure)
		}
		if enforcing && len(tokens) > 0 {
			famMiscAssertLeakControl(t, label+"/"+form, req)
		}
	}

	approve := actRowEnsurePersonalApproveToken(t, b.stack)
	session, _ := actRowSessionValue("ordinary", actRowCredPersonal, "")
	req := famMiscAgentTokenWrite(t, b.stack, entry, h.caseCounter.Add(1), session)
	req.Credential = credUnauthenticated
	req.Headers = http.Header{"Authorization": {"Bearer " + approve}}
	req.UserAgent = h.nextUserAgent("mixed-gate-control-" + b.name + "-" + entry.ID)
	ans, logLines, before, after, _ := famMiscSendSettled(t, settler, b, label+"/control", req)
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
// snapshots of every table and probe, and gives the answer's window too. The closing snapshot
// waits for the cursor workers alone (r4AwaitCursors): the table guard holds each cursor at or past
// every event the window wrote (identifierCursorViolations), and the keyword fill and the Legion
// facts loop move theirs only after the commit that wakes them, so a snapshot read right after an
// accepted write can find the window's event ahead of a cursor. No other writer is waited for, so
// the window still holds what an accepted write leaves for the workers it starts, such as its
// search_items_queue row. Where req carries a writer mark (identifierWriterTerms), it is read once
// the opening snapshot has taken the hold of the suggestion outcome sweep, which the closing one
// releases.
func famMiscSendSettled(t *testing.T, settler *famKeyedSettler, b famMiscBuild, label string, req identifierBuiltRequest) (httpAnswer, []string, identifierEffectSnapshot, identifierEffectSnapshot, identifierTimeWindow) {
	t.Helper()
	auth := famKeyedBuiltAuthorization(b.stack, req)
	settler.settle(t, label, b.stack, auth, req.ExtraTables, b.beside...)
	if b.holdsOutbox {
		famMiscRequireOutboxHold(t, label, b.stack)
	}
	before := captureEffectSnapshot(t, context.Background(), b.stack.Pool, b.stack.Probes, req.ExtraTables)
	if req.writerTerms != nil {
		req.writerTerms.read(b.stack.DatabaseURL)
	}
	ans, window, logLines := b.stack.sendBuilt(t, req)
	r4AwaitCursors(t, b.stack.Pool, label, before)
	after := captureEffectSnapshot(t, context.Background(), b.stack.Pool, b.stack.Probes, req.ExtraTables)
	return ans, logLines, before, after, window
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
		if identifierRequestHoldsLoneCR(req) {
			if places := identifierLoneCRPlaces(ans.body, ans.header, logLines, req.StructuredExceptions, identifierSentBackslashRValues(req)); len(places) != 0 {
				leaked = append(leaked, "a lone CR the request sent reaches the answer or lines at "+strings.Join(places, ", "))
			}
			identifierNoteLoneCRLayerScan(req)
		}
		checks = append(checks, famMiscNewCheck("no-leak", leaked))
	}
	effects := append(identifierSnapshotTableDiffs(before, after, nil), identifierSnapshotProbeDiffs(before, after, nil)...)
	return append(checks, famMiscNewCheck("no-effects", effects))
}

// TestShadowedAskRewordJudgesItsQueueRowAsAWrite holds a shadowed reword's windows, which wait
// after the request for the cursor workers alone (famMiscSendSettled), to the row the
// asks_search_items_queue trigger queues for the reworded ask
// (store/migrations/20261201082432_search_items_queue.up.sql:135-137): an accepted reword's queue
// row on W or B is a write of the route's compared set, so the table guard finds nothing outside
// that set, and the same row on H still fails the refusal's no-effect check, naming the table.
func TestShadowedAskRewordJudgesItsQueueRowAsAWrite(t *testing.T) {
	for _, pattern := range []string{"/api/v1/asks/{id}", "/api/v2/asks/{id}"} {
		t.Run(pattern, func(t *testing.T) {
			before := identifierEffectSnapshot{Tables: map[string]string{}, Unlisted: map[string]identifierTableFingerprint{}}
			after := identifierEffectSnapshot{Tables: map[string]string{}, Unlisted: map[string]identifierTableFingerprint{}}
			for _, table := range identifierWithTables(defaultSnapshotTables, identifierRouteWrites(http.MethodPatch, pattern)) {
				before.Tables[table], after.Tables[table] = "unchanged", "unchanged"
			}
			if _, compared := before.Tables["search_items_queue"]; compared {
				after.Tables["search_items_queue"], after.Counts = "queued", map[string]int{"search_items_queue": 1}
			} else {
				before.Unlisted["search_items_queue"] = identifierTableFingerprint{Rows: 0, Versions: "none"}
				after.Unlisted["search_items_queue"] = identifierTableFingerprint{Rows: 1, Versions: "queued"}
			}
			if guard := identifierTableGuard(before, after); len(guard) != 0 {
				t.Errorf("an accepted reword's own queue row must be no table outside its compared set: %v", guard)
			}
			refused := httpAnswer{status: http.StatusBadRequest, body: []byte(`{"error":"refused","code":"INVALID_IDENTIFIER"}`), header: http.Header{}}
			checks := famMiscRefusalChecks("PATCH "+pattern+"/H", http.StatusBadRequest, "INVALID_IDENTIFIER", nil, false, identifierBuiltRequest{}, refused, nil, before, after)
			failed := famMiscFailed(checks)
			if len(failed) != 1 || !strings.HasPrefix(failed[0], "no-effects: ") || !strings.Contains(failed[0], "table search_items_queue changed") {
				t.Errorf("a queue row on H must fail the no-effect check alone, naming search_items_queue: %v", failed)
			}
		})
	}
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
			stack := h.ensureUpgradedFromWarning(t)
			famMiscMu.Lock()
			seed := famMiscSeed
			famMiscMu.Unlock()
			if seed == nil || seed.HistoricalDocID == "" {
				t.Fatal("historical raw-CR W seed did not run")
			}
			docID, wantRaw := seed.HistoricalDocID, seed.HistoricalDocText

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
	// Each enforcement build's stop scans its whole stderr for these (identifierRoleStack.stop):
	// head's and head-upgraded's for the refused write and the paths this family sends them, and
	// the keyed, structured-member and stored-identifier stacks' for those families' seeds.
	h.Rig.protectTokens(forbidden...)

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
		tokens := h.Rig.protectedTokens()
		summary := map[string]any{
			"mode":          h.Inputs.Mode,
			"head_commit":   head.Health.Commit,
			"head_log_sha":  sha256HexString(head.Process.Output.String()),
			"checked_pairs": len(tokens),
		}
		summaryPath := filepath.Join(h.Inputs.EvidenceDir, "logs-evidence-summary.json")
		if err := os.WriteFile(summaryPath, append([]byte(famKeyedJSON(t, summary)), '\n'), 0o644); err != nil {
			t.Fatalf("write evidence summary: %v", err)
		}

		scannedFiles, findings, err := scanIdentifierEvidence(h.Inputs.EvidenceDir, tokens)
		if err != nil {
			t.Fatalf("walk evidence dir: %v", err)
		}
		t.Logf("scanned %d public evidence file(s) for %d protected token pair(s); findings=%d", scannedFiles, len(tokens), len(findings))
		if len(findings) != 0 {
			t.Errorf("public evidence leaked protected identifier: %s", formatLeakFindingsSummary(findings))
		}
	})
}
