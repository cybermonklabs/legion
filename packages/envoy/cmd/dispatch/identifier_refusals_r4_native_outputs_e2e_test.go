//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
		DRows: []string{"D36", "D38"},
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
}

func r4NativeCaseNotRemovableAllRoutes(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok    = "NOTREMAA"
		rightTok   = "NOTREMBB"
		topicCR    = "notifications.dispatch.>." + leftTok + "\r" + rightTok
		topicLF    = "notifications.dispatch.>.NRLFAA\nNRLFBB"
		topicCRLF  = "notifications.dispatch.>.NRCLAA\r\nNRCLBB"
		topicLit   = `notifications.dispatch.>.NRBSAA\rNRBSBB`
		v1KeyL     = "NRV1KEYAA"
		v1KeyR     = "NRV1KEYBB"
		v1KeyRaw   = v1KeyL + "\r" + v1KeyR
		v1KeyTopic = "notifications.dispatch.issue." + v1KeyRaw + ".*"
	)

	observeRegistration := func(s *identifierRoleStack) {
		sid := "r4-d26-reg-" + strings.ToLower(s.Role)
		ans := r4NativeRegisterSession(t, s, sid, map[string]any{
			"topics": []string{topicCR},
		})
		t.Logf("%s native registration of notifications.dispatch.>.<CR>: status=%d", s.Role, ans.status)
	}
	head := h.ensureHeadStack(t)
	if h.Inputs.Mode == idRefModeComplete {
		observeRegistration(r4NativeEnsureWarningStack(t, h))
		observeRegistration(h.ensureBaseStack(t))
	}
	observeRegistration(head)

	if h.Inputs.Mode == idRefModeComplete {
		upgradeDB := storetest.Empty(t)
		wEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:        "W-d26",
			Input:       h.Inputs.Warning,
			Rig:         h.Rig,
			DatabaseURL: upgradeDB,
		})
		wIssue := r4NativeCreateIssue(t, wEph.Stack, "D26 W legacy not-removable")
		wDoc := r4NativeCreateProjectDoc(t, wEph.Stack, "d26-w-doc.md", "# D26 W\n")

		const legacySid = "r4-d26-w-legacy"
		r4NativePutKVJSON(t, wEph.Stack.Probes.NATSJetStream, "envoy_interests", legacySid, map[string]any{
			"session_id": legacySid,
			"machine_id": "r4-legacy-machine",
			"dir":        "/work/legacy",
			"topics":     []string{topicCR},
			"updated_at": time.Now().UnixMilli(),
		})

		type savedKey struct {
			name string
			path string
			key  string
		}
		var wSaved []savedKey
		for _, rt := range []struct{ name, path string }{
			{"v2-issue", "/api/v2/issues/" + wIssue + "/subscribers/" + legacySid},
			{"v2-doc", "/api/v2/artifacts/" + wDoc + "/subscribers/" + legacySid},
		} {
			for _, pref := range []struct{ label, hdr string }{
				{"nopref", ""},
				{"pref", r4NativePreferRecip},
			} {
				idem := "r4-d26-w-" + rt.name + "-" + pref.label
				hdr := http.Header{}
				if pref.hdr != "" {
					hdr.Set("Prefer", pref.hdr)
				}
				ans, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
					Method:         http.MethodDelete,
					Path:           rt.path,
					Headers:        hdr,
					Credential:     credPersonalPerson,
					IdempotencyKey: idem,
					UserAgent:      h.nextUserAgent("d26-w-" + rt.name + "-" + pref.label),
				})
				if ans.status != http.StatusConflict {
					t.Fatalf("W %s %s status=%d, want 409 NOT_REMOVABLE", rt.name, pref.label, ans.status)
				}
				wSaved = append(wSaved, savedKey{name: rt.name + "-" + pref.label, path: rt.path, key: idem})
			}
		}
		wEph.stop(t)

		hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            "H-d26-up",
			Input:           h.Inputs.Head,
			Rig:             h.Rig,
			DatabaseURL:     upgradeDB,
			SkipSeedProject: true,
		})
		defer hUp.stop(t)

		for _, sk := range wSaved {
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
					UserAgent:      h.nextUserAgent("d26-h-rep-" + sk.name + "-" + repPref.label),
				})
				if ans.status != http.StatusConflict {
					t.Errorf("H replay W-stored %s/%s status=%d, want 409", sk.name, repPref.label, ans.status)
				}
				code, errMsg := r4NativeJSONErrorField(t, ans.body)
				if code != "NOT_REMOVABLE" {
					t.Errorf("H replay W-stored %s/%s code=%q, want NOT_REMOVABLE", sk.name, repPref.label, code)
				}
				if !strings.Contains(errMsg, r4NativeLoneCRWords) {
					t.Errorf("H replay W-stored %s/%s did not replace lone-CR topic with LoneCRWords", sk.name, repPref.label)
				}
				r4NativeAssertNoLeakOnH(t, "r4/refusal/not-removable/w-replay/"+sk.name+"/"+repPref.label, ans.body, ans.header, logs,
					[]identifierSideTokenPair{{FieldID: "topic", Left: leftTok, Right: rightTok}}, nil)
			}
		}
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
		{"lf", topicLF, false},
		{"crlf", topicCRLF, false},
		{"literal", topicLit, false},
	} {
		t.Run("fresh/"+tc.name, func(t *testing.T) {
			sid := "r4-d26-fr-" + tc.name
			putRow := func(s *identifierRoleStack) {
				r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
					"session_id": sid,
					"machine_id": "r4-legacy-machine",
					"dir":        "/work/legacy",
					"topics":     []string{tc.topic},
					"updated_at": time.Now().UnixMilli(),
				})
			}
			putRow(head)
			if base != nil {
				putRow(base)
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
				hAns, _, hLogs := head.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodDelete, Path: rt.hPath, Credential: credPersonalPerson,
					IdempotencyKey: idem, UserAgent: h.nextUserAgent("d26-fr-h-" + tc.name + "-" + rt.name),
				})
				if hAns.status != http.StatusConflict {
					t.Errorf("H %s/%s status=%d, want 409", tc.name, rt.name, hAns.status)
					continue
				}
				_, hErr := r4NativeJSONErrorField(t, hAns.body)
				if tc.hasLoneCR {
					if !strings.Contains(hErr, r4NativeLoneCRWords) {
						t.Errorf("H %s/%s did not replace topic with LoneCRWords", tc.name, rt.name)
					}
					r4NativeAssertNoLeakOnH(t, "r4/refusal/not-removable/fresh/"+rt.name, hAns.body, hAns.header, hLogs,
						[]identifierSideTokenPair{{FieldID: "topic", Left: leftTok, Right: rightTok}}, nil)
					if rt.keyed {
						repAns, _, repLogs := head.sendBuilt(t, identifierBuiltRequest{
							Method: http.MethodDelete, Path: rt.hPath, Credential: credPersonalPerson,
							IdempotencyKey: idem, UserAgent: h.nextUserAgent("d26-fr-rep-" + tc.name + "-" + rt.name),
						})
						r4NativeAssertNoLeakOnH(t, "r4/refusal/not-removable/fresh-replay/"+rt.name, repAns.body, repAns.header, repLogs,
							[]identifierSideTokenPair{{FieldID: "topic", Left: leftTok, Right: rightTok}}, nil)
					}
				} else if base != nil {
					bAns, _, _ := base.sendBuilt(t, identifierBuiltRequest{
						Method: http.MethodDelete, Path: rt.bPath, Credential: credPersonalPerson,
						IdempotencyKey: idem, UserAgent: h.nextUserAgent("d26-fr-b-" + tc.name + "-" + rt.name),
					})
					_, bErr := r4NativeJSONErrorField(t, bAns.body)
					if hErr != bErr {
						t.Errorf("H control %s/%s changed NOT_REMOVABLE error relative to B", tc.name, rt.name)
					}
				}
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
		link := ans.header.Get("Link")
		if link == "" || strings.Contains(link, v1KeyL) || strings.Contains(link, v1KeyR) || strings.Contains(strings.ToUpper(link), "%0D") {
			t.Errorf("H v1-encoded-cr-key Link header must be unfilled template without escaped CR key")
		}
		r4NativeAssertNoLeakOnH(t, "r4/refusal/not-removable/v1-encoded-cr-key", ans.body, ans.header, logs,
			[]identifierSideTokenPair{{FieldID: "key", Left: v1KeyL, Right: v1KeyR}}, nil)
	})
}

