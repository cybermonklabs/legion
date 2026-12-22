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
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
			if famKeyedKeyRowDigest(t, upgraded.Pool, c.Login, c.Key) != c.RowDigest {
				t.Fatalf("%s: W-seeded request_keys row changed across upgrade", c.Name)
			}
			famReplayRunCase(t, h, upgraded, c)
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

// famReplayStoredPermissions are the corrections the head makes to a stored refusal whose source
// slot holds a lone CR, which B replays as W stored it: the error's slots
// (famReplayErrorCorrectionProblems) and, in a structured refusal, each of its refusal, its changes
// reason and its findings' document, node, where and detail that holds such a slot
// (famReplayHoldsSlot). Each holds B's member to the stored one and the head's to that member's
// exact correction (famReplaySpecFormExpected); a member that holds no such slot takes no
// permission and compares exactly.
func famReplayStoredPermissions(c famReplayCase) []identifierR4Permission {
	if !c.SlotLoneCR {
		return nil
	}
	var stored struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(c.StoredBody, &stored)
	perms := []identifierR4Permission{{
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
	if !c.SpecForm {
		return perms
	}
	// Decoded as the comparison decodes both answers, so each member compares in the same types. A
	// stored refusal whose correction cannot be derived permits no member: the head's own check
	// names why (famReplayAssertStoredReplay).
	decoded, _ := decodeStrictJSON(c.StoredBody)
	storedMap, _ := decoded.(map[string]any)
	expected, err := famReplaySpecFormExpected(c, storedMap)
	if err != nil {
		return perms
	}
	permit := func(path string, storedValue, want any) {
		if !famReplayHoldsSlot(c, storedValue) {
			return
		}
		perms = append(perms, identifierR4Permission{
			RuleID: "R4-stored-refusal-replay",
			Path:   path,
			Check: func(left, right any) error {
				if !reflect.DeepEqual(left, storedValue) {
					return fmt.Errorf("B's %s is not the stored one", path)
				}
				if !reflect.DeepEqual(right, want) {
					return fmt.Errorf("the head's %s is not the stored one's exact source-slot correction", path)
				}
				return nil
			},
		})
	}
	for _, member := range []string{"refusal", "changes_reason"} {
		permit("$."+member, storedMap[member], expected[member])
	}
	findings, _ := storedMap["findings"].([]any)
	shown, _ := expected["findings"].([]any)
	for i := range min(len(findings), len(shown)) {
		finding, _ := findings[i].(map[string]any)
		shownFinding, _ := shown[i].(map[string]any)
		for _, member := range []string{"document", "node", "where", "detail"} {
			if value, present := finding[member]; present {
				permit(fmt.Sprintf("$.findings[%d].%s", i, member), value, shownFinding[member])
			}
		}
	}
	return perms
}

// famReplayHoldsSlot reports whether value, a stored refusal's member, is text that holds one of
// c's declared source slots that hold a lone CR, as it stands or as Go's %q spells it.
func famReplayHoldsSlot(c famReplayCase, value any) bool {
	text, ok := value.(string)
	if !ok {
		return false
	}
	for _, source := range c.SlotValues {
		if famReplayHoldsRawLoneCR(source) && (strings.Contains(text, source) || strings.Contains(text, strconv.Quote(source))) {
			return true
		}
	}
	return false
}

// refusedFirst reports whether the head refuses c's repeat before it reads the key: c's request
// holds a value the head's pre-claim rule refuses, and it carries no going run that ended, whose
// refused-run path in withinGoingRun runs ahead of that rule and reaches the stored answer.
func (c famReplayCase) refusedFirst() bool {
	return c.Early != nil && c.RunHeader == ""
}

// famReplayRunCase repeats c, a refusal W stored under a key, on the database H migrated from W's:
// in complete mode first on migration-compatible B against the same row, then on the head. B must
// give W's stored answer byte for byte (famReplayBaseProblems), and its repeat is compared with W's
// repeat of the key before the migration (famReplayCompareWToB). The head gives the stored answer
// with the stored error's lone-CR source slots corrected (famReplayAssertStoredReplay), or, where
// it refuses first (famReplayCase.refusedFirst), its pre-claim refusal. Each repeat must have no
// effect (famReplayEffectProblems), and B's is compared with the head's (famReplayCompareBToH).
func famReplayRunCase(t *testing.T, h *identifierRefusalsHarness, upgraded *identifierRoleStack, c famReplayCase) {
	t.Helper()
	label := "keyed/legacy-refusal-replay/" + c.Name
	identifierInventoryLabel(t, label)
	var base *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseOn(t, upgraded.DatabaseURL)
	} else {
		identifierInventoryNotComparedReason(t, "no-b-in-mode", "production mode runs no B; P's repeat is held to W's stored answer and to no effect")
	}

	var bObs identifierObservedAnswer
	var effects identifierEffectConfig
	if base != nil {
		effects = h.effectConfig(t, identifierBuiltRequest{Method: c.Method, Path: c.Path})
		var bAns httpAnswer
		bAns, bObs, _ = famReplaySend(t, base, c, h.nextUserAgent("replay-B-"+c.Template), h.ByID)
		for _, problem := range famReplayBaseProblems(c, bAns) {
			t.Errorf("%s: B %s", label, problem)
		}
		if c.WReplay == nil {
			t.Errorf("%s: W kept no repeat of the key at seeding, so its W-to-B comparison cannot run", label)
		} else if failure := identifierWarningComparisonFailure(famReplayCompareWToB(c, *c.WReplay, bObs, effects), identifierInventoryEnabled()); failure != "" {
			t.Errorf("%s %s", label, failure)
		}
	}
	hAns, hObs, hLogs := famReplaySend(t, upgraded, c, h.nextUserAgent("replay-"+upgraded.Role+"-"+c.Template), h.ByID)
	if c.refusedFirst() {
		famKeyedAssertPreClaimRefusal(t, label, c.Early.Status, c.Early.Code, c.Early.Field, c.Tokens, hAns, hLogs)
	} else {
		famReplayAssertStoredReplay(t, c, hAns, hLogs)
	}
	if famKeyedKeyRowDigest(t, upgraded.Pool, c.Login, c.Key) != c.RowDigest {
		t.Errorf("%s: a repeat modified the held request_keys row", label)
	}
	if base == nil {
		return
	}
	routes, err := identifierTreeV1Routes()
	if err != nil {
		t.Fatalf("%s: read the /api/v1 routes' successors from %s: %v", label, identifierAPIDir, err)
	}
	if res := famReplayCompareBToH(c, bObs, hObs, effects, routes); !res.Equal {
		t.Errorf("%s: B-to-H comparison found %d differences: %s", label, len(res.Differences), famKeyedComparisonSummary(res))
	}
}

// famReplaySend sends c's repeat to stack as W sent the stored request, W's credential and key
// included, in a request capture of its own, and holds the repeat to no effect. A repeat whose slot
// holds a lone CR carries c's side tokens, which the send protects, and an enforcement build's
// answer and lines are held to holding no token and no lone CR the request sent
// (identifierLeakScan), which holds a role-name value whose sides no token can name (T7, T10, T11,
// T13). The capture
// compares the default tables and the table guard holds every other one unchanged, since a repeat
// changes no row: a table a list builder reads after the request (identifierWToBAfterTables) would
// be kept whole on W's repeat until its case runs. It answers what stack answered, the observation
// a comparison takes, with the request as stack received it on its route among entries
// (famReplayPattern), and the log lines the repeat caused.
func famReplaySend(t *testing.T, stack *identifierRoleStack, c famReplayCase, userAgent string, entries map[string]identifierInventoryEntry) (httpAnswer, identifierObservedAnswer, []string) {
	t.Helper()
	credential, err := famReplayCredential(c.Headers)
	if err != nil {
		t.Fatalf("keyed/legacy-refusal-replay/%s: %v", c.Name, err)
	}
	tokens := famReplayRepeatTokens(c)
	req := identifierBuiltRequest{
		Method: c.Method, Path: c.Path, Body: c.Body, Headers: famKeyedCloneHeaders(c.Headers), Credential: credential,
		UserAgent: userAgent, SideTokens: tokens, inventoryEffects: &identifierRequestEffectDelta{},
	}
	ans, te, win, logLines, clocks := stack.sendBuiltWitnessed(t, req)
	if identifierEnforcingRole(stack.Input.Role) {
		identifierLeakScan(t, "keyed/legacy-refusal-replay/"+c.Name, req, ans, logLines, tokens)
	}
	for _, problem := range famReplayEffectProblems(req.inventoryEffects) {
		t.Errorf("keyed/legacy-refusal-replay/%s: %s's repeat %s", c.Name, stack.Role, problem)
	}
	return ans, identifierObservedAnswer{
		Method: req.Method, Status: ans.status, Header: ans.header, TransferEncoding: te, Body: ans.body, Window: win,
		BuildCommit: stack.Health.Commit, BuiltCommit: stack.Input.DispatchCommit, Clocks: clocks, RequestEffects: req.inventoryEffects,
		Sent: stack.sentRequest(req, famReplayPattern(c.Method, c.Path, entries)),
	}, logLines
}

// famReplayRepeatTokens is the side tokens c's repeat carries and an enforcement build's answer to
// it is scanned for: c's, where its slot holds a lone CR (SlotLoneCR), and none for a CRLF or
// backslash-r form, whose stored refusal names the value it was sent and is replayed as stored.
func famReplayRepeatTokens(c famReplayCase) []identifierSideTokenPair {
	if !c.SlotLoneCR {
		return nil
	}
	return c.Tokens
}

// TestFamReplayProtectsOnlyALoneCRRepeat holds the replay's repeats to famReplayRepeatTokens over
// a stored refusal replayed whole that names the value its form sent: the lone-CR and
// backslash-lone-CR forms' repeats fail the layered leak scan by their case, and the CRLF and
// backslash-r forms' pass.
func TestFamReplayProtectsOnlyALoneCRRepeat(t *testing.T) {
	t.Parallel()
	tokens := famReplayTok("name", "FRPROBEA", "FRPROBEB")
	for _, form := range famReplayQForms() {
		value := "FRPROBEA" + form.insert + "FRPROBEB"
		c := famReplayCase{
			Name: "T99/r1-name-" + form.name, Method: http.MethodPost, Path: "/api/v1/projects/FRP/artifacts",
			Body: `{"name":` + strconv.Quote(value) + `}`, SlotLoneCR: form.loneCR(), Tokens: tokens,
		}
		stored, err := json.Marshal(map[string]string{"code": "INVALID_NAME", "error": "name " + value + " is refused"})
		if err != nil {
			t.Fatal(err)
		}
		ans := httpAnswer{status: http.StatusBadRequest, header: http.Header{"Content-Type": {"application/json"}}, body: stored}
		req := identifierBuiltRequest{Method: c.Method, Path: c.Path, Body: c.Body, Headers: http.Header{"Content-Type": {"application/json"}}}
		failures := identifierRunSoftly(t, func(tb testing.TB) {
			identifierLeakScan(tb, "probe/"+c.Name, req, ans, nil, famReplayRepeatTokens(c))
		})
		if (failures != 0) != form.loneCR() {
			t.Errorf("%s: %d failures, want failing=%t", c.Name, failures, form.loneCR())
		}
	}
}

// famReplayPattern is the route pattern of method and path among entries, the identifier
// inventory (identifierRouteOf): the one pattern the route's entries share, or "" where no entry
// is the route or its entries name more than one pattern, so no entry of the W-to-B list chosen by
// its route applies.
func famReplayPattern(method, path string, entries map[string]identifierInventoryEntry) string {
	route, _, _, ok := identifierRouteOf(identifierBuiltRequest{Method: method, Path: path}, entries)
	if !ok || len(route) == 0 {
		return ""
	}
	for _, entry := range route[1:] {
		if entry.Pattern != route[0].Pattern {
			return ""
		}
	}
	return route[0].Pattern
}

// famReplayCompareWToB compares W's repeat of c's key, sent before the migration, with B's after
// it, as a repeat of a key W created, under the compatibility list's entries for the case and no
// other rule.
func famReplayCompareWToB(c famReplayCase, wObs, bObs identifierObservedAnswer, effects identifierEffectConfig) identifierComparisonResult {
	request := identifierWToBRequestOf(bObs.Sent)
	request.ProvedSession = r4CredentialSession(request.Credential)
	request.Replay, request.KeyOrigin = wtobReplayWCreated, wtobReplayWCreated
	return compareIdentifierAnswers(wObs, bObs, identifierRefusalBuildWToBConfig(wObs, bObs, identifierRefusalBuildWToB{
		Mode: compareWToB, WToB: &identifierWToBCase{CaseID: "keyed/legacy-refusal-replay/" + c.Name, Request: request}, Effects: effects,
	}))
}

// famReplayCredential is the kind of the credential W sent a stored request with
// (famReplayRig.credHeaders), which names the tables its own use stamps in a repeat's capture
// (identifierOwnRequestTablesOf): the shared agent token, the personal token the seeder minted, or
// the person's cookie.
func famReplayCredential(headers http.Header) (identifierCredentialKind, error) {
	switch auth := headers.Get("Authorization"); {
	case auth == "Bearer "+dispatchTestAgentToken:
		return credSharedAgent, nil
	case strings.HasPrefix(auth, "Bearer "):
		return credPersonalPerson, nil
	case auth == "" && headers.Get("Cookie") != "":
		return credPersonCookie, nil
	}
	return "", errors.New("the stored request carries none of the credentials the seeder sends")
}

// famReplayBaseProblems names each way B's answer to a repeat is not W's stored answer replayed
// under its key: B keeps every stored byte, the stored error's source slots included.
func famReplayBaseProblems(c famReplayCase, ans httpAnswer) []string {
	var problems []string
	if ans.status != c.StoredStatus {
		problems = append(problems, fmt.Sprintf("answered %d, want the stored %d", ans.status, c.StoredStatus))
	}
	if !bytes.Equal(ans.body, c.StoredBody) {
		problems = append(problems, fmt.Sprintf("answered body sha256=%s, want the stored body sha256=%s",
			sha256HexString(string(ans.body)), sha256HexString(string(c.StoredBody))))
	}
	if ans.header.Get(contracts.IdempotencyKeyHeader) != c.Key {
		problems = append(problems, "did not echo the stored key")
	}
	if rep := ans.header.Get(contracts.IdempotencyReplayedHeader); rep != "?1" {
		problems = append(problems, fmt.Sprintf("answered %s=%q, want ?1", contracts.IdempotencyReplayedHeader, rep))
	}
	if cl := ans.header.Get("Content-Length"); cl != "" && cl != strconv.Itoa(len(ans.body)) {
		problems = append(problems, fmt.Sprintf("answered Content-Length=%q for %d body bytes", cl, len(ans.body)))
	}
	return problems
}

// famReplayEffectProblems names what a repeat's capture shows it did: a row outside the tables a
// request's own credential stamps (identifierOwnRequestTables), which the capture judges itself, a
// probe that moved, or a call it sent; or that the capture observed nothing, which rules out none.
// A row is named by its key's digest, since a key can hold a value the case protects.
func famReplayEffectProblems(effects *identifierRequestEffectDelta) []string {
	if !identifierRequestEffectsObserved(effects) {
		return []string{"has no observed effects, so no write can be ruled out"}
	}
	var problems []string
	for _, table := range slices.Sorted(maps.Keys(effects.Tables)) {
		if identifierOwnRequestTables[table] {
			continue
		}
		for _, row := range effects.Tables[table] {
			problems = append(problems, fmt.Sprintf("wrote %s row sha256=%s", table, sha256HexString(row.Key)))
		}
	}
	for _, probe := range slices.Sorted(maps.Keys(effects.Probes)) {
		if moved := effects.Probes[probe]; moved != 0 {
			problems = append(problems, fmt.Sprintf("moved probe %s by %d", probe, moved))
		}
	}
	for _, log := range slices.Sorted(maps.Keys(effects.Calls)) {
		if sent := len(effects.Calls[log]); sent > 0 {
			problems = append(problems, fmt.Sprintf("sent %d %s calls", sent, log))
		}
	}
	return problems
}

// famReplayCompareBToH compares B's repeat of c with the head's, each with its request effects and
// under no compatibility rule. Where the head refuses first (famReplayCase.refusedFirst), the two
// answers differ by the head's own rule and each is held alone (famReplayBaseProblems,
// famKeyedAssertPreClaimRefusal), so the two captures alone are compared, as window answers;
// elsewhere the answers compare whole under the stored refusal's corrections
// (famReplayStoredPermissions) and the head's refusal Link on its route among routes
// (famReplayUnfilledLink).
func famReplayCompareBToH(c famReplayCase, bObs, hObs identifierObservedAnswer, effects identifierEffectConfig, routes identifierV1Routes) identifierComparisonResult {
	cfg := identifierComparisonConfig{Mode: compareBToH, Effects: effects}
	if c.refusedFirst() {
		return compareIdentifierAnswers(famReplayWindow(bObs), famReplayWindow(hObs), cfg)
	}
	cfg.R4Permissions = famReplayStoredPermissions(c)
	if link, ok := famReplayUnfilledLink(c, hObs.Sent, routes); ok {
		cfg.R4Permissions = append(cfg.R4Permissions, link)
	}
	return compareIdentifierAnswers(bObs, hObs, cfg)
}

// famReplayUnfilledLink is the permission of the head's Link on its repeat of c, a stored refusal,
// on the /api/v1 route sent names among routes. Where a value the route's successor fills from c's
// path or query holds a lone CR, B fills the Link with it as with any value (writeParts,
// api/v1_successor.go:286 at B 222d669e), while the head checks each raw value of a refusal before
// escaping and answers the route's unfilled successor Link (writeParts and unfilledFor, :291 and
// :230 at H), the Link identifierV1RefusalLink derives. Off the routes identifierRefusedBeforeHandler
// names, whose refusal on B links the unfilled successor too, that derived Link is the unfilled one
// only for such a value; every other repeat takes no permission, so its Link compares exactly.
func famReplayUnfilledLink(c famReplayCase, sent *identifierSentRequest, routes identifierV1Routes) (identifierR4Permission, bool) {
	if c.StoredStatus < http.StatusBadRequest || sent == nil {
		return identifierR4Permission{}, false
	}
	name := c.Method + " " + sent.Pattern
	route, declared := routes[name]
	if !declared || identifierRefusedBeforeHandler[name] {
		return identifierR4Permission{}, false
	}
	link, err := identifierV1RefusalLink(route, c.Path)
	if err != nil || !strings.HasPrefix(link, wtobLinkV1Index+"; title=") {
		return identifierR4Permission{}, false
	}
	return identifierR4TransformPermission("header:Link", r4PermittedTransform{
		RuleID: "R4/unfilled-successor-link", Kind: r4TransformUnfilledSuccessorLink, Expected: link,
	}), true
}

// famReplayWindow is obs's capture alone, as an R4 window's answer holds it (r4ObserveWindow).
func famReplayWindow(obs identifierObservedAnswer) identifierObservedAnswer {
	window := identifierObservedAnswer{Window: obs.Window, BuildCommit: obs.BuildCommit, BuiltCommit: obs.BuiltCommit, RequestEffects: obs.RequestEffects}
	if obs.RequestEffects != nil {
		window.Window = obs.RequestEffects.Window
	}
	return window
}

func famReplayAssertSpecFormMembers(t *testing.T, c famReplayCase, storedMap, gotMap map[string]any) {
	t.Helper()
	for _, problem := range famReplaySpecFormProblems(c, storedMap, gotMap) {
		t.Errorf("%s: %s", c.Name, problem)
	}
}

func famReplaySpecFormProblems(c famReplayCase, storedMap, gotMap map[string]any) []string {
	expected, err := famReplaySpecFormExpected(c, storedMap)
	if err != nil {
		return []string{err.Error()}
	}
	if !reflect.DeepEqual(expected, gotMap) {
		return []string{"structured replay differs outside its exact source-name corrections"}
	}
	return nil
}

// famReplaySpecFormExpected is the structured refusal the head replays for storedMap: every
// declared lone-CR source slot of its error, refusal and changes reason, and of its findings'
// document names and places, shown as the placeholder words, and every other member as stored.
func famReplaySpecFormExpected(c famReplayCase, storedMap map[string]any) (map[string]any, error) {
	expected := maps.Clone(storedMap)
	for _, key := range []string{"error", "refusal", "changes_reason"} {
		value, present := storedMap[key]
		if !present {
			if key == "error" {
				return nil, errors.New("stored structured refusal has no error")
			}
			continue
		}
		text, ok := value.(string)
		if !ok || (key == "error" && text == "") {
			return nil, errors.New("stored structured refusal has an invalid " + key)
		}
		shown, err := famReplayReplaceSourceSlots(c, text, key == "error")
		if err != nil {
			return nil, err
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
			return nil, errors.New("stored structured findings are not an array")
		}
		shown := make([]any, len(findings))
		for i, value := range findings {
			finding, ok := value.(map[string]any)
			if !ok {
				return nil, errors.New("stored structured finding is not an object")
			}
			shownFinding := maps.Clone(finding)
			if value, present := finding["document"]; present {
				if name, ok := value.(string); ok && famReplayHoldsRawLoneCR(name) && !slices.Contains(c.SlotValues, name) {
					return nil, errors.New("stored finding has no complete document-source metadata")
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
	return expected, nil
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
			rowBefore := famKeyedKeyRowDigest(t, head.Pool, login, key)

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
			if famKeyedKeyRowDigest(t, head.Pool, login, key) != rowBefore {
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
	beforeRow := famKeyedKeyRowDigest(t, head.Pool, login, key)

	if _, err := io.WriteString(pw, body); err != nil {
		_ = pw.Close()
		t.Fatalf("write repeat body to pipe: %v", err)
	}
	_ = pw.Close()

	hAns := testwait.Receive(t, "H drained repeat answer", hDone)
	afterRow := famKeyedKeyRowDigest(t, head.Pool, login, key)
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
			beforeRow := famKeyedKeyRowDigest(t, upgraded.Pool, tc.login, key)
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
					if famKeyedKeyRowDigest(t, upgraded.Pool, tc.login, key) != beforeRow {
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
			beforeRow := famKeyedKeyRowDigest(t, upgraded.Pool, login, key)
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
					if famKeyedKeyRowDigest(t, upgraded.Pool, login, key) != beforeRow {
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

// TestLegacyRefusalReplayComparesBWithTheHeadWhole holds a stored refusal's B-to-H comparison to
// both repeats' answers and request effects. The head's exact correction of a lone-CR source slot,
// in the error and in a structured refusal's other members, compares equal with B's stored bytes;
// any other change to a member on either side, and a row, a probe or a call only the head's
// capture holds, each fail it. Where the head refuses first, only the two captures compare.
func TestLegacyRefusalReplayComparesBWithTheHeadWhole(t *testing.T) {
	t.Parallel()
	const slot = "FRLEFT\rFRRIGHT.md"
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	bWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	hWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	encode := func(v map[string]any) []byte {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	quiet := func(win identifierTimeWindow) *identifierRequestEffectDelta {
		return &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"issues": {}}, Probes: map[string]int64{"listener_requests": 0},
			Calls: map[string][]map[string]any{"listener": {}}, Window: win,
		}
	}
	row := func(win identifierTimeWindow) *identifierRequestEffectDelta {
		d := quiet(win)
		d.Tables["issues"] = []r4TableRow{{Key: "key=K-1", Columns: map[string]any{"operation": "added", "after": map[string]any{"key": "K-1", "title": "Replayed"}}}}
		return d
	}
	probe := func(win identifierTimeWindow) *identifierRequestEffectDelta {
		d := quiet(win)
		d.Probes["listener_requests"] = 1
		return d
	}
	call := func(win identifierTimeWindow) *identifierRequestEffectDelta {
		d := quiet(win)
		d.Calls["listener"] = []map[string]any{identifierProbeCall(http.MethodGet, "/v1/interests/K-1", http.StatusOK,
			&identifierCapturedRequest{EscapedPath: "/v1/interests/K-1", RequestURI: "/v1/interests/K-1", Header: map[string]any{}})}
		return d
	}
	compare := func(c famReplayCase, bBody, hBody []byte, hStatus int, hEffects *identifierRequestEffectDelta) identifierComparisonResult {
		answer := func(win identifierTimeWindow, status int, body []byte, effects *identifierRequestEffectDelta) identifierObservedAnswer {
			return identifierObservedAnswer{Method: http.MethodPatch, Status: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: body, Window: win, RequestEffects: effects}
		}
		return famReplayCompareBToH(c, answer(bWin, c.StoredStatus, bBody, quiet(bWin)), answer(hWin, hStatus, hBody, hEffects), identifierEffectConfig{}, nil)
	}
	failsAt := func(t *testing.T, res identifierComparisonResult, at string) {
		t.Helper()
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, at) }) {
			t.Fatalf("the comparison must fail at %s: %v", at, res.Differences)
		}
	}
	taken := func(name string) map[string]any {
		return map[string]any{"code": "ARTIFACT_NAME_TAKEN", "error": "an artifact named \"" + name + "\" already exists"}
	}
	stored, corrected := encode(taken(slot)), encode(taken(famKeyedValuePlaceholder))
	replay := famReplayCase{Name: "T12/r1-s3-name-lone-cr", Key: "fam-replay-t12-1", StoredStatus: http.StatusConflict, StoredBody: stored, SlotLoneCR: true, SlotValues: []string{slot}}

	t.Run("stored-replay", func(t *testing.T) {
		if res := compare(replay, stored, corrected, http.StatusConflict, quiet(hWin)); !res.Equal {
			t.Fatalf("B's stored bytes and the head's exact correction, neither with an effect, must compare equal: %v", res.Differences)
		}
		recoded := taken(famKeyedValuePlaceholder)
		recoded["code"] = "ARTIFACT_INPUT"
		for _, c := range []struct {
			name, at     string
			bBody, hBody []byte
			hEffects     *identifierRequestEffectDelta
		}{
			{"a-row-only-the-head-wrote", "table:issues[", stored, corrected, row(hWin)},
			{"a-probe-only-the-head-moved", "effect:listener_requests", stored, corrected, probe(hWin)},
			{"a-call-only-the-head-sent", "effect:listener-calls", stored, corrected, call(hWin)},
			{"another-head-member", "$.code", stored, encode(recoded), quiet(hWin)},
			{"another-head-correction", "$.error", stored, encode(taken("another name")), quiet(hWin)},
			{"a-corrected-b", "$.error", corrected, corrected, quiet(hWin)},
		} {
			t.Run(c.name, func(t *testing.T) {
				failsAt(t, compare(replay, c.bBody, c.hBody, http.StatusConflict, c.hEffects), c.at)
			})
		}
	})

	t.Run("structured-refusal", func(t *testing.T) {
		judged := func(name string) map[string]any {
			message := "the verification " + name + " version 1 names a check no sentence states"
			return map[string]any{"code": "SPEC_FORM", "error": message, "refusal": message, "changes_reason": message,
				"findings": []any{map[string]any{"document": name, "where": name + " version 1", "kind": "procedure", "rule": "sentence-words", "line": 3}}}
		}
		stale, fixed := judged(slot), judged(famKeyedValuePlaceholder)
		with := func(v map[string]any, member string, value any) []byte {
			changed := maps.Clone(v)
			changed[member] = value
			return encode(changed)
		}
		spec := famReplayCase{Name: "SPEC_FORM/verification-name-lone-cr", Key: "fam-replay-spec-1", StoredStatus: http.StatusUnprocessableEntity,
			StoredBody: encode(stale), SlotLoneCR: true, SpecForm: true, SlotValues: []string{slot}}
		if res := compare(spec, spec.StoredBody, encode(fixed), spec.StoredStatus, quiet(hWin)); !res.Equal {
			t.Fatalf("B's stored structured refusal and the head's exact correction of each member must compare equal: %v", res.Differences)
		}
		finding := func(v map[string]any, member, value string) []any {
			changed := maps.Clone(v["findings"].([]any)[0].(map[string]any))
			changed[member] = value
			return []any{changed}
		}
		for _, c := range []struct {
			name, at     string
			bBody, hBody []byte
		}{
			{"an-uncorrected-head-refusal", "$.refusal", spec.StoredBody, with(fixed, "refusal", stale["refusal"])},
			{"an-uncorrected-head-finding", "$.findings[0].document", spec.StoredBody, with(fixed, "findings", stale["findings"])},
			{"a-corrected-b-changes-reason", "$.changes_reason", with(stale, "changes_reason", fixed["changes_reason"]), encode(fixed)},
			{"a-head-refusal-changing-other-text", "$.refusal", spec.StoredBody,
				with(fixed, "refusal", strings.Replace(fixed["refusal"].(string), "names a check", "names two checks", 1))},
			{"a-head-finding-place-changing-other-text", "$.findings[0].where", spec.StoredBody,
				with(fixed, "findings", finding(fixed, "where", famKeyedValuePlaceholder+" version 2"))},
		} {
			t.Run(c.name, func(t *testing.T) {
				failsAt(t, compare(spec, c.bBody, c.hBody, spec.StoredStatus, quiet(hWin)), c.at)
			})
		}

		t.Run("a-member-holding-no-identifier-takes-no-permission", func(t *testing.T) {
			const reason = "Revise the verification before asking again."
			plain := spec
			plain.StoredBody = with(stale, "changes_reason", reason)
			var paths []string
			for _, perm := range famReplayStoredPermissions(plain) {
				paths = append(paths, perm.Path)
			}
			if want := []string{"$.error", "$.refusal", "$.findings[0].document", "$.findings[0].where"}; !slices.Equal(paths, want) {
				t.Fatalf("permissions at %q, want only the members whose stored text holds the identifier %q", paths, want)
			}
			if res := compare(plain, plain.StoredBody, with(fixed, "changes_reason", reason), plain.StoredStatus, quiet(hWin)); !res.Equal {
				t.Fatalf("a member holding no identifier that both sides keep must compare equal: %v", res.Differences)
			}
			failsAt(t, compare(plain, plain.StoredBody, with(fixed, "changes_reason", famKeyedValuePlaceholder), plain.StoredStatus, quiet(hWin)), "$.changes_reason")
		})
	})

	t.Run("refused-first", func(t *testing.T) {
		early := replay
		early.Early = &famReplayField{EntryID: "r10-patch-api-v1-artifacts-id-name", Status: http.StatusBadRequest, Code: "ARTIFACT_INPUT", Field: "name"}
		refusal := encode(map[string]any{"code": "ARTIFACT_INPUT", "error": "name holds a lone carriage return; remove it"})
		if res := compare(early, stored, refusal, http.StatusBadRequest, quiet(hWin)); !res.Equal {
			t.Fatalf("where the head refuses first, captures with no effect on either side must compare equal: %v", res.Differences)
		}
		failsAt(t, compare(early, stored, refusal, http.StatusBadRequest, row(hWin)), "table:issues[")
		ranOut := early
		ranOut.RunHeader = "0195d1a0-3242-7000-8000-000000000001"
		if res := compare(ranOut, stored, corrected, http.StatusConflict, quiet(hWin)); !res.Equal {
			t.Fatalf("a repeat under a going run that ended reaches the stored answer on both builds and must compare whole: %v", res.Differences)
		}
		failsAt(t, compare(ranOut, stored, refusal, http.StatusBadRequest, quiet(hWin)), "status mismatch")
	})
}

// TestLegacyRefusalReplayHoldsTheHeadsLinkToItsRefusalRule holds the Link of the head's repeat of a
// stored refusal on a /api/v1 route, as the tree declares the route's successor, to the head's
// refusal rule. Where the session the successor fills holds a lone CR, alone or after a backslash,
// B's filled Link and the head's unfilled one compare equal, and the head's filled Link, another
// route's unfilled Link and a missing Link each fail, as the comparison with no route to derive the
// rule from does. Where it holds a CR LF or a literal backslash-r, no permission is taken: the two
// filled Links compare equal and the head's unfilled one fails. A route whose B refusal links the
// unfilled successor too, a route that names no successor and a stored success take none either.
func TestLegacyRefusalReplayHoldsTheHeadsLinkToItsRefusalRule(t *testing.T) {
	t.Parallel()
	routes, err := identifierTreeV1Routes()
	if err != nil {
		t.Fatalf("read the /api/v1 routes' successors from %s: %v", identifierAPIDir, err)
	}
	const (
		pattern  = "/api/v1/agents/{session_id}/artifacts"
		unfilled = `</api/v2>; rel="successor-version"; title="POST /api/v2/agents/{session_id}/artifacts"`
	)
	start := time.Date(2026, 12, 20, 7, 55, 29, 0, time.UTC)
	bWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	hWin := identifierTimeWindow{Start: start.Add(time.Second), End: start.Add(3 * time.Second)}
	refusal := func(session string) []byte {
		raw, err := json.Marshal(map[string]any{"code": "INVALID_SESSION_ID", "error": fmt.Sprintf("session_id %q is not a session id", session)})
		if err != nil {
			t.Fatal(err)
		}
		return append(raw, '\n')
	}
	row := func(form, insert string) famReplayCase {
		session := "FRTTHONEA" + insert + "FRTTHONEB"
		return famReplayCase{Name: "T31/r1-path-session-" + form, Method: http.MethodPost, Path: "/api/v1/agents/" + url.PathEscape(session) + "/artifacts",
			Key: "fam-replay-t31-r1-path-session-" + form, StoredStatus: http.StatusBadRequest, StoredBody: refusal(session),
			SlotLoneCR: famReplayHoldsRawLoneCR(session), SlotValues: []string{session}}
	}
	filled := func(c famReplayCase) string {
		return "</api/v2" + strings.TrimPrefix(c.Path, "/api/v1") + `>; rel="successor-version"`
	}
	sent := func(c famReplayCase) *identifierSentRequest {
		return &identifierSentRequest{Method: c.Method, Pattern: pattern, Path: c.Path}
	}
	answer := func(c famReplayCase, win identifierTimeWindow, body []byte, link string) identifierObservedAnswer {
		header := http.Header{"Content-Type": {"application/json"}}
		if link != "" {
			header.Set("Link", link)
		}
		return identifierObservedAnswer{Method: c.Method, Status: c.StoredStatus, Header: header, Body: body, Window: win, Sent: sent(c),
			RequestEffects: &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: win}}
	}
	compare := func(t *testing.T, c famReplayCase, routes identifierV1Routes, bLink, hLink string) identifierComparisonResult {
		t.Helper()
		hBody := c.StoredBody
		if c.SlotLoneCR {
			hBody = refusal(famKeyedValuePlaceholder)
		}
		return famReplayCompareBToH(c, answer(c, bWin, c.StoredBody, bLink), answer(c, hWin, hBody, hLink), identifierEffectConfig{}, routes)
	}
	failsAtLink := func(t *testing.T, res identifierComparisonResult) {
		t.Helper()
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "header:Link ") }) {
			t.Fatalf("the comparison must fail at header:Link: %v", res.Differences)
		}
		t.Logf("differences: %v", res.Differences)
	}

	for _, form := range []struct{ name, insert string }{{"lone-cr", "\r"}, {"backslash-lone-cr", "\\\r"}} {
		c := row(form.name, form.insert)
		t.Run(form.name, func(t *testing.T) {
			if !c.SlotLoneCR {
				t.Fatal("the session must hold a raw lone CR")
			}
			res := compare(t, c, routes, filled(c), unfilled)
			if !res.Equal || !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
				return b.Path == "header:Link" && b.Kind == "r4-permission" && b.Source == "R4/unfilled-successor-link"
			}) {
				t.Fatalf("B's filled Link and the head's unfilled one must compare equal under the head's refusal rule: %v (bindings %v)", res.Differences, res.Bindings)
			}
			for name, hLink := range map[string]string{
				"the-head's-filled-link":        filled(c),
				"another-route's-unfilled-link": `</api/v2>; rel="successor-version"; title="GET /api/v2/agents/{session_id}/artifacts"`,
				"the-index-link":                wtobLinkV1Index,
				"no-link-on-the-head":           "",
			} {
				t.Run(name, func(t *testing.T) { failsAtLink(t, compare(t, c, routes, filled(c), hLink)) })
			}
			t.Run("the-unfilled-link-with-no-route-to-derive-the-rule-from", func(t *testing.T) {
				failsAtLink(t, compare(t, c, nil, filled(c), unfilled))
			})
		})
	}
	for _, form := range []struct{ name, insert string }{{"crlf", "\r\n"}, {"backslash-r", `\r`}} {
		c := row(form.name, form.insert)
		t.Run(form.name, func(t *testing.T) {
			if _, ok := famReplayUnfilledLink(c, sent(c), routes); ok {
				t.Fatal("a session that holds no lone CR must take no Link permission")
			}
			if res := compare(t, c, routes, filled(c), filled(c)); !res.Equal {
				t.Fatalf("both builds' filled Links must compare equal: %v", res.Differences)
			}
			failsAtLink(t, compare(t, c, routes, filled(c), unfilled))
		})
	}
	t.Run("routes-and-answers-that-take-no-permission", func(t *testing.T) {
		slug := url.PathEscape("FRTTHTHREEA\rFRTTHTHREEB")
		for _, c := range []struct {
			name, pattern, path string
			status              int
		}{
			{"a-route-whose-B-refusal-links-the-unfilled-successor", "/api/v1/issues/{key}/artifacts/{slug}/edits", "/api/v1/issues/FRDG-1/artifacts/" + slug + "/edits", http.StatusNotFound},
			{"a-route-that-names-no-successor", "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert", "/api/v1/issues/FRDI-1/artifacts/" + slug + "/premortem-convert", http.StatusNotFound},
			{"a-stored-success", pattern, row("lone-cr", "\r").Path, http.StatusCreated},
		} {
			if _, declared := routes[http.MethodPost+" "+c.pattern]; !declared {
				t.Fatalf("%s: the tree declares no POST %s", c.name, c.pattern)
			}
			replay := famReplayCase{Method: http.MethodPost, Path: c.path, StoredStatus: c.status}
			if perm, ok := famReplayUnfilledLink(replay, &identifierSentRequest{Method: http.MethodPost, Pattern: c.pattern, Path: c.path}, routes); ok {
				t.Errorf("%s took the Link permission %s", c.name, perm.RuleID)
			}
		}
	})
}

