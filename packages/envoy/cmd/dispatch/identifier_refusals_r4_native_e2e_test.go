//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

func init() {
	registerR4Case(r4Case{
		Name:  "scalars/native-and-stored-controls",
		PRow:  "P01",
		DRows: []string{"D38"},
		Run:   r4NativeCaseScalarsControls,
	})
	registerR4Case(r4Case{
		Name:  "native/decoded-interest",
		PRow:  "P02",
		DRows: []string{"D01", "D34", "D38"},
		Run:   r4NativeCaseDecodedInterest,
	})
	registerR4Case(r4Case{
		Name:  "native/layout-generation",
		PRow:  "P02",
		DRows: []string{"D02", "D34", "D38"},
		Run:   r4NativeCaseLayoutGeneration,
	})
	registerR4Case(r4Case{
		Name:  "native/layout-checksum",
		PRow:  "P02",
		DRows: []string{"D03", "D34", "D38"},
		Run:   r4NativeCaseLayoutChecksum,
	})
	registerR4Case(r4Case{
		Name:  "native/delivery-mode-title",
		PRow:  "P02",
		DRows: []string{"D34", "D38"},
		Run:   r4NativeCaseDeliveryModeTitle,
	})
	registerR4Case(r4Case{
		Name:  "native/slot-d/read",
		PRow:  "P03",
		DRows: []string{"D33", "D34", "D38"},
		Run:   r4NativeCaseSlotDRead,
	})
	registerR4Case(r4Case{
		Name:  "native/slot-d/publish",
		PRow:  "P03",
		DRows: []string{"D33"},
		Run:   r4NativeCaseSlotDPublish,
	})
	registerR4Case(r4Case{
		Name:  "native/slot-d/send",
		PRow:  "P03",
		DRows: []string{"D33", "D34"},
		Run:   r4NativeCaseSlotDSend,
	})
	registerR4Case(r4Case{
		Name:  "target-read/registry",
		PRow:  "P03",
		DRows: []string{"D05"},
		Run:   r4NativeCaseTargetReadRegistry,
	})
	registerR4Case(r4Case{
		Name:  "target-read/moved-role-send",
		PRow:  "P03",
		DRows: []string{"D06"},
		Run:   r4NativeCaseTargetReadMovedRoleSend,
	})
	registerR4Case(r4Case{
		Name:  "target-read/nonleader-interest",
		PRow:  "P03",
		DRows: []string{"D07"},
		Run:   r4NativeCaseTargetReadNonleaderInterest,
	})
	registerR4Case(r4Case{
		Name:  "target-read/holder-bucket-open",
		PRow:  "P03",
		DRows: []string{"D09"},
		Run:   r4NativeCaseTargetReadHolderBucketOpen,
	})
}

func r4NativeCaseScalarsControls(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}

	type scalarControl struct {
		name      string
		val       string
		hasLoneCR bool
		leftTok   string
		rightTok  string
	}
	controls := []scalarControl{
		{name: "ordinary", val: "SCLRORDAA-clean-SCLRORDBB", hasLoneCR: false, leftTok: "SCLRORDAA", rightTok: "SCLRORDBB"},
		{name: "lf", val: "SCLRLFAA\nSCLRLFBB", hasLoneCR: false, leftTok: "SCLRLFAA", rightTok: "SCLRLFBB"},
		{name: "crlf", val: "SCLRCLAA\r\nSCLRCLBB", hasLoneCR: false, leftTok: "SCLRCLAA", rightTok: "SCLRCLBB"},
		{name: "literal-backslash-r", val: `SCLRBSAA\rSCLRBSBB`, hasLoneCR: false, leftTok: "SCLRBSAA", rightTok: "SCLRBSBB"},
		{name: "leading-cr", val: "\rSCLRLDAA", hasLoneCR: true, leftTok: "SCLRLDAA"},
		{name: "interior-cr", val: "SCLRINAA\rSCLRINBB", hasLoneCR: true, leftTok: "SCLRINAA", rightTok: "SCLRINBB"},
		{name: "trailing-cr", val: "SCLRTRAA\r", hasLoneCR: true, leftTok: "SCLRTRAA"},
		{name: "mixed-cr-crlf", val: "SCLRMXAA\rSCLRMXMID\r\nSCLRMXBB", hasLoneCR: true, leftTok: "SCLRMXAA", rightTok: "SCLRMXBB"},
	}

	runStack := func(s *identifierRoleStack, tc scalarControl) httpAnswer {
		sid := "r4-p01-" + tc.name
		r4NativeSeedLiveSessionKV(t, s.Probes.NATSJetStream, sid, "p01 scalar control", []string{"aside"})
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
			"session_id": tc.val,
			"machine_id": "r4-seed-machine",
			"dir":        "/work",
			"topics":     []string{"notifications.agent." + sid},
			"updated_at": time.Now().UnixMilli(),
		})
		return r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+sid), idRefListenerAPIToken, nil)
	}

	for _, tc := range controls {
		t.Run(tc.name, func(t *testing.T) {
			var bAns httpAnswer
			if warn != nil {
				wAns := runStack(warn, tc)
				if wAns.status != http.StatusInternalServerError {
					t.Fatalf("W p01 %s status=%d, want 500", tc.name, wAns.status)
				}
			}
			if base != nil {
				bAns = runStack(base, tc)
				if bAns.status != http.StatusInternalServerError {
					t.Fatalf("B p01 %s status=%d, want 500", tc.name, bAns.status)
				}
			}
			hAns := runStack(head, tc)
			if hAns.status != http.StatusInternalServerError {
				t.Fatalf("H p01 %s status=%d, want 500", tc.name, hAns.status)
			}
			_, hErr := r4NativeJSONErrorField(t, hAns.body)
			if tc.hasLoneCR {
				if !strings.Contains(hErr, r4NativeLoneCRWords) {
					t.Errorf("H p01 %s: native diagnostic did not replace lone-CR identifier with LoneCRWords", tc.name)
				}
				r4NativeAssertNoLeakOnH(t, "r4/scalars/"+tc.name, hAns.body, hAns.header, nil,
					[]identifierSideTokenPair{{FieldID: "session_id", Left: tc.leftTok, Right: tc.rightTok}}, nil)
			} else if base != nil {
				_, bErr := r4NativeJSONErrorField(t, bAns.body)
				if hErr != bErr {
					t.Errorf("H p01 %s control changed non-lone-CR diagnostic relative to B (b_sha=%s h_sha=%s)",
						tc.name, sha256HexString(bErr)[:12], sha256HexString(hErr)[:12])
				}
			}
		})
	}
}

