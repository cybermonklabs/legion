//go:build e2e

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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
// at most three of this family's run beside the harness's.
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
	m := famMiscMixed{h: h, builders: builders, settler: newFamKeyedSettler(t), warningCodes: famKeyedWarningCodes(t), refusedOnBase: famMiscRefusedOnBaseControls(t, h)}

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
	base := famMiscBuild{name: "B", stack: baseOnUpgraded, beside: []*identifierRoleStack{upgraded}, project: baseProject, holdsOutbox: true}
	famMiscHandOutboxTo(t, baseOnUpgraded, upgraded)
	if len(plain) > 0 {
		if h.upgradedReference == "" {
			t.Fatal("mixed-build: the upgraded database was not copied before H booted on it, so B-own has no database")
		}
		own := famMiscOwnOn(t, h, "plain", h.upgradedReference, identifierStackOptions{}, baseProject)
		for _, entry := range plain {
			t.Run(entry.ID, func(t *testing.T) { m.runEntry(t, entry, head, base, own, nil) })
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
		hookHead, hookBase, hookOwn := famMiscMixedHookPair(t, h, headProject, baseProject)
		for _, entry := range hooked {
			t.Run(entry.ID, func(t *testing.T) { m.runEntry(t, entry, hookHead, hookBase, hookOwn, nil) })
		}
		hookOwn.stack.stop(t)
		hookBase.stack.stop(t)
		hookHead.stack.stop(t)
	}
	if len(grouped) > 0 {
		groupHead, groupBase, groupOwn, requests := famMiscMixedGroupPair(t, h, builders, headProject, baseProject, grouped)
		for _, entry := range grouped {
			t.Run(entry.ID, func(t *testing.T) {
				seeded, ok := requests[entry.ID]
				if !ok {
					t.Fatalf("mixed-build/%s: no request built on the warning build's database", entry.ID)
				}
				m.runEntry(t, entry, groupHead, groupBase, groupOwn, &seeded)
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
			reference := famMiscReference(t, db)
			appBase := famMiscStartGitHubOn(t, h, entry.ID, h.Inputs.Base.Role, h.Inputs.Base, db, entry.TestHook)
			if !entry.TestHook {
				famMiscAwaitOutboxHold(t, appBase)
			}
			appHead := famMiscStartGitHubOn(t, h, entry.ID, h.Inputs.Head.Role, h.Inputs.Head, db, entry.TestHook)
			appOwn := famMiscStartGitHubOn(t, h, entry.ID, h.Inputs.Base.Role+"-own", h.Inputs.Base, reference, entry.TestHook)
			famKeyedCreateProject(t, appHead, headProject)
			famKeyedCreateProject(t, appBase, baseProject)
			famKeyedCreateProject(t, appOwn, baseProject)
			m.runEntry(t, entry,
				famMiscBuild{name: "H", stack: appHead, beside: []*identifierRoleStack{appBase}, project: headProject},
				famMiscBuild{name: "B", stack: appBase, beside: []*identifierRoleStack{appHead}, project: baseProject, holdsOutbox: !entry.TestHook, startedFirst: true},
				famMiscBuild{name: "B-own", stack: appOwn, project: baseProject}, nil)
		})
	}
}

// famMiscMixed is what every mixed-build case reads.
type famMiscMixed struct {
	h             *identifierRefusalsHarness
	builders      map[string]registeredEntryBuilder
	settler       *famKeyedSettler
	warningCodes  map[string]string
	refusedOnBase map[string]bool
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
// request is built on its own stack, base's and own's with one seq.
func (m famMiscMixed) runEntry(t *testing.T, entry identifierInventoryEntry, head, base, own famMiscBuild, seeded *identifierBuiltRequest) {
	reg, ok := m.builders[entry.ID]
	if !ok {
		t.Fatalf("no registered builder for mixed-build refuses entry %s (%s %s field=%s branch=%s)",
			entry.ID, entry.Method, entry.Pattern, entry.Field, entry.Branch)
	}
	controlForm := famKeyedControlForm(entry)
	if controlForm == "" || !slices.Contains(reg.Forms, controlForm) {
		t.Fatalf("builder for %s does not register control form %q (registered=%v)", entry.ID, controlForm, reg.Forms)
	}
	identifierInventoryNoWToB(t, "W cannot boot on the database H migrated; B's answer there, beside H, is compared with B's on a copy of that database taken before H booted, which only B migrated (b-on-h-database)")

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
	target := head
	if m.refusedOnBase[entry.ID] {
		t.Logf("mixed-build/%s/head: control: the refused request goes to B, so its no-effect checks must fail", entry.ID)
		target = base
	}
	hAns, hLogs, before, after, hWindow := famMiscSendSettled(t, m.settler, target, "mixed-build/"+entry.ID+"/head", hReq)
	hWant := identifierExpectedHeadRefusalOn(t, entry.Method, entry.Pattern, entry.Branch, hReq.Path, entry.Status, entry.Code, entry.Field)
	famKeyedAssertHeadRefusal(t, "mixed-build/"+entry.ID+"/head", hWant, hReq.Method, hReq.SideTokens, hAns, hWindow, hLogs)
	assertEffectSnapshotEqual(t, "mixed-build/"+entry.ID+"/head", before, after)

	// A seeded request's state is as W wrote it after H's refusal, so B is sent the same request.
	var bReq identifierBuiltRequest
	var bSeq int64
	if seeded != nil {
		bReq = *seeded
	} else {
		bSeq = m.h.caseCounter.Add(1)
		bReq = reg.Builder(t, &identifierCaseEnv{Stack: base.stack, Project: base.project, Form: controlForm, Seq: bSeq}, entry, controlForm)
	}
	bReq.UserAgent = m.h.nextUserAgent("mixed-b-" + entry.ID)
	bReq.inventoryEffects = &identifierRequestEffectDelta{}
	var sharedPrior identifierEffectSnapshot
	bReq.priorState = &sharedPrior
	m.settler.settle(t, "mixed-build/"+entry.ID+"/base", base.stack, famKeyedBuiltAuthorization(base.stack, bReq), bReq.ExtraTables, base.beside...)
	if base.holdsOutbox {
		famMiscRequireOutboxHold(t, "mixed-build/"+entry.ID+"/base", base.stack)
	}
	bAns, _, bWindow, bRawLogs, bClocks := base.stack.sendBuiltWitnessed(t, bReq)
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
		ownReq = *seeded
	} else {
		ownReq = reg.Builder(t, &identifierCaseEnv{Stack: own.stack, Project: own.project, Form: controlForm, Seq: bSeq}, entry, controlForm)
	}
	servedFrom := head.stack.startXact
	if base.startedFirst {
		servedFrom = base.stack.startXact
	}
	m.compareWithOwn(t, entry, own, base, servedFrom, ownReq, bReq, famMiscSent{bAns, bWindow, bClocks, bPaired}, sharedPrior)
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
// the left (famMiscBOnHDatabase). It compares them only where the two databases held the route's
// tables alike before the two requests (famMiscPriorState), the check that the copy matched,
// sharedPrior as sharedReq's capture read shared's and hStart the transaction snapshot as the first
// process after W's seeding served it.
func (m famMiscMixed) compareWithOwn(t *testing.T, entry identifierInventoryEntry, own, shared famMiscBuild, hStart string, ownReq, sharedReq identifierBuiltRequest, sharedSent famMiscSent, sharedPrior identifierEffectSnapshot) {
	label := "mixed-build/" + entry.ID + "/base-own"
	ownReq.UserAgent = m.h.nextUserAgent("mixed-b-own-" + entry.ID)
	ownReq.inventoryEffects = &identifierRequestEffectDelta{}
	var ownPrior identifierEffectSnapshot
	ownReq.priorState = &ownPrior
	m.settler.settle(t, label, own.stack, famKeyedBuiltAuthorization(own.stack, ownReq), ownReq.ExtraTables, own.beside...)
	ownAns, _, ownWindow, _, ownClocks := own.stack.sendBuiltWitnessed(t, ownReq)
	ownSent := famMiscSent{ownAns, ownWindow, ownClocks, own.stack.sendPairedGETWitnessed(t, label, ownReq, ownAns, ownWindow, ownClocks)}
	if !famMiscJudgePriorState(t, entry.ID, famMiscPriorState(t, entry, own, shared, hStart, ownReq, sharedReq, ownPrior, sharedPrior), identifierInventoryEnabled(), identifierInventoryMixedBuild) {
		return
	}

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
	res := famMiscBOnHDatabase(ownObs, sharedObs, ownReq, sharedReq, binder, m.h.effectConfig(t, sharedReq))
	if !res.Equal {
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
// key from its project's next_number (api/issue_create.go:551-556 at B 7e7470c1, :554-559 at H),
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
// api/agent_tokens.go:452 at B 7e7470c1 and H, the row minted at :150).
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
// under its lease (legionfacts.Lease, legionfacts/consumer.go:28 at B 7e7470c1 and H), and a pass
// records the build of the process that ran it as issue_facts_computed.computed_build
// (markComputedWhole, consumer.go:1017, Deps.Build = processBuild(),
// startup_late_background.go:44), so on a database H serves beside B a row B's request owed can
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
// the pass's lease as each pass ends (duty/exclusive.go:431 at B 7e7470c1 and H), its time the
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
// as each pass ends (duty/exclusive.go:431 at B 7e7470c1 and H), the consumer's start and end
// lines of each pass, the end line with the events the pass consumed (legionfacts/consumer.go:406
// and :515), and the whole read's line (legion/whole_read.go:93), logged once its record has
// announced itself on the state channel the consumer wakes on (legion/store.go:302,
// cmd/dispatch/startup_wakes.go:61).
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
// other did not (famMiscPriorStateClass).
const (
	famMiscPriorWSeeds  = "w-seeds"
	famMiscPriorHWrites = "h-writes"
	famMiscPriorOther   = "other"
)

var famMiscPriorSides = [2]string{"B-own", "B-shared"}

// famMiscPriorStateTables is the route's tables whose rows a mixed-build request reads: those its
// inventory entry says its write changes, those its handler and the workers its request starts
// write (identifierRouteWrites), and the request's own compared and read tables.
func famMiscPriorStateTables(entry identifierInventoryEntry, req identifierBuiltRequest) []string {
	tables := identifierWithTables(entry.Effects, identifierRouteWrites(entry.Method, entry.Pattern))
	tables = identifierWithTables(tables, req.ExtraTables)
	return identifierWithTables(tables, req.ReadTables)
}

// famMiscPriorState is entry's not-comparable record where the rows of the route's tables
// (famMiscPriorStateTables) that the two B requests' captures read before them, ownPrior on own's
// database and sharedPrior on shared's, differ under refusal-build's B-to-H binders, the fixture
// tokens' (bindFixtureTokenRows) and those the rows' own pairing makes (famMiscPriorStateDiffs), or
// where a capture read none; nil where they agree. hStart is the transaction snapshot as the first
// process after W's seeding, H's or a B that started first (famMiscBuild.startedFirst), served
// shared's database (identifierRoleStack.startXact).
func famMiscPriorState(t *testing.T, entry identifierInventoryEntry, own, shared famMiscBuild, hStart string, ownReq, sharedReq identifierBuiltRequest, ownPrior, sharedPrior identifierEffectSnapshot) *identifierMixedBuildRecord {
	var unread []string
	for side, prior := range [2]identifierEffectSnapshot{ownPrior, sharedPrior} {
		if prior.Rows == nil {
			unread = append(unread, famMiscPriorSides[side])
		}
	}
	if len(unread) > 0 {
		rec := famMiscNotComparable(entry.ID, nil, unread, hStart, sharedPrior.XactEnd)
		return &rec
	}
	binder := newIdentifierIDBinder()
	bindFixtureTokenRows(t, own.stack, shared.stack, binder)
	tables := identifierWithTables(famMiscPriorStateTables(entry, ownReq), famMiscPriorStateTables(entry, sharedReq))
	diffs := famMiscPriorStateDiffs(ownPrior, sharedPrior, tables, binder)
	if len(diffs) == 0 {
		return nil
	}
	rec := famMiscNotComparable(entry.ID, diffs, nil, hStart, sharedPrior.XactEnd)
	return &rec
}

// famMiscPriorDiff is a row one side's prior state holds that pairs with no row of the other's: its
// table, key and xmin, and its side, 0 for B-own and 1 for B-shared.
type famMiscPriorDiff struct {
	table, key, xmin string
	side             int
}

// famMiscPriorStateDiffs is each row of tables that own's prior state or shared's holds and the
// other pairs with none of, once binder binds what is generated. Rows pair where their images
// agree: each value with every timestamp masked, each token binder holds replaced by its right-hand
// counterpart and each other UUID masked. A pair binds the UUIDs its two rows hold, in order, so
// rows pair first where exactly one row of each side has an image, whose bindings can tell apart
// rows a later image holds alike; once none pairs so, the rows of the first table with an image on
// both sides pair in key order. A pair whose UUIDs binder refuses, as not one to one, pairs neither.
func famMiscPriorStateDiffs(own, shared identifierEffectSnapshot, tables []string, binder *identifierIDBinder) []famMiscPriorDiff {
	type row struct {
		key, xmin       string
		value           map[string]any
		paired, refused bool
	}
	rows := [2]map[string][]*row{{}, {}}
	held := map[string]bool{}
	for side, snap := range [2]identifierEffectSnapshot{own, shared} {
		for _, table := range tables {
			got, ok := snap.Rows[table]
			if !ok {
				got, ok = snap.ReadRows[table]
			}
			if !ok {
				continue
			}
			held[table] = true
			for _, key := range slices.Sorted(maps.Keys(got.Rows)) {
				value := make(map[string]any, len(got.Rows[key]))
				for col, raw := range got.Rows[key] {
					decoded, err := decodeStrictJSON(raw)
					if err != nil {
						decoded = string(raw)
					}
					value[col] = decoded
				}
				rows[side][table] = append(rows[side][table], &row{key: key, xmin: got.XMin[key], value: value})
			}
		}
	}
	uuid := func(token string) bool { return identifierUUIDPattern.FindString(token) == token }
	var image func(v any, side int) any
	image = func(v any, side int) any {
		switch tv := v.(type) {
		case map[string]any:
			out := make(map[string]any, len(tv))
			for k, x := range tv {
				out[k] = image(x, side)
			}
			return out
		case []any:
			out := make([]any, len(tv))
			for i, x := range tv {
				out[i] = image(x, side)
			}
			return out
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
				case uuid(token):
					token = "\x00uuid"
				}
				b.WriteString(token)
			}
			return b.String()
		}
		return v
	}
	var bind func(table string, l, r any) error
	bind = func(table string, l, r any) error {
		switch lv := l.(type) {
		case map[string]any:
			rv, _ := r.(map[string]any)
			for _, k := range slices.Sorted(maps.Keys(lv)) {
				if err := bind(table, lv[k], rv[k]); err != nil {
					return err
				}
			}
		case []any:
			rv, _ := r.([]any)
			for i := range min(len(lv), len(rv)) {
				if err := bind(table, lv[i], rv[i]); err != nil {
					return err
				}
			}
		case string:
			rs, _ := r.(string)
			lt, rt := identifierEmbeddedTokens(lv), identifierEmbeddedTokens(rs)
			for i := range min(len(lt), len(rt)) {
				if uuid(lt[i]) && uuid(rt[i]) {
					if err := binder.BindPair(lt[i], rt[i], "b-on-h-database prior state "+table); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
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
				sig, _ := json.Marshal(image(r.value, side))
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
				if bind(table, l[i].value, r[i].value) != nil {
					l[i].refused, r[i].refused = true, true
					continue
				}
				l[i].paired, r[i].paired = true, true
			}
		}
		return took
	}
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
			break
		}
	}
	var diffs []famMiscPriorDiff
	for _, table := range names {
		for side := range 2 {
			for _, r := range rows[side][table] {
				if !r.paired {
					diffs = append(diffs, famMiscPriorDiff{table: table, key: r.key, xmin: r.xmin, side: side})
				}
			}
		}
	}
	return diffs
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

// famMiscPriorStateClass is the class of d. A row of B-own's is other: no writer of the shared
// database explains a row it lacks. A row of B-shared's whose xmin committed before hStart, the
// transaction snapshot as the first process after W's seeding (H's, or a B that started first)
// served that database, was written by W's seeding, its only writer before then, so B-own's copy
// should hold it too, and any later one by H's process or another serving beside it; a row whose
// xmin cannot be placed against hStart and sharedEnd, the shared capture's snapshot, is other.
func famMiscPriorStateClass(d famMiscPriorDiff, hStart, sharedEnd string) string {
	if d.side == 0 {
		return famMiscPriorOther
	}
	window := identifierXactWindow{Before: hStart, After: sharedEnd}
	x, err := strconv.ParseUint(d.xmin, 10, 64)
	if _, _, ok := window.bounds(); err != nil || !ok {
		return famMiscPriorOther
	}
	if window.xid32Own(x, true) {
		return famMiscPriorWSeeds
	}
	return famMiscPriorHWrites
}

// famMiscNotComparable is entry's record of a case not comparable for diffs, the rows its two
// databases held differently, or unread, the sides whose prior state no capture read: each row
// classed (famMiscPriorStateClass) and the first idRefMixedBuildRowsKept named. The case takes the
// first of other, h-writes and w-seeds any row has, an unread side counting as other, so no
// row the environment leaves unexplained is hidden under a class it explains.
func famMiscNotComparable(entry string, diffs []famMiscPriorDiff, unread []string, hStart, sharedEnd string) identifierMixedBuildRecord {
	rank := map[string]int{famMiscPriorWSeeds: 1, famMiscPriorHWrites: 2, famMiscPriorOther: 3}
	rec := identifierMixedBuildRecord{Entry: entry, Outcome: idRefMixedBuildNotComparable, RowsByClass: map[string]int{}, Unread: unread}
	if len(unread) > 0 {
		rec.Class = famMiscPriorOther
	}
	for _, d := range diffs {
		class := famMiscPriorStateClass(d, hStart, sharedEnd)
		rec.RowsByClass[class]++
		if rank[class] > rank[rec.Class] {
			rec.Class = class
		}
		if len(rec.Rows) < idRefMixedBuildRowsKept {
			rec.Rows = append(rec.Rows, identifierMixedBuildRow{Table: d.table, KeySHA256: sha256HexString(d.key)[:16], Side: famMiscPriorSides[d.side], Class: class})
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

// famMiscJudgePriorState records entry's mixed-build outcome on t's case through record and reports
// whether its two B answers may be compared: notComparable nil records the case compared, and any
// other never is. As a refusal-build comparison's verdict does (identifierWarningComparisonFailure),
// a case not comparable fails t unless the run collects (collect, the difference inventory on), which
// logs it beside its record in place of failing, since a collect run gathers what a ruling needs.
func famMiscJudgePriorState(t famMiscJudgeT, entry string, notComparable *identifierMixedBuildRecord, collect bool, record func(identifierInventoryT, identifierMixedBuildRecord)) bool {
	if notComparable == nil {
		record(t, identifierMixedBuildRecord{Entry: entry, Outcome: idRefMixedBuildCompared})
		return true
	}
	record(t, *notComparable)
	named := make([]string, 0, len(notComparable.Rows))
	for _, row := range notComparable.Rows {
		named = append(named, fmt.Sprintf("%s[sha256=%s] on %s (%s)", row.Table, row.KeySHA256, row.Side, row.Class))
	}
	msg := fmt.Sprintf("mixed-build/%s: not comparable (class %s): the route's tables held other rows on the two databases B answers on before B's requests, so B's two answers were not compared; rows by class %v, sides unread %v, first rows: %s",
		entry, notComparable.Class, notComparable.RowsByClass, notComparable.Unread, strings.Join(named, "; "))
	if collect {
		t.Logf("%s", msg)
	} else {
		t.Errorf("%s", msg)
	}
	return false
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

// TestMixedBuildPriorStateHoldsTheTwoDatabasesAlike holds the prior-state check of mixed-build's two
// databases to passing where the route's tables hold the same rows, generated ids and times apart,
// and to failing on a row one side holds alone, named by its table and key and classed by its
// writer, on a value no binding explains, and on an id the binder holds bound to another; a table
// outside the route's tables is not read.
func TestMixedBuildPriorStateHoldsTheTwoDatabasesAlike(t *testing.T) {
	t.Parallel()
	const (
		ownID, sharedID   = "0195d1a0-3242-7000-8000-0000000000a1", "0195d1a0-3242-7000-8000-0000000000b1"
		hStart, sharedEnd = "800:800:", "1000:1000:"
	)
	type held struct {
		row  map[string]any
		xmin string
	}
	snap := func(tables map[string]map[string]held) identifierEffectSnapshot {
		out := identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{}}
		for name, rows := range tables {
			table := identifierSnapshotTable{PrimaryKey: []string{"key"}, Rows: map[string]map[string]json.RawMessage{}, XMin: map[string]string{}}
			for key, r := range rows {
				cols := map[string]json.RawMessage{}
				for col, v := range r.row {
					cols[col], _ = json.Marshal(v)
				}
				table.Rows[key], table.XMin[key] = cols, r.xmin
			}
			out.Rows[name] = table
		}
		return out
	}
	issue := func(key, id, title, created, xmin string) map[string]held {
		return map[string]held{"key=" + key: {row: map[string]any{"key": key, "primary_artifact_id": id, "title": title, "created_at": created}, xmin: xmin}}
	}
	ownAt, sharedAt := "2026-12-19T12:00:00.000001+00:00", "2026-12-19T12:05:00.000002+00:00"
	own := snap(map[string]map[string]held{"issues": issue("FMXB-1", ownID, "Seeded", ownAt, "700")})
	shared := snap(map[string]map[string]held{"issues": issue("FMXB-1", sharedID, "Seeded", sharedAt, "900")})
	binder := newIdentifierIDBinder()
	if diffs := famMiscPriorStateDiffs(own, shared, []string{"issues"}, binder); len(diffs) != 0 {
		t.Fatalf("rows alike but for a generated id and a time must leave the case comparable: %v", diffs)
	}
	if _, ok := binder.match(ownID, sharedID); !ok {
		t.Fatal("the paired rows' generated ids must be bound")
	}

	seededRows := issue("FMXB-1", sharedID, "Seeded", sharedAt, "900")
	maps.Copy(seededRows, issue("WSEED-1", "0195d1a0-3242-7000-8000-0000000000b2", "W's", sharedAt, "700"))
	maps.Copy(seededRows, issue("HROW-1", "0195d1a0-3242-7000-8000-0000000000b3", "H's", sharedAt, "900"))
	seeded := snap(map[string]map[string]held{"issues": seededRows, "graph_nodes": issue("OUTSIDE-1", sharedID, "x", sharedAt, "900")})
	diffs := famMiscPriorStateDiffs(own, seeded, []string{"issues"}, newIdentifierIDBinder())
	rec := famMiscNotComparable("r01-seeded", diffs, nil, hStart, sharedEnd)
	want := []identifierMixedBuildRow{
		{Table: "issues", KeySHA256: sha256HexString("key=HROW-1")[:16], Side: "B-shared", Class: famMiscPriorHWrites},
		{Table: "issues", KeySHA256: sha256HexString("key=WSEED-1")[:16], Side: "B-shared", Class: famMiscPriorWSeeds},
	}
	if rec.Outcome != idRefMixedBuildNotComparable || rec.Class != famMiscPriorHWrites || !slices.Equal(rec.Rows, want) ||
		!maps.Equal(rec.RowsByClass, map[string]int{famMiscPriorWSeeds: 1, famMiscPriorHWrites: 1}) {
		t.Fatalf("a row on one side alone must make the case not comparable, named by its table and key and classed by its writer, and a table outside the route's tables must not be read: %+v", rec)
	}

	retitled := snap(map[string]map[string]held{"issues": issue("FMXB-1", sharedID, "Changed", sharedAt, "900")})
	if rec := famMiscNotComparable("r01-retitled", famMiscPriorStateDiffs(own, retitled, []string{"issues"}, newIdentifierIDBinder()), nil, hStart, sharedEnd); len(rec.Rows) != 2 || rec.Class != famMiscPriorOther {
		t.Fatalf("a value no binding explains must leave both rows unpaired, the case classed other: %+v", rec)
	}
	bound := newIdentifierIDBinder()
	if err := bound.BindPair(ownID, "0195d1a0-3242-7000-8000-0000000000b9", "elsewhere"); err != nil {
		t.Fatal(err)
	}
	if diffs := famMiscPriorStateDiffs(own, shared, []string{"issues"}, bound); len(diffs) != 2 {
		t.Fatalf("an id the binder holds bound to another must keep its rows apart: %v", diffs)
	}
	if rec := famMiscNotComparable("r01-unread", nil, []string{"B-own"}, hStart, sharedEnd); rec.Class != famMiscPriorOther || !slices.Equal(rec.Unread, []string{"B-own"}) {
		t.Fatalf("a side whose prior state no capture read must make the case not comparable: %+v", rec)
	}

	entry := identifierInventoryEntry{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/artifacts", Effects: []string{"artifacts", "events"}}
	tables := famMiscPriorStateTables(entry, identifierBuiltRequest{ExtraTables: []string{"comments"}, ReadTables: []string{"projects"}})
	for _, table := range []string{"artifacts", "events", "comments", "projects"} {
		if !slices.Contains(tables, table) {
			t.Errorf("the route's tables must hold %s: %v", table, tables)
		}
	}
	if slices.Contains(tables, "graph_tuples") {
		t.Errorf("the route's tables must hold no table the route does not name: %v", tables)
	}
}

// TestMixedBuildNotComparableCaseFails holds famMiscJudgePriorState to recording a case whose prior
// states differ as not comparable, never compared, and failing it, naming its rows, outside a
// collect run, where it can never be reported as passed; in a collect run to logging it, named, in
// place of failing; and to passing a comparable case on to its comparison.
func TestMixedBuildNotComparableCaseFails(t *testing.T) {
	t.Parallel()
	inv, err := newIdentifierDifferenceInventory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	record := func(c identifierInventoryT, rec identifierMixedBuildRecord) { inv.markMixedBuild(inv.bind(c, ""), rec) }
	judge := func(entry string, notComparable *identifierMixedBuildRecord, collect bool) (*famMiscFakeJudgeT, bool) {
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/" + entry}}
		compare := famMiscJudgePriorState(fake, entry, notComparable, collect, record)
		fake.end()
		return fake, compare
	}
	if alike, compare := judge("r01-alike", nil, false); !compare || alike.Failed() {
		t.Fatal("a case whose prior states agree must go on to its comparison unfailed")
	}
	named := "issues[sha256=" + sha256HexString("key=WSEED-1")[:16] + "] on B-shared (w-seeds)"
	notComparable := func(entry string) *identifierMixedBuildRecord {
		rec := famMiscNotComparable(entry, []famMiscPriorDiff{{table: "issues", key: "key=WSEED-1", xmin: "700", side: 1}}, nil, "800:800:", "1000:1000:")
		return &rec
	}
	if asserted, compare := judge("r01-asserted", notComparable("r01-asserted"), false); compare || !asserted.Failed() || len(asserted.errors) != 1 || !strings.Contains(asserted.errors[0], named) {
		t.Fatalf("outside a collect run a not-comparable case must fail, naming its rows, and never reach its comparison: %v", asserted.errors)
	}
	if collected, compare := judge("r01-collected", notComparable("r01-collected"), true); compare || collected.Failed() || len(collected.logs) != 1 ||
		!strings.Contains(collected.logs[0], named) || !strings.Contains(collected.logs[0], "class w-seeds") {
		t.Fatalf("a collect run must log a not-comparable case, named with its class and rows, in place of failing it, and never reach its comparison: %v %v", collected.errors, collected.logs)
	}
	sum, err := inv.writeSummary(nil)
	if err != nil {
		t.Fatal(err)
	}
	if mb := sum.MixedBuild; mb.CasesCompared != 1 || mb.CasesNotComparable != 2 || !slices.Equal(mb.NoComparableForm, []string{"r01-asserted", "r01-collected"}) ||
		sum.NotComparedByReason[idRefMixedBuildNotComparableReason] != 2 {
		t.Fatalf("each not-comparable case, collected or failed, must be recorded so and never counted compared: %+v", sum)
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
// creates there the project its builders seed in.
func famMiscOwnOn(t *testing.T, h *identifierRefusalsHarness, phase, reference string, opts identifierStackOptions, project string) famMiscBuild {
	t.Helper()
	opts.DatabaseURL = reference
	s := startIdentifierRoleStackWith(t, h.Inputs.Base.Role+"-mixed-"+phase+"-own", h.Inputs.Base, h.Rig, opts)
	famKeyedCreateProject(t, s, project)
	return famMiscBuild{name: "B-own", stack: s, project: project}
}

// famMiscReference copies source, the database a phase's H and B serve, for B-own, and answers the
// copy's URL. The copy is a file copy on source's server, taken once W has stopped and before any
// other build served source (famMiscReferenceRefusal), so it holds W's rows with their ids, a
// request built for source means the same there, and B alone migrates it. Like every test database
// it runs with JIT off; t's end drops it with force. A copy Postgres refuses fails t, naming the
// sessions still connected to source where that is why (famMiscReferenceFailure).
func famMiscReference(t *testing.T, source string) string {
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
	name := from + "_ref"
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
// two databases where, as a copy holds them, the route's tables hold W's rows with the same ids and
// xmins on both, beside a row each B wrote with an id of its own, so the case goes on to its
// comparison recorded compared; and to failing it, as w-seeds, where B-own lacks one of W's rows.
func TestMixedBuildPriorStateKeepsACopysEqualRowsComparable(t *testing.T) {
	t.Parallel()
	const hStart, sharedEnd = "800:800:", "1000:1000:"
	type held struct{ key, id, xmin, at string }
	snap := func(rows ...held) identifierEffectSnapshot {
		table := identifierSnapshotTable{PrimaryKey: []string{"key"}, Rows: map[string]map[string]json.RawMessage{}, XMin: map[string]string{}}
		for _, r := range rows {
			cols := map[string]json.RawMessage{}
			for col, v := range map[string]string{"key": r.key, "id": r.id, "created_at": r.at} {
				cols[col], _ = json.Marshal(v)
			}
			table.Rows["key="+r.key], table.XMin["key="+r.key] = cols, r.xmin
		}
		return identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{"issues": table}}
	}
	const seededAt = "2026-12-19T12:00:00.000001+00:00"
	wClaim := held{"FMSC-1", "0195d1a0-3242-7000-8000-0000000000c1", "700", seededAt}
	wState := held{"FMSC-2", "0195d1a0-3242-7000-8000-0000000000c2", "701", seededAt}
	ownProject := held{"FMXB-1", "0195d1a0-3242-7000-8000-0000000000a1", "1200", "2026-12-19T12:05:00.000001+00:00"}
	sharedProject := held{"FMXB-1", "0195d1a0-3242-7000-8000-0000000000b1", "950", "2026-12-19T12:06:00.000002+00:00"}
	shared := snap(wClaim, wState, sharedProject)
	judge := func(own identifierEffectSnapshot) (*famMiscFakeJudgeT, bool, []identifierMixedBuildRecord) {
		var notComparable *identifierMixedBuildRecord
		if diffs := famMiscPriorStateDiffs(own, shared, []string{"issues"}, newIdentifierIDBinder()); len(diffs) > 0 {
			rec := famMiscNotComparable("r07-copy", diffs, nil, hStart, sharedEnd)
			notComparable = &rec
		}
		var recorded []identifierMixedBuildRecord
		fake := &famMiscFakeJudgeT{fakeInventoryT: fakeInventoryT{name: "TestIdentifierRefusalsLive/mixed-build/r07-copy"}}
		compare := famMiscJudgePriorState(fake, "r07-copy", notComparable, false, func(_ identifierInventoryT, rec identifierMixedBuildRecord) { recorded = append(recorded, rec) })
		return fake, compare, recorded
	}
	if fake, compare, recorded := judge(snap(wClaim, wState, ownProject)); !compare || fake.Failed() || len(recorded) != 1 || recorded[0].Outcome != idRefMixedBuildCompared {
		t.Fatalf("W's rows held alike, ids and xmins included, must leave the case comparable and record it compared: compare=%t errors=%v recorded=%+v", compare, fake.errors, recorded)
	}
	fake, compare, recorded := judge(snap(wClaim, ownProject))
	if compare || !fake.Failed() || len(recorded) != 1 || recorded[0].Outcome != idRefMixedBuildNotComparable || recorded[0].Class != famMiscPriorWSeeds ||
		!slices.Equal(recorded[0].Rows, []identifierMixedBuildRow{{Table: "issues", KeySHA256: sha256HexString("key=FMSC-2")[:16], Side: "B-shared", Class: famMiscPriorWSeeds}}) {
		t.Fatalf("a W row the copy lacks must make the case not comparable as w-seeds, naming the row, and fail it: compare=%t errors=%v recorded=%+v", compare, fake.errors, recorded)
	}
}

// famMiscMixedHookPair serves the mixed-build test-hook entries. Their routes answer only where the
// agent stream is the in-memory relay a hook stack runs (DISPATCH_TEST_HOOKS without NATS); a
// NATS-backed H or B answers them 503 STREAM_UNAVAILABLE. H's hook stack migrates a database of its
// own and B's hook stack serves it beside H; own is a B hook stack on that database's copy, taken
// before H booted on it (famMiscReference).
func famMiscMixedHookPair(t *testing.T, h *identifierRefusalsHarness, headProject, baseProject string) (head, base, own famMiscBuild) {
	t.Helper()
	db := storetest.Empty(t)
	reference := famMiscReference(t, db)
	headStack := startIdentifierRoleStackWith(t, h.Inputs.Head.Role+"-mixed-hook", h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: db, DisableNATS: true})
	baseStack := startIdentifierRoleStackWith(t, h.Inputs.Base.Role+"-mixed-hook", h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: db, DisableNATS: true})
	famKeyedCreateProject(t, headStack, headProject)
	famKeyedCreateProject(t, baseStack, baseProject)
	return famMiscBuild{name: "H", stack: headStack, beside: []*identifierRoleStack{baseStack}, project: headProject},
		famMiscBuild{name: "B", stack: baseStack, beside: []*identifierRoleStack{headStack}, project: baseProject},
		famMiscOwnOn(t, h, "hook", reference, identifierStackOptions{DisableNATS: true}, baseProject)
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
// migrates the copy and answers there as own. The copy holds W's rows with their ids, so each
// request, by entry ID, serves both databases.
func famMiscMixedGroupPair(t *testing.T, h *identifierRefusalsHarness, builders map[string]registeredEntryBuilder, headProject, baseProject string, entries []identifierInventoryEntry) (head, base, own famMiscBuild, requests map[string]identifierBuiltRequest) {
	t.Helper()
	db := storetest.Empty(t)
	requests = func() map[string]identifierBuiltRequest {
		w := startIdentifierRoleStackWith(t, h.Inputs.Warning.Role+"-mixed-groups", h.Inputs.Warning, h.Rig, identifierStackOptions{DatabaseURL: db})
		defer w.stop(t)
		built := map[string]identifierBuiltRequest{}
		for _, entry := range entries {
			reg, ok := builders[entry.ID]
			form := famKeyedControlForm(entry)
			if !ok || form == "" || !slices.Contains(reg.Forms, form) {
				continue
			}
			seq := h.caseCounter.Add(1)
			t.Run(entry.ID+"/w-seed", func(t *testing.T) {
				built[entry.ID] = reg.Builder(t, &identifierCaseEnv{Stack: w, Project: headProject, Form: form, Seq: seq}, entry, form)
			})
		}
		w.quiesce(t, "mixed-build group W seeds")
		return built
	}()
	reference := famMiscReference(t, db)
	baseStack := startIdentifierRoleStackWith(t, h.Inputs.Base.Role+"-mixed-groups", h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: db})
	famMiscAwaitOutboxHold(t, baseStack)
	headStack := startIdentifierRoleStackWith(t, h.Inputs.Head.Role+"-mixed-groups", h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: db})
	ownStack := startIdentifierRoleStackWith(t, h.Inputs.Base.Role+"-mixed-groups-own", h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: reference})
	return famMiscBuild{name: "H", stack: headStack, beside: []*identifierRoleStack{baseStack}, project: headProject},
		famMiscBuild{name: "B", stack: baseStack, beside: []*identifierRoleStack{headStack}, project: baseProject, holdsOutbox: true, startedFirst: true},
		famMiscBuild{name: "B-own", stack: ownStack, project: baseProject}, requests
}

// famMiscOutboxHold is the events outbox's publisher hold (outbox/lease.go:22 at B 7e7470c1 and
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
// famMiscOutboxHold ("dispatch outbox: took the publisher hold", outbox/lease.go:501 at B 7e7470c1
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
// which releases the hold (outbox/lease.go:520 at B 7e7470c1 and H) and wakes base's standby, and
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
	hAns, hLogs, hBefore, hAfter, hWindow := famMiscSendSettled(t, settler, hb, label+"/H", hReq)
	for _, failure := range famMiscFailed(famMiscRefusalChecks(label+"/H", target.Status, target.Code, words, true, hReq, hAns, hLogs, hBefore, hAfter)) {
		t.Errorf("H %s/%s: %s", entry.ID, form, failure)
	}
	assertIdentifierHeadRefusal(t, label+"/H",
		identifierExpectedHeadRefusalOn(t, entry.Method, entry.Pattern, entry.Branch, hReq.Path, target.Status, target.Code, target.Field), hReq.Method, hAns, hWindow)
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
		ans, logLines, before, after, _ := famMiscSendSettled(t, settler, b, label+"/"+form, req)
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
// search_items_queue row.
func famMiscSendSettled(t *testing.T, settler *famKeyedSettler, b famMiscBuild, label string, req identifierBuiltRequest) (httpAnswer, []string, identifierEffectSnapshot, identifierEffectSnapshot, identifierTimeWindow) {
	t.Helper()
	auth := famKeyedBuiltAuthorization(b.stack, req)
	settler.settle(t, label, b.stack, auth, req.ExtraTables, b.beside...)
	if b.holdsOutbox {
		famMiscRequireOutboxHold(t, label, b.stack)
	}
	before := captureEffectSnapshot(t, context.Background(), b.stack.Pool, b.stack.Probes, req.ExtraTables)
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
		checks = append(checks, famMiscNewCheck("no-leak", leaked))
	}
	effects := append(identifierSnapshotTableDiffs(before, after, nil), identifierSnapshotProbeDiffs(before, after, nil)...)
	return append(checks, famMiscNewCheck("no-effects", effects))
}

// TestShadowedAskRewordJudgesItsQueueRowAsAWrite holds a shadowed reword's windows, which wait
// after the request for the cursor workers alone (famMiscSendSettled), to the row the
// asks_search_items_queue trigger queues for the reworded ask
// (store/migrations/20261201082432_search_items_queue.up.sql:136-138): an accepted reword's queue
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