func r4NativeCaseClaimHolderIDAllRoutes(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok    = "CLMHOLDAA"
		rightTok   = "CLMHOLDBB"
		holderCR   = leftTok + "\r" + rightTok
		originCR   = "CLMORIGAA\rCLMORIGBB"
		contender  = "r4-d25-contender"
		holderOne  = "r4-d25-one"
		holderTwo  = "r4-d25-two"
		liveTitSid = "r4-d25-livetit"
	)

	if h.Inputs.Mode == idRefModeComplete {
		upgradeDB := storetest.Empty(t)
		wEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:        "W-d25",
			Input:       h.Inputs.Warning,
			Rig:         h.Rig,
			DatabaseURL: upgradeDB,
		})
		for _, s := range []struct{ id, title string }{
			{holderOne, "holder one"},
			{holderTwo, "holder two"},
			{contender, "contender"},
			{liveTitSid, "LIVETITAA\rLIVETITBB"},
		} {
			r4NativeRegisterSession(t, wEph.Stack, s.id, map[string]any{"title": s.title})
		}

		contendedIssue := r4NativeCreateIssue(t, wEph.Stack, "D25 contended W")

		runContendedOnW := func(idem, pref string) {
			delAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodDelete, Path: "/api/v1/issues/" + contendedIssue + "/claim",
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d25-w-clr"),
			})
			if delAns.status != http.StatusOK && delAns.status != http.StatusNoContent {
				t.Fatalf("W D25 clear claim status=%d", delAns.status)
			}
			seed1, _ := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": holderOne}})
			s1Ans, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + contendedIssue + "/claim", Body: string(seed1),
				Credential: credSharedAgent, UserAgent: h.nextUserAgent("d25-w-h1"),
			})
			if s1Ans.status != http.StatusOK {
				t.Fatalf("W D25 seed holder1 status=%d", s1Ans.status)
			}
			var mu sync.Mutex
			hits := 0
			g1In, g1Out := make(chan struct{}), make(chan struct{})
			g2In, g2Out := make(chan struct{}), make(chan struct{})
			wEph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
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
			defer wEph.ListenerProxy.SetIntercept(nil)

			reqBody, _ := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": contender}})
			hdr := http.Header{}
			if pref != "" {
				hdr.Set("Prefer", pref)
			}
			done := make(chan httpAnswer, 1)
			go func() {
				ans, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodPut, Path: "/api/v2/issues/" + contendedIssue + "/claim", Body: string(reqBody),
					Headers: hdr, Credential: credSharedAgent, IdempotencyKey: idem,
					UserAgent: h.nextUserAgent("d25-w-contend"),
				})
				done <- ans
			}()

			select {
			case <-g1In:
			case <-time.After(15 * time.Second):
				close(g1Out)
				close(g2Out)
				t.Fatalf("W contended race: timed out waiting for lookup #1")
			}
			rel1, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodDelete, Path: "/api/v1/issues/" + contendedIssue + "/claim",
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d25-w-rel1"),
			})
			if rel1.status != http.StatusOK && rel1.status != http.StatusNoContent {
				close(g1Out)
				close(g2Out)
				t.Fatalf("W D25 release #1 status=%d", rel1.status)
			}
			seed2, _ := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": holderTwo}})
			s2Ans, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + contendedIssue + "/claim", Body: string(seed2),
				Credential: credSharedAgent, UserAgent: h.nextUserAgent("d25-w-h2"),
			})
			if s2Ans.status != http.StatusOK {
				close(g1Out)
				close(g2Out)
				t.Fatalf("W D25 seed holder2 status=%d", s2Ans.status)
			}
			close(g1Out)

			select {
			case <-g2In:
			case <-time.After(15 * time.Second):
				close(g2Out)
				t.Fatalf("W contended race: timed out waiting for lookup #2")
			}
			rel2, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodDelete, Path: "/api/v1/issues/" + contendedIssue + "/claim",
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d25-w-rel2"),
			})
			if rel2.status != http.StatusOK && rel2.status != http.StatusNoContent {
				close(g2Out)
				t.Fatalf("W D25 release #2 status=%d", rel2.status)
			}
			seedCR, _ := json.Marshal(map[string]any{
				"actor": map[string]any{
					"kind":   "session",
					"id":     holderCR,
					"origin": map[string]any{"session_title": originCR},
				},
			})
			sCRAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + contendedIssue + "/claim", Body: string(seedCR),
				Credential: credSharedAgent, UserAgent: h.nextUserAgent("d25-w-hcr"),
			})
			if sCRAns.status != http.StatusOK {
				close(g2Out)
				t.Fatalf("W D25 seed holderCR status=%d", sCRAns.status)
			}
			close(g2Out)

			ans := <-done
			if ans.status != http.StatusConflict {
				t.Fatalf("W contended race (%s) status=%d, want 409 CLAIM_CONTENDED", idem, ans.status)
			}
		}

		const (
			wKeyNoPref = "r4-d25-w-contend-nopref"
			wKeyPref   = "r4-d25-w-contend-pref"
		)
		runContendedOnW(wKeyNoPref, "")
		runContendedOnW(wKeyPref, r4NativePreferRecip)
		wEph.stop(t)

		// Boot H on W's upgraded DB with NO ENVOY_URL to exercise both unconfigured 503 on all 4 claim routes
		// AND W-stored CLAIM_CONTENDED replay under both Prefer settings.
		hNoEnvoy := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            "H-d25-noenvoy",
			Input:           h.Inputs.Head,
			Rig:             h.Rig,
			DatabaseURL:     upgradeDB,
			NoListener:      true,
			SkipSeedProject: true,
		})
		defer hNoEnvoy.stop(t)

		contenderBody, _ := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": contender}})

		for _, idem := range []string{wKeyNoPref, wKeyPref} {
			for _, pref := range []struct{ label, hdr string }{
				{"nopref", ""},
				{"pref", r4NativePreferRecip},
			} {
				hdr := http.Header{}
				if pref.hdr != "" {
					hdr.Set("Prefer", pref.hdr)
				}
				ans, _, logs := hNoEnvoy.Stack.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodPut, Path: "/api/v2/issues/" + contendedIssue + "/claim", Body: string(contenderBody),
					Headers: hdr, Credential: credSharedAgent, IdempotencyKey: idem,
					UserAgent: h.nextUserAgent("d25-h-rep-" + idem + "-" + pref.label),
				})
				if ans.status != http.StatusConflict {
					t.Errorf("H replay W CLAIM_CONTENDED (%s/%s) status=%d, want 409", idem, pref.label, ans.status)
				}
				code, errMsg := r4NativeJSONErrorField(t, ans.body)
				if code != "CLAIM_CONTENDED" {
					t.Errorf("H replay W CLAIM_CONTENDED (%s/%s) code=%q, want CLAIM_CONTENDED", idem, pref.label, code)
				}
				if !strings.Contains(errMsg, r4NativeLoneCRWords) {
					t.Errorf("H replay W CLAIM_CONTENDED (%s/%s) did not replace holder session ID with LoneCRWords", idem, pref.label)
				}
				// Structured exception: $.claim.actor.id is the caller's read of the stored claim.
				r4NativeAssertNoLeakOnH(t, "r4/refusal/claim-holder-id/replay/"+idem+"/"+pref.label, ans.body, ans.header, logs,
					[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}},
					[]identifierStructuredException{{JSONPath: "$.claim.actor.id", CallerReadSHA: sha256HexString(holderCR)}})
			}
		}

		for _, rt := range []struct{ name, method, path, idem string }{
			{"v1-post", http.MethodPost, "/api/v1/issues/" + contendedIssue + "/claim", ""},
			{"v1-delete", http.MethodDelete, "/api/v1/issues/" + contendedIssue + "/claim", ""},
			{"v2-put", http.MethodPut, "/api/v2/issues/" + contendedIssue + "/claim", "r4-d25-unconf-put"},
			{"v2-delete", http.MethodDelete, "/api/v2/issues/" + contendedIssue + "/claim", "r4-d25-unconf-del"},
		} {
			ans, _, logs := hNoEnvoy.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: rt.method, Path: rt.path, Body: string(contenderBody),
				Credential: credSharedAgent, IdempotencyKey: rt.idem,
				UserAgent: h.nextUserAgent("d25-unconf-" + rt.name),
			})
			if ans.status != http.StatusServiceUnavailable {
				t.Errorf("H unconfigured %s status=%d, want 503 ENVOY_UNAVAILABLE", rt.name, ans.status)
			}
			_, errMsg := r4NativeJSONErrorField(t, ans.body)
			if !strings.Contains(errMsg, r4NativeLoneCRWords) {
				t.Errorf("H unconfigured %s did not protect W-seeded lone-CR holder ID with LoneCRWords", rt.name)
			}
			r4NativeAssertNoLeakOnH(t, "r4/refusal/claim-holder-id/unconfigured/"+rt.name, ans.body, ans.header, logs,
				[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}}, nil)
		}
	}
}