func r4NativeCaseDecodedInterest(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}

	type interestCase struct {
		name      string
		slot      string
		val       string
		hasLoneCR bool
		leftTok   string
		rightTok  string
	}
	cases := []interestCase{
		{name: "session-id-lone-cr", slot: "session_id", val: "DECSIDAA\rDECSIDBB", hasLoneCR: true, leftTok: "DECSIDAA", rightTok: "DECSIDBB"},
		{name: "session-id-ordinary", slot: "session_id", val: "DECSIDORDAA-other-DECSIDORDBB", hasLoneCR: false, leftTok: "DECSIDORDAA", rightTok: "DECSIDORDBB"},
		{name: "session-id-lf", slot: "session_id", val: "DECSIDLFAA\nDECSIDLFBB", hasLoneCR: false, leftTok: "DECSIDLFAA", rightTok: "DECSIDLFBB"},
		{name: "session-id-crlf", slot: "session_id", val: "DECSIDCLAA\r\nDECSIDCLBB", hasLoneCR: false, leftTok: "DECSIDCLAA", rightTok: "DECSIDCLBB"},
		{name: "session-id-literal", slot: "session_id", val: `DECSIDBSAA\rDECSIDBSBB`, hasLoneCR: false, leftTok: "DECSIDBSAA", rightTok: "DECSIDBSBB"},
		{name: "machine-id-lone-cr", slot: "machine_id", val: "DECMIDAA\rDECMIDBB", hasLoneCR: true, leftTok: "DECMIDAA", rightTok: "DECMIDBB"},
		{name: "machine-id-ordinary", slot: "machine_id", val: "DECMIDORDAA-other-DECMIDORDBB", hasLoneCR: false, leftTok: "DECMIDORDAA", rightTok: "DECMIDORDBB"},
		{name: "machine-id-crlf", slot: "machine_id", val: "DECMIDCLAA\r\nDECMIDCLBB", hasLoneCR: false, leftTok: "DECMIDCLAA", rightTok: "DECMIDCLBB"},
		{name: "machine-id-literal", slot: "machine_id", val: `DECMIDBSAA\rDECMIDBSBB`, hasLoneCR: false, leftTok: "DECMIDBSAA", rightTok: "DECMIDBSBB"},
	}

	seedAndObserve := func(s *identifierRoleStack, issueKey string, tc interestCase) (intAns, regAns, unsubAns httpAnswer, unsubLogs []string) {
		sid := "r4-p02-dec-" + tc.name
		r4NativeSeedLiveSessionKV(t, s.Probes.NATSJetStream, sid, "decoded interest target", []string{"aside"})
		nowMs := time.Now().UnixMilli()
		if tc.slot == "session_id" {
			r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
				"session_id": tc.val,
				"machine_id": "r4-seed-machine",
				"dir":        "/work",
				"topics":     []string{"notifications.agent." + sid},
				"updated_at": nowMs,
			})
		} else {
			r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
				"session_id": sid,
				"machine_id": tc.val,
				"dir":        "/work",
				"topics":     []string{},
				"updated_at": nowMs,
				"stopped":    true,
			})
		}
		intAns = r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+sid), idRefListenerAPIToken, nil)
		regAns = r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		unsubAns, _, unsubLogs = s.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodDelete,
			Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + sid,
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("p02-dec-" + s.Role + "-" + tc.name),
		})
		return intAns, regAns, unsubAns, unsubLogs
	}

	hIssue := r4NativeCreateIssue(t, head, "P02 decoded interest H")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P02 decoded interest B")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P02 decoded interest W")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bInt, bReg, bUnsub httpAnswer
			if warn != nil {
				wInt, _, _, _ := seedAndObserve(warn, wIssue, tc)
				if wInt.status != http.StatusInternalServerError {
					t.Fatalf("W %s native interests status=%d, want 500", tc.name, wInt.status)
				}
			}
			if base != nil {
				bInt, bReg, bUnsub, _ = seedAndObserve(base, bIssue, tc)
				if bInt.status != http.StatusInternalServerError {
					t.Fatalf("B %s native interests status=%d, want 500", tc.name, bInt.status)
				}
			}
			hInt, hReg, hUnsub, hLogs := seedAndObserve(head, hIssue, tc)
			if hInt.status != http.StatusInternalServerError {
				t.Fatalf("H %s native interests status=%d, want 500", tc.name, hInt.status)
			}

			_, hIntErr := r4NativeJSONErrorField(t, hInt.body)
			_, hUnsubErr := r4NativeJSONErrorField(t, hUnsub.body)
			if tc.hasLoneCR {
				// Inspect native response before Dispatch client fallback so a client fallback cannot hide a missing store.boundInterest fix.
				if !strings.Contains(hIntErr, r4NativeLoneCRWords) {
					t.Errorf("H %s: native GET /v1/interests error must replace %s with LoneCRWords", tc.name, tc.slot)
				}
				tokens := []identifierSideTokenPair{{FieldID: tc.slot, Left: tc.leftTok, Right: tc.rightTok}}
				r4NativeAssertNoLeakOnH(t, "r4/native/decoded-interest/"+tc.name+"/native-interests", hInt.body, hInt.header, nil, tokens, nil)
				r4NativeAssertNoLeakOnH(t, "r4/native/decoded-interest/"+tc.name+"/native-registry", hReg.body, hReg.header, nil, tokens, nil)
				r4NativeAssertNoLeakOnH(t, "r4/native/decoded-interest/"+tc.name+"/dispatch-unsub", hUnsub.body, hUnsub.header, hLogs, tokens, nil)
				if !strings.Contains(hUnsubErr, r4NativeLoneCRWords) {
					t.Errorf("H %s: Dispatch subscriber refusal did not carry LoneCRWords from native %s", tc.name, tc.slot)
				}
			} else if base != nil {
				_, bIntErr := r4NativeJSONErrorField(t, bInt.body)
				_, bRegErr := r4NativeJSONErrorField(t, bReg.body)
				_, hRegErr := r4NativeJSONErrorField(t, hReg.body)
				_, bUnsubErr := r4NativeJSONErrorField(t, bUnsub.body)
				if hIntErr != bIntErr || hRegErr != bRegErr || hUnsubErr != bUnsubErr {
					t.Errorf("H %s control diverged from B baseline", tc.name)
				}
			}
		})
	}
}