// TestLegacyRefusalReplayComparesWWithB holds B's repeat of a key W stored to W's own repeat of it
// before the migration, as a repeat of a key W created, under the compatibility list and no other
// rule: the two replays of one stored refusal, neither with an effect, compare equal, and B's
// correction of the stored error, another status, a missing replay marker, or a row, a probe or a
// call only B's capture holds, each fail it.
func TestLegacyRefusalReplayComparesWWithB(t *testing.T) {
	t.Parallel()
	const (
		key  = "fam-replay-t12-r1-s3-name-lone-cr-7"
		path = "/api/v1/artifacts/0195d1a0-3242-7000-8000-0000000000a1"
	)
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	wWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	bWin := identifierTimeWindow{Start: start.Add(time.Hour), End: start.Add(time.Hour + 2*time.Second)}
	stored := []byte(`{"code":"ARTIFACT_NAME_TAKEN","error":"an artifact named \"FRLEFT\rFRRIGHT.md\" already exists"}` + "\n")
	c := famReplayCase{Name: "T12/r1-s3-name-lone-cr", Method: http.MethodPatch, Path: path, Key: key, StoredStatus: http.StatusConflict, StoredBody: stored,
		SlotLoneCR: true, SlotValues: []string{"FRLEFT\rFRRIGHT.md"}}
	quiet := func(win identifierTimeWindow) *identifierRequestEffectDelta {
		return &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"issues": {}}, Probes: map[string]int64{"listener_requests": 0},
			Calls: map[string][]map[string]any{"listener": {}}, Window: win,
		}
	}
	replay := func(win identifierTimeWindow) identifierObservedAnswer {
		return identifierObservedAnswer{
			Method: http.MethodPatch, Status: http.StatusConflict, Body: slices.Clone(stored), Window: win, RequestEffects: quiet(win),
			Header: http.Header{"Content-Type": {"application/json"}, "Idempotency-Key": {key}, "Idempotency-Replayed": {"?1"}},
			Sent: &identifierSentRequest{Method: http.MethodPatch, Pattern: "/api/v1/artifacts/{id}", Path: path, ContentType: "application/json",
				Body: []byte(`{"name":"FRLEFT\rFRRIGHT.md"}`), IdempotencyKey: key, Credential: credPersonalPerson},
		}
	}
	res := famReplayCompareWToB(c, replay(wWin), replay(bWin), identifierEffectConfig{})
	if !res.Equal || res.Mode != compareWToB || res.CompatList != wToBCompatibilityListVersion {
		t.Fatalf("two replays of one stored refusal must compare equal W-to-B under the list: mode=%s list=%q %v", res.Mode, res.CompatList, res.Differences)
	}
	for _, m := range []struct {
		name, at string
		change   func(*identifierObservedAnswer)
	}{
		{"a-corrected-error", "$.error", func(b *identifierObservedAnswer) {
			b.Body = bytes.Replace(b.Body, []byte(`FRLEFT\rFRRIGHT.md`), []byte(famKeyedValuePlaceholder), 1)
		}},
		{"another-status", "status mismatch", func(b *identifierObservedAnswer) { b.Status = http.StatusBadRequest }},
		{"no-replay-marker", "header:Idempotency-Replayed", func(b *identifierObservedAnswer) { b.Header.Del("Idempotency-Replayed") }},
		{"a-row-only-b-wrote", "table:issues[", func(b *identifierObservedAnswer) {
			b.RequestEffects.Tables["issues"] = []r4TableRow{{Key: "key=K-1", Columns: map[string]any{"operation": "added", "after": map[string]any{"key": "K-1"}}}}
		}},
		{"a-probe-only-b-moved", "effect:listener_requests", func(b *identifierObservedAnswer) { b.RequestEffects.Probes["listener_requests"] = 1 }},
		{"a-call-only-b-sent", "effect:listener-calls", func(b *identifierObservedAnswer) {
			b.RequestEffects.Calls["listener"] = []map[string]any{identifierProbeCall(http.MethodGet, "/v1/interests/K-1", http.StatusOK,
				&identifierCapturedRequest{EscapedPath: "/v1/interests/K-1", RequestURI: "/v1/interests/K-1", Header: map[string]any{}})}
		}},
	} {
		t.Run(m.name, func(t *testing.T) {
			b := replay(bWin)
			m.change(&b)
			res := famReplayCompareWToB(c, replay(wWin), b, identifierEffectConfig{})
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, m.at) }) {
				t.Fatalf("B's repeat must give W's replay exactly; want a difference at %s: %v", m.at, res.Differences)
			}
		})
	}
}