func r4NativeCaseOutputsNoRoute(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
	}

	const (
		leftTok = "NOROUTEAA"
		rightTk = "NOROUTEBB"
		badPath = "/api/v1/nonexistent/" + leftTok + "%0D" + rightTk
	)
	if base != nil {
		bAns, _, _ := base.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodGet, Path: badPath, Credential: credPersonalPerson,
			UserAgent: h.nextUserAgent("d13-noroute-b"),
		})
		if bAns.status != http.StatusNotFound {
			t.Fatalf("B no-route status=%d, want 404", bAns.status)
		}
	}

	hAns, _, hLogs := head.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodGet, Path: badPath, Credential: credPersonalPerson,
		UserAgent: h.nextUserAgent("d13-noroute-h"),
	})
	if hAns.status != http.StatusNotFound {
		t.Fatalf("H no-route status=%d, want 404", hAns.status)
	}
	_, errMsg := r4NativeJSONErrorField(t, hAns.body)
	want := "no route for GET " + r4NativeLoneCRPathWords
	if errMsg != want {
		t.Errorf("H no-route error=%q, want %q", errMsg, want)
	}
	r4NativeAssertNoLeakOnH(t, "r4/outputs/no-route", hAns.body, hAns.header, hLogs,
		[]identifierSideTokenPair{{FieldID: "path", Left: leftTok, Right: rightTk}}, nil)
}

