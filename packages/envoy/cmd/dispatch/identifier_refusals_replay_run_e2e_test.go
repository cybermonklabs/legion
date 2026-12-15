//go:build e2e

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func famReplayRun(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)

	t.Run("fixture-index", func(t *testing.T) {
		famReplayCheckFixtureIndex(t)
	})
	t.Run("T14-unkeyed", func(t *testing.T) {
		famReplayRunT14Unkeyed(t, h, head)
	})
	t.Run("T35-head", func(t *testing.T) {
		famReplayRunT35OnHead(t, h, head)
	})

	upgraded := h.ensureUpgradedFromWarning(t)

	famReplayMu.Lock()
	cases := append([]famReplayCase(nil), famReplayCases...)
	notes := append([]string(nil), famReplayNotes...)
	famReplayMu.Unlock()
	for _, note := range notes {
		t.Logf("replay note: %s", note)
	}
	if len(cases) == 0 {
		t.Fatal("W replay seeder recorded no stored refusal cases")
	}

	for _, c := range cases {
		c := c
		t.Run(c.Name, func(t *testing.T) {
			if c.SeedErr != "" {
				t.Fatalf("W seed failed: %s", c.SeedErr)
			}
			beforeRow := famKeyedKeyRowDigest(t, upgraded.Pool, c.Login, c.Key, true)
			if beforeRow != c.RowDigest {
				t.Fatalf("%s: W-seeded request_keys row changed across upgrade", c.Name)
			}
			if c.RunHeader != "" {
				famReplayRunRefusedRun(t, h, upgraded, c)
				return
			}

			ans, logLines := famKeyedSendRaw(t, upgraded, c.Method, c.Path, c.Headers, c.Body, h.nextUserAgent("replay-"+c.Template))
			afterRow := famKeyedKeyRowDigest(t, upgraded.Pool, c.Login, c.Key, true)
			if afterRow != beforeRow {
				t.Errorf("%s: repeat modified held request_keys row", c.Name)
			}
			if c.Early != nil {
				famKeyedAssertPreClaimRefusal(t, "keyed/legacy-refusal-replay/"+c.Name, c.Early.Status, c.Early.Code, c.Early.Field, c.Tokens, ans, logLines)
				return
			}
			famReplayAssertStoredReplay(t, c, ans, logLines)
		})
	}

	if h.Inputs.Mode == idRefModeComplete {
		t.Run("T2-inflight-b-barrier", func(t *testing.T) {
			famReplayRunT2InFlightBarrier(t, h, head)
		})
	}
	t.Run("native-captured-W-B", func(t *testing.T) {
		famReplayRunNativeCaptured(t, h, upgraded)
	})
}

func famReplayHoldsRawLoneCR(s string) bool {
	for i := range len(s) {
		if s[i] == '\r' && (i+1 == len(s) || s[i+1] != '\n') {
			return true
		}
	}
	return false
}

// famReplayHoldsEscapedLoneCR detects a Go %q escape `\r` that is neither `\r\n` nor an escaped
// literal backslash followed by `r` (`\\r`).
func famReplayHoldsEscapedLoneCR(s string) bool {
	for i := 0; i+1 < len(s); i++ {
		if s[i] != '\\' || s[i+1] != 'r' {
			continue
		}
		slashes := 0
		for j := i; j >= 0 && s[j] == '\\'; j-- {
			slashes++
		}
		if slashes%2 == 0 {
			continue
		}
		if i+3 < len(s) && s[i+2] == '\\' && s[i+3] == 'n' {
			continue
		}
		return true
	}
	return false
}

func famReplayAssertStoredReplay(t *testing.T, c famReplayCase, ans httpAnswer, logLines []string) {
	t.Helper()
	if ans.status != c.StoredStatus {
		t.Fatalf("%s: replay status=%d, want %d", c.Name, ans.status, c.StoredStatus)
	}
	if echoed := ans.header.Get(contracts.IdempotencyKeyHeader); echoed != c.Key {
		t.Errorf("%s: %s=%q, want key echoed", c.Name, contracts.IdempotencyKeyHeader, echoed)
	}
	if rep := ans.header.Get(contracts.IdempotencyReplayedHeader); rep != "?1" {
		t.Errorf("%s: %s=%q, want ?1", c.Name, contracts.IdempotencyReplayedHeader, rep)
	}
	if cl := ans.header.Get("Content-Length"); cl != "" && cl != strconv.Itoa(len(ans.body)) {
		t.Errorf("%s: Content-Length=%q, want %d", c.Name, cl, len(ans.body))
	}

	if !c.SlotLoneCR {
		if !bytes.Equal(ans.body, c.StoredBody) {
			t.Errorf("%s: control replay changed stored bytes (got sha256=%s want sha256=%s)",
				c.Name, sha256HexString(string(ans.body)), sha256HexString(string(c.StoredBody)))
		}
		return
	}

	var storedMap, gotMap map[string]any
	if err := json.Unmarshal(c.StoredBody, &storedMap); err != nil {
		t.Fatalf("%s: decode stored body: %v", c.Name, err)
	}
	if err := json.Unmarshal(ans.body, &gotMap); err != nil {
		t.Fatalf("%s: decode replayed body: %v", c.Name, err)
	}
	if gotMap["code"] != storedMap["code"] {
		t.Errorf("%s: code=%v, want %v", c.Name, gotMap["code"], storedMap["code"])
	}
	gotErr, gotOK := gotMap["error"].(string)
	storedErr, storedOK := storedMap["error"].(string)
	if !gotOK || !storedOK || storedErr == "" {
		t.Fatalf("%s: stored and replayed error members must be nonempty strings", c.Name)
	}
	for _, problem := range famReplayErrorCorrectionProblems(c, storedErr, gotErr) {
		t.Errorf("%s: %s", c.Name, problem)
	}
	if len(c.Tokens) > 0 {
		if findings := scanIdentifierLeaks(ans.body, ans.header, logLines, identifierLeakScanConfig{
			CaseID: "keyed/legacy-refusal-replay/" + c.Name,
			Tokens: c.Tokens,
		}); len(findings) != 0 {
			t.Errorf("%s: layered R4 scanner detected leak: %s", c.Name, formatLeakFindingsSummary(findings))
		}
	}

	for k, sv := range storedMap {
		if k == "error" {
			continue
		}
		if c.SpecForm && (k == "refusal" || k == "findings" || k == "changes_reason") {
			continue
		}
		if got, present := gotMap[k]; !present || !reflect.DeepEqual(got, sv) {
			t.Errorf("%s: replay member %q changed", c.Name, k)
		}
	}
	for k := range gotMap {
		if _, present := storedMap[k]; !present {
			t.Errorf("%s: replay added a member (name sha256=%s)", c.Name, sha256HexString(k))
		}
	}
	if c.SpecForm {
		famReplayAssertSpecFormMembers(t, c, storedMap, gotMap)
	}
}