// TestLegacyRefusalReplayNamesTheRouteOfItsRequest holds a repeat's request to the route pattern
// its inventory entries share, which the W-to-B list chooses route entries by, and to none where no
// entry is the route.
func TestLegacyRefusalReplayNamesTheRouteOfItsRequest(t *testing.T) {
	t.Parallel()
	entries := map[string]identifierInventoryEntry{
		"name":   {ID: "name", Method: http.MethodPatch, Pattern: "/api/v1/artifacts/{id}", Field: "name"},
		"actor":  {ID: "actor", Method: http.MethodPatch, Pattern: "/api/v1/artifacts/{id}", Field: "actor.id"},
		"upload": {ID: "upload", Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/artifacts", Field: "name"},
	}
	for _, c := range []struct{ method, path, want string }{
		{http.MethodPatch, "/api/v1/artifacts/0195d1a0-3242-7000-8000-0000000000a1", "/api/v1/artifacts/{id}"},
		{http.MethodPost, "/api/v1/issues/FRAB-1/artifacts", "/api/v1/issues/{key}/artifacts"},
		{http.MethodPost, "/api/v1/artifacts/0195d1a0-3242-7000-8000-0000000000a1", ""},
		{http.MethodPost, "/api/v1/artifacts/a/versions/1/reviews", ""},
	} {
		if got := famReplayPattern(c.method, c.path, entries); got != c.want {
			t.Errorf("%s %s: pattern %q, want %q", c.method, c.path, got, c.want)
		}
	}
}

// TestLegacyRefusalReplayHoldsEachRepeatToNoEffect holds each side's repeat to no effect on its
// own: a capture with nothing in it, or with only the use stamp of the credential the request
// presented, passes, and a stored row, a moved probe, a sent call or a capture that observed
// nothing each fail it.
func TestLegacyRefusalReplayHoldsEachRepeatToNoEffect(t *testing.T) {
	t.Parallel()
	quiet := func() *identifierRequestEffectDelta {
		return &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"request_keys": {}, "agent_tokens": {}}, Probes: map[string]int64{"listener_requests": 0, "nats_stream_head": 0},
			Calls: map[string][]map[string]any{"listener": {}, "nats": {}},
		}
	}
	if problems := famReplayEffectProblems(quiet()); len(problems) != 0 {
		t.Fatalf("a capture with nothing in it is no effect: %q", problems)
	}
	stamped := quiet()
	stamped.Tables["agent_tokens"] = []r4TableRow{{Key: "id=1", Columns: map[string]any{"operation": "changed"}}}
	if problems := famReplayEffectProblems(stamped); len(problems) != 0 {
		t.Fatalf("the presented token's use stamp, which the capture judges itself, is no effect of the repeat: %q", problems)
	}
	for _, c := range []struct {
		name, want string
		effects    func() *identifierRequestEffectDelta
	}{
		{"a-key-row", "wrote request_keys row", func() *identifierRequestEffectDelta {
			d := quiet()
			d.Tables["request_keys"] = []r4TableRow{{Key: "idempotency_key=k,login=ada", Columns: map[string]any{"operation": "changed"}}}
			return d
		}},
		{"a-moved-probe", "moved probe nats_stream_head by 1", func() *identifierRequestEffectDelta {
			d := quiet()
			d.Probes["nats_stream_head"] = 1
			return d
		}},
		{"a-sent-call", "sent 1 listener calls", func() *identifierRequestEffectDelta {
			d := quiet()
			d.Calls["listener"] = []map[string]any{{"method": http.MethodGet, "path": "/v1/interests/K-1"}}
			return d
		}},
		{"no-capture", "no observed effects", func() *identifierRequestEffectDelta { return nil }},
		{"a-failed-capture", "no observed effects", func() *identifierRequestEffectDelta {
			return identifierFailedEffects("after-snapshot", errors.New("snapshot read failed"))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			problems := famReplayEffectProblems(c.effects())
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, c.want) }) {
				t.Fatalf("problems %q, want one naming %q", problems, c.want)
			}
		})
	}
}