func r4NativeCaseLayoutGeneration(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}

	type genCase struct {
		name      string
		gen       string
		hasLoneCR bool
		leftTok   string
		rightTok  string
	}
	cases := []genCase{
		{name: "lone-cr", gen: "GENAA\rGENBB", hasLoneCR: true, leftTok: "GENAA", rightTok: "GENBB"},
		{name: "ordinary-bad", gen: "GENORDAA-bad-GENORDBB", hasLoneCR: false, leftTok: "GENORDAA", rightTok: "GENORDBB"},
		{name: "crlf-bad", gen: "GENCLAA\r\nGENCLBB", hasLoneCR: false, leftTok: "GENCLAA", rightTok: "GENCLBB"},
		{name: "literal-bad", gen: `GENBSAA\rGENBSBB`, hasLoneCR: false, leftTok: "GENBSAA", rightTok: "GENBSBB"},
	}

	seedAndRead := func(s *identifierRoleStack, issueKey string, tc genCase) (intAns, regAns, unsubAns httpAnswer, logs []string) {
		sid := "r4-p02-gen-" + tc.name
		r4NativeSeedLiveSessionKV(t, s.Probes.NATSJetStream, sid, "layout gen target", []string{"aside"})
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
			"chunked": map[string]any{
				"generation": tc.gen,
				"chunks":     1,
				"bytes":      10,
				"sha256":     strings.Repeat("0", 64),
			},
		})
		intAns = r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+sid), idRefListenerAPIToken, nil)
		regAns = r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		unsubAns, _, logs = s.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodDelete,
			Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + sid,
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("p02-gen-" + s.Role + "-" + tc.name),
		})
		return intAns, regAns, unsubAns, logs
	}

	hIssue := r4NativeCreateIssue(t, head, "P02 layout generation H")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P02 layout generation B")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P02 layout generation W")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bInt, bUnsub httpAnswer
			if warn != nil {
				wInt, _, _, _ := seedAndRead(warn, wIssue, tc)
				if wInt.status != http.StatusInternalServerError {
					t.Fatalf("W %s status=%d, want 500", tc.name, wInt.status)
				}
			}
			if base != nil {
				bInt, _, bUnsub, _ = seedAndRead(base, bIssue, tc)
				if bInt.status != http.StatusInternalServerError {
					t.Fatalf("B %s status=%d, want 500", tc.name, bInt.status)
				}
			}
			hInt, hReg, hUnsub, hLogs := seedAndRead(head, hIssue, tc)
			if hInt.status != http.StatusInternalServerError {
				t.Fatalf("H %s status=%d, want 500", tc.name, hInt.status)
			}
			_, hIntErr := r4NativeJSONErrorField(t, hInt.body)
			if tc.hasLoneCR {
				if !strings.Contains(hIntErr, r4NativeLoneCRWords) {
					t.Errorf("H %s: native kvchunk.ReadLayout did not protect Generation with LoneCRWords", tc.name)
				}
				tokens := []identifierSideTokenPair{{FieldID: "chunked.generation", Left: tc.leftTok, Right: tc.rightTok}}
				r4NativeAssertNoLeakOnH(t, "r4/native/layout-generation/"+tc.name+"/native", hInt.body, hInt.header, nil, tokens, nil)
				r4NativeAssertNoLeakOnH(t, "r4/native/layout-generation/"+tc.name+"/registry", hReg.body, hReg.header, nil, tokens, nil)
				r4NativeAssertNoLeakOnH(t, "r4/native/layout-generation/"+tc.name+"/dispatch", hUnsub.body, hUnsub.header, hLogs, tokens, nil)
			} else if base != nil {
				_, bIntErr := r4NativeJSONErrorField(t, bInt.body)
				_, bUnsubErr := r4NativeJSONErrorField(t, bUnsub.body)
				_, hUnsubErr := r4NativeJSONErrorField(t, hUnsub.body)
				if hIntErr != bIntErr || hUnsubErr != bUnsubErr {
					t.Errorf("H %s control diverged from B baseline", tc.name)
				}
			}
		})
	}
}