func famReplayErrorCorrectionProblems(c famReplayCase, storedErr, gotErr string) []string {
	if storedErr == "" {
		return []string{"stored error is missing"}
	}
	want, err := famReplayReplaceSourceSlots(c, storedErr, true)
	if err != nil {
		return []string{err.Error()}
	}
	if gotErr != want {
		return []string{fmt.Sprintf("replay error differs from its exact source-slot correction (got sha256=%s want sha256=%s)",
			sha256HexString(gotErr), sha256HexString(want))}
	}
	return nil
}

func famReplayReplaceSourceSlots(c famReplayCase, stored string, requireSources bool) (string, error) {
	if c.SlotLoneCR && len(c.SlotValues) == 0 {
		return "", fmt.Errorf("unsafe replay has no source slot values")
	}
	if c.Question && len(c.SlotValues) != 1 {
		return "", fmt.Errorf("question replay requires exactly one complete source question")
	}
	type replacement struct{ from, to string }
	var replacements []replacement
	seen := map[string]bool{}
	unsafe := 0
	for _, value := range c.SlotValues {
		if value == "" {
			return "", fmt.Errorf("replay source slot is empty")
		}
		if seen[value] {
			continue
		}
		seen[value] = true
		if !famReplayHoldsRawLoneCR(value) {
			continue
		}
		unsafe++
		if !c.SlotLoneCR {
			return "", fmt.Errorf("safe replay declares an unsafe source slot")
		}
		quoted := strconv.Quote(value)
		matched := strings.Contains(stored, quoted)
		placeholder := famKeyedValuePlaceholder
		if c.Question {
			placeholder = famKeyedQuestionPlaceholder
		} else {
			matched = matched || strings.Contains(stored, value)
			replacements = append(replacements, replacement{value, placeholder})
		}
		if requireSources && !matched {
			return "", fmt.Errorf("stored error does not contain its complete source slot (sha256=%s)", sha256HexString(value))
		}
		replacements = append(replacements, replacement{quoted, strconv.Quote(placeholder)})
	}
	if c.SlotLoneCR && unsafe == 0 {
		return "", fmt.Errorf("unsafe replay declares no unsafe source slot")
	}
	if len(replacements) == 0 {
		return stored, nil
	}
	slices.SortFunc(replacements, func(a, b replacement) int { return len(b.from) - len(a.from) })
	pairs := make([]string, 0, 2*len(replacements))
	for _, replacement := range replacements {
		pairs = append(pairs, replacement.from, replacement.to)
	}
	shown := strings.NewReplacer(pairs...).Replace(stored)
	if c.SlotLoneCR && !c.SpecForm && (famReplayHoldsRawLoneCR(shown) || famReplayHoldsEscapedLoneCR(shown)) {
		return "", fmt.Errorf("stored error holds unsafe text outside the declared source slots")
	}
	return shown, nil
}

func famReplayStoredErrorPermissions(c famReplayCase) []identifierR4Permission {
	if !c.SlotLoneCR {
		return nil
	}
	var stored struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(c.StoredBody, &stored)
	return []identifierR4Permission{{
		RuleID: "R4-stored-refusal-replay",
		Path:   "$.error",
		Check: func(left, right any) error {
			bErr, bOK := left.(string)
			hErr, hOK := right.(string)
			if !bOK || !hOK {
				return fmt.Errorf("error members are %T and %T, want strings", left, right)
			}
			if bErr != stored.Error {
				return fmt.Errorf("B's error is not the stored error (sha256=%s)", sha256HexString(bErr))
			}
			if problems := famReplayErrorCorrectionProblems(c, bErr, hErr); len(problems) > 0 {
				return errors.New(strings.Join(problems, "; "))
			}
			return nil
		},
	}}
}

var famReplayRefusedRunTables = []string{
	"artifacts", "artifact_versions", "issue_external_links", "broadcasts", "messages", "message_deliveries",
	"delivery_session_groups", "delivery_session_group_members", "going_requests", "going_events",
}

// famReplayRunRefusedRun repeats a W-stored refusal whose run withinGoingRun refuses, on
// migration-compatible B (complete mode alone runs B) and then on the head against the same row:
// B's answer is today's answerRefusedRun, which the head must give but for the stored error's
// corrected slots (famReplayAssertStoredReplay), each repeat with no effect.
func famReplayRunRefusedRun(t *testing.T, h *identifierRefusalsHarness, upgraded *identifierRoleStack, c famReplayCase) {
	t.Helper()
	var base *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseOn(t, upgraded.DatabaseURL)
	}
	label := "keyed/legacy-refusal-replay/" + c.Name
	observe := func(stack *identifierRoleStack) (httpAnswer, identifierObservedAnswer, []string) {
		t.Helper()
		ctx := context.Background()
		stack.openWindow(t, label+"/"+stack.Role)
		before := captureEffectSnapshot(t, ctx, stack.Pool, stack.Probes, famReplayRefusedRunTables)
		ans, obs, logLines := famKeyedSendObserved(t, stack, c.Method, c.Path, c.Headers, c.Body, h.nextUserAgent("replay-run-"+c.Template))
		after := captureEffectSnapshot(t, ctx, stack.Pool, stack.Probes, famReplayRefusedRunTables)
		assertEffectSnapshotEqual(t, label+"/"+stack.Role, before, after)
		if famKeyedKeyRowDigest(t, stack.Pool, c.Login, c.Key, true) != c.RowDigest {
			t.Errorf("%s: %s's refused-run repeat modified the held request_keys row", label, stack.Role)
		}
		return ans, obs, logLines
	}

	var bObs identifierObservedAnswer
	if base != nil {
		var bAns httpAnswer
		bAns, bObs, _ = observe(base)
		if bAns.status != c.StoredStatus || !bytes.Equal(bAns.body, c.StoredBody) {
			t.Errorf("%s: B answered %d sha256=%s, want the stored %d sha256=%s",
				label, bAns.status, sha256HexString(string(bAns.body)), c.StoredStatus, sha256HexString(string(c.StoredBody)))
		}
		if bAns.header.Get(contracts.IdempotencyKeyHeader) != c.Key || bAns.header.Get(contracts.IdempotencyReplayedHeader) != "?1" {
			t.Errorf("%s: B did not replay the stored answer under its key", label)
		}
	}

	hAns, hObs, hLogs := observe(upgraded)
	famReplayAssertStoredReplay(t, c, hAns, hLogs)
	if base != nil {
		if res := compareIdentifierAnswers(bObs, hObs, identifierComparisonConfig{
			Mode:          compareBToH,
			R4Permissions: famReplayStoredErrorPermissions(c),
		}); !res.Equal {
			t.Errorf("%s: B-to-H comparison found %d differences: %s", label, len(res.Differences), famKeyedComparisonSummary(res))
		}
	}
}

func famReplayAssertSpecFormMembers(t *testing.T, c famReplayCase, storedMap, gotMap map[string]any) {
	t.Helper()
	for _, problem := range famReplaySpecFormProblems(c, storedMap, gotMap) {
		t.Errorf("%s: %s", c.Name, problem)
	}
}

