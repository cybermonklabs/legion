//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

func init() {
	registerR4Case(r4Case{
		Name:  "refusal/not-removable/all-routes",
		PRow:  "P06",
		DRows: []string{"D26", "D38"},
		Run:   r4NativeCaseNotRemovableAllRoutes,
	})
	registerR4Case(r4Case{
		Name:  "refusal/claim-holder-id/all-routes",
		PRow:  "P06",
		DRows: []string{"D25", "D38"},
		Run:   r4NativeCaseClaimHolderIDAllRoutes,
	})
	registerR4Case(r4Case{
		Name:  "outputs/no-route",
		PRow:  "P06",
		DRows: []string{"D13", "D38"},
		Run:   r4NativeCaseOutputsNoRoute,
	})
	registerR4Case(r4Case{
		Name:  "outputs/successor-link",
		PRow:  "P06",
		DRows: []string{"D08", "D38"},
		Run:   r4NativeCaseOutputsSuccessorLink,
	})
	registerR4Case(r4Case{
		Name:  "outputs/accesslog",
		PRow:  "P06",
		DRows: []string{"D13", "D38"},
		Run:   r4NativeCaseOutputsAccessLog,
	})
	registerR4Case(r4Case{
		Name:  "outputs/key-paths",
		PRow:  "P06",
		DRows: []string{"D11"},
		Run:   r4NativeCaseOutputsKeyPaths,
	})
	registerR4Case(r4Case{
		Name:  "outputs/keyed-lost-answer-and-inflight",
		PRow:  "P06",
		DRows: []string{"D12"},
		Run:   r4NativeCaseOutputsKeyedLostAnswerAndInflight,
	})
	registerR4Case(r4Case{
		Name:  "outputs/destination",
		PRow:  "P06",
		DRows: []string{"D10", "D38"},
		Run:   r4NativeCaseOutputsDestination,
	})
	registerR4Case(r4Case{
		Name:  "outputs/fallback",
		PRow:  "P06",
		DRows: []string{"D30", "D38"},
		Run:   r4NativeCaseOutputsFallback,
	})
	registerR4Case(r4Case{
		Name:  "outputs/held",
		PRow:  "P06",
		DRows: []string{"D30", "D36", "D38"},
		Run:   r4NativeCaseOutputsHeld,
	})
	registerR4Case(r4Case{
		Name:  "outputs/outbox-holder",
		PRow:  "P06",
		DRows: []string{"D32"},
		Run:   r4NativeCaseOutputsOutboxHolder,
	})
	registerR4Case(r4Case{
		Name:  "outputs/expiry-role",
		PRow:  "P06",
		DRows: []string{"D35"},
		Run:   r4NativeCaseOutputsExpiryRole,
	})
	registerR4Case(r4Case{
		Name:  "refusal/structured-exceptions",
		PRow:  "P06",
		DRows: []string{"D38"},
		Run:   r4NativeCaseStructuredExceptions,
	})
	registerR4Case(r4Case{
		Name:  "refusal/id-ambiguous-deleted-by",
		PRow:  "P06",
		DRows: []string{"D38"},
		Run:   r4NativeCaseIDAmbiguousDeletedBy,
	})
}

func r4NativeAnySlotPerm(ruleID, path, slot, words string) identifierR4Permission {
	quoted := strconv.Quote(slot)
	quotedWords := strconv.Quote(words)
	escaped := url.PathEscape(slot)
	return identifierR4Permission{
		RuleID: ruleID,
		Path:   path,
		Check: func(left, right any) error {
			bVal, bOK := left.(string)
			hVal, hOK := right.(string)
			if !bOK || !hOK {
				return fmt.Errorf("expected string values, got left=%T right=%T", left, right)
			}
			want := bVal
			if strings.Contains(want, quoted) {
				want = strings.ReplaceAll(want, quoted, quotedWords)
			}
			if strings.Contains(want, slot) {
				want = strings.ReplaceAll(want, slot, words)
			}
			if strings.Contains(want, escaped) {
				want = strings.ReplaceAll(want, escaped, words)
			}
			if want == bVal {
				return fmt.Errorf("B value missing raw, quoted, or escaped slot (b_sha=%s)", sha256HexString(bVal)[:16])
			}
			if hVal == bVal {
				return fmt.Errorf("H equals B without R4 protection (sha=%s)", sha256HexString(hVal)[:16])
			}
			if hVal != want {
				return fmt.Errorf("H differs from expected R4 replacement (b_sha=%s h_sha=%s want_sha=%s)",
					sha256HexString(bVal)[:16], sha256HexString(hVal)[:16], sha256HexString(want)[:16])
			}
			return nil
		},
	}
}

func r4NativeRequestKeyDigest(t *testing.T, s *identifierRoleStack, idem string) string {
	t.Helper()
	var rowJSON string
	if err := s.Pool.QueryRow(context.Background(), `
		SELECT row_to_json(r)::text FROM (
			SELECT login, idempotency_key, request_digest, method, path, attempt, status, headers, encode(response, 'hex') AS response_hex, recovery, committed_at
			FROM request_keys WHERE idempotency_key = $1
		) r`, idem).Scan(&rowJSON); err != nil {
		t.Fatalf("%s read request_keys row %q: %v", s.Role, idem, err)
	}
	return sha256HexString(rowJSON)
}

func r4NativeFindAccessLine(t *testing.T, lines []string, ua string) parsedAccessLine {
	t.Helper()
	parsed, err := parseDispatchLogOutput([]byte(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatalf("parse access log: %v", err)
	}
	for _, al := range parsed.Access {
		if al.UserAgent == ua {
			return al
		}
	}
	t.Fatalf("no access log line recorded for user_agent=%s", ua)
	return parsedAccessLine{}
}

func r4NativeScrapeMetricLine(t *testing.T, s *identifierRoleStack, prefix string) string {
	t.Helper()
	ans := doHTTPRequest(t, s.DirectHTTP, http.MethodGet, s.Process.url("/metrics"), "", http.Header{}, "")
	if ans.status != http.StatusOK {
		t.Fatalf("%s GET /metrics status=%d", s.Role, ans.status)
	}
	for _, line := range strings.Split(string(ans.body), "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// r4NativeCreateIssueForced files an issue past the near-copy gate: a form loop files the same
// title on one stack once per form, which the gate refuses as POSSIBLE_DUPLICATE.
func r4NativeCreateIssueForced(t *testing.T, stack *identifierRoleStack, title string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"project": idRefProjectKey,
		"title":   title,
		"force":   true,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues", Body: string(body),
		Credential: credPersonalPerson, UserAgent: "r4-create-issue-forced-" + stack.Role,
	})
	var out struct {
		Key string `json:"key"`
	}
	if ans.status != http.StatusCreated || json.Unmarshal(ans.body, &out) != nil || out.Key == "" {
		t.Fatalf("%s forced create issue: status=%d body_sha256=%s", stack.Role, ans.status, sha256HexString(string(ans.body))[:12])
	}
	return out.Key
}

type r4NativeOutputForm struct {
	name      string
	value     string
	hasLoneCR bool
}

func r4NativeOutputForms(prefix, loneCR string) []r4NativeOutputForm {
	return []r4NativeOutputForm{
		{"lone-cr", loneCR, true},
		{"ordinary", prefix + "ORDAA-clean-" + prefix + "ORDBB", false},
		{"lf", prefix + "LFAA\n" + prefix + "LFBB", false},
		{"crlf", prefix + "CLAA\r\n" + prefix + "CLBB", false},
		{"mixed", prefix + "MXAA\r" + prefix + "MXMID\r\n" + prefix + "MXBB", true},
		{"literal", prefix + `BSAA\r` + prefix + "BSBB", false},
	}
}

func r4NativeLoneCRTokens(fieldID, value string) []identifierSideTokenPair {
	for i := range len(value) {
		if value[i] == '\r' && (i+1 >= len(value) || value[i+1] != '\n') {
			lStart := i
			for lStart > 0 && isR4TokenChar(value[lStart-1]) {
				lStart--
			}
			rEnd := i + 1
			for rEnd < len(value) && isR4TokenChar(value[rEnd]) {
				rEnd++
			}
			left, right := value[lStart:i], value[i+1:rEnd]
			if left != "" && right != "" {
				return []identifierSideTokenPair{{FieldID: fieldID, Left: left, Right: right}}
			}
		}
	}
	return nil
}

func isR4TokenChar(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func r4NativeCaseNotRemovableAllRoutes(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok    = "NOTREMAA"
		rightTok   = "NOTREMBB"
		topicCR    = "notifications.dispatch.>." + leftTok + "\r" + rightTok
		topicOrd   = "notifications.dispatch.>.NRORDAA-clean-NRORDBB"
		topicMixed = "notifications.dispatch.>.NRMXAA\rNRMXMID\r\nNRMXBB"
		topicLF    = "notifications.dispatch.>.NRLFAA\nNRLFBB"
		topicCRLF  = "notifications.dispatch.>.NRCLAA\r\nNRCLBB"
		topicLit   = `notifications.dispatch.>.NRBSAA\rNRBSBB`
		v1KeyL     = "NRV1KEYAA"
		v1KeyR     = "NRV1KEYBB"
		v1KeyRaw   = v1KeyL + "\r" + v1KeyR
		v1KeyTopic = "notifications.dispatch.issue." + v1KeyRaw + ".*"
	)

	type regResult struct {
		status int
		code   string
	}
	observeRegistration := func(s *identifierRoleStack) regResult {
		sid := "r4-d26-reg-" + strings.ToLower(s.Role)
		ans := r4NativeRegisterSession(t, s, sid, map[string]any{
			"topics": []string{topicCR},
		})
		code, _ := r4NativeJSONErrorField(t, ans.body)
		t.Logf("%s native registration of notifications.dispatch.>.<CR>: status=%d code=%q", s.Role, ans.status, code)
		if ans.status == 0 {
			t.Fatalf("%s native registration returned status 0", s.Role)
		}
		return regResult{status: ans.status, code: code}
	}
	head := h.ensureHeadStack(t)
	var bReg regResult
	if h.Inputs.Mode == idRefModeComplete {
		wReg := observeRegistration(r4NativeEnsureWarningStack(t, h))
		bReg = observeRegistration(h.ensureBaseStack(t))
		if wReg.status != bReg.status || wReg.code != bReg.code {
			t.Logf("W-to-B native registration differed: W=(%d,%q) B=(%d,%q)", wReg.status, wReg.code, bReg.status, bReg.code)
		}
	}
	hReg := observeRegistration(head)
	if h.Inputs.Mode == idRefModeComplete && (hReg.status != bReg.status || hReg.code != bReg.code) {
		t.Errorf("H native registration (%d,%q) changed relative to B (%d,%q)", hReg.status, hReg.code, bReg.status, bReg.code)
	}

	if h.Inputs.Mode == idRefModeComplete {
		type savedReplay struct {
			label      string
			path       string
			key        string
			storedBody []byte
			topic      string
			hasLoneCR  bool
		}
		runStoredReplay := func(t *testing.T, seederRole string, seederInput identifierRoleInput) {
			t.Helper()
			dbURL := storetest.Empty(t)
			sEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:        seederRole + "-d26",
				Input:       seederInput,
				Rig:         h.Rig,
				DatabaseURL: dbURL,
			})
			sIssue := r4NativeCreateIssue(t, sEph.Stack, "D26 "+seederRole+" stored not-removable")
			sDoc := r4NativeCreateProjectDoc(t, sEph.Stack, "d26-"+strings.ToLower(seederRole)+"-doc.md", "# D26\n")

			topics := []struct {
				name      string
				topic     string
				hasLoneCR bool
			}{
				{"lone-cr", topicCR, true},
				{"ordinary", topicOrd, false},
				{"mixed", topicMixed, true},
				{"lf", topicLF, false},
				{"crlf", topicCRLF, false},
				{"literal", topicLit, false},
			}
			var saved []savedReplay
			for _, tc := range topics {
				sid := "r4-d26-" + strings.ToLower(seederRole) + "-" + tc.name
				r4NativePutKVJSON(t, sEph.Stack.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
					"session_id": sid,
					"machine_id": "r4-legacy-machine",
					"dir":        "/work/legacy",
					"topics":     []string{tc.topic},
					"updated_at": time.Now().UnixMilli(),
				})
				routes := []struct{ name, path string }{
					{"v2-issue", "/api/v2/issues/" + sIssue + "/subscribers/" + sid},
					{"v2-doc", "/api/v2/artifacts/" + sDoc + "/subscribers/" + sid},
				}
				if !tc.hasLoneCR {
					routes = routes[:1]
				}
				for _, rt := range routes {
					for _, pref := range []struct{ label, hdr string }{
						{"nopref", ""},
						{"pref", r4NativePreferRecip},
					} {
						if !tc.hasLoneCR && pref.label == "pref" {
							continue
						}
						idem := fmt.Sprintf("r4-d26-%s-%s-%s-%s", strings.ToLower(seederRole), tc.name, rt.name, pref.label)
						hdr := http.Header{}
						if pref.hdr != "" {
							hdr.Set("Prefer", pref.hdr)
						}
						ans, _, _ := sEph.Stack.sendBuilt(t, identifierBuiltRequest{
							Method:         http.MethodDelete,
							Path:           rt.path,
							Headers:        hdr,
							Credential:     credPersonalPerson,
							IdempotencyKey: idem,
							UserAgent:      h.nextUserAgent("d26-seed-" + idem),
						})
						if ans.status != http.StatusConflict {
							t.Fatalf("%s %s status=%d, want 409 NOT_REMOVABLE", seederRole, idem, ans.status)
						}
						saved = append(saved, savedReplay{
							label:      seederRole + "/" + tc.name + "/" + rt.name + "/" + pref.label,
							path:       rt.path,
							key:        idem,
							storedBody: bytes.Clone(ans.body),
							topic:      tc.topic,
							hasLoneCR:  tc.hasLoneCR,
						})
					}
				}
			}
			sEph.stop(t)

			hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:            "H-d26-from-" + seederRole,
				Input:           h.Inputs.Head,
				Rig:             h.Rig,
				DatabaseURL:     dbURL,
				SkipSeedProject: true,
			})
			defer hUp.stop(t)

			for _, sk := range saved {
				beforeDigest := r4NativeRequestKeyDigest(t, hUp.Stack, sk.key)
				for _, repPref := range []struct{ label, hdr string }{
					{"replay-nopref", ""},
					{"replay-pref", r4NativePreferRecip},
				} {
					hdr := http.Header{}
					if repPref.hdr != "" {
						hdr.Set("Prefer", repPref.hdr)
					}
					ans, _, logs := hUp.Stack.sendBuilt(t, identifierBuiltRequest{
						Method:         http.MethodDelete,
						Path:           sk.path,
						Headers:        hdr,
						Credential:     credPersonalPerson,
						IdempotencyKey: sk.key,
						UserAgent:      h.nextUserAgent("d26-h-rep-" + sk.key + "-" + repPref.label),
					})
					if ans.status != http.StatusConflict {
						t.Errorf("H replay %s/%s status=%d, want 409", sk.label, repPref.label, ans.status)
					}
					if ans.header.Get("Idempotency-Key") != sk.key || ans.header.Get("Idempotency-Replayed") != "?1" {
						t.Errorf("H replay %s/%s missing replay headers (key=%q replayed=%q)",
							sk.label, repPref.label, ans.header.Get("Idempotency-Key"), ans.header.Get("Idempotency-Replayed"))
					}
					code, errMsg := r4NativeJSONErrorField(t, ans.body)
					if code != "NOT_REMOVABLE" {
						t.Errorf("H replay %s/%s code=%q, want NOT_REMOVABLE", sk.label, repPref.label, code)
					}
					if sk.hasLoneCR {
						if !strings.Contains(errMsg, r4NativeLoneCRWords) {
							t.Errorf("H replay %s/%s did not replace lone-CR topic with LoneCRWords", sk.label, repPref.label)
						}
						_, storedErr := r4NativeJSONErrorField(t, sk.storedBody)
						wantErr := strings.ReplaceAll(storedErr, sk.topic, r4NativeLoneCRWords)
						if errMsg != wantErr {
							t.Errorf("H replay %s/%s error differs from stored answer with only topic replaced", sk.label, repPref.label)
						}
						r4NativeAssertNoLeakOnH(t, "r4/refusal/not-removable/replay/"+sk.label+"/"+repPref.label, ans.body, ans.header, logs,
							r4NativeLoneCRTokens("topic", sk.topic), nil)
					} else if !bytes.Equal(ans.body, sk.storedBody) {
						t.Errorf("H replay control %s/%s altered stored non-lone-CR body bytes", sk.label, repPref.label)
					}
				}
				if afterDigest := r4NativeRequestKeyDigest(t, hUp.Stack, sk.key); afterDigest != beforeDigest {
					t.Errorf("H replay %s mutated stored request_keys row", sk.label)
				}
			}
		}
		t.Run("stored-replay/from-W", func(t *testing.T) { runStoredReplay(t, "W", h.Inputs.Warning) })
		t.Run("stored-replay/from-B", func(t *testing.T) { runStoredReplay(t, "B", h.Inputs.Base) })
	}

	hIssue := r4NativeCreateIssue(t, head, "D26 fresh H")
	hDoc := r4NativeCreateProjectDoc(t, head, "d26-h-doc.md", "# D26 H\n")
	var bIssue, bDoc string
	var base *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		bIssue = r4NativeCreateIssue(t, base, "D26 fresh B")
		bDoc = r4NativeCreateProjectDoc(t, base, "d26-b-doc.md", "# D26 B\n")
	}

	for _, tc := range []struct {
		name      string
		topic     string
		hasLoneCR bool
	}{
		{"lone-cr", topicCR, true},
		{"ordinary", topicOrd, false},
		{"mixed", topicMixed, true},
		{"lf", topicLF, false},
		{"crlf", topicCRLF, false},
		{"literal", topicLit, false},
	} {
		t.Run("fresh/"+tc.name, func(t *testing.T) {
			sid := "r4-d26-fr-" + tc.name
			putRow := func(s *identifierRoleStack) []byte {
				r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
					"session_id": sid,
					"machine_id": "r4-legacy-machine",
					"dir":        "/work/legacy",
					"topics":     []string{tc.topic},
					"updated_at": time.Now().UnixMilli(),
				})
				return r4NativeGetKVBytes(t, s.Probes.NATSJetStream, "envoy_interests", sid)
			}
			hInterestBefore := putRow(head)
			var bInterestBefore []byte
			if base != nil {
				bInterestBefore = putRow(base)
			}

			for _, rt := range []struct {
				name, hPath, bPath string
				keyed              bool
			}{
				{"v1-issue", "/api/v1/issues/" + hIssue + "/subscribers/" + sid, "/api/v1/issues/" + bIssue + "/subscribers/" + sid, false},
				{"v1-doc", "/api/v1/artifacts/" + hDoc + "/subscribers/" + sid, "/api/v1/artifacts/" + bDoc + "/subscribers/" + sid, false},
				{"v2-issue", "/api/v2/issues/" + hIssue + "/subscribers/" + sid, "/api/v2/issues/" + bIssue + "/subscribers/" + sid, true},
				{"v2-doc", "/api/v2/artifacts/" + hDoc + "/subscribers/" + sid, "/api/v2/artifacts/" + bDoc + "/subscribers/" + sid, true},
			} {
				idem := ""
				if rt.keyed {
					idem = "r4-d26-fr-" + tc.name + "-" + rt.name
				}
				hAns, hObs, hLogs := r4NativeSendObserved(t, head, identifierBuiltRequest{
					Method: http.MethodDelete, Path: rt.hPath, Credential: credPersonalPerson,
					IdempotencyKey: idem, UserAgent: h.nextUserAgent("d26-fr-h-" + tc.name + "-" + rt.name),
				})
				if hAns.status != http.StatusConflict {
					t.Errorf("H %s/%s status=%d, want 409", tc.name, rt.name, hAns.status)
					continue
				}
				var bObs identifierObservedAnswer
				if base != nil {
					var bAns httpAnswer
					bAns, bObs, _ = r4NativeSendObserved(t, base, identifierBuiltRequest{
						Method: http.MethodDelete, Path: rt.bPath, Credential: credPersonalPerson,
						IdempotencyKey: idem, UserAgent: h.nextUserAgent("d26-fr-b-" + tc.name + "-" + rt.name),
					})
					if bAns.status != http.StatusConflict {
						t.Fatalf("B %s/%s status=%d, want 409", tc.name, rt.name, bAns.status)
					}
					if rt.keyed {
						var perms []r4PermittedTransform
						if tc.hasLoneCR {
							perms = []r4PermittedTransform{{RuleID: "D26", Location: r4JSONLocation("ans", "$.error"), Kind: r4TransformWholeIdentifier, Slot: tc.topic}}
						}
						r4NativeAssertCompareTriple(t, "r4/refusal/not-removable/fresh/"+tc.name+"/"+rt.name, nil,
							r4Observation{Role: "B", Answers: map[string]identifierObservedAnswer{"ans": bObs}},
							r4Observation{Role: "H", Answers: map[string]identifierObservedAnswer{"ans": hObs}},
							r4ComparisonConfig{}, r4ComparisonConfig{Permitted: perms})
					} else {
						_, bErr := r4NativeJSONErrorField(t, bAns.body)
						_, hErr := r4NativeJSONErrorField(t, hAns.body)
						want := bErr
						if tc.hasLoneCR {
							want = strings.ReplaceAll(bErr, tc.topic, r4NativeLoneCRWords)
						}
						if hErr != want {
							t.Errorf("H fresh %s/%s error differs from B (hasLoneCR=%v)", tc.name, rt.name, tc.hasLoneCR)
						}
					}
				}
				_, hErr := r4NativeJSONErrorField(t, hAns.body)
				if tc.hasLoneCR {
					if !strings.Contains(hErr, r4NativeLoneCRWords) {
						t.Errorf("H %s/%s did not replace topic with LoneCRWords", tc.name, rt.name)
					}
					r4NativeAssertNoLeakOnH(t, "r4/refusal/not-removable/fresh/"+tc.name+"/"+rt.name, hAns.body, hAns.header, hLogs,
						r4NativeLoneCRTokens("topic", tc.topic), nil)
				}
				if rt.keyed {
					beforeKey := r4NativeRequestKeyDigest(t, head, idem)
					for _, pref := range []struct{ label, hdr string }{
						{"nopref", ""},
						{"pref", r4NativePreferRecip},
					} {
						hdr := http.Header{}
						if pref.hdr != "" {
							hdr.Set("Prefer", pref.hdr)
						}
						repAns, _, repLogs := head.sendBuilt(t, identifierBuiltRequest{
							Method: http.MethodDelete, Path: rt.hPath, Headers: hdr, Credential: credPersonalPerson,
							IdempotencyKey: idem, UserAgent: h.nextUserAgent("d26-fr-rep-" + tc.name + "-" + rt.name + "-" + pref.label),
						})
						if repAns.status != http.StatusConflict || repAns.header.Get("Idempotency-Replayed") != "?1" {
							t.Errorf("H fresh replay %s/%s/%s status=%d replayed=%q", tc.name, rt.name, pref.label, repAns.status, repAns.header.Get("Idempotency-Replayed"))
						}
						if !bytes.Equal(repAns.body, hAns.body) {
							t.Errorf("H fresh replay %s/%s/%s body differed from first stored H answer", tc.name, rt.name, pref.label)
						}
						if tc.hasLoneCR {
							r4NativeAssertNoLeakOnH(t, "r4/refusal/not-removable/fresh-replay/"+tc.name+"/"+rt.name+"/"+pref.label, repAns.body, repAns.header, repLogs,
								r4NativeLoneCRTokens("topic", tc.topic), nil)
						}
					}
					if afterKey := r4NativeRequestKeyDigest(t, head, idem); afterKey != beforeKey {
						t.Errorf("H fresh replay %s/%s mutated stored request_keys row", tc.name, rt.name)
					}
				}
			}
			if !bytes.Equal(hInterestBefore, r4NativeGetKVBytes(t, head.Probes.NATSJetStream, "envoy_interests", sid)) {
				t.Errorf("H fresh %s mutated stored envoy_interests record", tc.name)
			}
			if base != nil && !bytes.Equal(bInterestBefore, r4NativeGetKVBytes(t, base.Probes.NATSJetStream, "envoy_interests", sid)) {
				t.Errorf("B fresh %s mutated stored envoy_interests record", tc.name)
			}
		})
	}

	t.Run("v1-encoded-cr-key", func(t *testing.T) {
		const v1Sid = "r4-d26-v1key-sid"
		r4NativePutKVJSON(t, head.Probes.NATSJetStream, "envoy_interests", v1Sid, map[string]any{
			"session_id": v1Sid,
			"machine_id": "r4-legacy-machine",
			"dir":        "/work/v1key",
			"topics":     []string{v1KeyTopic},
			"updated_at": time.Now().UnixMilli(),
		})
		var beforeKeys int
		_ = head.Pool.QueryRow(context.Background(), `SELECT count(*) FROM request_keys`).Scan(&beforeKeys)
		ans, _, logs := head.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodDelete,
			Path:       "/api/v1/issues/" + url.PathEscape(v1KeyRaw) + "/subscribers/" + v1Sid,
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("d26-v1key"),
		})
		var afterKeys int
		_ = head.Pool.QueryRow(context.Background(), `SELECT count(*) FROM request_keys`).Scan(&afterKeys)
		if afterKeys != beforeKeys {
			t.Errorf("H v1-encoded-cr-key stored %d unexpected request_keys rows", afterKeys-beforeKeys)
		}
		if ans.status != http.StatusConflict {
			t.Errorf("H v1-encoded-cr-key status=%d, want 409 NOT_REMOVABLE", ans.status)
		}
		wantUnfilled := `</api/v2>; rel="successor-version"; title="DELETE /api/v2/issues/{key}/subscribers/{session_id}"`
		if gotLink := ans.header.Get("Link"); gotLink != wantUnfilled {
			t.Errorf("H v1-encoded-cr-key Link=%q, want exact unfilled %q", gotLink, wantUnfilled)
		}
		r4NativeAssertNoLeakOnH(t, "r4/refusal/not-removable/v1-encoded-cr-key", ans.body, ans.header, logs,
			[]identifierSideTokenPair{{FieldID: "key", Left: v1KeyL, Right: v1KeyR}}, nil)
	})
}