func r4NativeCaseLayoutChecksum(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}

	type shaCase struct {
		name      string
		sha       string
		hasLoneCR bool
	}
	cases := []shaCase{
		{name: "interior-cr", sha: "SHAAA\rSHABB", hasLoneCR: true},
		{name: "mixed-cr-crlf", sha: "SHAMXAA\r\r\nSHAMXBB", hasLoneCR: true},
		{name: "ordinary-bad", sha: "SHAORDAA-bad-SHAORDBB", hasLoneCR: false},
		{name: "lf-bad", sha: "SHALFAA\nSHALFBB", hasLoneCR: false},
		{name: "crlf-bad", sha: "SHACLAA\r\nSHACLBB", hasLoneCR: false},
		{name: "literal-bad", sha: `SHABSAA\rSHABSBB`, hasLoneCR: false},
	}

	type shaObs struct {
		intAns         httpAnswer
		regAns         httpAnswer
		unsubAns       httpAnswer
		resolveError   string
		manifestBefore []byte
		manifestAfter  []byte
		unsubLogLines  []string
	}

	observe := func(s *identifierRoleStack, issueKey string, tc shaCase) shaObs {
		sid := "r4-p02-sha-" + tc.name
		r4NativeSeedLiveSessionKV(t, s.Probes.NATSJetStream, sid, "layout checksum session", []string{"aside"})
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
			"chunked": map[string]any{
				"generation": "ABCDEFGHIJKLMNOPQRSTUVWXYZ",
				"chunks":     1,
				"bytes":      10,
				"sha256":     tc.sha,
			},
		})
		beforeRaw := r4NativeGetKVBytes(t, s.Probes.NATSJetStream, "envoy_interests", sid)

		intAns := r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+sid), idRefListenerAPIToken, nil)
		regAns := r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		unsubAns, _, unsubLogs := s.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodDelete,
			Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + sid,
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("p02-sha-unsub-" + s.Role + "-" + tc.name),
		})

		mentionBody, _ := json.Marshal(map[string]any{
			"body":     "P02 checksum mention @" + sid,
			"delivery": "aside",
			"mentions": []map[string]any{
				{"target": "session:" + sid},
			},
		})
		cAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodPost,
			Path:       "/api/v1/issues/" + issueKey + "/comments",
			Body:       string(mentionBody),
			Credential: credPersonCookie,
			UserAgent:  h.nextUserAgent("p02-sha-cmt-" + s.Role + "-" + tc.name),
		})
		var resolveErr string
		if cAns.status == http.StatusCreated {
			var created struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(cAns.body, &created) == nil && created.ID != "" {
				var resPtr *string
				_ = s.Pool.QueryRow(context.Background(),
					`SELECT resolve_error FROM comment_deliveries WHERE comment_id = $1 ORDER BY attempt ASC LIMIT 1`,
					created.ID).Scan(&resPtr)
				if resPtr != nil {
					resolveErr = *resPtr
				}
			}
		}

		afterRaw := r4NativeGetKVBytes(t, s.Probes.NATSJetStream, "envoy_interests", sid)
		return shaObs{
			intAns:         intAns,
			regAns:         regAns,
			unsubAns:       unsubAns,
			resolveError:   resolveErr,
			manifestBefore: beforeRaw,
			manifestAfter:  afterRaw,
			unsubLogLines:  unsubLogs,
		}
	}

	hIssue := r4NativeCreateIssue(t, head, "P02 layout checksum H")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P02 layout checksum B")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P02 layout checksum W")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bObs shaObs
			if warn != nil {
				wObs := observe(warn, wIssue, tc)
				if wObs.intAns.status != http.StatusInternalServerError {
					t.Fatalf("W %s native interests status=%d, want 500", tc.name, wObs.intAns.status)
				}
			}
			if base != nil {
				bObs = observe(base, bIssue, tc)
				if bObs.intAns.status != http.StatusInternalServerError {
					t.Fatalf("B %s native interests status=%d, want 500", tc.name, bObs.intAns.status)
				}
			}
			hObs := observe(head, hIssue, tc)
			if hObs.intAns.status != http.StatusInternalServerError {
				t.Fatalf("H %s native interests status=%d, want 500", tc.name, hObs.intAns.status)
			}
			if !bytes.Equal(hObs.manifestBefore, hObs.manifestAfter) {
				t.Errorf("H %s: stored KV manifest bytes mutated during read", tc.name)
			}

			_, hIntErr := r4NativeJSONErrorField(t, hObs.intAns.body)
			_, hUnsubErr := r4NativeJSONErrorField(t, hObs.unsubAns.body)
			if tc.hasLoneCR {
				wantSHA := r4NativeLoneCRLineFeeds(tc.sha)
				if strings.Contains(hIntErr, r4NativeLoneCRWords) {
					t.Errorf("H %s: checksum must stay metadata (LF-converted), not LoneCRWords placeholder", tc.name)
				}
				if r4NativeHoldsLoneCR(hIntErr) {
					t.Errorf("H %s: native GET /v1/interests error still holds raw lone CR in checksum diagnostic", tc.name)
				}
				if !strings.Contains(hIntErr, wantSHA) {
					t.Errorf("H %s: native GET /v1/interests error does not hold exact lone-CR-to-LF checksum form (preserving CRLF pairs)", tc.name)
				}
				if r4NativeHoldsLoneCR(hUnsubErr) {
					t.Errorf("H %s: Dispatch subscriber refusal still holds raw lone CR", tc.name)
				}
				if hObs.resolveError != "" && r4NativeHoldsLoneCR(hObs.resolveError) {
					t.Errorf("H %s: comment_deliveries.resolve_error still holds raw lone CR", tc.name)
				}
				if base != nil {
					_, bIntErr := r4NativeJSONErrorField(t, bObs.intAns.body)
					if r4NativeLoneCRLineFeeds(bIntErr) != hIntErr {
						t.Errorf("H %s: native interests error differs from exact lone-CR-to-LF transform of B", tc.name)
					}
					if bObs.resolveError != "" && hObs.resolveError != "" && r4NativeLoneCRLineFeeds(bObs.resolveError) != hObs.resolveError {
						t.Errorf("H %s: resolve_error differs from exact lone-CR-to-LF transform of B", tc.name)
					}
				}
			} else if base != nil {
				_, bIntErr := r4NativeJSONErrorField(t, bObs.intAns.body)
				_, bUnsubErr := r4NativeJSONErrorField(t, bObs.unsubAns.body)
				if hIntErr != bIntErr || hUnsubErr != bUnsubErr {
					t.Errorf("H %s control changed non-lone-CR checksum diagnostic relative to B", tc.name)
				}
			}
		})
	}
}

func r4NativeCaseDeliveryModeTitle(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}
	dispatchBearer := r4NativeDispatchBearer(t, h.Rig)

	type dmCase struct {
		name      string
		title     string
		hasLoneCR bool
	}
	cases := []dmCase{
		{name: "lone-cr", title: "DMTITAA\rDMTITBB", hasLoneCR: true},
		{name: "mixed-cr-crlf", title: "DMMXAA\rDMMXMID\r\nDMMXBB", hasLoneCR: true},
		{name: "ordinary", title: "DMORDAA-clean-DMORDBB", hasLoneCR: false},
		{name: "lf", title: "DMLFAA\nDMLFBB", hasLoneCR: false},
		{name: "crlf", title: "DMCLAA\r\nDMCLBB", hasLoneCR: false},
		{name: "literal", title: `DMBSAA\rDMBSBB`, hasLoneCR: false},
	}

	probe := func(s *identifierRoleStack, tc dmCase) (unadv, unread httpAnswer, storedTitle string) {
		sid := "r4-p02-dm-" + tc.name
		reg := r4NativeRegisterSession(t, s, sid, map[string]any{
			"title":        tc.title,
			"capabilities": []string{"aside"},
		})
		if reg.status != http.StatusOK {
			t.Fatalf("%s register %s: status=%d body=%s", s.Role, sid, reg.status, string(reg.body))
		}
		unadv = r4NativeListenerCall(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/send"), dispatchBearer, map[string]any{
			"source":         "dispatch",
			"target_session": sid,
			"message":        "unadvertised delivery mode probe",
			"payload":        `{"delivery":{"mode":"steer"}}`,
		})
		unread = r4NativeListenerCall(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/send"), dispatchBearer, map[string]any{
			"source":         "dispatch",
			"target_session": sid,
			"message":        "unreadable delivery mode probe",
			"payload":        `{"delivery":{"mode":"bogus"}}`,
		})
		regGet := r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		var info struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(regGet.body, &info)
		return unadv, unread, info.Title
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bUnadv, bUnread httpAnswer
			if warn != nil {
				wU, wR, _ := probe(warn, tc)
				if wU.status < 400 || wR.status < 400 {
					t.Fatalf("W %s expected 4xx refusals, got unadv=%d unread=%d", tc.name, wU.status, wR.status)
				}
			}
			if base != nil {
				bUnadv, bUnread, _ = probe(base, tc)
				if bUnadv.status < 400 || bUnread.status < 400 {
					t.Fatalf("B %s expected 4xx refusals, got unadv=%d unread=%d", tc.name, bUnadv.status, bUnread.status)
				}
			}
			hUnadv, hUnread, hStoredTitle := probe(head, tc)
			if hUnadv.status < 400 || hUnread.status < 400 {
				t.Fatalf("H %s expected 4xx refusals, got unadv=%d unread=%d", tc.name, hUnadv.status, hUnread.status)
			}
			if hStoredTitle != tc.title {
				t.Errorf("H %s: stored listener title mutated (want exact source bytes)", tc.name)
			}
			_, hUnadvErr := r4NativeJSONErrorField(t, hUnadv.body)
			_, hUnreadErr := r4NativeJSONErrorField(t, hUnread.body)

			if tc.hasLoneCR {
				wantTitle := r4NativeLoneCRLineFeeds(tc.title)
				if r4NativeHoldsLoneCR(hUnadvErr) || !strings.Contains(hUnadvErr, wantTitle) {
					t.Errorf("H %s: native deliveryModeVerdictFor unadvertised refusal did not convert title lone CR to LF", tc.name)
				}
				if r4NativeHoldsLoneCR(hUnreadErr) || !strings.Contains(hUnreadErr, wantTitle) {
					t.Errorf("H %s: native deliveryModeVerdictFor unreadable refusal did not convert title lone CR to LF", tc.name)
				}
				if base != nil {
					_, bUnadvErr := r4NativeJSONErrorField(t, bUnadv.body)
					_, bUnreadErr := r4NativeJSONErrorField(t, bUnread.body)
					if r4NativeLoneCRLineFeeds(bUnadvErr) != hUnadvErr {
						t.Errorf("H %s: unadvertised native error differs from exact lone-CR-to-LF transform of B", tc.name)
					}
					if r4NativeLoneCRLineFeeds(bUnreadErr) != hUnreadErr {
						t.Errorf("H %s: unreadable native error differs from exact lone-CR-to-LF transform of B", tc.name)
					}
				}
			} else if base != nil {
				_, bUnadvErr := r4NativeJSONErrorField(t, bUnadv.body)
				_, bUnreadErr := r4NativeJSONErrorField(t, bUnread.body)
				if hUnadvErr != bUnadvErr || hUnreadErr != bUnreadErr {
					t.Errorf("H %s control changed non-lone-CR native delivery-mode diagnostic relative to B", tc.name)
				}
			}
		})
	}
}