func famReplaySpecFormProblems(c famReplayCase, storedMap, gotMap map[string]any) []string {
	expected := maps.Clone(storedMap)
	for _, key := range []string{"error", "refusal", "changes_reason"} {
		value, present := storedMap[key]
		if !present {
			if key == "error" {
				return []string{"stored structured refusal has no error"}
			}
			continue
		}
		text, ok := value.(string)
		if !ok || (key == "error" && text == "") {
			return []string{"stored structured refusal has an invalid " + key}
		}
		shown, err := famReplayReplaceSourceSlots(c, text, key == "error")
		if err != nil {
			return []string{err.Error()}
		}
		expected[key] = shown
	}
	exactName := func(value any) any {
		for _, source := range c.SlotValues {
			if famReplayHoldsRawLoneCR(source) && value == source {
				return famKeyedValuePlaceholder
			}
		}
		return value
	}
	whereName := func(value any) any {
		text, ok := value.(string)
		if ok {
			for _, source := range c.SlotValues {
				if famReplayHoldsRawLoneCR(source) && strings.HasPrefix(text, source+" version ") {
					return famKeyedValuePlaceholder + text[len(source):]
				}
			}
		}
		return value
	}
	if value, present := storedMap["findings"]; present {
		findings, ok := value.([]any)
		if !ok {
			return []string{"stored structured findings are not an array"}
		}
		shown := make([]any, len(findings))
		for i, value := range findings {
			finding, ok := value.(map[string]any)
			if !ok {
				return []string{"stored structured finding is not an object"}
			}
			shownFinding := maps.Clone(finding)
			if value, present := finding["document"]; present {
				if name, ok := value.(string); ok && famReplayHoldsRawLoneCR(name) && !slices.Contains(c.SlotValues, name) {
					return []string{"stored finding has no complete document-source metadata"}
				}
				shownFinding["document"] = exactName(value)
			}
			if value, present := finding["where"]; present {
				shownFinding["where"] = whereName(value)
			}
			if finding["kind"] == "document" && finding["rule"] == "unreadable" {
				if value, present := finding["node"]; present {
					shownFinding["node"] = exactName(value)
				}
			}
			if finding["rule"] == "term-second-definition" {
				if value, present := finding["detail"]; present {
					shownFinding["detail"] = whereName(value)
				}
			}
			shown[i] = shownFinding
		}
		expected["findings"] = shown
	}
	if !reflect.DeepEqual(expected, gotMap) {
		return []string{"structured replay differs outside its exact source-name corrections"}
	}
	return nil
}

func famReplayCheckFixtureIndex(t *testing.T) {
	t.Helper()
	cmdIndexPath := filepath.Join("testdata", "identifier-refusals", "capture-index.json")
	rawIndex, err := os.ReadFile(cmdIndexPath)
	if err != nil {
		t.Fatalf("read %s: %v", cmdIndexPath, err)
	}
	var idx struct {
		WarningCommit string `json:"warning_commit"`
		Fixtures      []struct {
			Fixture  string `json:"fixture"`
			Template string `json:"template"`
			Role     string `json:"role"`
		} `json:"fixtures"`
		NotCaptured []struct {
			Fixture string `json:"fixture"`
			Reason  string `json:"reason"`
		} `json:"not_captured"`
	}
	if err := json.Unmarshal(rawIndex, &idx); err != nil {
		t.Fatalf("decode %s: %v", cmdIndexPath, err)
	}
	storedTemplates := map[string]bool{}
	for _, f := range idx.Fixtures {
		if f.Role == "stored" && f.Template != "" {
			storedTemplates[f.Template] = true
		}
	}

	apiDir := filepath.Join("..", "..", "internal", "dispatch", "api", "testdata", "identifier-refusals")
	metaFiles, err := filepath.Glob(filepath.Join(apiDir, "stored-refusal-*.meta.json"))
	if err != nil || len(metaFiles) == 0 {
		t.Fatalf("glob API stored-refusal fixtures in %s: count=%d err=%v", apiDir, len(metaFiles), err)
	}
	nativePath := filepath.Join(apiDir, "native-api-fixtures.json")
	if _, err := os.Stat(nativePath); err != nil {
		t.Fatalf("stat %s: %v", nativePath, err)
	}
	t.Logf("verified capture index (%d stored templates, %d API stored-refusal metas, native-api-fixtures.json present)",
		len(storedTemplates), len(metaFiles))
}

// famReplayRunT14Unkeyed confirms PUT /api/v2/settings/delivery is unkeyed (OfINFRA979). A duplicate
// lone-CR job name is a form the field's own duplicate check already refuses, so it keeps that
// refusal, its name slot shown as the placeholder words, with no key echo and no row.
func famReplayRunT14Unkeyed(t *testing.T, h *identifierRefusalsHarness, head *identifierRoleStack) {
	left, right := "FRTFOURTEENLA", "FRTFOURTEENLB"
	name := left + "\r" + right
	key := fmt.Sprintf("fam-replay-t14-unkeyed-%d", h.caseCounter.Add(1))
	body := famKeyedJSON(t, map[string]any{
		"deploy_repo":             idRefGitHubFullRepo,
		"deploy_workflow_path":    ".github/workflows/deploy.yaml",
		"production_job_names":    []string{name, name},
		"pr_checks_workflow_path": ".github/workflows/ci.yaml",
		"population_authors":      []string{"octocat"},
		"actor":                   famReplayActor("fam-replay-settings-session"),
	})
	headers := head.credentialHeaders(t, credPersonalPerson, http.MethodPut, "/api/v2/settings/delivery")
	headers.Set(contracts.IdempotencyKeyHeader, key)

	ans, logLines := famKeyedSendRaw(t, head, http.MethodPut, "/api/v2/settings/delivery", headers, body, h.nextUserAgent("replay-t14"))
	if ans.status != http.StatusBadRequest {
		t.Errorf("T14: status=%d, want %d", ans.status, http.StatusBadRequest)
	}
	rb, err := parseRefusalBody(ans.body)
	if err != nil {
		t.Fatalf("T14: answer is not a refusal JSON body: %v", err)
	}
	if want := "production_job_names names " + strconv.Quote(famKeyedValuePlaceholder) + " twice"; rb.Code != "DELIVERY_SETTINGS_INPUT" || rb.Error != want {
		t.Errorf("T14: refusal code=%q error sha256=%s, want DELIVERY_SETTINGS_INPUT and the duplicate refusal with its slot replaced", rb.Code, sha256HexString(rb.Error))
	}
	if ans.header.Get(contracts.IdempotencyKeyHeader) != "" || ans.header.Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Error("T14: the unkeyed route echoed a key or a replay marker")
	}
	if findings := scanIdentifierLeaks(ans.body, ans.header, logLines, identifierLeakScanConfig{
		CaseID: "keyed/legacy-refusal-replay/T14",
		Tokens: famReplayTok("production_job_names[]", left, right),
	}); len(findings) != 0 {
		t.Errorf("T14: layered R4 scanner detected leak: %s", formatLeakFindingsSummary(findings))
	}
	if keys, _, _ := famKeyedKeyCount(t, head.Pool, key); keys != 0 {
		t.Errorf("T14 must store no request_keys row, got %d", keys)
	}
}