// TestLegacyRefusalReplayHoldsBToTheStoredAnswer holds B's repeat to W's stored answer replayed
// under its key: the stored status and bytes, the key echoed, the replay marked and a length its
// bytes give pass, and each other one fails.
func TestLegacyRefusalReplayHoldsBToTheStoredAnswer(t *testing.T) {
	t.Parallel()
	stored := []byte(`{"code":"ARTIFACT_NAME_TAKEN","error":"an artifact named \"FRLEFT\rFRRIGHT.md\" already exists"}` + "\n")
	c := famReplayCase{Key: "fam-replay-t12-1", StoredStatus: http.StatusConflict, StoredBody: stored}
	replayed := func() httpAnswer {
		h := http.Header{}
		h.Set(contracts.IdempotencyKeyHeader, c.Key)
		h.Set(contracts.IdempotencyReplayedHeader, "?1")
		h.Set("Content-Length", strconv.Itoa(len(stored)))
		return httpAnswer{status: http.StatusConflict, header: h, body: slices.Clone(stored)}
	}
	if problems := famReplayBaseProblems(c, replayed()); len(problems) != 0 {
		t.Fatalf("the stored answer replayed under its key: %q", problems)
	}
	for _, m := range []struct {
		name   string
		change func(*httpAnswer)
	}{
		{"another-status", func(a *httpAnswer) { a.status = http.StatusBadRequest }},
		{"a-corrected-error", func(a *httpAnswer) {
			a.body = bytes.Replace(a.body, []byte(`FRLEFT\rFRRIGHT.md`), []byte(famKeyedValuePlaceholder), 1)
			a.header.Set("Content-Length", strconv.Itoa(len(a.body)))
		}},
		{"no-key-echo", func(a *httpAnswer) { a.header.Del(contracts.IdempotencyKeyHeader) }},
		{"not-marked-replayed", func(a *httpAnswer) { a.header.Del(contracts.IdempotencyReplayedHeader) }},
		{"a-length-its-bytes-do-not-give", func(a *httpAnswer) { a.header.Set("Content-Length", strconv.Itoa(len(a.body)+1)) }},
	} {
		t.Run(m.name, func(t *testing.T) {
			ans := replayed()
			m.change(&ans)
			if len(famReplayBaseProblems(c, ans)) == 0 {
				t.Fatal("B's repeat must give W's stored answer exactly, under its key")
			}
		})
	}
}