func r4NativeCaseClaimHolderIDAllRoutes(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok   = "CLMHOLDAA"
		rightTok  = "CLMHOLDBB"
		holderCR  = leftTok + "\r" + rightTok
		originCR  = "CLMORIGAA\rCLMORIGBB"
		contender = "r4-d25-contender"
		holderOne = "r4-d25-one"
		holderTwo = "r4-d25-two"
	)

	seedHolderSQL := func(t *testing.T, s *identifierRoleStack, issueKey, holderID, originTitle string) {
		t.Helper()
		actor := map[string]any{"kind": "session", "id": holderID}
		if originTitle != "" {
			actor["origin"] = map[string]any{"session_title": originTitle}
		}
		raw, _ := json.Marshal(actor)
		if _, err := s.Pool.Exec(context.Background(),
			`UPDATE issues SET claimed_by = $1::jsonb, claimed_at = now() WHERE key = $2`, string(raw), issueKey); err != nil {
			t.Fatalf("%s seed claim holder SQL: %v", s.Role, err)
		}
	}

	var raceObserved identifierObservedAnswer
	runContendedRace := func(t *testing.T, eph *r4NativeEphemeralStack, issueKey, finalHolder, finalOrigin, idem, pref string) (httpAnswer, []string) {
		t.Helper()
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE issues SET claimed_by = NULL, claimed_at = NULL WHERE key = $1`, issueKey); err != nil {
			t.Fatalf("%s clear claim: %v", eph.Stack.Role, err)
		}
		seedHolderSQL(t, eph.Stack, issueKey, holderOne, "")
		var mu sync.Mutex
		hits := 0
		g1In, g1Out := make(chan struct{}), make(chan struct{})
		g2In, g2Out := make(chan struct{}), make(chan struct{})
		eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") {
				mu.Lock()
				hits++
				n := hits
				mu.Unlock()
				if n == 1 {
					close(g1In)
					<-g1Out
				} else if n == 2 {
					close(g2In)
					<-g2Out
				}
			}
			return false
		})
		defer eph.ListenerProxy.SetIntercept(nil)

		reqBody, _ := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": contender}})
		hdr := http.Header{}
		if pref != "" {
			hdr.Set("Prefer", pref)
		}
		type result struct {
			ans  httpAnswer
			obs  identifierObservedAnswer
			logs []string
		}
		done := make(chan result, 1)
		go func() {
			ans, obs, logs := r4NativeSendObserved(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodPut, Path: "/api/v2/issues/" + issueKey + "/claim", Body: string(reqBody),
				Headers: hdr, Credential: credSharedAgent, IdempotencyKey: idem,
				UserAgent: h.nextUserAgent("d25-contend-" + eph.Stack.Role + "-" + idem),
			})
			done <- result{ans: ans, obs: obs, logs: logs}
		}()

		select {
		case <-g1In:
		case <-time.After(15 * time.Second):
			close(g1Out)
			close(g2Out)
			t.Fatalf("%s contended race: timed out waiting for lookup #1", eph.Stack.Role)
		}
		seedHolderSQL(t, eph.Stack, issueKey, holderTwo, "")
		close(g1Out)

		select {
		case <-g2In:
		case <-time.After(15 * time.Second):
			close(g2Out)
			t.Fatalf("%s contended race: timed out waiting for lookup #2", eph.Stack.Role)
		}
		seedHolderSQL(t, eph.Stack, issueKey, finalHolder, finalOrigin)
		close(g2Out)

		res := <-done
		raceObserved = res.obs
		if res.ans.status != http.StatusConflict {
			t.Fatalf("%s contended race (%s) status=%d, want 409 CLAIM_CONTENDED", eph.Stack.Role, idem, res.ans.status)
		}
		return res.ans, res.logs
	}

	t.Run("fresh-and-unreachable", func(t *testing.T) {
		runFresh := func(role string, input identifierRoleInput) (httpAnswer, []string, r4Observation) {
			eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:  role + "-d25-fresh",
				Input: input,
				Rig:   h.Rig,
			})
			defer eph.stop(t)
			for _, id := range []string{holderOne, holderTwo, contender} {
				r4NativeRegisterSession(t, eph.Stack, id, map[string]any{"title": id})
			}
			issueKey := r4NativeCreateIssue(t, eph.Stack, "D25 fresh")
			ans, logs := runContendedRace(t, eph, issueKey, holderCR, originCR, "r4-d25-fresh-key", "")
			var storedResponse []byte
			var keyJSON []byte
			if err := eph.Stack.Pool.QueryRow(context.Background(), `
				SELECT response, to_jsonb(k) || jsonb_build_object('response', convert_from(response, 'UTF8')::jsonb)
				FROM request_keys k WHERE idempotency_key = 'r4-d25-fresh-key'
			`).Scan(&storedResponse, &keyJSON); err != nil {
				t.Fatalf("%s read native fresh contention key: %v", role, err)
			}
			if !bytes.Equal(storedResponse, ans.body) {
				t.Errorf("%s fresh contention stored response bytes differ from native answer", role)
			}
			keyRow := map[string]any{}
			if err := json.Unmarshal(keyJSON, &keyRow); err != nil {
				t.Fatalf("%s decode fresh contention key row: %v", role, err)
			}
			var claimJSON []byte
			if err := eph.Stack.Pool.QueryRow(context.Background(), `
				SELECT jsonb_build_object('key', key, 'claimed_by', claimed_by, 'claimed_at', claimed_at)
				FROM issues WHERE key = $1`, issueKey).Scan(&claimJSON); err != nil {
				t.Fatalf("%s read native fresh contention claim: %v", role, err)
			}
			claimRow := map[string]any{}
			if err := json.Unmarshal(claimJSON, &claimRow); err != nil {
				t.Fatalf("%s decode fresh contention claim: %v", role, err)
			}
			return ans, logs, r4Observation{
				Role:    role,
				Answers: map[string]identifierObservedAnswer{"fresh": raceObserved},
				Tables: map[string][]r4TableRow{
					"request_keys": {{Key: "key=fresh", Columns: keyRow}},
					"issues":       {{Key: "issue=fresh", Columns: claimRow}},
				},
				Window: raceObserved.Window,
			}
		}
		var bAns httpAnswer
		var wObs, bObs r4Observation
		if h.Inputs.Mode == idRefModeComplete {
			_, _, wObs = runFresh("W", h.Inputs.Warning)
			bAns, _, bObs = runFresh("B", h.Inputs.Base)
		}
		hAns, hLogs, hObs := runFresh("H", h.Inputs.Head)
		code, hErr := r4NativeJSONErrorField(t, hAns.body)
		if code != "CLAIM_CONTENDED" || !strings.Contains(hErr, r4NativeLoneCRWords) {
			t.Errorf("H fresh CLAIM_CONTENDED code=%q did not replace holder ID with LoneCRWords", code)
		}
		if h.Inputs.Mode == idRefModeComplete {
			_, bErr := r4NativeJSONErrorField(t, bAns.body)
			if hErr != strings.ReplaceAll(strings.ReplaceAll(bErr, holderCR, r4NativeLoneCRWords), originCR, r4NativeLoneCRLineFeeds(originCR)) {
				t.Errorf("H fresh CLAIM_CONTENDED error differs from B with only holder replaced")
			}
			errorView := func(lv, rv any) error {
				l, lok := lv.(string)
				r, rok := rv.(string)
				want := strings.ReplaceAll(strings.ReplaceAll(l, holderCR, r4NativeLoneCRWords), originCR, r4NativeLoneCRLineFeeds(originCR))
				if !lok || !rok || l == want || r != want {
					return fmt.Errorf("fresh contention diagnostic differs outside its holder-ID and title components")
				}
				return nil
			}
			config := func(protect bool) r4ComparisonConfig {
				fresh := identifierComparisonConfig{
					TimestampPaths: map[string]identifierTimestampBinding{"$.claim.at": {SourceColumn: "issues.claimed_at"}},
				}
				cfg := r4ComparisonConfig{
					TableTimestamps: map[string]identifierTimestampBinding{
						"request_keys.created_at":        {SourceColumn: "request_keys.created_at"},
						"request_keys.response.claim.at": {SourceColumn: "issues.claimed_at"},
						"issues.claimed_at":              {SourceColumn: "issues.claimed_at"},
					},
				}
				if protect {
					fresh.R4Permissions = []identifierR4Permission{{RuleID: "D25", Path: "$.error", Check: errorView}}
					cfg.TablePermissions = []r4TablePermission{{
						RuleID: "D25", Location: r4TableLocation("request_keys", "key=fresh", "response.error"), Check: errorView,
					}}
				}
				cfg.AnswerConfigs = map[string]identifierComparisonConfig{"fresh": fresh}
				return cfg
			}
			r4NativeAssertCompareTriple(t, "r4/refusal/claim-holder-id/fresh", &wObs, bObs, hObs, config(false), config(true))
		}
		r4NativeAssertNoLeakOnH(t, "r4/refusal/claim-holder-id/fresh", hAns.body, hAns.header, hLogs,
			[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}},
			[]identifierStructuredException{{JSONPath: "$.claim.actor.id", CallerReadSHA: sha256HexString(holderCR)}})

		// A transport outage must not be mistaken for the nil-Envoy API-host branch.
		noEnvoyDB := storetest.Empty(t)
		hNoEnvoy := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:        "H-d25-unreach-prod",
			Input:       h.Inputs.Head,
			Rig:         h.Rig,
			DatabaseURL: noEnvoyDB,
			NoListener:  true,
		})
		defer hNoEnvoy.stop(t)
		uIssue := r4NativeCreateIssue(t, hNoEnvoy.Stack, "D25 unreachable H")
		seedHolderSQL(t, hNoEnvoy.Stack, uIssue, holderCR, originCR)
		contenderBody, _ := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": contender}})
		for _, rt := range []struct{ name, method, path, idem string }{
			{"v1-post", http.MethodPost, "/api/v1/issues/" + uIssue + "/claim", ""},
			{"v1-delete", http.MethodDelete, "/api/v1/issues/" + uIssue + "/claim", ""},
			{"v2-put", http.MethodPut, "/api/v2/issues/" + uIssue + "/claim", "r4-d25-unreach-put"},
			{"v2-delete", http.MethodDelete, "/api/v2/issues/" + uIssue + "/claim", "r4-d25-unreach-del"},
		} {
			ans, _, logs := hNoEnvoy.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: rt.method, Path: rt.path, Body: string(contenderBody),
				Credential: credSharedAgent, IdempotencyKey: rt.idem,
				UserAgent: h.nextUserAgent("d25-unreach-" + rt.name),
			})
			if ans.status != http.StatusServiceUnavailable {
				t.Errorf("H unreachable %s status=%d, want 503 ENVOY_UNAVAILABLE", rt.name, ans.status)
			}
			_, errMsg := r4NativeJSONErrorField(t, ans.body)
			if !strings.Contains(errMsg, r4NativeLoneCRWords) {
				t.Errorf("H unreachable %s did not protect lone-CR holder ID with LoneCRWords", rt.name)
			}
			r4NativeAssertNoLeakOnH(t, "r4/refusal/claim-holder-id/unreachable/"+rt.name, ans.body, ans.header, logs,
				[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}}, nil)
		}
	})

	if h.Inputs.Mode != idRefModeComplete {
		return
	}

	runStoredClaimReplay := func(t *testing.T, seederRole string, seederInput identifierRoleInput) {
		t.Helper()
		dbURL := storetest.Empty(t)
		sEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:        seederRole + "-d25",
			Input:       seederInput,
			Rig:         h.Rig,
			DatabaseURL: dbURL,
		})
		for _, id := range []string{holderOne, holderTwo, contender} {
			r4NativeRegisterSession(t, sEph.Stack, id, map[string]any{"title": id})
		}
		issueKey := r4NativeCreateIssue(t, sEph.Stack, "D25 "+seederRole+" contended")

		type storedCase struct {
			name       string
			holder     string
			origin     string
			key        string
			storedBody []byte
			hasLoneCR  bool
		}
		seeds := []struct {
			name, holder, origin, pref string
			hasLoneCR                  bool
		}{
			{"cr-nopref", holderCR, originCR, "", true},
			{"cr-pref", holderCR, originCR, r4NativePreferRecip, true},
			{"ordinary", "CLMORDAA-clean-CLMORDBB", "", "", false},
			{"mixed", "CLMMXAA\rCLMMXMID\r\nCLMMXBB", "", "", true},
			{"lf", "CLMLFAA\nCLMLFBB", "", "", false},
			{"crlf", "CLMCLAA\r\nCLMCLBB", "", "", false},
			{"literal", `CLMBSAA\rCLMBSBB`, "", "", false},
		}
		var saved []storedCase
		for _, sc := range seeds {
			idem := "r4-d25-" + strings.ToLower(seederRole) + "-" + sc.name
			ans, _ := runContendedRace(t, sEph, issueKey, sc.holder, sc.origin, idem, sc.pref)
			saved = append(saved, storedCase{
				name:       seederRole + "/" + sc.name,
				holder:     sc.holder,
				origin:     sc.origin,
				key:        idem,
				storedBody: bytes.Clone(ans.body),
				hasLoneCR:  sc.hasLoneCR,
			})
		}
		sEph.stop(t)

		hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            "H-d25-from-" + seederRole,
			Input:           h.Inputs.Head,
			Rig:             h.Rig,
			DatabaseURL:     dbURL,
			NoListener:      true,
			SkipSeedProject: true,
		})
		defer hUp.stop(t)
		contenderBody, _ := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": contender}})

		for _, sc := range saved {
			beforeKey := r4NativeRequestKeyDigest(t, hUp.Stack, sc.key)
			for _, pref := range []struct{ label, hdr string }{
				{"nopref", ""},
				{"pref", r4NativePreferRecip},
			} {
				if !sc.hasLoneCR && pref.label == "pref" {
					continue
				}
				hdr := http.Header{}
				if pref.hdr != "" {
					hdr.Set("Prefer", pref.hdr)
				}
				ans, _, logs := hUp.Stack.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodPut, Path: "/api/v2/issues/" + issueKey + "/claim", Body: string(contenderBody),
					Headers: hdr, Credential: credSharedAgent, IdempotencyKey: sc.key,
					UserAgent: h.nextUserAgent("d25-h-rep-" + sc.key + "-" + pref.label),
				})
				if ans.status != http.StatusConflict || ans.header.Get("Idempotency-Key") != sc.key || ans.header.Get("Idempotency-Replayed") != "?1" {
					t.Errorf("H replay %s/%s status=%d key=%q replayed=%q",
						sc.name, pref.label, ans.status, ans.header.Get("Idempotency-Key"), ans.header.Get("Idempotency-Replayed"))
				}
				if sc.hasLoneCR {
					code, errMsg := r4NativeJSONErrorField(t, ans.body)
					_, storedErr := r4NativeJSONErrorField(t, sc.storedBody)
					if code != "CLAIM_CONTENDED" || errMsg != strings.ReplaceAll(storedErr, sc.holder, r4NativeLoneCRWords) {
						t.Errorf("H replay %s/%s error did not match stored answer with only holder replaced", sc.name, pref.label)
					}
					r4NativeAssertNoLeakOnH(t, "r4/refusal/claim-holder-id/replay/"+sc.name+"/"+pref.label, ans.body, ans.header, logs,
						r4NativeLoneCRTokens("holder_session_id", sc.holder),
						[]identifierStructuredException{{JSONPath: "$.claim.actor.id", CallerReadSHA: sha256HexString(sc.holder)}})
				} else if !bytes.Equal(ans.body, sc.storedBody) {
					t.Errorf("H replay control %s/%s altered stored non-lone-CR body bytes", sc.name, pref.label)
				}
			}
			if afterKey := r4NativeRequestKeyDigest(t, hUp.Stack, sc.key); afterKey != beforeKey {
				t.Errorf("H replay %s mutated stored request_keys row", sc.name)
			}
		}
	}
	t.Run("stored-replay/from-W", func(t *testing.T) { runStoredClaimReplay(t, "W", h.Inputs.Warning) })
	t.Run("stored-replay/from-B", func(t *testing.T) { runStoredClaimReplay(t, "B", h.Inputs.Base) })
}

func r4NativeCaseOutputsNoRoute(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		warn = r4NativeEnsureWarningStack(t, h)
		base = h.ensureBaseStack(t)
	}
	for _, form := range r4NativeOutputForms("NRCTRL", "NOROUTEAA\rNOROUTEBB") {
		t.Run(form.name, func(t *testing.T) {
			rawPath := "/api/v1/nonexistent/" + form.value
			req := identifierBuiltRequest{
				Method: http.MethodGet, Path: "/api/v1/nonexistent/" + url.PathEscape(form.value),
				Credential: credPersonalPerson, UserAgent: "r4-d13-no-route-" + form.name,
			}
			observe := func(s *identifierRoleStack) (httpAnswer, r4Observation, []string) {
				ans, obs, logs := r4NativeSendObserved(t, s, req)
				if ans.status != http.StatusNotFound {
					t.Fatalf("%s no-route status=%d, want 404", s.Role, ans.status)
				}
				return ans, r4Observation{Role: s.Role, Answers: map[string]identifierObservedAnswer{"no_route": obs}}, logs
			}
			var wObs, bObs r4Observation
			if base != nil {
				_, wObs, _ = observe(warn)
				_, bObs, _ = observe(base)
			}
			hAns, hObs, hLogs := observe(head)
			_, errMsg := r4NativeJSONErrorField(t, hAns.body)
			want := "no route for GET " + rawPath
			var cfg r4ComparisonConfig
			if form.hasLoneCR {
				want = "no route for GET " + r4NativeLoneCRPathWords
				cfg.AnswerConfigs = map[string]identifierComparisonConfig{
					"no_route": {R4Permissions: []identifierR4Permission{
						r4NativeAnySlotPerm("D13", "$.error", rawPath, r4NativeLoneCRPathWords),
					}},
				}
			}
			if errMsg != want {
				t.Errorf("H no-route/%s error mismatch: got_sha=%s want_sha=%s", form.name, sha256HexString(errMsg), sha256HexString(want))
			}
			if base != nil {
				r4NativeAssertCompareTriple(t, "r4/outputs/no-route/"+form.name, &wObs, bObs, hObs, r4ComparisonConfig{}, cfg)
			}
			if form.hasLoneCR {
				r4NativeAssertNoLeakOnH(t, "r4/outputs/no-route/"+form.name, hAns.body, hAns.header, hLogs,
					r4NativeLoneCRTokens("path", form.value), nil)
			}
		})
	}
}

func r4NativeCaseOutputsSuccessorLink(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		warn = r4NativeEnsureWarningStack(t, h)
		base = h.ensureBaseStack(t)
	}

	createAsk := func(s *identifierRoleStack) string {
		issue := r4NativeCreateIssue(t, s, "D08 successor link "+s.Role)
		askBody, _ := json.Marshal(map[string]any{"question": "D08 ask?"})
		askAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issue + "/asks", Body: string(askBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d08-ask-" + s.Role),
		})
		var askOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(askAns.body, &askOut)
		if askOut.ID == "" {
			t.Fatalf("create D08 ask on %s failed: status=%d", s.Role, askAns.status)
		}
		return askOut.ID
	}

	hAsk := createAsk(head)
	var bAsk, wAsk string
	if base != nil {
		wAsk = createAsk(warn)
		bAsk = createAsk(base)
	}

	const (
		leftTok      = "SUCLNKAA"
		rightTk      = "SUCLNKBB"
		badSess      = leftTok + "\r" + rightTk
		wantUnfilled = `</api/v2>; rel="successor-version"; title="PUT /api/v2/asks/{id}/followers/{session_id}"`
	)

	hRefAns, hRefObs, hRefLogs := r4NativeSendObserved(t, head, identifierBuiltRequest{
		Method: http.MethodPut, Path: "/api/v1/asks/" + hAsk + "/followers/" + url.PathEscape(badSess),
		Credential: credPersonCookie, UserAgent: h.nextUserAgent("d08-foll-h"),
	})
	if hRefAns.status != http.StatusBadRequest {
		t.Errorf("H v1 follower refusal status=%d, want 400", hRefAns.status)
	}
	if gotLink := hRefAns.header.Get("Link"); gotLink != wantUnfilled {
		t.Errorf("H v1 follower refusal Link=%q, want exact unfilled %q", gotLink, wantUnfilled)
	}
	r4NativeAssertNoLeakOnH(t, "r4/outputs/successor-link", hRefAns.body, hRefAns.header, hRefLogs,
		[]identifierSideTokenPair{{FieldID: "session_id", Left: leftTok, Right: rightTk}}, nil)

	if base != nil {
		_, wRefObs, _ := r4NativeSendObserved(t, warn, identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v1/asks/" + wAsk + "/followers/" + url.PathEscape(badSess),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d08-foll-w"),
		})
		wObs := r4Observation{Role: "W", Answers: map[string]identifierObservedAnswer{"foll": wRefObs}}
		_, bRefObs, _ := r4NativeSendObserved(t, base, identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v1/asks/" + bAsk + "/followers/" + url.PathEscape(badSess),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d08-foll-b"),
		})
		wbBinder := newIdentifierIDBinder()
		_ = wbBinder.BindPair(wAsk, bAsk, "asks.id")
		bhBinder := newIdentifierIDBinder()
		_ = bhBinder.BindPair(bAsk, hAsk, "asks.id")
		r4NativeAssertCompareTriple(t, "r4/outputs/successor-link/lone-cr", &wObs,
			r4Observation{Role: "B", Answers: map[string]identifierObservedAnswer{"foll": bRefObs}},
			r4Observation{Role: "H", Answers: map[string]identifierObservedAnswer{"foll": hRefObs}},
			r4ComparisonConfig{IDBinder: wbBinder, CompatRules: []identifierCompatibilityRule{wb2UnkeyedNoPreferVary()}},
			r4ComparisonConfig{
				IDBinder: bhBinder,
				Permitted: []r4PermittedTransform{
					{RuleID: "D08", Location: r4HeaderLocation("foll", "Link"), Kind: r4TransformUnfilledSuccessorLink, Expected: wantUnfilled},
				},
			})
	}

	controls := []struct {
		name string
		sess string
	}{
		{"ordinary", "clean-follower-d08"},
		{"literal-backslash-r", `SUCLITAA\rSUCLITBB`},
		{"lf", "SUCLFAA\nSUCLFBB"},
		{"crlf", "SUCCLAA\r\nSUCCLBB"},
		{"mixed", "SUCMXAA\rSUCMXMID\r\nSUCMXBB"},
	}
	for _, tc := range controls {
		t.Run("control/"+tc.name, func(t *testing.T) {
			esc := url.PathEscape(tc.sess)
			hAns, hObs, hLogs := r4NativeSendObserved(t, head, identifierBuiltRequest{
				Method: http.MethodPut, Path: "/api/v1/asks/" + hAsk + "/followers/" + esc,
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d08-ctrl-h-" + tc.name),
			})
			hasCR := r4NativeHoldsLoneCR(tc.sess)
			wantLinkH := fmt.Sprintf(`</api/v2/asks/%s/followers/%s>; rel="successor-version"`, hAsk, esc)
			if hasCR {
				wantLinkH = wantUnfilled
				if hAns.status != http.StatusBadRequest {
					t.Errorf("H control %s status=%d, want 400", tc.name, hAns.status)
				}
				r4NativeAssertNoLeakOnH(t, "r4/outputs/successor-link/control/"+tc.name, hAns.body, hAns.header, hLogs,
					r4NativeLoneCRTokens("session_id", tc.sess), nil)
			}
			if got := hAns.header.Get("Link"); got != wantLinkH {
				t.Errorf("H control %s Link=%q, want %q", tc.name, got, wantLinkH)
			}
			if base != nil {
				wAns, wObs, _ := r4NativeSendObserved(t, warn, identifierBuiltRequest{
					Method: http.MethodPut, Path: "/api/v1/asks/" + wAsk + "/followers/" + esc,
					Credential: credPersonCookie, UserAgent: h.nextUserAgent("d08-ctrl-w-" + tc.name),
				})
				bAns, bObs, _ := r4NativeSendObserved(t, base, identifierBuiltRequest{
					Method: http.MethodPut, Path: "/api/v1/asks/" + bAsk + "/followers/" + esc,
					Credential: credPersonCookie, UserAgent: h.nextUserAgent("d08-ctrl-b-" + tc.name),
				})
				wantFilledW := fmt.Sprintf(`</api/v2/asks/%s/followers/%s>; rel="successor-version"`, wAsk, esc)
				if wAns.header.Get("Link") != wantFilledW {
					t.Errorf("W control %s Link=%q, want %q", tc.name, wAns.header.Get("Link"), wantFilledW)
				}
				wantFilledB := fmt.Sprintf(`</api/v2/asks/%s/followers/%s>; rel="successor-version"`, bAsk, esc)
				if bAns.header.Get("Link") != wantFilledB {
					t.Errorf("B control %s Link=%q, want %q", tc.name, bAns.header.Get("Link"), wantFilledB)
				}
				wbBinder := newIdentifierIDBinder()
				_ = wbBinder.BindPair(wAsk, bAsk, "asks.id")
				bhBinder := newIdentifierIDBinder()
				_ = bhBinder.BindPair(bAsk, hAsk, "asks.id")
				var perms []r4PermittedTransform
				if hasCR {
					perms = []r4PermittedTransform{
						{RuleID: "D08", Location: r4HeaderLocation("foll", "Link"), Kind: r4TransformUnfilledSuccessorLink, Expected: wantUnfilled},
					}
				}
				wWrap := r4Observation{Role: "W", Answers: map[string]identifierObservedAnswer{"foll": wObs}}
				r4NativeAssertCompareTriple(t, "r4/outputs/successor-link/control/"+tc.name, &wWrap,
					r4Observation{Role: "B", Answers: map[string]identifierObservedAnswer{"foll": bObs}},
					r4Observation{Role: "H", Answers: map[string]identifierObservedAnswer{"foll": hObs}},
					r4ComparisonConfig{IDBinder: wbBinder, CompatRules: []identifierCompatibilityRule{wb2UnkeyedNoPreferVary()}},
					r4ComparisonConfig{IDBinder: bhBinder, Permitted: perms})
			}
		})
	}
}

func r4NativeCaseOutputsAccessLog(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeOutputForms("ACCCTRL", "ACCLOGAA\rACCLOGBB") {
		t.Run(form.name, func(t *testing.T) {
			type accessObservation struct {
				obs      r4Observation
				logs     []string
				windows  map[string]identifierTimeWindow
				expected map[string]map[string]string
			}
			probe := func(role string, input identifierRoleInput) accessObservation {
				eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{Role: role + "-d13-" + form.name, Input: input, Rig: h.Rig})
				defer eph.stop(t)
				s := eph.Stack
				issue := r4NativeCreateIssue(t, s, "D13 accesslog")
				body, _ := json.Marshal(map[string]any{
					"name": "d13-seed-clean.md", "content": "# Legacy doc\n",
					"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
				})
				upload, _, _ := s.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodPost, Path: "/api/v1/issues/" + issue + "/artifacts", Body: string(body),
					Credential: credPersonalPerson, UserAgent: "r4-d13-upload-" + form.name,
				})
				if upload.status != http.StatusCreated {
					t.Fatalf("%s accesslog seed status=%d", role, upload.status)
				}
				name := form.value + ".md"
				if _, err := s.Pool.Exec(context.Background(),
					`UPDATE artifacts SET name = $1, slug = $1 WHERE issue_key = $2 AND name = 'd13-seed-clean.md'`, name, issue); err != nil {
					t.Fatalf("%s seed exact legacy filename: %v", role, err)
				}
				out := accessObservation{
					obs:      r4Observation{Role: role, Logs: map[string][]r4LogEntry{}},
					windows:  map[string]identifierTimeWindow{},
					expected: map[string]map[string]string{},
				}
				for _, route := range []struct{ label, path string }{
					{"matched", "/api/v1/issues/" + issue + "/artifacts/" + url.PathEscape(name)},
					{"unmatched", "/api/v1/no-such-route/" + url.PathEscape(form.value)},
				} {
					ua := "r4-d13-" + route.label + "-" + form.name
					ans, win, logs := s.sendBuilt(t, identifierBuiltRequest{
						Method: http.MethodGet, Path: route.path, Credential: credPersonalPerson, UserAgent: ua,
					})
					al := r4NativeFindAccessLine(t, logs, ua)
					fields := parseSlogTextLine(al.Raw)
					attrs := map[string]any{}
					for key, value := range fields {
						attrs[key] = value
					}
					out.obs.Logs[route.label] = []r4LogEntry{{Attrs: attrs, Window: win}}
					out.windows[route.label] = win
					out.logs = append(out.logs, logs...)
					out.expected[route.label] = map[string]string{
						"host": idRefCanonicalHost, "address": "127.0.0.1", "peer": "127.0.0.1", "bytes": strconv.Itoa(len(ans.body)),
					}
					if fields["method"] != http.MethodGet || al.Status != ans.status || al.Bytes != len(ans.body) {
						t.Errorf("%s %s access line differs from its request/answer", role, route.label)
					}
					if route.label == "matched" && ans.status != http.StatusOK {
						t.Errorf("%s matched exact legacy read status=%d, want 200", role, ans.status)
					}
					if route.label == "unmatched" && ans.status != http.StatusNotFound {
						t.Errorf("%s unmatched read status=%d, want 404", role, ans.status)
					}
					for key, want := range out.expected[route.label] {
						if fields[key] != want {
							t.Errorf("%s %s access field %s differs from request source", role, route.label, key)
						}
					}
					at, err := time.Parse(time.RFC3339Nano, fields["time"])
					if err != nil || !win.contains(at) {
						t.Errorf("%s %s access time is outside its request window", role, route.label)
					}
					for _, key := range []string{"elapsed_ms", "db_ms", "db_wait_ms", "roster_wait_ms", "db_calls"} {
						n, err := strconv.ParseInt(fields[key], 10, 64)
						if err != nil || n < 0 {
							t.Errorf("%s %s access field %s is not a nonnegative counter", role, route.label, key)
						}
						if key != "db_calls" && n > win.End.Sub(win.Start).Milliseconds() {
							t.Errorf("%s %s access timing %s exceeds its observed request", role, route.label, key)
						}
						if route.label == "unmatched" && key != "elapsed_ms" && n != 0 {
							t.Errorf("%s unmatched request unexpectedly records %s=%d", role, key, n)
						}
						if key == "roster_wait_ms" && n != 0 {
							t.Errorf("%s artifact/no-route read unexpectedly waits on a roster", role)
						}
						if key == "db_calls" && route.label == "matched" && n == 0 {
							t.Errorf("%s exact artifact read records no database statement", role)
						}
					}
					if role == "H" && form.hasLoneCR {
						want := al.Route
						if route.label == "unmatched" {
							want = "-"
						}
						if al.Path != want {
							t.Errorf("H %s access path is not its mounted route/dash", route.label)
						}
					}
				}
				return out
			}
			config := func(left, right accessObservation, protect bool) r4ComparisonConfig {
				cfg := r4ComparisonConfig{LogRunScopedAttrs: map[string]func(string, string) error{}, LogTimestampAttrs: map[string]identifierTimestampBinding{}}
				for _, label := range []string{"matched", "unmatched"} {
					cfg.LogTimestampAttrs[label+".time"] = identifierTimestampBinding{SourceColumn: label + " request completion"}
					for _, key := range []string{"host", "address", "peer", "bytes", "elapsed_ms", "db_ms", "db_wait_ms", "roster_wait_ms"} {
						cfg.LogRunScopedAttrs[label+"."+key] = func(lv, rv string) error {
							for _, side := range []struct {
								value string
								out   accessObservation
							}{{lv, left}, {rv, right}} {
								if want, ok := side.out.expected[label][key]; ok {
									if side.value != want {
										return fmt.Errorf("%s.%s differs from its request source", label, key)
									}
								} else {
									n, err := strconv.ParseInt(side.value, 10, 64)
									win := side.out.windows[label]
									if err != nil || n < 0 || n > win.End.Sub(win.Start).Milliseconds() {
										return fmt.Errorf("%s.%s is outside its request window", label, key)
									}
								}
							}
							return nil
						}
					}
					if protect {
						want := right.obs.Logs[label][0].Attrs["route"].(string)
						if label == "unmatched" {
							want = "-"
						}
						cfg.Permitted = append(cfg.Permitted, r4PermittedTransform{
							RuleID: "D13", Location: r4LogLocation(label, 0, "path"), Kind: r4TransformAccessLogPath, Expected: want,
						})
					}
				}
				return cfg
			}
			var wOut, bOut accessObservation
			if h.Inputs.Mode == idRefModeComplete {
				wOut = probe("W", h.Inputs.Warning)
				bOut = probe("B", h.Inputs.Base)
			}
			hOut := probe("H", h.Inputs.Head)
			if h.Inputs.Mode == idRefModeComplete {
				r4NativeAssertCompareTriple(t, "r4/outputs/accesslog/"+form.name, &wOut.obs, bOut.obs, hOut.obs,
					config(wOut, bOut, false), config(bOut, hOut, form.hasLoneCR))
			}
			if form.hasLoneCR {
				r4NativeAssertNoLeakOnH(t, "r4/outputs/accesslog/"+form.name, nil, nil, hOut.logs,
					r4NativeLoneCRTokens("path", form.value), nil)
			}
		})
	}
}

func r4NativeCaseOutputsKeyPaths(t *testing.T, h *identifierRefusalsHarness) {
	const (
		fLeft   = "KEYPTHAA"
		fRight  = "KEYPTHBB"
		badSess = fLeft + "\r" + fRight
		docL    = "KEYDOCAA"
		docR    = "KEYDOCBB"
		docName = docL + "\r" + docR + ".md"
		reusedK = "r4-d11-reused-key"
		commitK = "r4-d11-committed-key"
	)

	type kpObs struct {
		reusedAns    httpAnswer
		reusedLogs   []string
		commitAns    httpAnswer
		commitLogs   []string
		storedReused string
		storedCommit string
		obs          r4Observation
	}

	probe := func(t *testing.T, role string, input identifierRoleInput) kpObs {
		t.Helper()
		var (
			eph           *r4NativeEphemeralStack
			issueKey      string
			askID         string
			reusedBadPath string
			editPath      string
			editBody      []byte
			storedDocPath string
		)
		if h.Inputs.Mode == idRefModeComplete {
			upgradeDB := storetest.Empty(t)
			wEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:        "W-d11-" + role,
				Input:       h.Inputs.Warning,
				Rig:         h.Rig,
				DatabaseURL: upgradeDB,
			})
			issueKey = r4NativeCreateIssue(t, wEph.Stack, "D11 key paths "+role)
			askBody, _ := json.Marshal(map[string]any{"question": "D11 key paths ask?"})
			askAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/asks", Body: string(askBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d11-ask-w-" + role),
			})
			if askAns.status != http.StatusCreated {
				t.Fatalf("W D11 create ask status=%d", askAns.status)
			}
			var askOut struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(askAns.body, &askOut)
			askID = askOut.ID

			follAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPut, Path: "/api/v2/asks/" + askID + "/followers/" + url.PathEscape(badSess),
				Credential: credPersonCookie, IdempotencyKey: reusedK,
				UserAgent: h.nextUserAgent("d11-foll-w-" + role),
			})
			if follAns.status < 200 || follAns.status >= 300 {
				t.Fatalf("W D11 seed keyed v2 follower status=%d", follAns.status)
			}
			if err := wEph.Stack.Pool.QueryRow(context.Background(), `SELECT path FROM request_keys WHERE idempotency_key = $1`, reusedK).Scan(&reusedBadPath); err != nil {
				t.Fatalf("W D11 read stored reused request_key: %v", err)
			}
			if !r4NativeHoldsLoneCR(reusedBadPath) {
				t.Fatalf("W D11 expected reused request_keys.path to hold decoded lone CR")
			}

			upBody, _ := json.Marshal(map[string]any{
				"name":    docName,
				"content": "# Original D11\n",
				"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
			})
			upAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/artifacts", Body: string(upBody),
				Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d11-doc-w-" + role),
			})
			if upAns.status != http.StatusCreated {
				t.Fatalf("W D11 upload lone-CR filename doc status=%d", upAns.status)
			}
			editPath = "/api/v1/issues/" + issueKey + "/artifacts/" + url.PathEscape(docName) + "/versions"
			editBody, _ = json.Marshal(map[string]any{
				"summary": "Edited D11",
				"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
			})
			wEph.stop(t)

			eph = r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:            role + "-d11",
				Input:           input,
				Rig:             h.Rig,
				DatabaseURL:     upgradeDB,
				SkipSeedProject: true,
			})
			defer eph.stop(t)
			// Verification places the committed legacy-filename edit on the target build, so its
			// stored path is the decoded name this build's keyed layer wrote, not W's.
			firstEdit, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: editPath, Body: string(editBody),
				Credential: credPersonalPerson, IdempotencyKey: commitK,
				UserAgent: h.nextUserAgent("d11-commit1-" + role),
			})
			if firstEdit.status < 200 || firstEdit.status >= 300 {
				t.Fatalf("%s D11 commit legacy filename version status=%d", role, firstEdit.status)
			}
			if err := eph.Stack.Pool.QueryRow(context.Background(), `SELECT path FROM request_keys WHERE idempotency_key = $1`, commitK).Scan(&storedDocPath); err != nil {
				t.Fatalf("%s D11 read stored committed request_key: %v", role, err)
			}
			if !r4NativeHoldsLoneCR(storedDocPath) {
				t.Fatalf("%s D11 expected committed request_keys.path to hold decoded lone CR", role)
			}
		} else {
			eph = r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:  role + "-d11",
				Input: input,
				Rig:   h.Rig,
			})
			defer eph.stop(t)

			issueKey = r4NativeCreateIssue(t, eph.Stack, "D11 key paths "+role)
			askBody, _ := json.Marshal(map[string]any{"question": "D11 key paths ask?"})
			askAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/asks", Body: string(askBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d11-ask-" + role),
			})
			if askAns.status != http.StatusCreated {
				t.Fatalf("%s D11 create ask status=%d", role, askAns.status)
			}
			var askOut struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(askAns.body, &askOut)
			askID = askOut.ID

			follAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPut, Path: "/api/v2/asks/" + askID + "/followers/clean-d11-seed",
				Credential: credPersonCookie, IdempotencyKey: reusedK,
				UserAgent: h.nextUserAgent("d11-foll-" + role),
			})
			if follAns.status < 200 || follAns.status >= 300 {
				t.Fatalf("%s seed keyed v2 follower status=%d", role, follAns.status)
			}
			reusedBadPath = "/api/v2/asks/" + askID + "/followers/" + badSess
			if _, err := eph.Stack.Pool.Exec(context.Background(),
				`UPDATE request_keys SET path = $1 WHERE idempotency_key = $2`, reusedBadPath, reusedK); err != nil {
				t.Fatalf("%s rewrite request_keys.path for KEY_REUSED: %v", role, err)
			}

			upBody, _ := json.Marshal(map[string]any{
				"name":    "d11-seed-doc.md",
				"content": "# Original D11\n",
				"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
			})
			upAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/artifacts", Body: string(upBody),
				Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d11-doc-" + role),
			})
			if upAns.status != http.StatusCreated {
				t.Fatalf("%s seed doc status=%d", role, upAns.status)
			}
			if _, err := eph.Stack.Pool.Exec(context.Background(),
				`UPDATE artifacts SET name = $1 WHERE issue_key = $2 AND name = 'd11-seed-doc.md'`,
				docName, issueKey); err != nil {
				t.Fatalf("%s rewrite artifact name for KEY_COMMITTED: %v", role, err)
			}
			editPath = "/api/v1/issues/" + issueKey + "/artifacts/" + url.PathEscape(docName) + "/versions"
			editBody, _ = json.Marshal(map[string]any{
				"summary": "Edited D11",
				"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
			})
			firstEdit, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: editPath, Body: string(editBody),
				Credential: credPersonalPerson, IdempotencyKey: commitK,
				UserAgent: h.nextUserAgent("d11-commit1-" + role),
			})
			if firstEdit.status < 200 || firstEdit.status >= 300 {
				t.Fatalf("%s D11 commit legacy filename version status=%d", role, firstEdit.status)
			}
			if err := eph.Stack.Pool.QueryRow(context.Background(), `SELECT path FROM request_keys WHERE idempotency_key = $1`, commitK).Scan(&storedDocPath); err != nil {
				t.Fatalf("%s read stored committed request_key: %v", role, err)
			}
		}

		reusedBefore := r4NativeRequestKeyDigest(t, eph.Stack, reusedK)
		start := time.Now().UTC()
		reusedAns, reusedObs, reusedLogs := r4NativeSendObserved(t, eph.Stack, identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v2/asks/" + askID + "/followers/clean-d11-other",
			Credential: credPersonalPerson, IdempotencyKey: reusedK,
			UserAgent: h.nextUserAgent("d11-reused-" + role),
		})
		if reusedAfter := r4NativeRequestKeyDigest(t, eph.Stack, reusedK); reusedAfter != reusedBefore {
			t.Errorf("%s KEY_REUSED mutated stored request_keys row", role)
		}
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE request_keys SET status = NULL, headers = NULL, response = NULL, leased_at = now() - interval '1 hour' WHERE idempotency_key = $1`,
			commitK); err != nil {
			t.Fatalf("%s age committed request_key: %v", role, err)
		}
		commitBefore := r4NativeRequestKeyDigest(t, eph.Stack, commitK)
		commAns, commObs, commLogs := r4NativeSendObserved(t, eph.Stack, identifierBuiltRequest{
			Method: http.MethodPost, Path: editPath, Body: string(editBody),
			Credential: credPersonalPerson, IdempotencyKey: commitK,
			UserAgent: h.nextUserAgent("d11-commit2-" + role),
		})
		if commitAfter := r4NativeRequestKeyDigest(t, eph.Stack, commitK); commitAfter != commitBefore {
			t.Errorf("%s KEY_COMMITTED mutated stored request_keys row", role)
		}

		return kpObs{
			reusedAns:    reusedAns,
			reusedLogs:   reusedLogs,
			commitAns:    commAns,
			commitLogs:   commLogs,
			storedReused: reusedBadPath,
			storedCommit: storedDocPath,
			obs: r4Observation{
				Role: role,
				Answers: map[string]identifierObservedAnswer{
					"key_reused":    reusedObs,
					"key_committed": commObs,
				},
				Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
			},
		}
	}

	var bOut kpObs
	if h.Inputs.Mode == idRefModeComplete {
		bOut = probe(t, "B", h.Inputs.Base)
	}
	hOut := probe(t, "H", h.Inputs.Head)

	if hOut.reusedAns.status != http.StatusUnprocessableEntity {
		t.Errorf("H KEY_REUSED status=%d, want 422", hOut.reusedAns.status)
	}
	rCode, rErr := r4NativeJSONErrorField(t, hOut.reusedAns.body)
	if rCode != "KEY_REUSED" || !strings.Contains(rErr, r4NativeLoneCRPathWords) {
		t.Errorf("H KEY_REUSED code=%q did not replace held.path with LoneCRPathWords", rCode)
	}
	cCode, cErr := r4NativeJSONErrorField(t, hOut.commitAns.body)
	if cCode != "KEY_COMMITTED" || !strings.Contains(cErr, r4NativeLoneCRPathWords) {
		t.Errorf("H KEY_COMMITTED code=%q did not replace held.path with LoneCRPathWords", cCode)
	}
	if h.Inputs.Mode == idRefModeComplete {
		r4NativeAssertCompareTriple(t, "r4/outputs/key-paths", nil, bOut.obs, hOut.obs,
			r4ComparisonConfig{},
			r4ComparisonConfig{
				AnswerConfigs: map[string]identifierComparisonConfig{
					"key_reused":    {R4Permissions: []identifierR4Permission{r4NativeAnySlotPerm("D11", "$.error", bOut.storedReused, r4NativeLoneCRPathWords)}},
					"key_committed": {R4Permissions: []identifierR4Permission{r4NativeAnySlotPerm("D11", "$.error", bOut.storedCommit, r4NativeLoneCRPathWords)}},
				},
			})
	}
	r4NativeAssertNoLeakOnH(t, "r4/outputs/key-paths/key-reused", hOut.reusedAns.body, hOut.reusedAns.header, hOut.reusedLogs,
		[]identifierSideTokenPair{{FieldID: "path", Left: fLeft, Right: fRight}}, nil)
	r4NativeAssertNoLeakOnH(t, "r4/outputs/key-paths/key-committed", hOut.commitAns.body, hOut.commitAns.header, hOut.commitLogs,
		[]identifierSideTokenPair{{FieldID: "path", Left: docL, Right: docR}}, nil)

	type keyControl struct {
		ask, issue string
		paths      []string
		reusedErr  string
		commitErr  string
		obs        r4Observation
	}
	controlProbe := func(t *testing.T, role string, input identifierRoleInput, name, value string) keyControl {
		t.Helper()
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{Role: role + "-d11-" + name, Input: input, Rig: h.Rig})
		defer eph.stop(t)
		s := eph.Stack
		out := keyControl{issue: r4NativeCreateIssue(t, s, "D11 key path control")}
		askAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + out.issue + "/asks", Body: `{"question":"D11 key path control?"}`,
			Credential: credPersonCookie, UserAgent: "r4-d11-control-ask-" + name,
		})
		var askOut struct {
			ID string `json:"id"`
		}
		if askAns.status != http.StatusCreated || json.Unmarshal(askAns.body, &askOut) != nil || askOut.ID == "" {
			t.Fatalf("%s D11 %s create ask status=%d", role, name, askAns.status)
		}
		out.ask = askOut.ID
		follAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v2/asks/" + out.ask + "/followers/" + url.PathEscape(value),
			Credential: credPersonCookie, IdempotencyKey: reusedK, UserAgent: "r4-d11-control-follow-" + name,
		})
		if follAns.status < 200 || follAns.status >= 300 {
			t.Fatalf("%s D11 %s keyed follower status=%d", role, name, follAns.status)
		}
		docName := value + ".md"
		upBody, _ := json.Marshal(map[string]any{
			"name": docName, "content": "# D11 control\n",
			"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		})
		if upAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + out.issue + "/artifacts", Body: string(upBody),
			Credential: credPersonalPerson, UserAgent: "r4-d11-control-doc-" + name,
		}); upAns.status != http.StatusCreated {
			t.Fatalf("%s D11 %s upload control filename status=%d", role, name, upAns.status)
		}
		edit := identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + out.issue + "/artifacts/" + url.PathEscape(docName) + "/versions",
			Body:       `{"summary":"Edited D11 control","actor":{"kind":"session","id":"` + idRefSharedAgentSess + `"}}`,
			Credential: credPersonalPerson, IdempotencyKey: commitK, UserAgent: "r4-d11-control-commit-" + name,
		}
		if first, _, _ := s.sendBuilt(t, edit); first.status < 200 || first.status >= 300 {
			t.Fatalf("%s D11 %s commit control filename version status=%d", role, name, first.status)
		}
		for _, key := range []string{reusedK, commitK} {
			var path string
			if err := s.Pool.QueryRow(context.Background(), `SELECT path FROM request_keys WHERE idempotency_key = $1`, key).Scan(&path); err != nil {
				t.Fatalf("%s D11 %s read stored request path: %v", role, name, err)
			}
			out.paths = append(out.paths, path)
		}
		if want := "/api/v2/asks/" + out.ask + "/followers/" + value; out.paths[0] != want {
			t.Errorf("%s D11 %s stored follower path is not the exact decoded path", role, name)
		}
		reusedBefore := r4NativeRequestKeyDigest(t, s, reusedK)
		start := time.Now().UTC()
		reusedAns, _, _ := r4NativeSendObserved(t, s, identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v2/asks/" + out.ask + "/followers/clean-d11-other",
			Credential: credPersonalPerson, IdempotencyKey: reusedK, UserAgent: "r4-d11-control-reused-" + name,
		})
		if r4NativeRequestKeyDigest(t, s, reusedK) != reusedBefore {
			t.Errorf("%s D11 %s KEY_REUSED mutated stored request_keys row", role, name)
		}
		if _, err := s.Pool.Exec(context.Background(),
			`UPDATE request_keys SET status = NULL, headers = NULL, response = NULL, leased_at = now() - interval '1 hour' WHERE idempotency_key = $1`,
			commitK); err != nil {
			t.Fatalf("%s D11 %s age committed request_key: %v", role, name, err)
		}
		commitBefore := r4NativeRequestKeyDigest(t, s, commitK)
		edit.UserAgent = "r4-d11-control-commit-repeat-" + name
		commitAns, _, _ := r4NativeSendObserved(t, s, edit)
		if r4NativeRequestKeyDigest(t, s, commitK) != commitBefore {
			t.Errorf("%s D11 %s KEY_COMMITTED mutated stored request_keys row", role, name)
		}
		_, out.reusedErr = r4NativeJSONErrorField(t, reusedAns.body)
		_, out.commitErr = r4NativeJSONErrorField(t, commitAns.body)
		refusalRow := func(label string, ans httpAnswer) r4TableRow {
			code, message := r4NativeJSONErrorField(t, ans.body)
			bind := strings.NewReplacer(out.ask, "<ask>", out.issue, "<issue>")
			return r4TableRow{Key: "answer=" + label, Columns: map[string]any{
				"status": float64(ans.status), "code": code, "error": bind.Replace(message),
				"content_type": ans.header.Get("Content-Type"), "idempotency_key": ans.header.Get("Idempotency-Key"),
				"replayed": ans.header.Get(contracts.IdempotencyReplayedHeader),
			}}
		}
		out.obs = r4Observation{
			Role:   role,
			Tables: map[string][]r4TableRow{"key_refusals": {refusalRow("key_reused", reusedAns), refusalRow("key_committed", commitAns)}},
			Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
		}
		return out
	}
	for _, ctrl := range []struct{ name, value string }{
		{"ordinary", "KEYORDAA-clean-KEYORDBB"},
		{"lf", "KEYLFAA\nKEYLFBB"},
		{"crlf", "KEYCLAA\r\nKEYCLBB"},
		{"literal", `KEYBSAA\rKEYBSBB`},
	} {
		t.Run("control/"+ctrl.name, func(t *testing.T) {
			var wOut, bOut keyControl
			if h.Inputs.Mode == idRefModeComplete {
				wOut = controlProbe(t, "W", h.Inputs.Warning, ctrl.name, ctrl.value)
				bOut = controlProbe(t, "B", h.Inputs.Base, ctrl.name, ctrl.value)
			}
			hOut := controlProbe(t, "H", h.Inputs.Head, ctrl.name, ctrl.value)
			if !strings.Contains(hOut.reusedErr, hOut.paths[0]) || strings.Contains(hOut.reusedErr, r4NativeLoneCRPathWords) {
				t.Errorf("H D11 %s KEY_REUSED did not keep the stored control path", ctrl.name)
			}
			if !strings.Contains(hOut.commitErr, hOut.paths[1]) || strings.Contains(hOut.commitErr, r4NativeLoneCRPathWords) {
				t.Errorf("H D11 %s KEY_COMMITTED did not keep the stored control path", ctrl.name)
			}
			if h.Inputs.Mode == idRefModeComplete {
				r4NativeAssertCompareTriple(t, "r4/outputs/key-paths/control/"+ctrl.name, &wOut.obs, bOut.obs, hOut.obs,
					r4ComparisonConfig{}, r4ComparisonConfig{})
			}
		})
	}
}