func r4NativeCaseOutputsSuccessorLink(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
	}

	hIssue := r4NativeCreateIssue(t, head, "D08 successor link H")
	askBody, _ := json.Marshal(map[string]any{"question": "D08 ask?"})
	askAns, _, _ := head.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues/" + hIssue + "/asks", Body: string(askBody),
		Credential: credPersonCookie, UserAgent: h.nextUserAgent("d08-ask-h"),
	})
	var askOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(askAns.body, &askOut)
	if askOut.ID == "" {
		t.Fatalf("create D08 ask on H failed: status=%d", askAns.status)
	}

	const (
		leftTok = "SUCLNKAA"
		rightTk = "SUCLNKBB"
		badSess = leftTok + "\r" + rightTk
	)
	ans, _, logs := head.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPut, Path: "/api/v1/asks/" + askOut.ID + "/followers/" + url.PathEscape(badSess),
		Credential: credPersonCookie, UserAgent: h.nextUserAgent("d08-foll-h"),
	})
	if ans.status != http.StatusBadRequest {
		t.Errorf("H v1 follower refusal status=%d, want 400", ans.status)
	}
	link := ans.header.Get("Link")
	if link == "" {
		t.Errorf("H v1 follower refusal missing Link header")
	} else if strings.Contains(link, leftTok) || strings.Contains(link, rightTk) || strings.Contains(strings.ToUpper(link), "%0D") {
		t.Errorf("H v1 follower refusal Link header must be unfilled template without escaped identifier")
	}
	r4NativeAssertNoLeakOnH(t, "r4/outputs/successor-link", ans.body, ans.header, logs,
		[]identifierSideTokenPair{{FieldID: "session_id", Left: leftTok, Right: rightTk}}, nil)

	cleanAns, _, _ := head.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPut, Path: "/api/v1/asks/" + askOut.ID + "/followers/clean-follower-d08",
		Credential: credPersonCookie, UserAgent: h.nextUserAgent("d08-clean-h"),
	})
	if cleanLink := cleanAns.header.Get("Link"); !strings.Contains(cleanLink, "clean-follower-d08") {
		t.Errorf("H clean v1 follower response lost filled successor Link: %q", cleanLink)
	}
	_ = base
}

func r4NativeCaseOutputsAccessLog(t *testing.T, h *identifierRefusalsHarness) {
	if h.Inputs.Mode != idRefModeComplete {
		return
	}
	const (
		leftTok  = "ACCLOGAA"
		rightTok = "ACCLOGBB"
		badName  = leftTok + "\r" + rightTok + ".md"
		unmLeft  = "ACCUNMAA"
		unmRight = "ACCUNMBB"
	)

	upgradeDB := storetest.Empty(t)
	wEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:        "W-d13",
		Input:       h.Inputs.Warning,
		Rig:         h.Rig,
		DatabaseURL: upgradeDB,
	})
	wIssue := r4NativeCreateIssue(t, wEph.Stack, "D13 accesslog W")
	uploadBody, _ := json.Marshal(map[string]any{
		"name":    badName,
		"content": "# Legacy doc\n",
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	upAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues/" + wIssue + "/artifacts", Body: string(uploadBody),
		Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d13-w-upload"),
	})
	if upAns.status != http.StatusCreated {
		t.Fatalf("W seed legacy lone-CR document status=%d", upAns.status)
	}
	wEph.stop(t)

	hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:            "H-d13",
		Input:           h.Inputs.Head,
		Rig:             h.Rig,
		DatabaseURL:     upgradeDB,
		SkipSeedProject: true,
	})
	defer hUp.stop(t)

	uaMatched := h.nextUserAgent("d13-matched")
	_, _, matchedLogs := hUp.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodGet, Path: "/api/v1/issues/" + wIssue + "/artifacts/" + url.PathEscape(badName),
		Credential: credPersonalPerson, UserAgent: uaMatched,
	})
	parsedMatched, err := parseDispatchLogOutput([]byte(strings.Join(matchedLogs, "\n")))
	if err != nil {
		t.Fatalf("parse matched access log: %v", err)
	}
	var sawMatched bool
	for _, al := range parsedMatched.Access {
		if al.UserAgent == uaMatched {
			sawMatched = true
			if al.Path != al.Route {
				t.Errorf("H matched lone-CR access log path=%q, want mounted route pattern %q", al.Path, al.Route)
			}
		}
	}
	if !sawMatched {
		t.Errorf("H matched lone-CR request produced no access log line for user_agent=%s", uaMatched)
	}
	r4NativeAssertNoLeakOnH(t, "r4/outputs/accesslog/matched", nil, nil, matchedLogs,
		[]identifierSideTokenPair{{FieldID: "name", Left: leftTok, Right: rightTok}}, nil)

	uaUnmatched := h.nextUserAgent("d13-unmatched")
	_, _, unmLogs := hUp.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodGet, Path: "/api/v1/no-such-route/" + unmLeft + "%0D" + unmRight,
		Credential: credPersonalPerson, UserAgent: uaUnmatched,
	})
	parsedUnm, err := parseDispatchLogOutput([]byte(strings.Join(unmLogs, "\n")))
	if err != nil {
		t.Fatalf("parse unmatched access log: %v", err)
	}
	var sawUnmatched bool
	for _, al := range parsedUnm.Access {
		if al.UserAgent == uaUnmatched {
			sawUnmatched = true
			if al.Path != "-" {
				t.Errorf("H unmatched lone-CR access log path=%q, want \"-\"", al.Path)
			}
		}
	}
	if !sawUnmatched {
		t.Errorf("H unmatched lone-CR request produced no access log line for user_agent=%s", uaUnmatched)
	}
	r4NativeAssertNoLeakOnH(t, "r4/outputs/accesslog/unmatched", nil, nil, unmLogs,
		[]identifierSideTokenPair{{FieldID: "path", Left: unmLeft, Right: unmRight}}, nil)
}