func famReplayRunT35OnHead(t *testing.T, h *identifierRefusalsHarness, head *identifierRoleStack) {
	r := &famReplayRig{t: t, stack: head, inv: h.ByID, prefix: "FT"}
	for _, row := range famReplayT35Rows() {
		row := row
		t.Run(row.variant, func(t *testing.T) {
			r.t = t
			ex, askID, _ := r.famReplayT35Open(row, true)

			readAsk := func() string {
				var q string
				if err := head.Pool.QueryRow(context.Background(), `SELECT question FROM asks WHERE id = $1::uuid`, askID).Scan(&q); err != nil {
					t.Fatalf("read ask %s: %v", askID, err)
				}
				return sha256HexString(q)
			}
			askBefore := readAsk()

			key := fmt.Sprintf("fam-t35-head-%s-%d", row.variant, h.caseCounter.Add(1))
			headers := head.credentialHeaders(t, credSharedAgent, ex.method, ex.path)
			headers.Set(contracts.IdempotencyKeyHeader, key)

			fresh, freshLogs := famKeyedSendRaw(t, head, ex.method, ex.path, headers, string(ex.body), h.nextUserAgent("t35-fresh-"+row.variant))
			if fresh.status != http.StatusConflict || fresh.code() != "APPROVAL_WAITS_ON_HUMAN" {
				t.Fatalf("T35/%s fresh: status=%d code=%q, want 409 APPROVAL_WAITS_ON_HUMAN", row.variant, fresh.status, fresh.code())
			}
			if echoed := fresh.header.Get(contracts.IdempotencyKeyHeader); echoed != key {
				t.Errorf("T35/%s fresh: %s=%q, want key echoed", row.variant, contracts.IdempotencyKeyHeader, echoed)
			}
			login := famKeyedKeyLogin(t, head.Pool, key)
			rowBefore := famKeyedKeyRowDigest(t, head.Pool, login, key, true)

			var freshBody struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(fresh.body, &freshBody)
			if row.loneCR {
				if !strings.Contains(freshBody.Error, strconv.Quote(famKeyedQuestionPlaceholder)) {
					t.Errorf("T35/%s fresh: missing whole-question placeholder (sha256=%s)", row.variant, sha256HexString(freshBody.Error))
				}
				if strings.Contains(freshBody.Error, "Approve ") {
					t.Errorf("T35/%s fresh: leaked original question prefix", row.variant)
				}
				if findings := scanIdentifierLeaks(fresh.body, fresh.header, freshLogs, identifierLeakScanConfig{
					CaseID: "T35-head-fresh/" + row.variant,
					Tokens: famReplayTok("question", "FRTTHFIVEA", "FRTTHFIVEB"),
				}); len(findings) != 0 {
					t.Errorf("T35/%s fresh leak: %s", row.variant, formatLeakFindingsSummary(findings))
				}
			} else {
				if strings.Contains(freshBody.Error, famKeyedQuestionPlaceholder) {
					t.Errorf("T35/%s fresh control unexpectedly showed placeholder", row.variant)
				}
				if !strings.Contains(freshBody.Error, "Approve ") {
					t.Errorf("T35/%s fresh control lost original question text", row.variant)
				}
			}

			replay, replayLogs := famKeyedSendRaw(t, head, ex.method, ex.path, headers, string(ex.body), h.nextUserAgent("t35-replay-"+row.variant))
			if replay.status != fresh.status || replay.code() != "APPROVAL_WAITS_ON_HUMAN" {
				t.Errorf("T35/%s head-stored replay: status=%d code=%q, want 409 APPROVAL_WAITS_ON_HUMAN", row.variant, replay.status, replay.code())
			}
			if echoed := replay.header.Get(contracts.IdempotencyKeyHeader); echoed != key {
				t.Errorf("T35/%s head-stored replay: %s=%q, want key echoed", row.variant, contracts.IdempotencyKeyHeader, echoed)
			}
			if rep := replay.header.Get(contracts.IdempotencyReplayedHeader); rep != "?1" {
				t.Errorf("T35/%s head-stored replay: %s=%q, want ?1", row.variant, contracts.IdempotencyReplayedHeader, rep)
			}
			if !bytes.Equal(replay.body, fresh.body) {
				t.Errorf("T35/%s head-stored replay body differs from fresh (fresh=%s replay=%s)",
					row.variant, sha256HexString(string(fresh.body)), sha256HexString(string(replay.body)))
			}
			if row.loneCR {
				if findings := scanIdentifierLeaks(replay.body, replay.header, replayLogs, identifierLeakScanConfig{
					CaseID: "T35-head-replay/" + row.variant,
					Tokens: famReplayTok("question", "FRTTHFIVEA", "FRTTHFIVEB"),
				}); len(findings) != 0 {
					t.Errorf("T35/%s head-stored replay leak: %s", row.variant, formatLeakFindingsSummary(findings))
				}
			}
			if readAsk() != askBefore {
				t.Errorf("T35/%s: stored ask question changed", row.variant)
			}
			if famKeyedKeyRowDigest(t, head.Pool, login, key, true) != rowBefore {
				t.Errorf("T35/%s: stored request_keys row changed on replay", row.variant)
			}
		})
	}
}