func r4NativeCaseOutputsKeyedLostAnswerAndInflight(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok  = "D12KEYAA"
		rightTok = "D12KEYBB"
		badLabel = leftTok + "\r" + rightTok
		wKey     = "r4-d12-w-committed-key"
		freshKey = "r4-d12-fresh-key"
	)

	body, _ := json.Marshal(map[string]any{
		"project": idRefProjectKey,
		"title":   "D12 lost W commit",
		"labels":  []string{badLabel},
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	cleanBody, _ := json.Marshal(map[string]any{
		"project": idRefProjectKey,
		"title":   "D12 clean reuse of fresh key",
		"labels":  []string{"clean-d12"},
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})

	head := h.ensureHeadStack(t)
	freshBefore := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, []string{"issues", "request_keys"})
	freshRef, _, freshLogs := head.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues", Body: string(body),
		Credential: credPersonalPerson, IdempotencyKey: freshKey,
		UserAgent: h.nextUserAgent("d12-h-fresh-bad"),
	})
	freshAfter := captureEffectSnapshot(t, context.Background(), head.Pool, head.Probes, []string{"issues", "request_keys"})
	if freshRef.status != http.StatusBadRequest {
		t.Errorf("H D12 fresh key lone-CR status=%d, want 400", freshRef.status)
	}
	if freshRef.header.Get("Idempotency-Key") != "" {
		t.Errorf("H D12 fresh pre-claim refusal echoed Idempotency-Key header")
	}
	assertEffectSnapshotEqual(t, "r4/outputs/keyed-fresh-bad", freshBefore, freshAfter)
	r4NativeAssertNoLeakOnH(t, "r4/outputs/keyed-fresh-bad", freshRef.body, freshRef.header, freshLogs,
		[]identifierSideTokenPair{{FieldID: "labels[]", Left: leftTok, Right: rightTok}}, nil)

	cleanAns, _, _ := head.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues", Body: string(cleanBody),
		Credential: credPersonalPerson, IdempotencyKey: freshKey,
		UserAgent: h.nextUserAgent("d12-h-fresh-clean"),
	})
	if cleanAns.status != http.StatusCreated {
		t.Errorf("H D12 clean retry under unheld key status=%d, want 201 (not 422 KEY_REUSED)", cleanAns.status)
	}

	if h.Inputs.Mode != idRefModeComplete {
		return
	}

	upgradeDB := storetest.Empty(t)
	wEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:        "W-d12",
		Input:       h.Inputs.Warning,
		Rig:         h.Rig,
		DatabaseURL: upgradeDB,
	})
	wAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues", Body: string(body),
		Credential: credPersonalPerson, IdempotencyKey: wKey,
		UserAgent: h.nextUserAgent("d12-w-commit"),
	})
	if wAns.status != http.StatusCreated {
		t.Fatalf("W D12 commit status=%d, want 201", wAns.status)
	}
	wEph.stop(t)

	hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:            "H-d12",
		Input:           h.Inputs.Head,
		Rig:             h.Rig,
		DatabaseURL:     upgradeDB,
		SkipSeedProject: true,
	})
	defer hUp.stop(t)

	before := captureEffectSnapshot(t, context.Background(), hUp.Stack.Pool, hUp.Stack.Probes, []string{"issues", "request_keys"})
	retryAns, _, retryLogs := hUp.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues", Body: string(body),
		Credential: credPersonalPerson, IdempotencyKey: wKey,
		UserAgent: h.nextUserAgent("d12-h-retry"),
	})
	after := captureEffectSnapshot(t, context.Background(), hUp.Stack.Pool, hUp.Stack.Probes, []string{"issues", "request_keys"})
	if retryAns.status != http.StatusBadRequest {
		t.Errorf("H D12 retry after W commit status=%d, want 400 LABELS_INPUT", retryAns.status)
	}
	if retryAns.header.Get("Idempotency-Key") != "" {
		t.Errorf("H D12 pre-claim refusal echoed Idempotency-Key header")
	}
	assertEffectSnapshotEqual(t, "r4/outputs/keyed-lost-answer", before, after)
	r4NativeAssertNoLeakOnH(t, "r4/outputs/keyed-lost-answer", retryAns.body, retryAns.header, retryLogs,
		[]identifierSideTokenPair{{FieldID: "labels[]", Left: leftTok, Right: rightTok}}, nil)
}