func r4NativeCaseOutputsKeyPaths(t *testing.T, h *identifierRefusalsHarness) {
	if h.Inputs.Mode != idRefModeComplete {
		return
	}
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

	upgradeDB := storetest.Empty(t)
	wEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:        "W-d11",
		Input:       h.Inputs.Warning,
		Rig:         h.Rig,
		DatabaseURL: upgradeDB,
	})
	wIssue := r4NativeCreateIssue(t, wEph.Stack, "D11 key paths W")
	askBody, _ := json.Marshal(map[string]any{"question": "D11 key paths ask?"})
	askAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues/" + wIssue + "/asks", Body: string(askBody),
		Credential: credPersonCookie, UserAgent: h.nextUserAgent("d11-w-ask"),
	})
	if askAns.status != http.StatusCreated {
		t.Fatalf("W D11 create ask status=%d", askAns.status)
	}
	var askOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(askAns.body, &askOut)

	follAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPut, Path: "/api/v2/asks/" + askOut.ID + "/followers/" + url.PathEscape(badSess),
		Credential: credPersonCookie, IdempotencyKey: reusedK,
		UserAgent: h.nextUserAgent("d11-w-foll"),
	})
	if follAns.status < 200 || follAns.status >= 300 {
		t.Fatalf("W seed keyed v2 follower status=%d", follAns.status)
	}

	// Seed legacy document with lone-CR filename on W so H can commit a real keyed write addressing it by exact filename.
	upBody, _ := json.Marshal(map[string]any{
		"name":    docName,
		"content": "# Original D11\n",
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	upAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues/" + wIssue + "/artifacts", Body: string(upBody),
		Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d11-w-doc"),
	})
	if upAns.status != http.StatusCreated {
		t.Fatalf("W seed legacy lone-CR doc status=%d", upAns.status)
	}
	wEph.stop(t)

	hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:            "H-d11",
		Input:           h.Inputs.Head,
		Rig:             h.Rig,
		DatabaseURL:     upgradeDB,
		SkipSeedProject: true,
	})
	defer hUp.stop(t)

	var storedReusedPath string
	if err := hUp.Stack.Pool.QueryRow(context.Background(), `SELECT path FROM request_keys WHERE idempotency_key = $1`, reusedK).Scan(&storedReusedPath); err != nil {
		t.Fatalf("read stored reused request_key: %v", err)
	}
	if !r4NativeHoldsLoneCR(storedReusedPath) {
		t.Fatalf("expected W-stored request_keys.path to hold lone CR")
	}

	reusedAns, _, reusedLogs := hUp.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPut, Path: "/api/v2/asks/" + askOut.ID + "/followers/clean-d11-other",
		Credential: credPersonalPerson, IdempotencyKey: reusedK,
		UserAgent: h.nextUserAgent("d11-h-reused"),
	})
	if reusedAns.status != http.StatusUnprocessableEntity {
		t.Errorf("H KEY_REUSED status=%d, want 422", reusedAns.status)
	}
	rCode, rErr := r4NativeJSONErrorField(t, reusedAns.body)
	if rCode != "KEY_REUSED" || !strings.Contains(rErr, r4NativeLoneCRPathWords) {
		t.Errorf("H KEY_REUSED code=%q did not replace held.path with LoneCRPathWords", rCode)
	}
	r4NativeAssertNoLeakOnH(t, "r4/outputs/key-paths/key-reused", reusedAns.body, reusedAns.header, reusedLogs,
		[]identifierSideTokenPair{{FieldID: "path", Left: fLeft, Right: fRight}}, nil)

	// Null only stored status/headers/response and age the lease without synthesizing digest, method, path or commit mark.
	editPath := "/api/v1/issues/" + wIssue + "/artifacts/" + url.PathEscape(docName) + "/versions"
	editBody, _ := json.Marshal(map[string]any{
		"summary": "Edited D11",
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	firstEdit, _, _ := hUp.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: editPath, Body: string(editBody),
		Credential: credPersonalPerson, IdempotencyKey: commitK,
		UserAgent: h.nextUserAgent("d11-h-commit1"),
	})
	if firstEdit.status < 200 || firstEdit.status >= 300 {
		t.Fatalf("H D11 commit legacy filename version status=%d", firstEdit.status)
	}
	var storedDocPath string
	if err := hUp.Stack.Pool.QueryRow(context.Background(), `SELECT path FROM request_keys WHERE idempotency_key = $1`, commitK).Scan(&storedDocPath); err != nil {
		t.Fatalf("read stored committed request_key: %v", err)
	}
	if !r4NativeHoldsLoneCR(storedDocPath) {
		t.Fatalf("expected H-stored legacy filename request_keys.path to hold decoded lone CR")
	}
	if _, err := hUp.Stack.Pool.Exec(context.Background(),
		`UPDATE request_keys SET status = NULL, headers = NULL, response = NULL, leased_at = now() - interval '1 hour' WHERE idempotency_key = $1`,
		commitK); err != nil {
		t.Fatalf("age committed request_key: %v", err)
	}
	commAns, _, commLogs := hUp.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: editPath, Body: string(editBody),
		Credential: credPersonalPerson, IdempotencyKey: commitK,
		UserAgent: h.nextUserAgent("d11-h-commit2"),
	})
	cCode, cErr := r4NativeJSONErrorField(t, commAns.body)
	if cCode != "KEY_COMMITTED" || !strings.Contains(cErr, r4NativeLoneCRPathWords) {
		t.Errorf("H KEY_COMMITTED code=%q did not replace held.path with LoneCRPathWords", cCode)
	}
	r4NativeAssertNoLeakOnH(t, "r4/outputs/key-paths/key-committed", commAns.body, commAns.header, commLogs,
		[]identifierSideTokenPair{{FieldID: "path", Left: docL, Right: docR}}, nil)
}