// TestLegacyRefusalReplaySendsTheStoredCredential holds a repeat to the kind of the credential W
// sent the stored request with, which names the token table its own use stamps in the repeat's
// capture, and refuses a stored request that carries none of the seeder's credentials.
func TestLegacyRefusalReplaySendsTheStoredCredential(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		headers http.Header
		want    identifierCredentialKind
		tables  []string
	}{
		{"shared-agent", http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}, credSharedAgent, nil},
		{"seeded-personal-token", http.Header{"Authorization": {"Bearer dsp_famreplay"}}, credPersonalPerson, []string{"agent_tokens"}},
		{"person-cookie", http.Header{"Cookie": {"dispatch_session=v"}, "Origin": {idRefCanonicalOrigin}}, credPersonCookie, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := famReplayCredential(c.headers)
			if err != nil || got != c.want {
				t.Fatalf("credential = %q, %v; want %q", got, err, c.want)
			}
			if tables := identifierOwnRequestTablesOf(identifierBuiltRequest{Credential: got, Headers: c.headers}); !slices.Equal(tables, c.tables) {
				t.Fatalf("own request tables = %q, want %q", tables, c.tables)
			}
		})
	}
	if _, err := famReplayCredential(http.Header{"Content-Type": {"application/json"}}); err == nil {
		t.Fatal("a stored request with none of the seeder's credentials must be refused, not sent unauthenticated")
	}
}