func r4NativeCaseOutputsDestination(t *testing.T, h *identifierRefusalsHarness) {
	forms := r4NativeOutputForms("DESTCTRL..", "DESTREFAA\rDESTREFBB")
	forms = append(forms, r4NativeOutputForm{"other-refusal-too-large", strings.Repeat("s", 5000), false})
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) { r4NativeOutputsDestinationForm(t, h, form) })
	}
}

func r4NativeOutputsDestinationForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeOutputForm) {
	badSess := form.value
	badTopic := contracts.AgentTopicPrefix + badSess

	type destObs struct {
		firstLine  string
		secondLine string
		metricLine string
		refusedMap map[string]string
		allLines   []string
		obs        r4Observation
	}

	probe := func(t *testing.T, role string, input identifierRoleInput) destObs {
		t.Helper()
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:  role + "-d10",
			Input: input,
			Rig:   h.Rig,
		})
		defer eph.stop(t)

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D10 destination refusal "+role)
		askBody, _ := json.Marshal(map[string]any{"question": "D10 destination ask?"})
		askAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/asks", Body: string(askBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d10-ask-" + role),
		})
		if askAns.status != http.StatusCreated {
			t.Fatalf("%s D10 create ask status=%d", role, askAns.status)
		}
		var askOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(askAns.body, &askOut)
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`INSERT INTO ask_followers (ask_id, session_id) VALUES ($1, $2)`, askOut.ID, badSess); err != nil {
			t.Fatalf("%s seed lone-CR ask_followers: %v", role, err)
		}

		start := time.Now().UTC()
		beforeLen := len(eph.Stack.Process.Output.String())
		ansBody, _ := json.Marshal(map[string]any{"text": "clean answer triggering destination fan-out", "expected_edited_at": nil})
		cAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/asks/" + askOut.ID + "/answer", Body: string(ansBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d10-answer-" + role),
		})
		if cAns.status != http.StatusOK && cAns.status != http.StatusCreated {
			t.Fatalf("%s D10 answer ask status=%d", role, cAns.status)
		}

		r4NativeWaitUntil(t, 12*time.Second, role+" outbox destination refused + stand-in refused logs", func() bool {
			out := eph.Stack.Process.Output.String()
			if beforeLen > len(out) {
				return false
			}
			slice := out[beforeLen:]
			return strings.Contains(slice, "dispatch outbox: destination refused") &&
				strings.Contains(slice, "dispatch outbox: the stand-in was refused too")
		})

		slice := eph.Stack.Process.Output.String()[beforeLen:]
		lines := strings.Split(slice, "\n")
		var firstLine, secondLine string
		var firstCount, secondCount int
		for _, line := range lines {
			if strings.Contains(line, "dispatch outbox: destination refused") {
				firstCount++
				firstLine = line
			}
			if strings.Contains(line, "dispatch outbox: the stand-in was refused too") {
				secondCount++
				secondLine = line
			}
		}
		if firstCount != 1 || secondCount != 1 {
			t.Errorf("%s D10 expected 1 refusal and 1 stand-in refusal line, got %d and %d", role, firstCount, secondCount)
		}

		var refusedRaw []byte
		r4NativeWaitUntil(t, 10*time.Second, role+" events.refused_destinations recorded", func() bool {
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT refused_destinations::text FROM events WHERE issue_key = $1 AND type = 'ask.answered' AND refused_destinations IS NOT NULL ORDER BY id DESC LIMIT 1`,
				issueKey).Scan(&refusedRaw)
			return err == nil && len(refusedRaw) > 0
		})
		refusedMap := map[string]string{}
		if err := json.Unmarshal(refusedRaw, &refusedMap); err != nil {
			t.Fatalf("%s decode events.refused_destinations: %v", role, err)
		}

		metricLine := r4NativeScrapeMetricLine(t, eph.Stack, `envoy_dispatch_outbox_publish_failures_total{reason="refused"}`)

		f1 := parseSlogTextLine(firstLine)
		f2 := parseSlogTextLine(secondLine)
		return destObs{
			firstLine:  firstLine,
			secondLine: secondLine,
			metricLine: metricLine,
			refusedMap: refusedMap,
			allLines:   lines,
			obs: r4Observation{
				Role: role,
				Logs: map[string][]r4LogEntry{
					"dest_refused": {
						{Attrs: map[string]any{"msg": f1["msg"], "topic": f1["topic"], "error": f1["error"]}},
						{Attrs: map[string]any{"msg": f2["msg"], "topic": f2["topic"], "error": f2["error"]}},
					},
				},
				Tables: map[string][]r4TableRow{
					"events": {{
						Key: "event=ask.answered",
						Columns: map[string]any{
							"refused_destinations": string(refusedRaw),
						},
					}},
				},
				Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
			},
		}
	}

	var wOut, bOut destObs
	if h.Inputs.Mode == idRefModeComplete {
		wOut = probe(t, "W", h.Inputs.Warning)
		bOut = probe(t, "B", h.Inputs.Base)
	}
	hOut := probe(t, "H", h.Inputs.Head)

	wantErr := fmt.Sprintf("not a subject NATS accepts: %q", r4NativeLoneCRWords)
	for label, line := range map[string]string{"destination refused": hOut.firstLine, "stand-in refused": hOut.secondLine} {
		fields := parseSlogTextLine(line)
		if form.hasLoneCR && fields["topic"] != r4NativeLoneCRWords {
			t.Errorf("H D10 %s topic=%q, want %q", label, fields["topic"], r4NativeLoneCRWords)
		}
		if form.hasLoneCR && fields["error"] != wantErr {
			t.Errorf("H D10 %s error=%q, want %q", label, fields["error"], wantErr)
		}
	}
	if _, ok := hOut.refusedMap[badTopic]; !ok || len(hOut.refusedMap) != 1 {
		t.Errorf("H D10 events.refused_destinations must retain raw lone-CR subject unchanged (keys=%d)", len(hOut.refusedMap))
	}
	if hOut.metricLine != `envoy_dispatch_outbox_publish_failures_total{reason="refused"} 1` {
		t.Errorf("H D10 refusal metric=%q, want counted once (1)", hOut.metricLine)
	}
	if h.Inputs.Mode == idRefModeComplete {
		if hOut.metricLine != bOut.metricLine {
			t.Errorf("H D10 metric=%q differs from B=%q", hOut.metricLine, bOut.metricLine)
		}
		var perms []r4PermittedTransform
		if form.hasLoneCR {
			perms = []r4PermittedTransform{
				{RuleID: "D10", Location: r4LogLocation("dest_refused", 0, "topic"), Kind: r4TransformWholeIdentifier, Slot: badTopic},
				{RuleID: "D10", Location: r4LogLocation("dest_refused", 0, "error"), Kind: r4TransformWholeIdentifier, Slot: badTopic, Quoted: true},
				{RuleID: "D10", Location: r4LogLocation("dest_refused", 1, "topic"), Kind: r4TransformWholeIdentifier, Slot: badTopic},
				{RuleID: "D10", Location: r4LogLocation("dest_refused", 1, "error"), Kind: r4TransformWholeIdentifier, Slot: badTopic, Quoted: true},
			}
		}
		r4NativeAssertCompareTriple(t, "r4/outputs/destination/"+form.name, &wOut.obs, bOut.obs, hOut.obs,
			r4ComparisonConfig{}, r4ComparisonConfig{Permitted: perms})
	}
	if form.hasLoneCR {
		r4NativeAssertNoLeakOnH(t, "r4/outputs/destination/"+form.name, nil, nil, hOut.allLines,
			r4NativeLoneCRTokens("destination", form.value), nil)
	}
}

func r4NativeCaseOutputsFallback(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeOutputForms("FBCTRL..", "FBCOPYAA\rFBCOPYBB") {
		t.Run(form.name, func(t *testing.T) { r4NativeOutputsFallbackForm(t, h, form) })
	}
}

func r4NativeOutputsFallbackForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeOutputForm) {
	badDest := contracts.AgentTopicPrefix + form.value

	type fbObs struct {
		refusedLine    string
		withdrawnLine  string
		deadLetterLine string
		decideLine     string
		allLines       []string
		obs            r4Observation
	}

	probe := func(t *testing.T, s *identifierRoleStack) fbObs {
		t.Helper()
		issueKey := r4NativeCreateIssueForced(t, s, "D30 fallback destination "+s.Role)

		cmtBody, _ := json.Marshal(map[string]any{"body": "D30 fallback refused comment"})
		cAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/comments", Body: string(cmtBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d30-cmt-ref-" + s.Role),
		})
		var cOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(cAns.body, &cOut)
		var eventID int64
		if err := s.Pool.QueryRow(context.Background(),
			`SELECT id FROM events WHERE issue_key = $1 AND type = 'comment.created' ORDER BY id DESC LIMIT 1`, issueKey).Scan(&eventID); err != nil {
			t.Fatalf("%s find D30 refused event_id: %v", s.Role, err)
		}

		delCmtBody, _ := json.Marshal(map[string]any{"body": "D30 fallback withdrawn comment"})
		dcAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/comments", Body: string(delCmtBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d30-cmt-del-" + s.Role),
		})
		var dcOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(dcAns.body, &dcOut)
		var delEventID int64
		if err := s.Pool.QueryRow(context.Background(),
			`SELECT id FROM events WHERE issue_key = $1 AND type = 'comment.created' ORDER BY id DESC LIMIT 1`, issueKey).Scan(&delEventID); err != nil {
			t.Fatalf("%s find D30 withdrawn event_id: %v", s.Role, err)
		}
		delAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodDelete, Path: "/api/v1/comments/" + dcOut.ID,
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d30-del-" + s.Role),
		})
		if delAns.status != http.StatusOK && delAns.status != http.StatusNoContent {
			t.Fatalf("%s delete comment for D30 withdrawn status=%d", s.Role, delAns.status)
		}

		decideAnswer, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/comments",
			Body: `{"body":"D30 fallback envelope failure"}`, Credential: credPersonCookie,
			UserAgent: h.nextUserAgent("d30-decide-" + s.Role),
		})
		var decideComment struct {
			ID string `json:"id"`
		}
		if decideAnswer.status != http.StatusCreated || json.Unmarshal(decideAnswer.body, &decideComment) != nil {
			t.Fatalf("%s create D30 decide comment status=%d", s.Role, decideAnswer.status)
		}
		var decideEventID int64
		r4NativeWaitUntil(t, 15*time.Second, s.Role+" D30 decide event's initial publication", func() bool {
			return s.Pool.QueryRow(context.Background(), `
				SELECT id FROM events WHERE issue_key = $1 AND type = 'comment.created'
				AND id > $2 AND published_at IS NOT NULL ORDER BY id DESC LIMIT 1`, issueKey, delEventID).Scan(&decideEventID) == nil
		})
		// An epoch issue time makes the native envelope validator fail before any send.
		if _, err := s.Pool.Exec(context.Background(), `UPDATE events SET created_at = 'epoch' WHERE id = $1`, decideEventID); err != nil {
			t.Fatalf("%s inject D30 envelope validation failure: %v", s.Role, err)
		}

		start := time.Now().UTC()
		beforeLen := len(s.Process.Output.String())
		if _, err := s.Pool.Exec(context.Background(), `
			INSERT INTO comment_fallback_copies
				(comment_id, destination, event_id, session_id, next_attempt_at, attempt_count)
			VALUES ($1, $2, -1, 'r4-d30-dead-sid', now(), 9)
		`, cOut.ID, badDest+".dead"); err != nil {
			t.Fatalf("%s seed missing-event fallback failure: %v", s.Role, err)
		}
		if _, err := s.Pool.Exec(context.Background(), `
			INSERT INTO comment_fallback_copies (comment_id, destination, event_id, session_id, next_attempt_at)
			VALUES ($1, $2, $3, 'r4-d30-refused-sid', now()), ($4, $2, $5, 'r4-d30-withdrawn-sid', now())
		`, cOut.ID, badDest, eventID, dcOut.ID, delEventID); err != nil {
			t.Fatalf("%s seed D30 comment_fallback_copies rows: %v", s.Role, err)
		}
		if _, err := s.Pool.Exec(context.Background(), `
			INSERT INTO comment_fallback_copies (comment_id, destination, event_id, session_id, next_attempt_at)
			VALUES ($1, $2, $3, 'r4-d30-decide-sid', now())`,
			decideComment.ID, badDest+".decide", decideEventID); err != nil {
			t.Fatalf("%s seed D30 decide fallback row: %v", s.Role, err)
		}
		_ = r4NativeCreateIssueForced(t, s, "D30 wake outbox "+s.Role)

		var refPublished, wdPublished bool
		var refAttempts, wdAttempts int
		r4NativeWaitUntil(t, 15*time.Second, s.Role+" outbox fallback pass settles both rows", func() bool {
			var s1, s2 bool
			err1 := s.Pool.QueryRow(context.Background(),
				`SELECT settled_at IS NOT NULL, published, attempt_count FROM comment_fallback_copies WHERE comment_id = $1 AND destination = $2`,
				cOut.ID, badDest).Scan(&s1, &refPublished, &refAttempts)
			err2 := s.Pool.QueryRow(context.Background(),
				`SELECT settled_at IS NOT NULL, published, attempt_count FROM comment_fallback_copies WHERE comment_id = $1 AND destination = $2`,
				dcOut.ID, badDest).Scan(&s2, &wdPublished, &wdAttempts)
			return err1 == nil && err2 == nil && s1 && s2
		})
		var deadAttempts int
		r4NativeWaitUntil(t, 10*time.Second, s.Role+" fallback dead-letter threshold", func() bool {
			return s.Pool.QueryRow(context.Background(), `
				SELECT attempt_count FROM comment_fallback_copies WHERE comment_id = $1 AND destination = $2
			`, cOut.ID, badDest+".dead").Scan(&deadAttempts) == nil && deadAttempts == 10
		})
		var decideAttempts int
		var decideUnsettled, decidePublished, decideRetry bool
		r4NativeWaitUntil(t, 10*time.Second, s.Role+" D30 decide failure is retryable", func() bool {
			return s.Pool.QueryRow(context.Background(), `
				SELECT attempt_count, settled_at IS NULL, published, next_attempt_at > clock_timestamp()
				FROM comment_fallback_copies WHERE comment_id = $1 AND destination = $2`,
				decideComment.ID, badDest+".decide").Scan(&decideAttempts, &decideUnsettled, &decidePublished, &decideRetry) == nil &&
				decideAttempts > 0 && decideUnsettled && !decidePublished && decideRetry
		})

		lines := strings.Split(s.Process.Output.String()[beforeLen:], "\n")
		var refusedLine, withdrawnLine string
		var deadLetterLine, decideLine string
		for _, line := range lines {
			if strings.Contains(line, "dispatch outbox: fallback copy refused") && strings.Contains(line, cOut.ID) {
				refusedLine = line
			}
			if strings.Contains(line, "dispatch outbox: a fallback copy of a deleted comment is withdrawn, so nothing is sent") && strings.Contains(line, dcOut.ID) {
				withdrawnLine = line
			}
			if strings.Contains(line, "dispatch outbox: fallback copy reached dead-letter threshold") && strings.Contains(line, cOut.ID) {
				deadLetterLine = line
			}
			if strings.Contains(line, "dispatch outbox: decide fallback copy") && strings.Contains(line, decideComment.ID) {
				decideLine = line
			}
		}
		if refusedLine == "" || withdrawnLine == "" {
			t.Fatalf("%s D30 missing fallback log lines (refused=%v withdrawn=%v)", s.Role, refusedLine != "", withdrawnLine != "")
		}
		if deadLetterLine == "" {
			t.Fatalf("%s D30 missing native dead-letter log", s.Role)
		}
		if decideLine == "" || parseSlogTextLine(decideLine)["error"] != "validate envelope: issued_at must be set" {
			t.Fatalf("%s D30 missing native decide/validation failure", s.Role)
		}
		dcf := parseSlogTextLine(decideLine)
		df := parseSlogTextLine(deadLetterLine)
		rf := parseSlogTextLine(refusedLine)
		wf := parseSlogTextLine(withdrawnLine)
		return fbObs{
			refusedLine:    refusedLine,
			withdrawnLine:  withdrawnLine,
			deadLetterLine: deadLetterLine,
			decideLine:     decideLine,
			allLines:       lines,
			obs: r4Observation{
				Role: s.Role,
				Logs: map[string][]r4LogEntry{
					"fallback": {
						{Attrs: map[string]any{"msg": rf["msg"], "destination": rf["destination"], "error": rf["error"]}},
						{Attrs: map[string]any{"msg": wf["msg"], "destination": wf["destination"]}},
					},
					"dead_letter": {{Attrs: map[string]any{"msg": df["msg"], "destination": df["destination"], "attempts": df["attempts"]}}},
					"decide":      {{Attrs: map[string]any{"msg": dcf["msg"], "destination": dcf["destination"], "error": dcf["error"]}}},
				},
				Tables: map[string][]r4TableRow{
					"comment_fallback_copies": {
						{Key: "row=refused", Columns: map[string]any{"published": refPublished, "attempt_count": float64(refAttempts)}},
						{Key: "row=withdrawn", Columns: map[string]any{"published": wdPublished, "attempt_count": float64(wdAttempts)}},
						{Key: "row=dead-letter", Columns: map[string]any{"attempt_count": float64(deadAttempts)}},
						{Key: "row=decide", Columns: map[string]any{
							"attempt_count": float64(decideAttempts), "unsettled": decideUnsettled,
							"published": decidePublished, "retry_scheduled": decideRetry,
						}},
					},
				},
				Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
			},
		}
	}

	head := h.ensureHeadStack(t)
	var wOut, bOut fbObs
	if h.Inputs.Mode == idRefModeComplete {
		wOut = probe(t, r4NativeEnsureWarningStack(t, h))
		bOut = probe(t, h.ensureBaseStack(t))
	}
	hOut := probe(t, head)

	rf := parseSlogTextLine(hOut.refusedLine)
	wf := parseSlogTextLine(hOut.withdrawnLine)
	wantErr := fmt.Sprintf("not a subject NATS accepts: %q", r4NativeLoneCRWords)
	if form.hasLoneCR && (rf["destination"] != r4NativeLoneCRWords || rf["error"] != wantErr) {
		t.Errorf("H D30 refused line destination=%q error=%q, want %q / %q", rf["destination"], rf["error"], r4NativeLoneCRWords, wantErr)
	}
	if form.hasLoneCR && wf["destination"] != r4NativeLoneCRWords {
		t.Errorf("H D30 withdrawn line destination=%q, want %q", wf["destination"], r4NativeLoneCRWords)
	}
	if form.hasLoneCR && parseSlogTextLine(hOut.deadLetterLine)["destination"] != r4NativeLoneCRWords {
		t.Error("H D30 dead-letter destination did not protect the whole identifier")
	}
	if form.hasLoneCR && parseSlogTextLine(hOut.decideLine)["destination"] != r4NativeLoneCRWords {
		t.Error("H D30 decide destination did not protect the whole identifier")
	}
	if h.Inputs.Mode == idRefModeComplete {
		var perms []r4PermittedTransform
		if form.hasLoneCR {
			perms = []r4PermittedTransform{
				{RuleID: "D30", Location: r4LogLocation("fallback", 0, "destination"), Kind: r4TransformWholeIdentifier, Slot: badDest},
				{RuleID: "D30", Location: r4LogLocation("fallback", 0, "error"), Kind: r4TransformWholeIdentifier, Slot: badDest, Quoted: true},
				{RuleID: "D30", Location: r4LogLocation("fallback", 1, "destination"), Kind: r4TransformWholeIdentifier, Slot: badDest},
				{RuleID: "D30", Location: r4LogLocation("dead_letter", 0, "destination"), Kind: r4TransformWholeIdentifier, Slot: badDest + ".dead"},
				{RuleID: "D30", Location: r4LogLocation("decide", 0, "destination"), Kind: r4TransformWholeIdentifier, Slot: badDest + ".decide"},
			}
		}
		r4NativeAssertCompareTriple(t, "r4/outputs/fallback/"+form.name, &wOut.obs, bOut.obs, hOut.obs,
			r4ComparisonConfig{}, r4ComparisonConfig{Permitted: perms})
	}
	if form.hasLoneCR {
		r4NativeAssertNoLeakOnH(t, "r4/outputs/fallback/"+form.name, nil, nil, hOut.allLines,
			r4NativeLoneCRTokens("destination", form.value), nil)
	}
}

func r4NativeCaseOutputsHeld(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok  = "HELDERRAA"
		rightTok = "HELDERRBB"
		destL    = "HELDDSTAA"
		destR    = "HELDDSTBB"
		badDest  = contracts.AgentTopicPrefix + destL + "\r" + destR
	)
	type heldControl struct {
		name       string
		errText    string
		hasLoneCR  bool
		destLoneCR bool
	}
	controls := []heldControl{
		{name: "lone-cr", errText: `publish route "role:test": holder "` + leftTok + "\r" + rightTok + `" has not heartbeated`, hasLoneCR: true, destLoneCR: true},
		{name: "lone-cr-error-clean-destination", errText: `publish route "role:test": holder "` + leftTok + "\r" + rightTok + `" has not heartbeated`, hasLoneCR: true},
		{name: "clean-error-lone-cr-destination", errText: `publish route "role:test": holder "HELDDSTORD-clean" has not heartbeated`, destLoneCR: true},
		{name: "ordinary", errText: `publish route "role:test": holder "HELDORDAA-clean" has not heartbeated`, hasLoneCR: false},
		{name: "lf", errText: "publish route \"role:test\": LFAA\nLFBB", hasLoneCR: false},
		{name: "mixed", errText: "publish route \"role:test\": MXAA\rMID\r\nMXBB", hasLoneCR: true, destLoneCR: true},
		{name: "crlf", errText: "publish route \"role:test\": line1\r\nline2", hasLoneCR: false},
		{name: "literal", errText: `publish route "role:test": lit\rvalue`, hasLoneCR: false},
	}

	type heldResult struct {
		apiLines    map[string]string
		outboxLines map[string]string
		allLines    []string
		state       map[string]map[string]any
		probes      map[string]int64
	}

	driveRole := func(t *testing.T, role string, input identifierRoleInput) heldResult {
		t.Helper()
		_, directNATS := testnats.Start(t)
		bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
		bustest.ProvisionURL(t, directNATS, 1)
		dispNATSProxy := testnats.StartProxy(t, directNATS)

		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d36",
			Input:           input,
			Rig:             h.Rig,
			NATSURL:         directNATS,
			ListenerNATSURL: directNATS,
			DispatchNATSURL: dispNATSProxy.URL(),
		})
		defer eph.stop(t)

		sid := "r4-d36-sess-" + strings.ToLower(role)
		if reg := r4NativeRegisterSession(t, eph.Stack, sid, map[string]any{"capabilities": []string{"aside"}}); reg.status != http.StatusOK {
			t.Fatalf("%s register D36 session status=%d", role, reg.status)
		}

		issueByCtrl := map[string]string{}
		commentByCtrl := map[string]string{}
		earlierByCtrl := map[string]int64{}

		for _, tc := range controls {
			ikey := r4NativeCreateIssueForced(t, eph.Stack, "D36 held "+role+" "+tc.name)
			issueByCtrl[tc.name] = ikey
			var earlierID int64
			if err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT id FROM events WHERE issue_key = $1 ORDER BY id DESC LIMIT 1`, ikey).Scan(&earlierID); err != nil {
				t.Fatalf("%s find D36 earlier event for %s: %v", role, tc.name, err)
			}
			earlierByCtrl[tc.name] = earlierID
			// Wait for initial publish then rewind the earlier event to unpublished with its control publish_error and future retry.
			r4NativeWaitUntil(t, 10*time.Second, role+" "+tc.name+" initial event published", func() bool {
				var pub bool
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT published_at IS NOT NULL FROM events WHERE id = $1`, earlierID).Scan(&pub) == nil && pub
			})
			topicKey := "notifications.dispatch.issue." + ikey
			if _, err := eph.Stack.Pool.Exec(context.Background(), `
				UPDATE events
				SET published_at = NULL,
				    publish_error = $2,
				    attempt_count = 3,
				    next_attempt_at = now() + interval '1 hour',
				    published_destinations = '{}'::text[],
				    owed_keys = ARRAY[$3::text],
				    owed_seq = (SELECT last_seq FROM issues WHERE key = $4)
				WHERE id = $1
			`, earlierID, tc.errText, topicKey, ikey); err != nil {
				t.Fatalf("%s stage earlier unpublished event %s: %v", role, tc.name, err)
			}
		}

		beforeLen := len(eph.Stack.Process.Output.String())
		for _, tc := range controls {
			ikey := issueByCtrl[tc.name]
			cmtBody, _ := json.Marshal(map[string]any{
				"body":     "D36 held mention " + tc.name,
				"delivery": "aside",
				"mentions": []map[string]any{{"target": "session:" + sid}},
			})
			cAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + ikey + "/comments", Body: string(cmtBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d36-cmt-" + role + "-" + tc.name),
			})
			if cAns.status != http.StatusCreated {
				t.Fatalf("%s D36 create comment %s status=%d", role, tc.name, cAns.status)
			}
			var cOut struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(cAns.body, &cOut)
			commentByCtrl[tc.name] = cOut.ID
			var cmtEventID int64
			if err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT id FROM events WHERE issue_key = $1 AND type = 'comment.created' ORDER BY id DESC LIMIT 1`, ikey).Scan(&cmtEventID); err != nil {
				t.Fatalf("%s find D36 comment event %s: %v", role, tc.name, err)
			}
			fbDest := contracts.AgentTopicPrefix + "r4-d36-fb-" + tc.name
			if tc.destLoneCR {
				fbDest = badDest
			}
			if _, err := eph.Stack.Pool.Exec(context.Background(), `
				INSERT INTO comment_fallback_copies (comment_id, destination, event_id, session_id, next_attempt_at)
				VALUES ($1, $2, $3, $4, now())
			`, cOut.ID, fbDest, cmtEventID, "r4-d36-fb-"+tc.name); err != nil {
				t.Fatalf("%s seed D36 fallback copy %s: %v", role, tc.name, err)
			}
		}

		const (
			apiMarker    = "dispatch: a comment mention's send waits behind an earlier event of its owner"
			outboxMarker = "dispatch outbox: a fallback copy of a mention waits behind an earlier event of its owner"
		)
		apiLines := map[string]string{}
		outboxLines := map[string]string{}

		r4NativeWaitUntil(t, 95*time.Second, role+" both API and outbox held-WARN sites for every control", func() bool {
			out := eph.Stack.Process.Output.String()
			if beforeLen > len(out) {
				return false
			}
			for _, line := range strings.Split(out[beforeLen:], "\n") {
				if strings.Contains(line, apiMarker) {
					f := parseSlogTextLine(line)
					for _, tc := range controls {
						if f["comment"] == commentByCtrl[tc.name] {
							apiLines[tc.name] = line
						}
					}
				}
				if strings.Contains(line, outboxMarker) {
					f := parseSlogTextLine(line)
					for _, tc := range controls {
						if f["comment_id"] == commentByCtrl[tc.name] {
							outboxLines[tc.name] = line
						}
					}
				}
			}
			return len(apiLines) == len(controls) && len(outboxLines) == len(controls)
		})

		state := map[string]map[string]any{}
		for _, tc := range controls {
			var readBack string
			var eventUnpublished bool
			var eventAttempts int
			if err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT publish_error, published_at IS NULL, attempt_count FROM events WHERE id = $1`, earlierByCtrl[tc.name]).Scan(&readBack, &eventUnpublished, &eventAttempts); err != nil {
				t.Fatalf("%s read back D36 publish_error %s: %v", role, tc.name, err)
			}
			if readBack != tc.errText {
				t.Errorf("%s D36 %s rewrote historical events.publish_error", role, tc.name)
			}
			var copyPublished, copyUnsettled, copyWaits bool
			var copyAttempts int
			if err := eph.Stack.Pool.QueryRow(context.Background(), `
				SELECT published, attempt_count, settled_at IS NULL, next_attempt_at > clock_timestamp()
				FROM comment_fallback_copies WHERE comment_id = $1`, commentByCtrl[tc.name]).Scan(&copyPublished, &copyAttempts, &copyUnsettled, &copyWaits); err != nil {
				t.Fatalf("%s read D36 held fallback copy %s: %v", role, tc.name, err)
			}
			var deliveryStates string
			if err := eph.Stack.Pool.QueryRow(context.Background(), `
				SELECT coalesce(string_agg(state || '/' || attempt::text || '/' || duplicate::text, ',' ORDER BY attempt), '')
				FROM comment_deliveries WHERE comment_id = $1`, commentByCtrl[tc.name]).Scan(&deliveryStates); err != nil {
				t.Fatalf("%s read D36 held mention deliveries %s: %v", role, tc.name, err)
			}
			state[tc.name] = map[string]any{
				"event_unpublished": eventUnpublished, "event_attempts": float64(eventAttempts),
				"copy_published": copyPublished, "copy_attempts": float64(copyAttempts),
				"copy_unsettled": copyUnsettled, "copy_waits": copyWaits, "mention_deliveries": deliveryStates,
			}
		}
		probes := map[string]int64{}
		for _, gauge := range []string{"envoy_dispatch_mention_sends_held", "envoy_dispatch_outbox_fallback_copies_held"} {
			line := r4NativeScrapeMetricLine(t, eph.Stack, gauge+" ")
			n, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, gauge)), 10, 64)
			if err != nil {
				t.Fatalf("%s read held gauge %s: %v", role, gauge, err)
			}
			probes[gauge] = n
		}

		return heldResult{
			apiLines:    apiLines,
			outboxLines: outboxLines,
			allLines:    strings.Split(eph.Stack.Process.Output.String()[beforeLen:], "\n"),
			state:       state,
			probes:      probes,
		}
	}

	var wRes, bRes, hRes heldResult
	if h.Inputs.Mode == idRefModeComplete {
		wRes = driveRole(t, "W", h.Inputs.Warning)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			bRes = driveRole(t, "B", h.Inputs.Base)
		}()
		go func() {
			defer wg.Done()
			hRes = driveRole(t, "H", h.Inputs.Head)
		}()
		wg.Wait()
	} else {
		hRes = driveRole(t, "H", h.Inputs.Head)
	}

	for _, tc := range controls {
		apiH := parseSlogTextLine(hRes.apiLines[tc.name])
		obxH := parseSlogTextLine(hRes.outboxLines[tc.name])
		wantErr := tc.errText
		if tc.hasLoneCR {
			wantErr = r4NativeLoneCRWords
		}
		if apiH["publish_error"] != wantErr {
			t.Errorf("H D36 %s API held-WARN publish_error mismatch (hasLoneCR=%v got_sha=%s want_sha=%s)",
				tc.name, tc.hasLoneCR, sha256HexString(apiH["publish_error"])[:12], sha256HexString(wantErr)[:12])
		}
		if obxH["publish_error"] != wantErr {
			t.Errorf("H D36 %s outbox held-WARN publish_error mismatch (hasLoneCR=%v got_sha=%s want_sha=%s)",
				tc.name, tc.hasLoneCR, sha256HexString(obxH["publish_error"])[:12], sha256HexString(wantErr)[:12])
		}
		if tc.destLoneCR && obxH["destination"] != r4NativeLoneCRWords {
			t.Errorf("H D36 %s outbox held-WARN destination did not protect the whole lone-CR destination", tc.name)
		}
		if !tc.destLoneCR && obxH["destination"] != contracts.AgentTopicPrefix+"r4-d36-fb-"+tc.name {
			t.Errorf("H D36 %s outbox held-WARN changed a clean destination", tc.name)
		}
		if tc.hasLoneCR && (r4NativeHoldsLoneCR(apiH["publish_error"]) || r4NativeHoldsLoneCR(obxH["publish_error"])) {
			t.Errorf("H D36 %s held-WARN still holds raw lone CR", tc.name)
		}
		if h.Inputs.Mode == idRefModeComplete {
			observation := func(role string, res heldResult) r4Observation {
				api := parseSlogTextLine(res.apiLines[tc.name])
				obx := parseSlogTextLine(res.outboxLines[tc.name])
				return r4Observation{
					Role: role,
					Logs: map[string][]r4LogEntry{
						"held_warn": {
							{Attrs: map[string]any{"msg": api["msg"], "publish_error": api["publish_error"]}},
							{Attrs: map[string]any{"msg": obx["msg"], "destination": obx["destination"], "publish_error": obx["publish_error"]}},
						},
					},
					Tables: map[string][]r4TableRow{"held_state": {{Key: "control=" + tc.name, Columns: res.state[tc.name]}}},
					Probes: res.probes,
				}
			}
			wObs := observation("W", wRes)
			var perms []r4PermittedTransform
			if tc.hasLoneCR {
				perms = append(perms,
					r4PermittedTransform{RuleID: "D36", Location: r4LogLocation("held_warn", 0, "publish_error"), Kind: r4TransformWholeIdentifier, Slot: tc.errText},
					r4PermittedTransform{RuleID: "D36", Location: r4LogLocation("held_warn", 1, "publish_error"), Kind: r4TransformWholeIdentifier, Slot: tc.errText})
			}
			if tc.destLoneCR {
				perms = append(perms,
					r4PermittedTransform{RuleID: "D36", Location: r4LogLocation("held_warn", 1, "destination"), Kind: r4TransformWholeIdentifier, Slot: badDest})
			}
			r4NativeAssertCompareTriple(t, "r4/outputs/held/"+tc.name, &wObs, observation("B", bRes), observation("H", hRes),
				r4ComparisonConfig{}, r4ComparisonConfig{Permitted: perms})
		}
	}
	heldTokens := []identifierSideTokenPair{
		{FieldID: "destination", Left: destL, Right: destR},
		{FieldID: "publish_error", Left: leftTok, Right: rightTok},
		{FieldID: "publish_error", Left: "MXAA", Right: "MID"},
	}
	r4NativeAssertNoLeakOnH(t, "r4/outputs/held", nil, nil, hRes.allLines, heldTokens, nil)
}

func r4NativeCaseOutputsOutboxHolder(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeOutputForms("OBXCTRL", "OBXHLDAA\rOBXHLDBB") {
		t.Run(form.name, func(t *testing.T) { r4NativeOutputsOutboxHolderForm(t, h, form) })
	}
}

func r4NativeOutputsOutboxHolderForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeOutputForm) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		warn = r4NativeEnsureWarningStack(t, h)
		base = h.ensureBaseStack(t)
	}

	holderID := form.value
	roleName := "r4-d32-outbox-role-" + form.name

	type obxObs struct {
		publishErr string
		lapsedLine string
		waitsLine  string
		allLines   []string
		obs        r4Observation
	}

	probe := func(t *testing.T, s *identifierRoleStack) obxObs {
		t.Helper()
		issueKey := r4NativeCreateIssueForced(t, s, "D32 outbox holder "+s.Role)
		routeBody, _ := json.Marshal(map[string]any{"route": "role:" + roleName})
		rAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPatch, Path: "/api/v1/issues/" + issueKey, Body: string(routeBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d32-route-" + s.Role),
		})
		if rAns.status != http.StatusOK {
			t.Fatalf("%s D32 set issue route status=%d", s.Role, rAns.status)
		}
		r4NativeWaitUntil(t, 10*time.Second, s.Role+" D32 issue.updated published before seeding lone-CR holder", func() bool {
			var pub bool
			return s.Pool.QueryRow(context.Background(),
				`SELECT published_at IS NOT NULL FROM events WHERE issue_key = $1 AND type = 'issue.updated' ORDER BY id DESC LIMIT 1`,
				issueKey).Scan(&pub) == nil && pub
		})
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		start := time.Now().UTC()
		beforeLen := len(s.Process.Output.String())
		cmtBody, _ := json.Marshal(map[string]any{"body": "D32 outbox event on role-routed issue"})
		cAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/comments", Body: string(cmtBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d32-cmt-" + s.Role),
		})
		if cAns.status != http.StatusCreated {
			t.Fatalf("%s D32 create comment status=%d", s.Role, cAns.status)
		}

		var publishErr string
		var attemptCount int
		r4NativeWaitUntil(t, 15*time.Second, s.Role+" events.publish_error and outbox holder logs", func() bool {
			var pe *string
			if err := s.Pool.QueryRow(context.Background(),
				`SELECT publish_error, attempt_count FROM events WHERE issue_key = $1 AND type = 'comment.created' AND publish_error IS NOT NULL ORDER BY id DESC LIMIT 1`,
				issueKey).Scan(&pe, &attemptCount); err != nil || pe == nil || *pe == "" {
				return false
			}
			publishErr = *pe
			slice := s.Process.Output.String()[beforeLen:]
			return strings.Contains(slice, "dispatch outbox: a role's holder is not answering") &&
				strings.Contains(slice, "dispatch outbox: event waits for its role's holder")
		})
		var eventID int64
		var unpublished, retryScheduled bool
		var destinations string
		if err := s.Pool.QueryRow(context.Background(), `
			SELECT id, published_at IS NULL, next_attempt_at > clock_timestamp(), to_json(published_destinations)::text
			FROM events WHERE issue_key = $1 AND type = 'comment.created' ORDER BY id DESC LIMIT 1`,
			issueKey).Scan(&eventID, &unpublished, &retryScheduled, &destinations); err != nil {
			t.Fatalf("%s read outbox retry classification: %v", s.Role, err)
		}
		if !unpublished || !retryScheduled || attemptCount < 1 {
			t.Errorf("%s holder refusal did not retain its unpublished retry", s.Role)
		}
		sends := r4NativeOutputStoredEventCount(t, s, eventID)

		lines := strings.Split(s.Process.Output.String()[beforeLen:], "\n")
		var lapsedLine, waitsLine string
		for _, line := range lines {
			if strings.Contains(line, "dispatch outbox: a role's holder is not answering") && strings.Contains(line, roleName) {
				lapsedLine = line
			}
			if strings.Contains(line, "dispatch outbox: event waits for its role's holder") && waitsLine == "" {
				waitsLine = line
			}
		}
		if lapsedLine == "" || waitsLine == "" {
			t.Fatalf("%s D32 missing expected holder log lines (lapsed=%v waits=%v)", s.Role, lapsedLine != "", waitsLine != "")
		}
		lf := parseSlogTextLine(lapsedLine)
		wf := parseSlogTextLine(waitsLine)
		return obxObs{
			publishErr: publishErr,
			lapsedLine: lapsedLine,
			waitsLine:  waitsLine,
			allLines:   lines,
			obs: r4Observation{
				Role: s.Role,
				Logs: map[string][]r4LogEntry{
					"holder": {
						{Attrs: map[string]any{"msg": lf["msg"], "role": lf["role"], "holder": lf["holder"], "holder_state": lf["holder_state"]}},
						{Attrs: map[string]any{"msg": wf["msg"], "holder": wf["holder"], "holder_state": wf["holder_state"], "error": wf["error"]}},
					},
				},
				Tables: map[string][]r4TableRow{
					"events": {{
						Key: "event=comment.created",
						Columns: map[string]any{
							"publish_error": publishErr,
							"attempt_count": float64(attemptCount), "unpublished": unpublished,
							"retry_scheduled": retryScheduled, "published_destinations": strings.ReplaceAll(destinations, issueKey, "<issue>"),
						},
					}},
				},
				Probes: map[string]int64{"stored_event_copies": sends},
				Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
			},
		}
	}

	var wOut, bOut obxObs
	if base != nil {
		wOut = probe(t, warn)
		bOut = probe(t, base)
	}
	hOut := probe(t, head)

	if form.hasLoneCR {
		tokens := r4NativeLoneCRTokens("holder", holderID)
		if !strings.Contains(hOut.publishErr, r4NativeLoneCRWords) || (len(tokens) > 0 && (strings.Contains(hOut.publishErr, tokens[0].Left) || strings.Contains(hOut.publishErr, tokens[0].Right))) {
			t.Errorf("H D32 outbox events.publish_error did not protect lone-CR holder with LoneCRWords")
		}
	}
	lf := parseSlogTextLine(hOut.lapsedLine)
	wf := parseSlogTextLine(hOut.waitsLine)
	if form.hasLoneCR && lf["holder"] != r4NativeLoneCRWords {
		t.Errorf("H D32 role.go lapsed log holder=%q, want %q", lf["holder"], r4NativeLoneCRWords)
	}
	if form.hasLoneCR && (wf["holder"] != r4NativeLoneCRWords || !strings.Contains(wf["error"], r4NativeLoneCRWords)) {
		t.Errorf("H D32 publisher.go waits log holder=%q did not protect lone-CR holder", wf["holder"])
	}
	if base != nil {
		var perms []r4PermittedTransform
		if form.hasLoneCR {
			perms = []r4PermittedTransform{
				{RuleID: "D32", Location: r4TableLocation("events", "event=comment.created", "publish_error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
				{RuleID: "D32", Location: r4LogLocation("holder", 0, "holder"), Kind: r4TransformWholeIdentifier, Slot: holderID},
				{RuleID: "D32", Location: r4LogLocation("holder", 1, "holder"), Kind: r4TransformWholeIdentifier, Slot: holderID},
				{RuleID: "D32", Location: r4LogLocation("holder", 1, "error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
			}
		}
		r4NativeAssertCompareTriple(t, "r4/outputs/outbox-holder/"+form.name, &wOut.obs, bOut.obs, hOut.obs,
			r4ComparisonConfig{}, r4ComparisonConfig{Permitted: perms})
	}
	if form.hasLoneCR {
		r4NativeAssertNoLeakOnH(t, "r4/outputs/outbox-holder/"+form.name, nil, nil, hOut.allLines,
			r4NativeLoneCRTokens("holder", holderID), nil)
	}
}

func r4NativeOutputStoredEventCount(t *testing.T, s *identifierRoleStack, eventID int64) int64 {
	t.Helper()
	info, err := s.Probes.NATSJetStream.StreamInfo("ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("%s read notification stream: %v", s.Role, err)
	}
	var count int64
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq && seq != 0; seq++ {
		msg, err := s.Probes.NATSJetStream.GetMsg("ENVOY_NOTIFICATIONS", seq)
		if err != nil {
			continue
		}
		var envelope struct {
			Source        string `json:"source"`
			SourceEventID string `json:"source_event_id"`
		}
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatalf("%s decode native stored envelope: %v", s.Role, err)
		}
		if envelope.Source == "dispatch" && envelope.SourceEventID == strconv.FormatInt(eventID, 10) {
			count++
		}
	}
	return count
}

func r4NativeCaseOutputsExpiryRole(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeOutputForms("invalid/EXPCTRL", "EXPROLAA\rEXPROLBB") {
		t.Run(form.name, func(t *testing.T) { r4NativeOutputsExpiryRoleForm(t, h, form) })
	}
}

func r4NativeOutputsExpiryRoleForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeOutputForm) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		warn = r4NativeEnsureWarningStack(t, h)
		base = h.ensureBaseStack(t)
	}
	badRole := form.value

	type expObs struct {
		logLine  string
		allLines []string
		advanced bool
		obs      r4Observation
	}

	probe := func(t *testing.T, s *identifierRoleStack) expObs {
		t.Helper()
		var beforeCursor int64
		_ = s.Pool.QueryRow(context.Background(), `SELECT coalesce((SELECT sequence FROM outbox_kept_expiry_cursor WHERE id), 0)`).Scan(&beforeCursor)

		notice := bus.KeptCopyExpiry{
			EventID:       "r4-d35-expiry-evt-" + form.name,
			SourceEventID: "999999",
			Role:          badRole,
			Attempt:       1,
			DedupeKey:     "dispatch-999999",
			Sequence:      1,
			KeptAt:        time.Now().Add(-time.Hour).UnixMilli(),
			DroppedAt:     time.Now().UnixMilli(),
		}
		raw, err := json.Marshal(notice)
		if err != nil {
			t.Fatal(err)
		}

		start := time.Now().UTC()
		beforeLen := len(s.Process.Output.String())
		ack, err := s.Probes.NATSJetStream.Publish(bus.KeptExpiredSubject("r4-d35-trigger"), raw)
		if err != nil {
			t.Fatalf("%s publish D35 expiry notice: %v", s.Role, err)
		}
		// Wake the outbox scan so passKeptExpiries runs immediately rather than waiting 30s for keptExpiryReadEvery.
		_ = r4NativeCreateIssueForced(t, s, "D35 wake outbox "+s.Role)

		r4NativeWaitUntil(t, 12*time.Second, s.Role+" outbox_kept_expiry_cursor advances past D35 notice", func() bool {
			var cur int64
			if err := s.Pool.QueryRow(context.Background(),
				`SELECT coalesce((SELECT sequence FROM outbox_kept_expiry_cursor WHERE id), 0)`).Scan(&cur); err != nil {
				return false
			}
			return cur >= int64(ack.Sequence) && cur > beforeCursor
		})

		lines := strings.Split(s.Process.Output.String()[beforeLen:], "\n")
		var matchedLine string
		for _, line := range lines {
			if strings.Contains(line, "dispatch outbox: an expiry notice names no copy this outbox") {
				matchedLine = line
			}
		}
		if matchedLine == "" {
			t.Fatalf("%s D35 did not observe expiry-notice refusal log line", s.Role)
		}
		f := parseSlogTextLine(matchedLine)
		return expObs{
			logLine:  matchedLine,
			allLines: lines,
			advanced: true,
			obs: r4Observation{
				Role: s.Role,
				Logs: map[string][]r4LogEntry{
					"expiry": {{Attrs: map[string]any{"msg": f["msg"], "role": f["role"], "error": f["error"]}}},
				},
				Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
				Probes: map[string]int64{"cursor_advanced": 1},
			},
		}
	}

	var wOut, bOut expObs
	if base != nil {
		wOut = probe(t, warn)
		bOut = probe(t, base)
	}
	hOut := probe(t, head)

	fields := parseSlogTextLine(hOut.logLine)
	if form.hasLoneCR && fields["role"] != r4NativeLoneCRWords {
		t.Errorf("H D35 expiry log role=%q, want %q", fields["role"], r4NativeLoneCRWords)
	}
	if form.hasLoneCR && !strings.Contains(fields["error"], r4NativeLoneCRWords) {
		t.Errorf("H D35 expiry log error did not replace lone-CR role with LoneCRWords")
	}
	if base != nil {
		bFields := parseSlogTextLine(bOut.logLine)
		if !hOut.advanced || !bOut.advanced {
			t.Errorf("D35 cursor advancement mismatch: B=%v H=%v", bOut.advanced, hOut.advanced)
		}
		wantErr := bFields["error"]
		if form.hasLoneCR && strings.Contains(wantErr, strconv.Quote(badRole)) {
			wantErr = strings.ReplaceAll(wantErr, strconv.Quote(badRole), strconv.Quote(r4NativeLoneCRWords))
		}
		if form.hasLoneCR {
			wantErr = strings.ReplaceAll(wantErr, badRole, r4NativeLoneCRWords)
		}
		if fields["error"] != wantErr {
			t.Errorf("H D35 expiry log error differs from B with only role replaced")
		}
		var perms []r4PermittedTransform
		if form.hasLoneCR {
			perms = []r4PermittedTransform{
				{RuleID: "D35", Location: r4LogLocation("expiry", 0, "role"), Kind: r4TransformWholeIdentifier, Slot: badRole},
				{RuleID: "D35", Location: r4LogLocation("expiry", 0, "error"), Kind: r4TransformWholeIdentifier, Slot: badRole, Quoted: strings.Contains(bFields["error"], strconv.Quote(badRole))},
			}
		}
		r4NativeAssertCompareTriple(t, "r4/outputs/expiry-role/"+form.name, &wOut.obs, bOut.obs, hOut.obs,
			r4ComparisonConfig{}, r4ComparisonConfig{Permitted: perms})
	}
	if form.hasLoneCR {
		r4NativeAssertNoLeakOnH(t, "r4/outputs/expiry-role/"+form.name, nil, nil, hOut.allLines,
			r4NativeLoneCRTokens("role", badRole), nil)
	}
}

func r4NativeCaseStructuredExceptions(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok  = "STRCHGAA"
		rightTok = "STRCHGBB"
		holderCR = leftTok + "\r" + rightTok
		idem     = "r4-d38-status-change-key"
	)
	type changedOut struct {
		answers map[string]httpAnswer
		logs    []string
		obs     r4Observation
	}
	probe := func(role string, input identifierRoleInput) changedOut {
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{Role: role + "-d38-changed", Input: input, Rig: h.Rig})
		defer eph.stop(t)
		s := eph.Stack
		issue := r4NativeCreateIssue(t, s, "D38 status change")
		holder, _ := json.Marshal(map[string]any{"kind": "session", "id": holderCR})
		if _, err := s.Pool.Exec(context.Background(),
			`UPDATE issues SET claimed_by = $1::jsonb, claimed_at = now() WHERE key = $2`, string(holder), issue); err != nil {
			t.Fatalf("%s seed lone-CR claim holder: %v", role, err)
		}
		change := identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issue + "/status-change", Body: `{"status":"in_progress"}`,
			Credential: credPersonCookie, IdempotencyKey: idem, UserAgent: "r4-d38-status-change-" + role,
		}
		if first, _, _ := s.sendBuilt(t, change); first.status != http.StatusOK {
			code, _ := r4NativeJSONErrorField(t, first.body)
			t.Fatalf("%s keyed status change status=%d code=%q", role, first.status, code)
		}
		readAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/issues/" + issue, Credential: credPersonalPerson, UserAgent: "r4-d38-read-" + role,
		})
		var read struct {
			Claim json.RawMessage `json:"claim"`
		}
		if readAns.status != http.StatusOK || json.Unmarshal(readAns.body, &read) != nil || len(read.Claim) == 0 {
			t.Fatalf("%s caller read of the claimed issue status=%d", role, readAns.status)
		}
		change.UserAgent = "r4-d38-status-change-replay-" + role
		replay, _, replayLogs := s.sendBuilt(t, change)
		if _, err := s.Pool.Exec(context.Background(), `
			UPDATE request_keys SET status = NULL, headers = NULL, response = NULL, leased_at = now()
			WHERE idempotency_key = $1`, idem); err != nil {
			t.Fatalf("%s hold the status change key in flight: %v", role, err)
		}
		change.UserAgent = "r4-d38-status-change-in-flight-" + role
		inFlight, _, inFlightLogs := s.sendBuilt(t, change)
		out := changedOut{
			answers: map[string]httpAnswer{"replay": replay, "in_flight": inFlight},
			logs:    append(replayLogs, inFlightLogs...),
			obs:     r4Observation{Role: role, Tables: map[string][]r4TableRow{}},
		}
		for _, label := range []string{"replay", "in_flight"} {
			ans := out.answers[label]
			var body struct {
				Code    string `json:"code"`
				Error   string `json:"error"`
				Changed []struct {
					Key    string          `json:"key"`
					Status string          `json:"status"`
					Issue  json.RawMessage `json:"issue"`
				} `json:"changed"`
			}
			if err := json.Unmarshal(ans.body, &body); err != nil {
				t.Fatalf("%s decode %s status change answer: %v", role, label, err)
			}
			var snapshot struct {
				Claim json.RawMessage `json:"claim"`
			}
			var changedStatus string
			if len(body.Changed) == 1 {
				changedStatus = body.Changed[0].Status
				_ = json.Unmarshal(body.Changed[0].Issue, &snapshot)
			}
			var claim struct {
				Actor struct {
					ID string `json:"id"`
				} `json:"actor"`
			}
			_ = json.Unmarshal(snapshot.Claim, &claim)
			out.obs.Tables["status_change"] = append(out.obs.Tables["status_change"], r4TableRow{Key: "answer=" + label, Columns: map[string]any{
				"status": float64(ans.status), "code": body.Code, "error": strings.ReplaceAll(body.Error, issue, "<issue>"),
				"replayed": ans.header.Get(contracts.IdempotencyReplayedHeader), "retry_after": ans.header.Get("Retry-After"),
				"changed": float64(len(body.Changed)), "changed_status": changedStatus,
				"claim_is_caller_read":      r4NativeSameJSON(snapshot.Claim, read.Claim),
				"holder_is_stored_spelling": claim.Actor.ID == holderCR,
			}})
		}
		return out
	}

	var wOut, bOut changedOut
	if h.Inputs.Mode == idRefModeComplete {
		wOut = probe("W", h.Inputs.Warning)
		bOut = probe("B", h.Inputs.Base)
	}
	hOut := probe("H", h.Inputs.Head)
	want := map[string]map[string]any{
		"answer=replay":    {"status": float64(http.StatusOK), "replayed": "?1"},
		"answer=in_flight": {"status": float64(http.StatusConflict), "code": "KEY_IN_FLIGHT"},
	}
	for _, row := range hOut.obs.Tables["status_change"] {
		for column, value := range want[row.Key] {
			if row.Columns[column] != value {
				t.Errorf("H D38 status change %s %s=%v, want %v", row.Key, column, row.Columns[column], value)
			}
		}
		if row.Columns["changed"] != float64(1) || row.Columns["claim_is_caller_read"] != true || row.Columns["holder_is_stored_spelling"] != true {
			t.Errorf("H D38 status change %s changed[].issue.claim is not the caller's read of the stored claim", row.Key)
		}
	}
	if h.Inputs.Mode == idRefModeComplete {
		r4NativeAssertCompareTriple(t, "r4/refusal/structured-exceptions/status-change", &wOut.obs, bOut.obs, hOut.obs,
			r4ComparisonConfig{}, r4ComparisonConfig{})
	}
	for _, label := range []string{"replay", "in_flight"} {
		ans := hOut.answers[label]
		exceptions := []identifierStructuredException{{JSONPath: "$.changed[0].issue.claim.actor.id", CallerReadSHA: sha256HexString(holderCR)}}
		if label == "replay" {
			exceptions = append(exceptions, identifierStructuredException{JSONPath: "$.issue.claim.actor.id", CallerReadSHA: sha256HexString(holderCR)})
		}
		r4NativeAssertNoLeakOnH(t, "r4/refusal/structured-exceptions/status-change/"+label, ans.body, ans.header, hOut.logs,
			[]identifierSideTokenPair{{FieldID: "claim_holder", Left: leftTok, Right: rightTok}}, exceptions)
	}
}

func r4NativeSameJSON(left, right json.RawMessage) bool {
	var l, r any
	if json.Unmarshal(left, &l) != nil || json.Unmarshal(right, &r) != nil {
		return false
	}
	return jsonEqualExact(l, r)
}

func r4NativeCaseIDAmbiguousDeletedBy(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok    = "AMBDELAA"
		rightTok   = "AMBDELBB"
		perIssue   = 2000
		batch      = 10000
		maxCreated = 300000
		workers    = 24
	)
	writerID, writerRole, writerInput := leftTok+"\r"+rightTok, "W", h.Inputs.Warning
	if h.Inputs.Mode != idRefModeComplete {
		writerID, writerRole, writerInput = "r4-d38-ambiguous-writer", "H", h.Inputs.Head
	}
	actor := map[string]string{"kind": "session", "id": writerID}
	db := storetest.Empty(t)
	client := &http.Client{
		Transport: &http.Transport{MaxIdleConns: workers, MaxIdleConnsPerHost: workers},
		Timeout:   time.Minute,
	}
	call := func(s *identifierRoleStack, method, path string, body any) (httpAnswer, error) {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req, err := http.NewRequest(method, s.Process.url(path), bytes.NewReader(raw))
		if err != nil {
			return httpAnswer{}, err
		}
		req.Host = idRefCanonicalHost
		req.Header = s.credentialHeaders(t, credPersonalPerson, method, path)
		req.Header.Set("User-Agent", "r4-d38-ambiguous-"+s.Role)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			return httpAnswer{}, err
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		if _, err := out.ReadFrom(resp.Body); err != nil {
			return httpAnswer{}, err
		}
		return httpAnswer{status: resp.StatusCode, header: resp.Header, body: out.Bytes()}, nil
	}
	createComment := func(s *identifierRoleStack, issue string, n int) (string, error) {
		ans, err := call(s, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": fmt.Sprintf("D38 collision %d", n), "actor": actor})
		if err != nil {
			return "", err
		}
		var out struct {
			ID string `json:"id"`
		}
		if ans.status != http.StatusCreated || json.Unmarshal(ans.body, &out) != nil || out.ID == "" {
			return "", fmt.Errorf("create comment status=%d", ans.status)
		}
		return out.ID, nil
	}
	deletedBy := func(s *identifierRoleStack, id string) json.RawMessage {
		ans, err := call(s, http.MethodGet, "/api/v1/comments/"+id, nil)
		var read struct {
			Comment struct {
				DeletedBy json.RawMessage `json:"deleted_by"`
			} `json:"comment"`
		}
		if err != nil || ans.status != http.StatusOK || json.Unmarshal(ans.body, &read) != nil {
			t.Fatalf("%s caller read of the deleted comment status=%d err=%v", s.Role, ans.status, err)
		}
		return read.Comment.DeletedBy
	}

	writer := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{Role: writerRole + "-d38-ambiguous", Input: writerInput, Rig: h.Rig, DatabaseURL: db})
	ws := writer.Stack
	var issues []string
	newIssue := func() string {
		issue := r4NativeCreateIssueForced(t, ws, "D38 ambiguous")
		issues = append(issues, issue)
		return issue
	}
	probeID, err := createComment(ws, newIssue(), 0)
	if err != nil {
		t.Fatalf("%s D38 writer's first comment: %v", ws.Role, err)
	}
	if ans, err := call(ws, http.MethodDelete, "/api/v1/comments/"+probeID, map[string]any{"actor": actor}); err != nil || ans.status != http.StatusOK {
		t.Fatalf("%s D38 writer cannot delete its own comment: status=%d err=%v", ws.Role, ans.status, err)
	}
	var probeActor struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(deletedBy(ws, probeID), &probeActor) != nil || probeActor.ID != writerID {
		t.Fatalf("%s D38 deleted_by is not the writing actor", ws.Role)
	}

	start := time.Now()
	created, batches := 1, 0
	var pair []string
	for pair == nil && created < maxCreated {
		batches++
		jobs := make(chan [2]any)
		var mu sync.Mutex
		var firstErr error
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range jobs {
					if _, err := createComment(ws, job[0].(string), job[1].(int)); err != nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						mu.Unlock()
					}
				}
			}()
		}
		issue := issues[len(issues)-1]
		for n := created; n < created+batch; n++ {
			if n%perIssue == 0 {
				issue = newIssue()
			}
			jobs <- [2]any{issue, n}
		}
		close(jobs)
		wg.Wait()
		if firstErr != nil {
			t.Fatalf("%s D38 bulk create batch %d: %v", ws.Role, batches, firstErr)
		}
		created += batch
		var ids []string
		err := ws.Pool.QueryRow(context.Background(), `
			SELECT coalesce(array_agg(id::text ORDER BY id), '{}') FROM comments
			WHERE issue_key = any($1) AND left(id::text, 8) = (
				SELECT left(id::text, 8) FROM comments WHERE issue_key = any($1)
				GROUP BY 1 HAVING count(*) > 1 ORDER BY 1 LIMIT 1)`, issues).Scan(&ids)
		if err != nil {
			t.Fatalf("%s D38 read-only prefix query: %v", ws.Role, err)
		}
		if len(ids) > 1 {
			pair = ids
		}
	}
	t.Logf("r4/d38-ambiguous writer=%s comments=%d batches=%d batch_size=%d workers=%d issues=%d elapsed=%s",
		ws.Role, created, batches, batch, workers, len(issues), time.Since(start).Round(time.Second))
	if pair == nil {
		t.Fatalf("%s D38 no two of %d native comment IDs share 8 hex digits", ws.Role, created)
	}
	target, prefix := pair[0], pair[0][:8]
	if ans, err := call(ws, http.MethodDelete, "/api/v1/comments/"+target, map[string]any{"actor": actor}); err != nil || ans.status != http.StatusOK {
		t.Fatalf("%s D38 delete one comment of the colliding pair: status=%d err=%v", ws.Role, ans.status, err)
	}
	t.Logf("r4/d38-ambiguous prefix_sha=%s candidates_sha=%s deleted_sha=%s",
		sha256HexString(prefix)[:16], sha256HexString(strings.Join(pair, ","))[:16], sha256HexString(target)[:16])

	type ambiguousOut struct {
		ans  httpAnswer
		logs []string
		obs  r4Observation
		at   int
	}
	observe := func(s *identifierRoleStack) ambiguousOut {
		ans, obs, logs := r4NativeSendObserved(t, s, identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/comments/" + prefix,
			Credential: credPersonalPerson, UserAgent: "r4-d38-ambiguous-prefix-" + s.Role,
		})
		var refusal struct {
			Code       string `json:"code"`
			Candidates []struct {
				ID        string          `json:"id"`
				DeletedBy json.RawMessage `json:"deleted_by"`
			} `json:"candidates"`
		}
		if ans.status != http.StatusConflict || json.Unmarshal(ans.body, &refusal) != nil || refusal.Code != "ID_AMBIGUOUS" {
			t.Fatalf("%s D38 prefix read status=%d, want 409 ID_AMBIGUOUS", s.Role, ans.status)
		}
		read := deletedBy(s, target)
		at := -1
		var ids []string
		for i, candidate := range refusal.Candidates {
			ids = append(ids, candidate.ID)
			if candidate.ID == target {
				at = i
				if !r4NativeSameJSON(candidate.DeletedBy, read) {
					t.Errorf("%s D38 candidate deleted_by differs from the caller's read of the post", s.Role)
				}
			}
		}
		if strings.Join(ids, ",") != strings.Join(pair, ",") || at < 0 {
			t.Errorf("%s D38 ID_AMBIGUOUS candidates are not the native colliding pair", s.Role)
		}
		var stored struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(read, &stored) != nil || stored.ID != writerID {
			t.Errorf("%s D38 caller-readable deleted_by is not the stored writer", s.Role)
		}
		return ambiguousOut{ans: ans, logs: logs, at: at, obs: r4Observation{
			Role: s.Role, Answers: map[string]identifierObservedAnswer{"prefix": obs},
		}}
	}
	writerOut := observe(ws)
	writer.stop(t)
	if h.Inputs.Mode != idRefModeComplete {
		return
	}
	readOn := func(role string, input identifierRoleInput) ambiguousOut {
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role: role + "-d38-ambiguous", Input: input, Rig: h.Rig, DatabaseURL: db, SkipSeedProject: true,
		})
		defer eph.stop(t)
		return observe(eph.Stack)
	}
	bOut := readOn("B", h.Inputs.Base)
	hOut := readOn("H", h.Inputs.Head)
	r4NativeAssertCompareTriple(t, "r4/refusal/id-ambiguous-deleted-by", &writerOut.obs, bOut.obs, hOut.obs,
		r4ComparisonConfig{}, r4ComparisonConfig{})
	r4NativeAssertNoLeakOnH(t, "r4/refusal/id-ambiguous-deleted-by", hOut.ans.body, hOut.ans.header, hOut.logs,
		[]identifierSideTokenPair{{FieldID: "deleted_by", Left: leftTok, Right: rightTok}},
		[]identifierStructuredException{{JSONPath: fmt.Sprintf("$.candidates[%d].deleted_by.id", hOut.at), CallerReadSHA: sha256HexString(writerID)}})
}