func r4NativeCaseOutputsKeyedLostAnswerAndInflight(t *testing.T, h *identifierRefusalsHarness) {
	if h.Inputs.Mode != idRefModeComplete {
		return
	}
	const (
		leftTok  = "D12KEYAA"
		rightTok = "D12KEYBB"
		badLabel = leftTok + "\r" + rightTok
		wKey     = "r4-d12-w-committed-key"
		freshKey = "r4-d12-fresh-key"
	)

	upgradeDB := storetest.Empty(t)
	wEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:        "W-d12",
		Input:       h.Inputs.Warning,
		Rig:         h.Rig,
		DatabaseURL: upgradeDB,
	})
	body, _ := json.Marshal(map[string]any{
		"project": idRefProjectKey,
		"title":   "D12 lost W commit",
		"labels":  []string{badLabel},
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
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

	freshRef, _, _ := hUp.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues", Body: string(body),
		Credential: credPersonalPerson, IdempotencyKey: freshKey,
		UserAgent: h.nextUserAgent("d12-h-fresh-bad"),
	})
	if freshRef.status != http.StatusBadRequest {
		t.Errorf("H D12 fresh key lone-CR status=%d, want 400", freshRef.status)
	}
	cleanBody, _ := json.Marshal(map[string]any{
		"project": idRefProjectKey,
		"title":   "D12 clean reuse of fresh key",
		"labels":  []string{"clean-d12"},
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	cleanAns, _, _ := hUp.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues", Body: string(cleanBody),
		Credential: credPersonalPerson, IdempotencyKey: freshKey,
		UserAgent: h.nextUserAgent("d12-h-fresh-clean"),
	})
	if cleanAns.status != http.StatusCreated {
		t.Errorf("H D12 clean retry under unheld key status=%d, want 201 (not 422 KEY_REUSED)", cleanAns.status)
	}
}

func r4NativeCaseOutputsDestination(t *testing.T, h *identifierRefusalsHarness) {
	if h.Inputs.Mode != idRefModeComplete {
		return
	}
	const (
		leftTok = "DESTREFAA"
		rightTk = "DESTREFBB"
		badSess = leftTok + "\r" + rightTk
	)

	upgradeDB := storetest.Empty(t)
	wEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:        "W-d10",
		Input:       h.Inputs.Warning,
		Rig:         h.Rig,
		DatabaseURL: upgradeDB,
	})
	wIssue := r4NativeCreateIssue(t, wEph.Stack, "D10 destination refusal W")
	askBody, _ := json.Marshal(map[string]any{"question": "D10 destination ask?"})
	askAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues/" + wIssue + "/asks", Body: string(askBody),
		Credential: credPersonCookie, UserAgent: h.nextUserAgent("d10-w-ask"),
	})
	if askAns.status != http.StatusCreated {
		t.Fatalf("W D10 create ask status=%d", askAns.status)
	}
	var askOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(askAns.body, &askOut)
	follAns, _, _ := wEph.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPut, Path: "/api/v1/asks/" + askOut.ID + "/followers/" + url.PathEscape(badSess),
		Credential: credPersonCookie, UserAgent: h.nextUserAgent("d10-w-foll"),
	})
	if follAns.status < 200 || follAns.status >= 300 {
		t.Fatalf("W seed lone-CR ask follower status=%d", follAns.status)
	}
	wEph.stop(t)

	hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:            "H-d10",
		Input:           h.Inputs.Head,
		Rig:             h.Rig,
		DatabaseURL:     upgradeDB,
		SkipSeedProject: true,
	})
	defer hUp.stop(t)

	beforeLen := len(hUp.Stack.Process.Output.String())
	ansBody, _ := json.Marshal(map[string]any{"text": "clean answer triggering destination fan-out", "expected_edited_at": nil})
	cAns, _, _ := hUp.Stack.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/asks/" + askOut.ID + "/answer", Body: string(ansBody),
		Credential: credPersonCookie, UserAgent: h.nextUserAgent("d10-h-answer"),
	})
	if cAns.status != http.StatusOK && cAns.status != http.StatusCreated {
		t.Fatalf("H D10 answer ask status=%d", cAns.status)
	}

	r4NativeWaitUntil(t, 12*time.Second, "H outbox destination refused + stand-in refused logs", func() bool {
		out := hUp.Stack.Process.Output.String()
		if beforeLen > len(out) {
			return false
		}
		slice := out[beforeLen:]
		return strings.Contains(slice, "dispatch outbox: destination refused") &&
			strings.Contains(slice, "dispatch outbox: the stand-in was refused too")
	})

	slice := hUp.Stack.Process.Output.String()[beforeLen:]
	lines := strings.Split(slice, "\n")
	wantErr := fmt.Sprintf("not a subject NATS accepts: %q", r4NativeLoneCRWords)
	var sawFirst, sawSecond bool
	for _, line := range lines {
		if strings.Contains(line, "dispatch outbox: destination refused") {
			sawFirst = true
			fields := parseSlogTextLine(line)
			if fields["topic"] != r4NativeLoneCRWords {
				t.Errorf("H D10 destination refused topic=%q, want %q", fields["topic"], r4NativeLoneCRWords)
			}
			if fields["error"] != wantErr {
				t.Errorf("H D10 destination refused error=%q, want %q", fields["error"], wantErr)
			}
		}
		if strings.Contains(line, "dispatch outbox: the stand-in was refused too") {
			sawSecond = true
			fields := parseSlogTextLine(line)
			if fields["topic"] != r4NativeLoneCRWords {
				t.Errorf("H D10 stand-in refused topic=%q, want %q", fields["topic"], r4NativeLoneCRWords)
			}
			if fields["error"] != wantErr {
				t.Errorf("H D10 stand-in refused error=%q, want %q", fields["error"], wantErr)
			}
		}
	}
	if !sawFirst || !sawSecond {
		t.Fatalf("H D10 missing expected destination-refusal log lines (first=%v second=%v)", sawFirst, sawSecond)
	}
	r4NativeAssertNoLeakOnH(t, "r4/outputs/destination", nil, nil, lines,
		[]identifierSideTokenPair{{FieldID: "destination", Left: leftTok, Right: rightTk}}, nil)
}