// famReplayRunT2InFlightBarrier exercises corrected replay of an early-refusal template through
// answerDrainedRepeat: B holds an in-flight T2 PATCH behind an issue owner lock while H runs
// requestKeyInFlight behind a request_keys table lock, then B settles its 409 EXTERNAL_LINK_TAKEN
// before H's chunked body finishes arriving.
func famReplayRunT2InFlightBarrier(t *testing.T, h *identifierRefusalsHarness, head *identifierRoleStack) {
	baseOnH := h.ensureBaseOn(t, head.DatabaseURL)
	const proj = "FRIB"
	famKeyedCreateProject(t, head, proj)
	holderIssue, _ := famKeyedCreateIssue(t, head, proj, "T2 inflight holder", "")
	targetIssue, _ := famKeyedCreateIssue(t, head, proj, "T2 inflight target", "")

	link := fmt.Sprintf("https://example.test/FRTIBAA/%s\r", uuid.NewString()[:8])
	seedAns, _, _ := baseOnH.sendBuilt(t, identifierBuiltRequest{
		Method:     http.MethodPatch,
		Path:       "/api/v1/issues/" + holderIssue,
		Body:       famKeyedJSON(t, map[string]any{"external_links": []map[string]string{{"url": link}}, "actor": famReplayActor("fam-replay-t2-seed")}),
		Credential: credPersonalPerson,
		UserAgent:  h.nextUserAgent("t2-inflight-seed"),
	})
	if seedAns.status != http.StatusOK {
		t.Fatalf("B seed holder external link: status=%d code=%s", seedAns.status, seedAns.code())
	}

	path := "/api/v1/issues/" + targetIssue
	body := famKeyedJSON(t, map[string]any{
		"external_links": []map[string]string{{"url": link}},
		"actor":          famReplayActor("fam-replay-t2-target"),
	})
	key := fmt.Sprintf("fam-t2-inflight-%d", h.caseCounter.Add(1))
	headers := baseOnH.credentialHeaders(t, credPersonalPerson, http.MethodPatch, path)
	headers.Set(contracts.IdempotencyKeyHeader, key)

	ctx := context.Background()
	tx1, err := head.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin owner lock tx: %v", err)
	}
	defer func() { _ = tx1.Rollback(ctx) }()
	if err := store.LockOwner(ctx, tx1, store.IssueOwner(targetIssue)); err != nil {
		t.Fatalf("hold owner lock for %s: %v", targetIssue, err)
	}

	bDone := make(chan httpAnswer, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPatch, baseOnH.Process.url(path), strings.NewReader(body))
		if err != nil {
			bDone <- httpAnswer{status: -1, body: []byte(err.Error())}
			return
		}
		req.Header = famKeyedCloneHeaders(headers)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", h.nextUserAgent("t2-inflight-b"))
		req.Host = idRefCanonicalHost
		resp, err := baseOnH.DirectHTTP.Do(req)
		if err != nil {
			bDone <- httpAnswer{status: -1, body: []byte(err.Error())}
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		bDone <- httpAnswer{status: resp.StatusCode, header: resp.Header, body: raw}
	}()

	famKeyedWaitPatchQueuedBehind(t, head.Pool, tx1, bDone)

	tx2, err := head.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin request_keys lock tx: %v", err)
	}
	defer func() { _ = tx2.Rollback(ctx) }()
	if _, err := tx2.Exec(ctx, `LOCK TABLE request_keys IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatalf("lock request_keys: %v", err)
	}

	pr, pw := io.Pipe()
	hUA := h.nextUserAgent("t2-inflight-h")
	beforeHLog := len(head.Process.Output.String())
	hDone := make(chan httpAnswer, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPatch, head.Process.url(path), pr)
		if err != nil {
			hDone <- httpAnswer{status: -1, body: []byte(err.Error())}
			return
		}
		req.ContentLength = -1
		req.Header = famKeyedCloneHeaders(headers)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", hUA)
		req.Host = idRefCanonicalHost
		resp, err := head.DirectHTTP.Do(req)
		if err != nil {
			hDone <- httpAnswer{status: -1, body: []byte(err.Error())}
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		hDone <- httpAnswer{status: resp.StatusCode, header: resp.Header, body: raw}
	}()

	hPID := testwait.Until(t, "H requestKeyInFlight queued behind request_keys lock", func() (uint32, bool) {
		select {
		case early := <-hDone:
			t.Fatalf("H answered early (%d %s) before requestKeyInFlight", early.status, early.code())
		default:
		}
		rows, err := head.Pool.Query(ctx, `
			SELECT pid FROM pg_stat_activity
			WHERE datname = current_database() AND query LIKE '%select status is null%'
		`)
		if err != nil {
			t.Fatalf("query pg_stat_activity: %v", err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("collect pids: %v", err)
		}
		for _, pid := range pids {
			queued, err := storetest.QueuedBehind(ctx, tx2, pid)
			if err != nil {
				t.Fatalf("check queue for pid %d: %v", pid, err)
			}
			if queued {
				return pid, true
			}
		}
		return 0, false
	})

	// Release request_keys lock so H's liveness read observes B's in-flight row and enters
	// answerDrainedRepeat, waiting on pw before reading the rest of the body.
	if err := tx2.Rollback(ctx); err != nil {
		t.Fatalf("release request_keys lock: %v", err)
	}
	testwait.Until(t, "H requestKeyInFlight to finish", func() (string, bool) {
		var state string
		if err := head.Pool.QueryRow(ctx, `SELECT state FROM pg_stat_activity WHERE pid = $1`, hPID).Scan(&state); err != nil {
			return "", true
		}
		return state, state == "idle"
	})

	if err := tx1.Rollback(ctx); err != nil {
		t.Fatalf("release issue owner lock: %v", err)
	}
	bAns := testwait.Receive(t, "B T2 refusal answer", bDone)
	if bAns.status != http.StatusConflict || bAns.code() != "EXTERNAL_LINK_TAKEN" {
		t.Fatalf("B first T2 answer: status=%d code=%q, want 409 EXTERNAL_LINK_TAKEN", bAns.status, bAns.code())
	}
	login := famKeyedKeyLogin(t, head.Pool, key)
	beforeRow := famKeyedKeyRowDigest(t, head.Pool, login, key, true)

	if _, err := io.WriteString(pw, body); err != nil {
		_ = pw.Close()
		t.Fatalf("write repeat body to pipe: %v", err)
	}
	_ = pw.Close()

	hAns := testwait.Receive(t, "H drained repeat answer", hDone)
	afterRow := famKeyedKeyRowDigest(t, head.Pool, login, key, true)
	if afterRow != beforeRow {
		t.Errorf("T2 in-flight drained repeat modified held request_keys row")
	}
	var logLines []string
	if out := head.Process.Output.String(); beforeHLog <= len(out) {
		if parsed, err := parseDispatchLogOutput([]byte(out[beforeHLog:])); err == nil {
			logLines = parsed.AllLines
		}
	}
	famReplayAssertStoredReplay(t, famReplayCase{
		Name:         "T2/inflight-drained-repeat",
		Template:     "T2",
		Key:          key,
		StoredStatus: bAns.status,
		StoredBody:   bAns.body,
		SlotLoneCR:   true,
		Tokens:       famReplayTok("external_links[].url", "FRTIBAA", ""),
		SlotValues:   []string{link},
	}, hAns, logLines)
}

// famReplayRequestDigest mirrors api.writeRequestFields + body SHA-256 so native-captured W/B
// responses can be seeded into request_keys without altering any captured byte.
func famReplayRequestDigest(method, pattern string, pathValues []string, query, contentType string, body []byte) string {
	d := sha256.New()
	field := func(v string) {
		var buf [binary.MaxVarintLen64]byte
		d.Write(buf[:binary.PutUvarint(buf[:], uint64(len(v)))])
		_, _ = io.WriteString(d, v)
	}
	field(method)
	field(pattern)
	for _, pv := range pathValues {
		field(pv)
	}
	field(query)
	ct := strings.TrimSpace(contentType)
	if mediaType, params, err := mime.ParseMediaType(ct); err == nil {
		delete(params, "boundary")
		ct = mime.FormatMediaType(mediaType, params)
	}
	field(ct)
	d.Write(body)
	return hex.EncodeToString(d.Sum(nil))
}

func famReplayRunNativeCaptured(t *testing.T, h *identifierRefusalsHarness, upgraded *identifierRoleStack) {
	apiDir := filepath.Join("..", "..", "internal", "dispatch", "api", "testdata", "identifier-refusals")
	rawManifest, err := os.ReadFile(filepath.Join(apiDir, "native-api-fixtures.json"))
	if err != nil {
		t.Fatalf("read native-api-fixtures.json: %v", err)
	}
	var manifest struct {
		Fixtures []struct {
			CaseID    string `json:"case_id"`
			BuildRole string `json:"build_role"`
			Status    int    `json:"status"`
			RawSHA256 string `json:"raw_sha256"`
			File      string `json:"file"`
		} `json:"fixtures"`
	}
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		t.Fatalf("decode native-api-fixtures.json: %v", err)
	}
	shaByFile := map[string]string{}
	for _, f := range manifest.Fixtures {
		if f.File != "" {
			shaByFile[f.File] = f.RawSHA256
		}
	}

	readFixture := func(file string) []byte {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(apiDir, file))
		if err != nil {
			t.Fatalf("read native fixture %s: %v", file, err)
		}
		if wantSHA, ok := shaByFile[file]; ok && wantSHA != "" {
			if got := sha256HexString(string(raw)); got != wantSHA {
				t.Fatalf("native fixture %s sha256=%s, manifest says %s", file, got, wantSHA)
			}
		}
		return raw
	}

	const proj = "FRNC"
	famKeyedCreateProject(t, upgraded, proj)
	issueKey, _ := famKeyedCreateIssue(t, upgraded, proj, "Native captured replay target", "")
	docAns, _, _ := upgraded.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost,
		Path:   "/api/v1/projects/" + proj + "/artifacts",
		Body: famKeyedJSON(t, map[string]any{
			"name":    "native-t49-target.md",
			"content": "# Native T49\n\nProject document target.\n",
		}),
		Credential: credPersonCookie,
		UserAgent:  h.nextUserAgent("native-t49-doc"),
	})
	if docAns.status != http.StatusCreated {
		t.Fatalf("seed native T49 project doc: status=%d code=%s", docAns.status, docAns.code())
	}
	var docUp famReplayUploaded
	if err := json.Unmarshal(docAns.body, &docUp); err != nil || docUp.Artifact.ID == "" {
		t.Fatalf("decode native T49 project doc: err=%v", err)
	}
	docID := docUp.Artifact.ID
	storedHeaders := famKeyedJSON(t, http.Header{"Content-Type": {"application/json"}})
	for _, tc := range []struct {
		name      string
		file      string
		method    string
		pattern   string
		path      string
		pathVals  []string
		body      string
		wantCode  string
		cred      identifierCredentialKind
		login     string
		keepTitle bool
	}{
		{
			name:     "T29-w-holder-lone-cr",
			file:     "stored-refusal-T29-s1-holder-lone-cr.body",
			method:   http.MethodPost,
			pattern:  "/api/v1/issues/{key}/claim",
			path:     "/api/v1/issues/" + issueKey + "/claim",
			pathVals: []string{issueKey},
			body:     famKeyedJSON(t, map[string]any{"actor": famReplayActor("fam-replay-t29-claimant")}),
			wantCode: "ISSUE_CLAIMED",
			cred:     credPersonalPerson,
			login:    strings.ToLower(idRefPersonEmail),
		},
		{
			name:      "T29-w-live-title-cr",
			file:      "stored-refusal-T29-w-live-title-cr.body",
			method:    http.MethodPost,
			pattern:   "/api/v1/issues/{key}/claim",
			path:      "/api/v1/issues/" + issueKey + "/claim",
			pathVals:  []string{issueKey},
			body:      famKeyedJSON(t, map[string]any{"actor": famReplayActor("fam-replay-t29-claimant")}),
			wantCode:  "ISSUE_CLAIMED",
			cred:      credPersonalPerson,
			login:     strings.ToLower(idRefPersonEmail),
			keepTitle: true,
		},
		{
			name:      "T29-b-live-title-cr",
			file:      "stored-refusal-T29-b-live-title-cr.body",
			method:    http.MethodPost,
			pattern:   "/api/v1/issues/{key}/claim",
			path:      "/api/v1/issues/" + issueKey + "/claim",
			pathVals:  []string{issueKey},
			body:      famKeyedJSON(t, map[string]any{"actor": famReplayActor("fam-replay-t29-claimant")}),
			wantCode:  "ISSUE_CLAIMED",
			cred:      credPersonalPerson,
			login:     strings.ToLower(idRefPersonEmail),
			keepTitle: true,
		},
		{
			name:      "T30-w-nopref",
			file:      "stored-refusal-T30-w-nopref.body",
			method:    http.MethodPut,
			pattern:   "/api/v2/issues/{key}/claim",
			path:      "/api/v2/issues/" + issueKey + "/claim",
			pathVals:  []string{issueKey},
			body:      famKeyedJSON(t, map[string]any{"actor": famReplayActor("fam-replay-t30-contender")}),
			wantCode:  "CLAIM_CONTENDED",
			cred:      credSharedAgent,
			login:     "agent-token",
			keepTitle: true,
		},
		{
			name:      "T30-b-nopref",
			file:      "stored-refusal-T30-b-nopref.body",
			method:    http.MethodPut,
			pattern:   "/api/v2/issues/{key}/claim",
			path:      "/api/v2/issues/" + issueKey + "/claim",
			pathVals:  []string{issueKey},
			body:      famKeyedJSON(t, map[string]any{"actor": famReplayActor("fam-replay-t30-contender")}),
			wantCode:  "CLAIM_CONTENDED",
			cred:      credSharedAgent,
			login:     "agent-token",
			keepTitle: true,
		},
		{
			name:      "T30-w-pref",
			file:      "stored-refusal-T30-w-pref.body",
			method:    http.MethodPut,
			pattern:   "/api/v2/issues/{key}/claim",
			path:      "/api/v2/issues/" + issueKey + "/claim",
			pathVals:  []string{issueKey},
			body:      famKeyedJSON(t, map[string]any{"actor": famReplayActor("fam-replay-t30-contender")}),
			wantCode:  "CLAIM_CONTENDED",
			cred:      credSharedAgent,
			login:     "agent-token",
			keepTitle: true,
		},
		{
			name:      "T30-b-pref",
			file:      "stored-refusal-T30-b-pref.body",
			method:    http.MethodPut,
			pattern:   "/api/v2/issues/{key}/claim",
			path:      "/api/v2/issues/" + issueKey + "/claim",
			pathVals:  []string{issueKey},
			body:      famKeyedJSON(t, map[string]any{"actor": famReplayActor("fam-replay-t30-contender")}),
			wantCode:  "CLAIM_CONTENDED",
			cred:      credSharedAgent,
			login:     "agent-token",
			keepTitle: true,
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			storedBody := readFixture(tc.file)
			var storedClaim struct {
				Code  string `json:"code"`
				Error string `json:"error"`
				Claim struct {
					Actor struct {
						ID string `json:"id"`
					} `json:"actor"`
				} `json:"claim"`
			}
			if err := json.Unmarshal(storedBody, &storedClaim); err != nil || storedClaim.Claim.Actor.ID == "" {
				t.Fatalf("%s: decode stored claim fixture: %v", tc.name, err)
			}
			key := fmt.Sprintf("fam-native-%s-%d", tc.name, h.caseCounter.Add(1))
			digest := famReplayRequestDigest(tc.method, tc.pattern, tc.pathVals, "", "application/json", []byte(tc.body))
			if _, err := upgraded.Pool.Exec(context.Background(), `
				INSERT INTO request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, headers, response)
				VALUES ($1, $2, $3, $4, $5, null, 409, $6::jsonb, $7)
			`, tc.login, key, digest, tc.method, tc.path, storedHeaders, storedBody); err != nil {
				t.Fatalf("seed native request_keys for %s: %v", tc.name, err)
			}
			beforeRow := famKeyedKeyRowDigest(t, upgraded.Pool, tc.login, key, true)
			wantErr := storedClaim.Error
			if famReplayHoldsRawLoneCR(storedClaim.Claim.Actor.ID) {
				wantErr = strings.ReplaceAll(storedClaim.Error, storedClaim.Claim.Actor.ID, famKeyedValuePlaceholder)
			}

			for _, pref := range []struct{ name, val string }{{"no-prefer", ""}, {"prefer", famReplayPreferRecipient}} {
				t.Run(pref.name, func(t *testing.T) {
					headers := upgraded.credentialHeaders(t, tc.cred, tc.method, tc.path)
					headers.Set(contracts.IdempotencyKeyHeader, key)
					if pref.val != "" {
						headers.Set("Prefer", pref.val)
					}
					ans, _ := famKeyedSendRaw(t, upgraded, tc.method, tc.path, headers, tc.body, h.nextUserAgent("native-"+tc.name+"-"+pref.name))
					if ans.status != http.StatusConflict || ans.code() != tc.wantCode {
						t.Fatalf("%s/%s: status=%d code=%q, want 409 %s", tc.name, pref.name, ans.status, ans.code(), tc.wantCode)
					}
					if ans.header.Get(contracts.IdempotencyKeyHeader) != key || ans.header.Get(contracts.IdempotencyReplayedHeader) != "?1" {
						t.Errorf("%s/%s: missing replay headers", tc.name, pref.name)
					}
					var gotMap, origMap map[string]any
					_ = json.Unmarshal(ans.body, &gotMap)
					_ = json.Unmarshal(storedBody, &origMap)
					if gotErr, _ := gotMap["error"].(string); gotErr != wantErr {
						t.Errorf("%s/%s: replay error mismatch (got sha256=%s want sha256=%s)",
							tc.name, pref.name, sha256HexString(gotErr), sha256HexString(wantErr))
					}
					if !reflect.DeepEqual(gotMap["claim"], origMap["claim"]) {
						t.Errorf("%s/%s: structured claim member changed on replay", tc.name, pref.name)
					}
					if famKeyedKeyRowDigest(t, upgraded.Pool, tc.login, key, true) != beforeRow {
						t.Errorf("%s/%s: held request_keys row changed", tc.name, pref.name)
					}
				})
			}
		})
	}

	const sess = "fam-native-t49-sess"
	for _, tc := range []struct {
		name     string
		file     string
		pattern  string
		path     string
		pathVals []string
	}{
		{"T49-w-v2-issue", "stored-refusal-T49-w-legacy-v2-issue-nopref.body", "/api/v2/issues/{key}/subscribers/{session_id}", "/api/v2/issues/" + issueKey + "/subscribers/" + sess, []string{issueKey, sess}},
		{"T49-b-v2-issue", "stored-refusal-T49-b-legacy-v2-issue-nopref.body", "/api/v2/issues/{key}/subscribers/{session_id}", "/api/v2/issues/" + issueKey + "/subscribers/" + sess, []string{issueKey, sess}},
		{"T49-w-v2-artifact", "stored-refusal-T49-w-legacy-v2-artifact-nopref.body", "/api/v2/artifacts/{id}/subscribers/{session_id}", "/api/v2/artifacts/" + docID + "/subscribers/" + sess, []string{docID, sess}},
		{"T49-b-v2-artifact", "stored-refusal-T49-b-legacy-v2-artifact-nopref.body", "/api/v2/artifacts/{id}/subscribers/{session_id}", "/api/v2/artifacts/" + docID + "/subscribers/" + sess, []string{docID, sess}},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			storedBody := readFixture(tc.file)
			key := fmt.Sprintf("fam-native-%s-%d", tc.name, h.caseCounter.Add(1))
			login := strings.ToLower(idRefPersonEmail)
			digest := famReplayRequestDigest(http.MethodDelete, tc.pattern, tc.pathVals, "", "", nil)
			if _, err := upgraded.Pool.Exec(context.Background(), `
				INSERT INTO request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, headers, response)
				VALUES ($1, $2, $3, 'DELETE', $4, null, 409, $5::jsonb, $6)
			`, login, key, digest, tc.path, storedHeaders, storedBody); err != nil {
				t.Fatalf("seed native T49 request_keys for %s: %v", tc.name, err)
			}
			beforeRow := famKeyedKeyRowDigest(t, upgraded.Pool, login, key, true)
			wantErr := "session is subscribed only via a broader topic (" + famKeyedValuePlaceholder + "); removing it would affect every other issue and document"

			for _, pref := range []struct{ name, val string }{{"no-prefer", ""}, {"prefer", famReplayPreferRecipient}} {
				t.Run(pref.name, func(t *testing.T) {
					headers := upgraded.credentialHeaders(t, credPersonCookie, http.MethodDelete, tc.path)
					headers.Set(contracts.IdempotencyKeyHeader, key)
					if pref.val != "" {
						headers.Set("Prefer", pref.val)
					}
					ans, logLines := famKeyedSendRaw(t, upgraded, http.MethodDelete, tc.path, headers, "", h.nextUserAgent("native-"+tc.name+"-"+pref.name))
					if ans.status != http.StatusConflict || ans.code() != "NOT_REMOVABLE" {
						t.Fatalf("%s/%s: status=%d code=%q, want 409 NOT_REMOVABLE", tc.name, pref.name, ans.status, ans.code())
					}
					if ans.header.Get(contracts.IdempotencyKeyHeader) != key || ans.header.Get(contracts.IdempotencyReplayedHeader) != "?1" {
						t.Errorf("%s/%s: missing replay headers", tc.name, pref.name)
					}
					rb, err := parseRefusalBody(ans.body)
					if err != nil {
						t.Fatalf("%s/%s: parse refusal: %v", tc.name, pref.name, err)
					}
					if rb.Error != wantErr {
						t.Errorf("%s/%s: T49 replay error mismatch (got sha256=%s want sha256=%s)",
							tc.name, pref.name, sha256HexString(rb.Error), sha256HexString(wantErr))
					}
					if findings := scanIdentifierLeaks(ans.body, ans.header, logLines, identifierLeakScanConfig{
						CaseID: tc.name + "/" + pref.name,
						Tokens: famReplayTok("topic", "LEGTOPAA", "LEGTOPBB"),
					}); len(findings) != 0 {
						t.Errorf("%s/%s leak: %s", tc.name, pref.name, formatLeakFindingsSummary(findings))
					}
					if famKeyedKeyRowDigest(t, upgraded.Pool, login, key, true) != beforeRow {
						t.Errorf("%s/%s: held request_keys row changed", tc.name, pref.name)
					}
				})
			}
		})
	}
}

func TestStoredReplayCorrectionPreservesOtherText(t *testing.T) {
	for _, quoted := range []bool{false, true} {
		t.Run(strconv.FormatBool(quoted), func(t *testing.T) {
			value := "REPLAYLEFT\rREPLAYRIGHT.md"
			slot, replacement := value, famKeyedValuePlaceholder
			if quoted {
				slot, replacement = strconv.Quote(value), strconv.Quote(replacement)
			}
			c := famReplayCase{SlotLoneCR: true, SlotValues: []string{value}}
			stored := "before [" + slot + "] after 23"
			want := "before [" + replacement + "] after 23"
			if problems := famReplayErrorCorrectionProblems(c, stored, want); len(problems) != 0 {
				t.Fatal("the exact component replacement must be accepted")
			}
			for _, changed := range []string{
				replacement,
				"changed " + want,
				strings.Replace(want, "23", "24", 1),
				strings.TrimSuffix(want, " after 23"),
			} {
				if len(famReplayErrorCorrectionProblems(c, stored, changed)) == 0 {
					t.Fatal("protecting an identifier cannot authorize changing or dropping surrounding text")
				}
			}
		})
	}
	t.Run("whole-question", func(t *testing.T) {
		question := "Approve REPLAYLEFT\rREPLAYRIGHT.md? Keep the summary."
		c := famReplayCase{SlotLoneCR: true, Question: true, SlotValues: []string{question}}
		stored := "before " + strconv.Quote(question) + " after"
		want := "before " + strconv.Quote(famKeyedQuestionPlaceholder) + " after"
		if problems := famReplayErrorCorrectionProblems(c, stored, want); len(problems) != 0 {
			t.Fatal("the exact whole-question replacement must be accepted")
		}
		if len(famReplayErrorCorrectionProblems(c, stored, strings.TrimSuffix(want, " after"))) == 0 {
			t.Fatal("the question replacement cannot authorize dropping surrounding text")
		}
	})
	t.Run("source-metadata-is-required", func(t *testing.T) {
		value := "REPLAYLEFT\rREPLAYRIGHT.md"
		stored := "before " + strconv.Quote(value) + " after"
		for _, values := range [][]string{nil, {""}, {"another\rsource.md"}, {"safe.md"}} {
			c := famReplayCase{SlotLoneCR: true, SlotValues: values}
			if len(famReplayErrorCorrectionProblems(c, stored, strconv.Quote(famKeyedValuePlaceholder))) == 0 {
				t.Fatal("missing or unrelated source metadata cannot establish an exact correction")
			}
		}
		incomplete := famReplayCase{SlotLoneCR: true, SlotValues: []string{value}}
		stored = value + "; another\rsource.md"
		if len(famReplayErrorCorrectionProblems(incomplete, stored, famKeyedValuePlaceholder+"; another\rsource.md")) == 0 {
			t.Fatal("an undeclared unsafe source cannot be kept as an unexplained part of the correction")
		}
		c := famReplayCase{SlotLoneCR: true, Question: true, SlotValues: []string{value}}
		question := "Approve " + value + "? Keep the summary."
		if len(famReplayErrorCorrectionProblems(c, "before "+strconv.Quote(question)+" after", "before "+strconv.Quote(famKeyedQuestionPlaceholder)+" after")) == 0 {
			t.Fatal("a document name cannot stand in for the complete stored question")
		}
	})
	t.Run("all-source-occurrences-and-safe-controls", func(t *testing.T) {
		value := "REPLAYLEFT\rREPLAYRIGHT.md"
		other := "OTHERLEFT\\\rOTHERRIGHT.png"
		c := famReplayCase{SlotLoneCR: true, SlotValues: []string{value, other, value}}
		stored := "before " + strconv.Quote(value) + " (" + value + "); " + strconv.Quote(other) + " after 23"
		want := "before " + strconv.Quote(famKeyedValuePlaceholder) + " (" + famKeyedValuePlaceholder + "); " + strconv.Quote(famKeyedValuePlaceholder) + " after 23"
		if problems := famReplayErrorCorrectionProblems(c, stored, want); len(problems) != 0 {
			t.Fatal("every raw and quoted source occurrence must take exactly its component replacement")
		}
		for _, value := range []string{"SAFELEFT\nSAFERIGHT.md", "SAFELEFT\r\nSAFERIGHT.md", `SAFELEFT\rSAFERIGHT.md`} {
			c := famReplayCase{SlotValues: []string{value}}
			stored := "before " + strconv.Quote(value) + " after 23"
			if problems := famReplayErrorCorrectionProblems(c, stored, stored); len(problems) != 0 {
				t.Fatal("safe controls must keep every byte")
			}
			if len(famReplayErrorCorrectionProblems(c, stored, strings.TrimSuffix(stored, " after 23"))) == 0 {
				t.Fatal("a safe control cannot lose its original suffix")
			}
		}
	})
	t.Run("structured-refusal-preserves-all-other-members", func(t *testing.T) {
		value := "REPLAYLEFT\rREPLAYRIGHT.md"
		c := famReplayCase{SlotLoneCR: true, SpecForm: true, SlotValues: []string{value}}
		message := "before " + value + " version 3 after 23"
		corrected := "before " + famKeyedValuePlaceholder + " version 3 after 23"
		stored := map[string]any{
			"code": "SPEC_FORM", "error": message, "refusal": message, "changes_reason": message, "next_step": "keep this",
			"findings_total": float64(1), "extra": map[string]any{"kept": "verbatim"},
			"findings": []any{map[string]any{"document": value, "where": value + " version 3", "node": "run-check", "kind": "procedure",
				"rule": "sentence-words", "detail": "unchanged", "excerpt": "free\rtext", "version": float64(3), "extra": "kept"}},
		}
		got := map[string]any{
			"code": "SPEC_FORM", "error": corrected, "refusal": corrected, "changes_reason": corrected, "next_step": "keep this",
			"findings_total": float64(1), "extra": map[string]any{"kept": "verbatim"},
			"findings": []any{map[string]any{"document": famKeyedValuePlaceholder, "where": famKeyedValuePlaceholder + " version 3", "node": "run-check", "kind": "procedure",
				"rule": "sentence-words", "detail": "unchanged", "excerpt": "free\rtext", "version": float64(3), "extra": "kept"}},
		}
		if problems := famReplaySpecFormProblems(c, stored, got); len(problems) != 0 {
			t.Fatal("only declared document slots may change in a complete structured refusal")
		}
		for _, mutate := range []func(map[string]any){
			func(v map[string]any) { delete(v, "next_step") },
			func(v map[string]any) { v["unknown"] = true },
			func(v map[string]any) { v["refusal"] = famKeyedValuePlaceholder },
			func(v map[string]any) { v["findings_total"] = float64(2) },
			func(v map[string]any) { v["findings"] = []any{} },
			func(v map[string]any) {
				v["findings"].([]any)[0].(map[string]any)["excerpt"] = famKeyedValuePlaceholder
			},
			func(v map[string]any) {
				delete(v["findings"].([]any)[0].(map[string]any), "extra")
			},
		} {
			var changed map[string]any
			raw, err := json.Marshal(got)
			if err != nil || json.Unmarshal(raw, &changed) != nil {
				t.Fatal("copy structured control")
			}
			mutate(changed)
			if len(famReplaySpecFormProblems(c, stored, changed)) == 0 {
				t.Fatal("a structured correction cannot excuse missing, added or changed non-slot members")
			}
		}
	})
}