func r4NativeCaseSlotDRead(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}

	const (
		leftTok  = "SLOTDRDAA"
		rightTok = "SLOTDRDBB"
		holderID = leftTok + "\r" + rightTok
		roleName = "r4-slotd-read-role"
	)

	probe := func(s *identifierRoleStack, issueKey string) (roleAns httpAnswer, resolveErr, msgErr string) {
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		roleAns = r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/roles/"+roleName+"?include=unresponsive"), idRefListenerAPIToken, nil)

		cmtBody, _ := json.Marshal(map[string]any{
			"body":     "slot D comment mention",
			"delivery": "aside",
			"mentions": []map[string]any{
				{"target": "role:" + roleName},
			},
		})
		cAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodPost,
			Path:       "/api/v1/issues/" + issueKey + "/comments",
			Body:       string(cmtBody),
			Credential: credPersonCookie,
			UserAgent:  h.nextUserAgent("slotd-read-cmt-" + s.Role),
		})
		if cAns.status == http.StatusCreated {
			var created struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(cAns.body, &created) == nil && created.ID != "" {
				var p *string
				_ = s.Pool.QueryRow(context.Background(),
					`SELECT resolve_error FROM comment_deliveries WHERE comment_id = $1 ORDER BY attempt ASC LIMIT 1`,
					created.ID).Scan(&p)
				if p != nil {
					resolveErr = *p
				}
			}
		}

		msgBody, _ := json.Marshal(map[string]any{
			"body":     "slot D issue message",
			"target":   "role:" + roleName,
			"delivery": "aside",
		})
		mAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodPost,
			Path:       "/api/v1/issues/" + issueKey + "/messages",
			Body:       string(msgBody),
			Credential: credPersonCookie,
			UserAgent:  h.nextUserAgent("slotd-read-msg-" + s.Role),
		})
		if mAns.status == http.StatusCreated {
			var created struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(mAns.body, &created) == nil && created.ID != "" {
				var p *string
				_ = s.Pool.QueryRow(context.Background(),
					`SELECT error FROM message_deliveries WHERE message_id = $1 ORDER BY attempt ASC LIMIT 1`,
					created.ID).Scan(&p)
				if p != nil {
					msgErr = *p
				}
			}
		}
		return roleAns, resolveErr, msgErr
	}

	hIssue := r4NativeCreateIssue(t, head, "P03 slot D read H")
	var bRoleAns httpAnswer
	if warn != nil {
		wRoleAns, _, _ := probe(warn, r4NativeCreateIssue(t, warn, "P03 slot D read W"))
		if wRoleAns.status != http.StatusNotFound {
			t.Fatalf("W slot-d/read GET /v1/roles status=%d, want 404", wRoleAns.status)
		}
	}
	if base != nil {
		bRoleAns, _, _ = probe(base, r4NativeCreateIssue(t, base, "P03 slot D read B"))
		if bRoleAns.status != http.StatusNotFound {
			t.Fatalf("B slot-d/read GET /v1/roles status=%d, want 404", bRoleAns.status)
		}
	}

	hRoleAns, hResolveErr, hMsgErr := probe(head, hIssue)
	if hRoleAns.status != http.StatusNotFound {
		t.Fatalf("H slot-d/read GET /v1/roles status=%d, want 404", hRoleAns.status)
	}
	var parsed struct {
		Error  string `json:"error"`
		Holder string `json:"holder"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(hRoleAns.body, &parsed); err != nil {
		t.Fatalf("decode H slot-d/read body: %v", err)
	}
	if parsed.Holder != holderID {
		t.Errorf("H slot-d/read: typed RoleRefusal.Holder must stay as stored")
	}
	if !strings.Contains(parsed.Error, r4NativeLoneCRWords) {
		t.Errorf("H slot-d/read: native RoleRefusal.Error did not replace lone-CR holder with LoneCRWords")
	}
	if strings.Contains(parsed.Error, leftTok) || strings.Contains(parsed.Error, rightTok) {
		t.Errorf("H slot-d/read: native RoleRefusal.Error leaked holder token")
	}
	if hResolveErr != "" && (!strings.Contains(hResolveErr, r4NativeLoneCRWords) || strings.Contains(hResolveErr, leftTok) || strings.Contains(hResolveErr, rightTok)) {
		t.Errorf("H slot-d/read: comment_deliveries.resolve_error did not carry protected holder text")
	}
	if hMsgErr != "" && (!strings.Contains(hMsgErr, r4NativeLoneCRWords) || strings.Contains(hMsgErr, leftTok) || strings.Contains(hMsgErr, rightTok)) {
		t.Errorf("H slot-d/read: message_deliveries.error did not carry protected holder text")
	}
	if base != nil {
		var bParsed struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(bRoleAns.body, &bParsed)
		wantErr := strings.ReplaceAll(bParsed.Error, holderID, r4NativeLoneCRWords)
		if parsed.Error != wantErr {
			t.Errorf("H slot-d/read: native RoleRefusal.Error differs from B with only holder replaced by LoneCRWords")
		}
	}
}

func r4NativeCaseSlotDPublish(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}
	dispatchBearer := r4NativeDispatchBearer(t, h.Rig)

	const (
		leftTok  = "SLOTDPUBAA"
		rightTok = "SLOTDPUBBB"
		holderID = leftTok + "\r" + rightTok
		roleName = "r4-slotd-pub-role"
	)

	probe := func(s *identifierRoleStack) (keepFalseDispatch, keepFalseEnvoy httpAnswer) {
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		keepFalse := false
		// Record the empirical native-capture finding: source:"dispatch" with keep:false
		// (and no dispatch_post / keep_for) is refused 400 first at cmd/listener/api.go:1769.
		keepFalseDispatch = r4NativeListenerCall(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/publish"), dispatchBearer, map[string]any{
			"source":  "dispatch",
			"topic":   "notifications.role." + roleName,
			"message": "slot D publish keep:false dispatch",
			"keep":    &keepFalse,
		})
		// source:"envoy" with keep:false passes source validation and reaches refuseRoleHolder -> roleHolderRefusal.
		keepFalseEnvoy = r4NativeListenerCall(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/publish"), idRefListenerAPIToken, map[string]any{
			"source":  "envoy",
			"topic":   "notifications.role." + roleName,
			"message": "slot D publish keep:false envoy",
			"keep":    &keepFalse,
		})
		return keepFalseDispatch, keepFalseEnvoy
	}

	var bEnvoy httpAnswer
	if warn != nil {
		wDisp, wEnv := probe(warn)
		t.Logf("W slot-d/publish: keep:false source:dispatch status=%d; source:envoy status=%d", wDisp.status, wEnv.status)
	}
	if base != nil {
		var bDisp httpAnswer
		bDisp, bEnvoy = probe(base)
		t.Logf("B slot-d/publish: keep:false source:dispatch status=%d; source:envoy status=%d", bDisp.status, bEnvoy.status)
	}

	hDisp, hEnvoy := probe(head)
	if hDisp.status != http.StatusBadRequest {
		t.Errorf("H slot-d/publish: expected source:dispatch keep:false to refuse 400 first (cmd/listener/api.go:1769), got %d", hDisp.status)
	}
	if hEnvoy.status != http.StatusNotFound {
		t.Fatalf("H slot-d/publish source:envoy status=%d, want 404", hEnvoy.status)
	}
	var parsed struct {
		Error  string `json:"error"`
		Holder string `json:"holder"`
	}
	if err := json.Unmarshal(hEnvoy.body, &parsed); err != nil {
		t.Fatalf("decode H slot-d/publish body: %v", err)
	}
	if parsed.Holder != holderID {
		t.Errorf("H slot-d/publish: typed RoleRefusal.Holder must stay as stored")
	}
	if !strings.Contains(parsed.Error, r4NativeLoneCRWords) || strings.Contains(parsed.Error, leftTok) || strings.Contains(parsed.Error, rightTok) {
		t.Errorf("H slot-d/publish: native RoleRefusal.Error did not protect lone-CR holder with LoneCRWords")
	}
	if base != nil {
		var bParsed struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(bEnvoy.body, &bParsed)
		if parsed.Error != strings.ReplaceAll(bParsed.Error, holderID, r4NativeLoneCRWords) {
			t.Errorf("H slot-d/publish: RoleRefusal.Error differs from B with only holder replaced")
		}
	}
}

func r4NativeCaseSlotDSend(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}
	dispatchBearer := r4NativeDispatchBearer(t, h.Rig)

	const (
		leftTok  = "SLOTDSNDAA"
		rightTok = "SLOTDSNDBB"
		holderID = leftTok + "\r" + rightTok
		roleName = "r4-slotd-send-role"
	)

	probe := func(s *identifierRoleStack) httpAnswer {
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		return r4NativeListenerCall(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/send"), dispatchBearer, map[string]any{
			"source":         "dispatch",
			"target_session": "r4-slotd-gone-target",
			"role":           roleName,
			"message":        "slot D role-marked send",
		})
	}

	var bAns httpAnswer
	if warn != nil {
		wAns := probe(warn)
		if wAns.status != http.StatusNotFound {
			t.Fatalf("W slot-d/send status=%d, want 404", wAns.status)
		}
	}
	if base != nil {
		bAns = probe(base)
		if bAns.status != http.StatusNotFound {
			t.Fatalf("B slot-d/send status=%d, want 404", bAns.status)
		}
	}
	hAns := probe(head)
	if hAns.status != http.StatusNotFound {
		t.Fatalf("H slot-d/send status=%d, want 404", hAns.status)
	}
	var parsed struct {
		Code   string `json:"code"`
		Error  string `json:"error"`
		Holder string `json:"holder"`
	}
	if err := json.Unmarshal(hAns.body, &parsed); err != nil {
		t.Fatalf("decode H slot-d/send body: %v", err)
	}
	if parsed.Holder != holderID {
		t.Errorf("H slot-d/send: typed RoleRefusal.Holder must stay as stored")
	}
	if !strings.Contains(parsed.Error, r4NativeLoneCRWords) || strings.Contains(parsed.Error, leftTok) || strings.Contains(parsed.Error, rightTok) {
		t.Errorf("H slot-d/send: native role-marked send refusal did not protect lone-CR holder with LoneCRWords")
	}
	if base != nil {
		var bParsed struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(bAns.body, &bParsed)
		if parsed.Error != strings.ReplaceAll(bParsed.Error, holderID, r4NativeLoneCRWords) {
			t.Errorf("H slot-d/send: native error differs from B with only holder replaced")
		}
	}
}

func r4NativeCaseTargetReadRegistry(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok = "TRREGAA"
		rightTk = "TRREGBB"
		badID   = leftTok + "\r" + rightTk
	)

	probe := func(role string, input identifierRoleInput) (httpAnswer, string) {
		_, directNATS := testnats.Start(t)
		bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
		bustest.ProvisionURL(t, directNATS, 1)
		proxy := testnats.StartProxy(t, directNATS)

		lst := startNativeListenerProcess(t, role+"-trreg", input.ListenerBin, proxy.URL(), h.Rig.issuerURL)
		defer func() {
			lst.Terminate(t)
			lst.WaitExit(t, "stop target-read/registry listener "+role)
		}()

		// Cut listener's NATS connection before Refresh starts so Refresh waits on reconnect past its bound before key validation runs.
		proxy.Cut()
		defer proxy.Restore()

		client := &http.Client{Timeout: 15 * time.Second}
		ans := r4NativeListenerCall(t, client, http.MethodGet, lst.url("/v1/registry/"+url.PathEscape(badID)+"?include=unresponsive"), idRefListenerAPIToken, nil)
		return ans, lst.Output.String()
	}

	if h.Inputs.Mode == idRefModeComplete {
		bAns, _ := probe("B", h.Inputs.Base)
		if bAns.status != http.StatusServiceUnavailable {
			t.Logf("B target-read/registry status=%d (want 503)", bAns.status)
		}
	}

	hAns, hLogs := probe("H", h.Inputs.Head)
	if hAns.status != http.StatusServiceUnavailable {
		t.Fatalf("H target-read/registry status=%d, want 503", hAns.status)
	}
	_, hErr := r4NativeJSONErrorField(t, hAns.body)
	if !strings.Contains(hErr, r4NativeLoneCRWords) {
		t.Errorf("H target-read/registry: Refresh timeout diagnostic did not replace lone-CR session ID with LoneCRWords")
	}
	r4NativeAssertNoLeakOnH(t, "r4/target-read/registry", hAns.body, hAns.header, strings.Split(hLogs, "\n"),
		[]identifierSideTokenPair{{FieldID: "session_id", Left: leftTok, Right: rightTk}}, nil)
}

func r4NativeCaseTargetReadMovedRoleSend(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok  = "TRMVDAA"
		rightTok = "TRMVDBB"
		holderID = leftTok + "\r" + rightTok
	)
	dispatchBearer := r4NativeDispatchBearer(t, h.Rig)

	probe := func(role string, input identifierRoleInput) (httpAnswer, string) {
		_, directNATS := testnats.Start(t)
		bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
		bustest.ProvisionURL(t, directNATS, 1)

		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d06",
			Input:           input,
			Rig:             h.Rig,
			NATSURL:         directNATS,
			SkipSeedProject: true,
		})
		defer eph.stop(t)

		natsProxy := eph.Stack.Probes.ListenerNATS
		if natsProxy == nil {
			t.Fatalf("%s ephemeral stack missing Probes.ListenerNATS", role)
		}
		lst := eph.Stack.Listener
		client := &http.Client{Timeout: 15 * time.Second}

		var lastAns httpAnswer
		var lastFired bool
		for attempt := range 10 {
			roleName := fmt.Sprintf("r4-d06-moved-role-%d", attempt)
			natsProxy.Restore()
			if attempt > 0 {
				r4NativeWaitUntil(t, 10*time.Second, role+" listener NATS reconnected before retry", func() bool {
					ans := r4NativeListenerCall(t, client, http.MethodGet, lst.url("/v1/roles/"+roleName), idRefListenerAPIToken, nil)
					return ans.status == http.StatusNotFound || ans.status == http.StatusOK
				})
			}
			// Include an unknown JSON field preserved by DecodeKeeping so the listener's readLoop
			// observes the TCP EOF from the armed cut before RefreshFromLeader checks conn status.
			r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
				"holder_session_id":   holderID,
				"claimed_at":          time.Now().UnixMilli(),
				"previous_session_id": "",
				"pad":                 strings.Repeat("p", 64*1024),
			})

			wantKey := "$KV.envoy_roles." + roleName
			matchRoleClaimRead := func(subject string, payload []byte) bool {
				if subject == "$JS.API.DIRECT.GET.KV_envoy_roles."+wantKey {
					return true
				}
				if subject == "$JS.API.STREAM.MSG.GET.KV_envoy_roles" {
					var req struct {
						LastBySubj string `json:"last_by_subj"`
					}
					return json.Unmarshal(payload, &req) == nil && req.LastBySubj == wantKey
				}
				return false
			}
			// Cut after the two role-claim reads complete so RefreshFromLeader starts on a reconnecting connection.
			fired := natsProxy.ArmCutAfter(matchRoleClaimRead, 2)
			lastAns = r4NativeListenerCall(t, client, http.MethodPost, lst.url("/v1/messages/send"), dispatchBearer, map[string]any{
				"source":         "dispatch",
				"target_session": fmt.Sprintf("r4-d06-old-target-%d", attempt),
				"role":           roleName,
				"message":        fmt.Sprintf("moved role send attempt %d", attempt),
			})
			select {
			case <-fired:
				lastFired = true
				if lastAns.status == http.StatusServiceUnavailable {
					return lastAns, lst.Output.String()
				}
			default:
				lastFired = false
			}
		}
		t.Fatalf("%s target-read/moved-role-send did not hit 503 after armed two-claim cut (fired=%v last status=%d replied=%d body_sha=%s)",
			role, lastFired, lastAns.status, len(natsProxy.RepliedSubjects()), sha256HexString(string(lastAns.body))[:12])
		return lastAns, lst.Output.String()
	}

	var bErr string
	if h.Inputs.Mode == idRefModeComplete {
		bAns, _ := probe("B", h.Inputs.Base)
		_, bErr = r4NativeJSONErrorField(t, bAns.body)
		t.Logf("B target-read/moved-role-send status=%d", bAns.status)
	}

	hAns, hLogs := probe("H", h.Inputs.Head)
	if hAns.status != http.StatusServiceUnavailable {
		t.Fatalf("H target-read/moved-role-send status=%d, want 503", hAns.status)
	}
	_, hErr := r4NativeJSONErrorField(t, hAns.body)
	if !strings.Contains(hErr, r4NativeLoneCRWords) {
		t.Errorf("H target-read/moved-role-send: RefreshFromLeader diagnostic did not replace lone-CR holder with LoneCRWords")
	}
	if bErr != "" && strings.ReplaceAll(bErr, holderID, r4NativeLoneCRWords) != hErr {
		t.Errorf("H target-read/moved-role-send: error differs from B with only holder replaced")
	}
	r4NativeAssertNoLeakOnH(t, "r4/target-read/moved-role-send", hAns.body, hAns.header, strings.Split(hLogs, "\n"),
		[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}}, nil)
}

func r4NativeCaseTargetReadNonleaderInterest(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok = "TRNLIAA"
		rightTk = "TRNLIBB"
		badID   = leftTok + "\r" + rightTk
	)

	probe := func(role string, input identifierRoleInput) {
		_, directNATS := testnats.Start(t)
		bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
		bustest.ProvisionURL(t, directNATS, 1)
		lstProxy := testnats.StartProxy(t, directNATS)

		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d07",
			Input:           input,
			Rig:             h.Rig,
			NATSURL:         directNATS,
			ListenerNATSURL: lstProxy.URL(),
			DispatchNATSURL: directNATS,
		})
		defer eph.stop(t)

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D07 nonleader interest "+role)
		docID := r4NativeCreateProjectDoc(t, eph.Stack, "d07-doc.md", "# D07\n\nBody.\n")

		lstProxy.Cut()
		defer lstProxy.Restore()

		escID := url.PathEscape(badID)
		routes := []struct {
			name         string
			path         string
			expectV1Link bool
		}{
			{"v1-issue", "/api/v1/issues/" + issueKey + "/subscribers/" + escID, true},
			{"v2-issue", "/api/v2/issues/" + issueKey + "/subscribers/" + escID, false},
			{"v1-doc", "/api/v1/artifacts/" + docID + "/subscribers/" + escID, true},
			{"v2-doc", "/api/v2/artifacts/" + docID + "/subscribers/" + escID, false},
		}

		for _, rt := range routes {
			ans, _, logLines := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodDelete,
				Path:       rt.path,
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("d07-" + role + "-" + rt.name),
			})
			if ans.status != http.StatusServiceUnavailable {
				t.Errorf("%s %s: status=%d, want 503 ENVOY_UNAVAILABLE", role, rt.name, ans.status)
				continue
			}
			if role == "H" {
				code, errMsg := r4NativeJSONErrorField(t, ans.body)
				if code != "ENVOY_UNAVAILABLE" {
					t.Errorf("H %s: code=%q, want ENVOY_UNAVAILABLE", rt.name, code)
				}
				if !strings.Contains(errMsg, r4NativeLoneCRWords) {
					t.Errorf("H %s: refusal error did not replace lone-CR session ID with LoneCRWords", rt.name)
				}
				if rt.expectV1Link {
					link := ans.header.Get("Link")
					if link == "" {
						t.Errorf("H %s: missing v1 successor Link header", rt.name)
					} else if strings.Contains(link, leftTok) || strings.Contains(link, rightTk) || strings.Contains(strings.ToUpper(link), "%0D") {
						t.Errorf("H %s: v1 successor Link leaked lone-CR identifier instead of unfilled template", rt.name)
					}
				}
				r4NativeAssertNoLeakOnH(t, "r4/target-read/nonleader-interest/"+rt.name, ans.body, ans.header, logLines,
					[]identifierSideTokenPair{{FieldID: "session_id", Left: leftTok, Right: rightTk}}, nil)
			}
		}
	}

	if h.Inputs.Mode == idRefModeComplete {
		probe("B", h.Inputs.Base)
	}
	probe("H", h.Inputs.Head)
}

func r4NativeCaseTargetReadHolderBucketOpen(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok  = "TRBKTAA"
		rightTok = "TRBKTBB"
		holderID = leftTok + "\r" + rightTok
		roleName = "r4-d09-bucket-open-role"
	)

	probe := func(role string, input identifierRoleInput) (publishErr string, logLines []string) {
		_, directNATS := testnats.Start(t)
		bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
		bustest.ProvisionURL(t, directNATS, 1)
		dispNATSProxy := testnats.StartProxy(t, directNATS)

		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d09",
			Input:           input,
			Rig:             h.Rig,
			NATSURL:         directNATS,
			ListenerNATSURL: directNATS,
			DispatchNATSURL: dispNATSProxy.URL(),
		})
		defer eph.stop(t)

		r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D09 holder bucket open "+role)
		routeBody, _ := json.Marshal(map[string]any{"route": "role:" + roleName})
		routeAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodPatch,
			Path:       "/api/v1/issues/" + issueKey,
			Body:       string(routeBody),
			Credential: credPersonCookie,
			UserAgent:  h.nextUserAgent("d09-route-" + role),
		})
		if routeAns.status != http.StatusOK {
			t.Fatalf("%s D09 set issue route status=%d", role, routeAns.status)
		}

		// Withhold the session bucket's STREAM.INFO open past Buckets.within's 2-second bound while other publishes still complete.
		held := dispNATSProxy.Withhold("$JS.API.STREAM.INFO.KV_envoy_sessions", "")
		defer held.Release()

		beforeLen := len(eph.Stack.Process.Output.String())
		cmtBody, _ := json.Marshal(map[string]any{"body": "D09 role route comment"})
		cmtAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodPost,
			Path:       "/api/v1/issues/" + issueKey + "/comments",
			Body:       string(cmtBody),
			Credential: credPersonCookie,
			UserAgent:  h.nextUserAgent("d09-cmt-" + role),
		})
		if cmtAns.status != http.StatusCreated {
			t.Fatalf("%s D09 create comment status=%d", role, cmtAns.status)
		}
		r4NativeWaitUntil(t, 12*time.Second, role+" events.publish_error recorded after Buckets.Holder timeout", func() bool {
			var pe *string
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT publish_error FROM events WHERE issue_key = $1 AND publish_error IS NOT NULL ORDER BY id DESC LIMIT 1`,
				issueKey).Scan(&pe)
			if err == nil && pe != nil && *pe != "" {
				publishErr = *pe
				return true
			}
			return false
		})

		out := eph.Stack.Process.Output.String()
		if beforeLen <= len(out) {
			logLines = strings.Split(out[beforeLen:], "\n")
		}
		return publishErr, logLines
	}

	var bErr string
	if h.Inputs.Mode == idRefModeComplete {
		bErr, _ = probe("B", h.Inputs.Base)
	}
	hErr, hLogs := probe("H", h.Inputs.Head)
	if !strings.Contains(hErr, r4NativeLoneCRWords) {
		t.Errorf("H target-read/holder-bucket-open: events.publish_error did not replace holder ID with LoneCRWords")
	}
	if strings.Contains(hErr, leftTok) || strings.Contains(hErr, rightTok) {
		t.Errorf("H target-read/holder-bucket-open: events.publish_error leaked holder side token")
	}
	if bErr != "" && strings.ReplaceAll(bErr, holderID, r4NativeLoneCRWords) != hErr {
		t.Errorf("H target-read/holder-bucket-open: events.publish_error differs from B with only holder replaced")
	}
	r4NativeAssertNoLeakOnH(t, "r4/target-read/holder-bucket-open", nil, nil, hLogs,
		[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}}, nil)
}