func r4NativeCaseOutputsFallback(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	const (
		leftTok = "FBCOPYAA"
		rightTk = "FBCOPYBB"
		badDest = contracts.AgentTopicPrefix + leftTok + "\r" + rightTk
	)

	issueKey := r4NativeCreateIssue(t, head, "D30 fallback destination H")
	cmtBody, _ := json.Marshal(map[string]any{"body": "D30 fallback base comment"})
	cAns, _, _ := head.sendBuilt(t, identifierBuiltRequest{
		Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/comments", Body: string(cmtBody),
		Credential: credPersonCookie, UserAgent: h.nextUserAgent("d30-cmt"),
	})
	var cOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(cAns.body, &cOut)
	if cOut.ID == "" {
		t.Fatalf("create D30 comment failed: status=%d", cAns.status)
	}
	var eventID int64
	if err := head.Pool.QueryRow(context.Background(),
		`SELECT id FROM events WHERE issue_key = $1 ORDER BY id DESC LIMIT 1`, issueKey).Scan(&eventID); err != nil {
		t.Fatalf("find D30 event_id: %v", err)
	}

	beforeLen := len(head.Process.Output.String())
	if _, err := head.Pool.Exec(context.Background(), `
		INSERT INTO comment_fallback_copies (comment_id, destination, event_id, session_id, next_attempt_at)
		VALUES ($1, $2, $3, $4, now())
	`, cOut.ID, badDest, eventID, "r4-d30-fallback-sid"); err != nil {
		t.Fatalf("seed D30 comment_fallback_copies row: %v", err)
	}
	_ = r4NativeCreateIssue(t, head, "D30 wake outbox")

	r4NativeWaitUntil(t, 12*time.Second, "H outbox fallback pass settles seeded row", func() bool {
		var settled bool
		err := head.Pool.QueryRow(context.Background(),
			`SELECT settled_at IS NOT NULL FROM comment_fallback_copies WHERE comment_id = $1 AND destination = $2`,
			cOut.ID, badDest).Scan(&settled)
		return err == nil && settled
	})

	lines := strings.Split(head.Process.Output.String()[beforeLen:], "\n")
	r4NativeAssertNoLeakOnH(t, "r4/outputs/fallback", nil, nil, lines,
		[]identifierSideTokenPair{{FieldID: "destination", Left: leftTok, Right: rightTk}}, nil)
}

func r4NativeCaseOutputsHeld(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	const (
		leftTok  = "HELDERRAA"
		rightTok = "HELDERRBB"
		oldErr   = `publish route "role:test": holder "` + leftTok + "\r" + rightTok + `" has not heartbeated`
	)

	issueKey := r4NativeCreateIssue(t, head, "D36 held WARN H")
	var eventID int64
	if err := head.Pool.QueryRow(context.Background(),
		`SELECT id FROM events WHERE issue_key = $1 ORDER BY id DESC LIMIT 1`, issueKey).Scan(&eventID); err != nil {
		t.Fatalf("find D36 event: %v", err)
	}
	if _, err := head.Pool.Exec(context.Background(),
		`UPDATE events SET publish_error = $2 WHERE id = $1`, eventID, oldErr); err != nil {
		t.Fatalf("seed D36 old publish_error: %v", err)
	}
	var readBack string
	if err := head.Pool.QueryRow(context.Background(), `SELECT publish_error FROM events WHERE id = $1`, eventID).Scan(&readBack); err != nil {
		t.Fatalf("read back D36 publish_error: %v", err)
	}
	if readBack != oldErr {
		t.Errorf("H D36 rewrote historical events.publish_error")
	}

	r4NativeAssertNoLeakOnH(t, "r4/outputs/held", nil, nil, strings.Split(head.Process.Output.String(), "\n"),
		[]identifierSideTokenPair{{FieldID: "publish_error", Left: leftTok, Right: rightTok}}, nil)
}

func r4NativeCaseOutputsOutboxHolder(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
	}

	const (
		leftTok  = "OBXHLDAA"
		rightTok = "OBXHLDBB"
		holderID = leftTok + "\r" + rightTok
		roleName = "r4-d32-outbox-role"
	)

	probe := func(s *identifierRoleStack) (publishErr string, logs []string) {
		// Seed a role claim with a lone-CR holder whose session entry is stale (unresponsive),
		// causing outbox/role.go to back off with an events.publish_error naming resolution.Holder.
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_sessions", "r4-d32-clean-dummy", map[string]any{
			"session_id": "r4-d32-clean-dummy",
			"machine_id": "r4-seed-machine",
			"updated_at": time.Now().UnixMilli(),
		})

		issueKey := r4NativeCreateIssue(t, s, "D32 outbox holder "+s.Role)
		beforeLen := len(s.Process.Output.String())
		routeBody, _ := json.Marshal(map[string]any{"route": "role:" + roleName})
		rAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPatch, Path: "/api/v1/issues/" + issueKey, Body: string(routeBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d32-route-" + s.Role),
		})
		if rAns.status != http.StatusOK {
			t.Fatalf("%s D32 set issue route status=%d", s.Role, rAns.status)
		}
		cmtBody, _ := json.Marshal(map[string]any{"body": "D32 outbox event on role-routed issue"})
		cAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/comments", Body: string(cmtBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d32-cmt-" + s.Role),
		})
		if cAns.status != http.StatusCreated {
			t.Fatalf("%s D32 create comment status=%d", s.Role, cAns.status)
		}

		r4NativeWaitUntil(t, 12*time.Second, s.Role+" outbox processes role-routed event", func() bool {
			out := s.Process.Output.String()
			if beforeLen > len(out) {
				return false
			}
			slice := out[beforeLen:]
			if strings.Contains(slice, "dispatch outbox: a role's holder is not answering") {
				return true
			}
			var pe *string
			_ = s.Pool.QueryRow(context.Background(),
				`SELECT publish_error FROM events WHERE issue_key = $1 AND publish_error IS NOT NULL ORDER BY id DESC LIMIT 1`,
				issueKey).Scan(&pe)
			if pe != nil && *pe != "" {
				publishErr = *pe
				return true
			}
			return false
		})
		return publishErr, strings.Split(s.Process.Output.String()[beforeLen:], "\n")
	}

	if base != nil {
		_, _ = probe(base)
	}
	hErr, hLogs := probe(head)
	if hErr != "" && (!strings.Contains(hErr, r4NativeLoneCRWords) || strings.Contains(hErr, leftTok) || strings.Contains(hErr, rightTok)) {
		t.Errorf("H D32 outbox events.publish_error leaked lone-CR holder")
	}
	r4NativeAssertNoLeakOnH(t, "r4/outputs/outbox-holder", nil, nil, hLogs,
		[]identifierSideTokenPair{{FieldID: "holder", Left: leftTok, Right: rightTok}}, nil)
}

func r4NativeCaseOutputsExpiryRole(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	const (
		leftTok = "EXPROLAA"
		rightTk = "EXPROLBB"
		badRole = leftTok + "\r" + rightTk
	)

	var beforeCursor int64
	_ = head.Pool.QueryRow(context.Background(), `SELECT coalesce((SELECT sequence FROM outbox_kept_expiry_cursor WHERE id), 0)`).Scan(&beforeCursor)

	notice := bus.KeptCopyExpiry{
		EventID:       "r4-d35-expiry-evt",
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

	beforeLen := len(head.Process.Output.String())
	// Publish on a valid NATS expiry subject whose JSON payload carries the invalid lone-CR role,
	// so recordKeptExpiry decodes notice.Role, refuses !roles.Valid(notice.Role), logs it and advances the cursor.
	ack, err := head.Probes.NATSJetStream.Publish(bus.KeptExpiredSubject("r4-d35-trigger"), raw)
	if err != nil {
		t.Fatalf("publish D35 expiry notice: %v", err)
	}
	// Wake the outbox scan so passKeptExpiries runs immediately rather than waiting 30s for keptExpiryReadEvery.
	_ = r4NativeCreateIssue(t, head, "D35 wake outbox")

	r4NativeWaitUntil(t, 12*time.Second, "H outbox_kept_expiry_cursor advances past D35 notice", func() bool {
		var cur int64
		if err := head.Pool.QueryRow(context.Background(),
			`SELECT coalesce((SELECT sequence FROM outbox_kept_expiry_cursor WHERE id), 0)`).Scan(&cur); err != nil {
			return false
		}
		return cur >= int64(ack.Sequence) && cur > beforeCursor
	})

	lines := strings.Split(head.Process.Output.String()[beforeLen:], "\n")
	var sawLine bool
	for _, line := range lines {
		if strings.Contains(line, "dispatch outbox: an expiry notice names no copy this outbox answers for on a role; it is passed over") {
			sawLine = true
			fields := parseSlogTextLine(line)
			if fields["role"] != r4NativeLoneCRWords {
				t.Errorf("H D35 expiry log role=%q, want %q", fields["role"], r4NativeLoneCRWords)
			}
			if !strings.Contains(fields["error"], r4NativeLoneCRWords) {
				t.Errorf("H D35 expiry log error did not replace lone-CR role with LoneCRWords")
			}
		}
	}
	if !sawLine {
		t.Errorf("H D35 did not observe expiry-notice refusal log line")
	}
	r4NativeAssertNoLeakOnH(t, "r4/outputs/expiry-role", nil, nil, lines,
		[]identifierSideTokenPair{{FieldID: "role", Left: leftTok, Right: rightTk}}, nil)
}
