//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func init() {
	registerR4Case(r4Case{
		Name:  "client-target/unreachable-and-outages",
		PRow:  "P04",
		DRows: []string{"D04", "D38"},
		Run:   r4NativeCaseClientTargetOutages,
	})
	registerR4Case(r4Case{
		Name:  "listener-reason/recognized-prefixes-and-opaque",
		PRow:  "P04",
		DRows: []string{"D27", "D34", "D38"},
		Run:   r4NativeCaseListenerReasonProjections,
	})
	registerR4Case(r4Case{
		Name:  "client-refusal-log/named-consumers",
		PRow:  "P04",
		DRows: []string{"D27", "D31"},
		Run:   r4NativeCaseClientRefusalLogConsumers,
	})
	registerR4Case(r4Case{
		Name:  "delivery-title/resolve-error",
		PRow:  "P05",
		DRows: []string{"D28", "D34", "D38"},
		Run:   r4NativeCaseDeliveryTitleResolveError,
	})
	registerR4Case(r4Case{
		Name:  "delivery-title/receipt/all-producers",
		PRow:  "P05",
		DRows: []string{"D28", "D34", "D38"},
		Run:   r4NativeCaseDeliveryTitleReceiptProducers,
	})
}

func r4NativeCaseClientTargetOutages(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok = "CTOUTAA"
		rightTk = "CTOUTBB"
		badID   = leftTok + "\r" + rightTk
	)

	// Acquire a closed loopback port so Dispatch hits a genuine connection-refused ErrUnreachable path.
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closedLn.Addr().String()
	_ = closedLn.Close()

	runUnreachable := func(role string, input identifierRoleInput) {
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:           role + "-d04-unreach",
			Input:          input,
			Rig:            h.Rig,
			NoListener:     true,
			CustomEnvoyURL: "http://" + closedAddr,
		})
		defer eph.stop(t)

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D04 unreachable "+role)
		ans, _, logs := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodDelete,
			Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + url.PathEscape(badID),
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("d04-unreach-" + role),
		})
		if ans.status != http.StatusServiceUnavailable {
			t.Errorf("%s unreachable status=%d, want 503", role, ans.status)
			return
		}
		if role == "H" {
			_, errMsg := r4NativeJSONErrorField(t, ans.body)
			if !strings.Contains(errMsg, r4NativeLoneCRWords) {
				t.Errorf("H unreachable: GET target diagnostic did not replace lone-CR ID with LoneCRWords")
			}
			r4NativeAssertNoLeakOnH(t, "r4/client-target/unreachable", ans.body, ans.header, logs,
				[]identifierSideTokenPair{{FieldID: "session_id", Left: leftTok, Right: rightTk}}, nil)
		}
	}

	if h.Inputs.Mode == idRefModeComplete {
		runUnreachable("B", h.Inputs.Base)
	}
	runUnreachable("H", h.Inputs.Head)

	outageStatuses := []struct {
		name      string
		status    int
		body      string
		malformed bool
	}{
		{"408", http.StatusRequestTimeout, `{"error":"request timeout"}`, false},
		{"429", http.StatusTooManyRequests, `{"error":"rate limited"}`, false},
		{"502", http.StatusBadGateway, `{"error":"bad gateway"}`, false},
		{"503", http.StatusServiceUnavailable, `{"error":"service unavailable"}`, false},
		{"504", http.StatusGatewayTimeout, `{"error":"gateway timeout"}`, false},
		{"malformed-200", http.StatusOK, `{not-json`, true},
	}

	runOutages := func(role string, input identifierRoleInput) map[string]httpAnswer {
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:  role + "-d04-outage",
			Input: input,
			Rig:   h.Rig,
		})
		defer eph.stop(t)

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D04 outages "+role)
		results := map[string]httpAnswer{}

		for _, tc := range outageStatuses {
			var sawOutbound atomic.Int64
			eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasPrefix(r.URL.Path, "/v1/interests/") || strings.HasPrefix(r.URL.Path, "/v1/registry/") || strings.HasPrefix(r.URL.Path, "/v1/roles/") {
					sawOutbound.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
					return true
				}
				return false
			})

			ans, _, logs := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method:     http.MethodDelete,
				Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + url.PathEscape(badID),
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("d04-" + role + "-" + tc.name),
			})
			results[tc.name] = ans
			if sawOutbound.Load() == 0 {
				t.Errorf("%s outage %s: listener proxy saw 0 outbound GET requests", role, tc.name)
			}
			if role == "H" {
				_, errMsg := r4NativeJSONErrorField(t, ans.body)
				if !strings.Contains(errMsg, r4NativeLoneCRWords) {
					t.Errorf("H outage %s: GET target diagnostic did not protect lone-CR ID with LoneCRWords (status=%d)", tc.name, ans.status)
				}
				r4NativeAssertNoLeakOnH(t, "r4/client-target/outage-"+tc.name, ans.body, ans.header, logs,
					[]identifierSideTokenPair{{FieldID: "session_id", Left: leftTok, Right: rightTk}}, nil)
			}
		}
		eph.ListenerProxy.SetIntercept(nil)
		return results
	}

	var bResults map[string]httpAnswer
	if h.Inputs.Mode == idRefModeComplete {
		bResults = runOutages("B", h.Inputs.Base)
	}
	hResults := runOutages("H", h.Inputs.Head)
	for _, tc := range outageStatuses {
		if bResults != nil && bResults[tc.name].status != hResults[tc.name].status {
			t.Errorf("outage %s: H status=%d differs from B status=%d", tc.name, hResults[tc.name].status, bResults[tc.name].status)
		}
	}
}

func r4NativeCaseListenerReasonProjections(t *testing.T, h *identifierRefusalsHarness) {
	type reasonCase struct {
		name      string
		rawReason string
		wantProj  string
		leftTok   string
		rightTok  string
		hasLoneCR bool
	}
	cases := []reasonCase{
		{
			name:      "prefix-envoy-listener",
			rawReason: "envoy listener: OPAQELAA\rOPAQELBB",
			wantProj:  "envoy listener: " + r4NativeLoneCRWords,
			leftTok:   "OPAQELAA", rightTok: "OPAQELBB", hasLoneCR: true,
		},
		{
			name:      "prefix-account-token",
			rawReason: "envoy listener account token: OPAQATAA\rOPAQATBB",
			wantProj:  "envoy listener account token: " + r4NativeLoneCRWords,
			leftTok:   "OPAQATAA", rightTok: "OPAQATBB", hasLoneCR: true,
		},
		{
			name:      "prefix-no-live-session-space",
			rawReason: "no live session OPAQNSAA\rOPAQNSBB",
			wantProj:  "no live session " + r4NativeLoneCRWords,
			leftTok:   "OPAQNSAA", rightTok: "OPAQNSBB", hasLoneCR: true,
		},
		{
			name:      "prefix-no-live-session-bare-cr",
			rawReason: "no live session\rOPAQNBAA",
			wantProj:  "no live session: " + r4NativeLoneCRWords,
			leftTok:   "OPAQNBAA", hasLoneCR: true,
		},
		{
			name:      "prefix-no-live-session-nonspace",
			rawReason: "no live sessionXOPAQNXAA\rOPAQNXBB",
			wantProj:  "no live session: " + r4NativeLoneCRWords,
			leftTok:   "OPAQNXAA", rightTok: "OPAQNXBB", hasLoneCR: true,
		},
		{
			name:      "unprefixed-opaque",
			rawReason: "OPAQRWAA\rOPAQRWBB",
			wantProj:  r4NativeLoneCRWords,
			leftTok:   "OPAQRWAA", rightTok: "OPAQRWBB", hasLoneCR: true,
		},
		{
			name:      "control-ordinary",
			rawReason: "ordinary listener refusal text",
			wantProj:  "ordinary listener refusal text",
			hasLoneCR: false,
		},
		{
			name:      "control-crlf",
			rawReason: "crlf line1\r\nline2",
			wantProj:  "crlf line1\r\nline2",
			hasLoneCR: false,
		},
		{
			name:      "control-literal-backslash-r",
			rawReason: `literal\rreason`,
			wantProj:  `literal\rreason`,
			hasLoneCR: false,
		},
	}

	probe := func(role string, input identifierRoleInput) {
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:  role + "-d27",
			Input: input,
			Rig:   h.Rig,
		})
		defer eph.stop(t)

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D27 opaque reasons "+role)

		for _, tc := range cases {
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				sid := "r4-d27-" + tc.name
				// Intercept GET /v1/registry/<sid> with a 503 wrapper carrying the opaque reason,
				// exercising the API-owned listenerReasonView inside the method/target/status wrapper.
				eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
					if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"+sid) {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusServiceUnavailable)
						_ = json.NewEncoder(w).Encode(map[string]string{"error": tc.rawReason})
						return true
					}
					return false
				})

				msgBody, _ := json.Marshal(map[string]any{
					"body":     "D27 opaque reason message",
					"target":   "session:" + sid,
					"delivery": "aside",
				})
				ans, _, logs := eph.Stack.sendBuilt(t, identifierBuiltRequest{
					Method:     http.MethodPost,
					Path:       "/api/v1/issues/" + issueKey + "/messages",
					Body:       string(msgBody),
					Credential: credPersonCookie,
					UserAgent:  h.nextUserAgent("d27-" + role + "-" + tc.name),
				})
				if ans.status != http.StatusCreated {
					t.Fatalf("%s %s create message status=%d", role, tc.name, ans.status)
				}
				var created struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(ans.body, &created)
				var errText *string
				_ = eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT error FROM message_deliveries WHERE message_id = $1 ORDER BY attempt ASC LIMIT 1`,
					created.ID).Scan(&errText)
				gotErr := ""
				if errText != nil {
					gotErr = *errText
				}

				// Also exercise message Retry (POST /api/v1/messages/{id}/deliveries) on the same opaque reason.
				retryBody, _ := json.Marshal(map[string]any{"delivery": "aside"})
				_, _, retryLogs := eph.Stack.sendBuilt(t, identifierBuiltRequest{
					Method:     http.MethodPost,
					Path:       "/api/v1/messages/" + created.ID + "/deliveries",
					Body:       string(retryBody),
					Credential: credPersonCookie,
					UserAgent:  h.nextUserAgent("d27-retry-" + role + "-" + tc.name),
				})

				if role == "H" && tc.hasLoneCR {
					if !strings.Contains(gotErr, tc.wantProj) {
						t.Errorf("H %s: message_deliveries.error missing expected projection %q", tc.name, tc.wantProj)
					}
					if tc.leftTok != "" && strings.Contains(gotErr, tc.leftTok) {
						t.Errorf("H %s: message_deliveries.error leaked left side token", tc.name)
					}
					if tc.rightTok != "" && strings.Contains(gotErr, tc.rightTok) {
						t.Errorf("H %s: message_deliveries.error leaked right side token", tc.name)
					}
					r4NativeAssertNoLeakOnH(t, "r4/listener-reason/"+tc.name, nil, nil, append(logs, retryLogs...),
						[]identifierSideTokenPair{{FieldID: "reason", Left: tc.leftTok, Right: tc.rightTok}}, nil)
				}
			})
		}

		// Exercise CodeRoleNotKept 404, CodeMaybeStored 503, long uncut 500, and 64 KiB 503 identity-body re-read.
		t.Run(role+"/code-role-not-kept-and-maybe-stored", func(t *testing.T) {
			const (
				rnkL   = "RNKOPAA"
				rnkR   = "RNKOPBB"
				msL    = "MSOPAA"
				msR    = "MSOPBB"
				rnkSid = "r4-d27-rnk-session"
				msSid  = "r4-d27-ms-session"
			)
			r4NativeRegisterSession(t, eph.Stack, rnkSid, map[string]any{"capabilities": []string{"aside"}})
			r4NativeRegisterSession(t, eph.Stack, msSid, map[string]any{"capabilities": []string{"aside"}})
			r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", "r4-d27-rnk-role", map[string]any{
				"holder_session_id": rnkSid,
				"claimed_at":        time.Now().UnixMilli(),
			})
			r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", "r4-d27-ms-role", map[string]any{
				"holder_session_id": msSid,
				"claimed_at":        time.Now().UnixMilli(),
			})

			eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
					raw, _ := io.ReadAll(r.Body)
					var req struct {
						TargetSession string `json:"target_session"`
					}
					_ = json.Unmarshal(raw, &req)
					if req.TargetSession == rnkSid {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusNotFound)
						_ = json.NewEncoder(w).Encode(map[string]string{
							"code":  "role_not_kept",
							"error": "envoy listener: " + rnkL + "\r" + rnkR,
						})
						return true
					}
					if req.TargetSession == msSid {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusServiceUnavailable)
						_ = json.NewEncoder(w).Encode(map[string]string{
							"code":  "maybe_stored",
							"error": msL + "\r" + msR,
						})
						return true
					}
				}
				return false
			})

			rnkBody, _ := json.Marshal(map[string]any{"body": "rnk test", "target": "role:r4-d27-rnk-role", "delivery": "aside"})
			rnkAns, _, rnkLogs := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(rnkBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d27-rnk-" + role),
			})
			var rnkCreated struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(rnkAns.body, &rnkCreated)
			if role == "H" && rnkCreated.ID != "" {
				var errText *string
				_ = eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT error FROM message_deliveries WHERE message_id = $1 ORDER BY attempt DESC LIMIT 1`, rnkCreated.ID).Scan(&errText)
				if errText != nil && (!strings.Contains(*errText, "envoy listener: "+r4NativeLoneCRWords) || strings.Contains(*errText, rnkL) || strings.Contains(*errText, rnkR)) {
					t.Errorf("H CodeRoleNotKept: message_deliveries.error did not apply prefix-preserving projection")
				}
				r4NativeAssertNoLeakOnH(t, "r4/listener-reason/code-role-not-kept", nil, nil, rnkLogs,
					[]identifierSideTokenPair{{FieldID: "role_not_kept", Left: rnkL, Right: rnkR}}, nil)
			}

			msBody, _ := json.Marshal(map[string]any{"body": "ms test", "target": "role:r4-d27-ms-role", "delivery": "aside"})
			msAns, _, msLogs := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(msBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d27-ms-" + role),
			})
			var msCreated struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(msAns.body, &msCreated)
			if role == "H" && msCreated.ID != "" {
				var errText *string
				_ = eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT error FROM message_deliveries WHERE message_id = $1 ORDER BY attempt DESC LIMIT 1`, msCreated.ID).Scan(&errText)
				if errText != nil && (strings.Contains(*errText, msL) || strings.Contains(*errText, msR)) {
					t.Errorf("H CodeMaybeStored: stored error must remain fixed StoreUnconfirmedCause and leak nothing")
				}
				r4NativeAssertNoLeakOnH(t, "r4/listener-reason/code-maybe-stored", nil, nil, msLogs,
					[]identifierSideTokenPair{{FieldID: "maybe_stored", Left: msL, Right: msR}}, nil)
			}
		})

		t.Run(role+"/long-500-uncut-and-64kib-503-reread", func(t *testing.T) {
			longReason := strings.Repeat("safe-reason-chunk-", 5000)
			eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasPrefix(r.URL.Path, "/v1/interests/r4-long-500") {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": longReason})
					return true
				}
				if strings.HasPrefix(r.URL.Path, "/v1/interests/r4-long-503") {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Retry-After", "1")
					w.WriteHeader(http.StatusServiceUnavailable)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": longReason})
					return true
				}
				return false
			})

			ans500, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodDelete, Path: "/api/v1/issues/" + issueKey + "/subscribers/r4-long-500",
				Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d27-long500-" + role),
			})
			_, err500 := r4NativeJSONErrorField(t, ans500.body)
			if !strings.Contains(err500, longReason) {
				t.Errorf("%s long 500 reason was unexpectedly truncated", role)
			}

			ans503, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodDelete, Path: "/api/v1/issues/" + issueKey + "/subscribers/r4-long-503",
				Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d27-long503-" + role),
			})
			_, err503 := r4NativeJSONErrorField(t, ans503.body)
			if strings.Contains(err503, longReason) {
				t.Errorf("%s 64 KiB 503 identity-body re-read unexpectedly decoded an oversized reason", role)
			}
		})

		eph.ListenerProxy.SetIntercept(nil)
	}

	if h.Inputs.Mode == idRefModeComplete {
		probe("B", h.Inputs.Base)
	}
	probe("H", h.Inputs.Head)
}

func r4NativeCaseClientRefusalLogConsumers(t *testing.T, h *identifierRefusalsHarness) {
	const (
		leftTok  = "CRLCAA"
		rightTok = "CRLCBB"
		badID    = leftTok + "\r" + rightTok
		reasonL  = "CRLRAA"
		reasonR  = "CRLRBB"
	)

	probe := func(role string, input identifierRoleInput) {
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:  role + "-d31",
			Input: input,
			Rig:   h.Rig,
		})
		defer eph.stop(t)

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D31 named consumers "+role)

		eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasPrefix(r.URL.Path, "/v1/interests/") || strings.HasPrefix(r.URL.Path, "/v1/sessions") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "envoy listener: " + reasonL + "\r" + reasonR})
				return true
			}
			return false
		})
		subAns, _, subLogs := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodDelete, Path: "/api/v1/issues/" + issueKey + "/subscribers/r4-d31-sub",
			Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d31-sub-" + role),
		})
		if role == "H" {
			if subAns.status != http.StatusServiceUnavailable {
				t.Errorf("H subscribers ENVOY_UNAVAILABLE status=%d, want 503", subAns.status)
			}
			r4NativeAssertNoLeakOnH(t, "r4/client-refusal-log/subscribers", subAns.body, subAns.header, subLogs,
				[]identifierSideTokenPair{{FieldID: "reason", Left: reasonL, Right: reasonR}}, nil)
		}

		bcastBody, _ := json.Marshal(map[string]any{
			"body":        "d31 broadcast check",
			"delivery":    "aside",
			"session_ids": []string{"r4-d31-sub"},
		})
		bcastAns, _, bcastLogs := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/broadcasts", Body: string(bcastBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d31-bcast-" + role),
		})
		if role == "H" {
			r4NativeAssertNoLeakOnH(t, "r4/client-refusal-log/broadcasts", bcastAns.body, bcastAns.header, bcastLogs,
				[]identifierSideTokenPair{{FieldID: "reason", Left: reasonL, Right: reasonR}}, nil)
		}

		eph.ListenerProxy.SetIntercept(nil)
		cleanSid := "r4-d31-target"
		r4NativeRegisterSession(t, eph.Stack, cleanSid, map[string]any{"capabilities": []string{"aside"}})
		msgBody, _ := json.Marshal(map[string]any{
			"body":     "d31 message for reply lookup",
			"target":   "session:" + cleanSid,
			"delivery": "aside",
		})
		mAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(msgBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d31-msg-" + role),
		})
		var msgOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(mAns.body, &msgOut)
		if msgOut.ID != "" {
			// Replace attempt session_id in DB with a W-style lone-CR session ID to exercise lookUpRoleHolderReply's own raw interpolation.
			_, _ = eph.Stack.Pool.Exec(context.Background(),
				`UPDATE message_deliveries SET session_id = $1 WHERE message_id = $2`, badID, msgOut.ID)

			eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/successors") {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": reasonL + "\r" + reasonR})
					return true
				}
				return false
			})
			repBody, _ := json.Marshal(map[string]any{
				"actor":   map[string]string{"kind": "session", "id": "r4-d31-other-replier"},
				"attempt": 1,
				"body":    "reply hitting unavailable successors",
			})
			repUnavail, _, repUnavailLogs := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/messages/" + msgOut.ID + "/reply", Body: string(repBody),
				Credential: credSharedAgent, UserAgent: h.nextUserAgent("d31-rep-unavail-" + role),
			})
			if role == "H" {
				if repUnavail.status != http.StatusServiceUnavailable {
					t.Errorf("H lookUpRoleHolderReply unavailable status=%d, want 503", repUnavail.status)
				}
				_, errMsg := r4NativeJSONErrorField(t, repUnavail.body)
				if !strings.Contains(errMsg, r4NativeLoneCRWords) {
					t.Errorf("H lookUpRoleHolderReply unavailable did not protect lone-CR attemptSession")
				}
				r4NativeAssertNoLeakOnH(t, "r4/client-refusal-log/role-reply-unavailable", repUnavail.body, repUnavail.header, repUnavailLogs,
					[]identifierSideTokenPair{
						{FieldID: "attempt_session", Left: leftTok, Right: rightTok},
						{FieldID: "reason", Left: reasonL, Right: reasonR},
					}, nil)
			}

			eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/successors") {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, `{"read_pending":true,"successors":[]}`)
					return true
				}
				return false
			})
			repPend, _, repPendLogs := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/messages/" + msgOut.ID + "/reply", Body: string(repBody),
				Credential: credSharedAgent, UserAgent: h.nextUserAgent("d31-rep-pending-" + role),
			})
			if role == "H" {
				if repPend.status != http.StatusServiceUnavailable {
					t.Errorf("H lookUpRoleHolderReply read_pending status=%d, want 503", repPend.status)
				}
				_, errMsg := r4NativeJSONErrorField(t, repPend.body)
				if !strings.Contains(errMsg, r4NativeLoneCRWords) {
					t.Errorf("H lookUpRoleHolderReply read_pending did not protect lone-CR attemptSession")
				}
				r4NativeAssertNoLeakOnH(t, "r4/client-refusal-log/role-reply-pending", repPend.body, repPend.header, repPendLogs,
					[]identifierSideTokenPair{{FieldID: "attempt_session", Left: leftTok, Right: rightTok}}, nil)
			}
		}
		eph.ListenerProxy.SetIntercept(nil)
	}

	if h.Inputs.Mode == idRefModeComplete {
		probe("B", h.Inputs.Base)
	}
	probe("H", h.Inputs.Head)
}

func r4NativeCaseDeliveryTitleResolveError(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}

	type titleCase struct {
		name      string
		title     string
		hasLoneCR bool
	}
	cases := []titleCase{
		{name: "lone-cr", title: "RSTITAA\rRSTITBB", hasLoneCR: true},
		{name: "mixed-cr-crlf", title: "RSMXAA\rRSMXMID\r\nRSMXBB", hasLoneCR: true},
		{name: "ordinary", title: "RSORDAA-clean-RSORDBB", hasLoneCR: false},
		{name: "lf", title: "RSLFAA\nRSLFBB", hasLoneCR: false},
		{name: "crlf", title: "RSCLAA\r\nRSCLBB", hasLoneCR: false},
		{name: "literal", title: `RSBSAA\rRSBSBB`, hasLoneCR: false},
	}

	type obs struct {
		commentResolveErr string
		msgDeliveryErr    string
		receiptPayloadErr string
		storedTitle       string
	}

	probe := func(t *testing.T, s *identifierRoleStack, issueKey string, tc titleCase) obs {
		t.Helper()
		sid := "r4-p05-re-" + tc.name
		reg := r4NativeRegisterSession(t, s, sid, map[string]any{
			"title":        tc.title,
			"capabilities": []string{"aside"},
		})
		if reg.status != http.StatusOK {
			t.Fatalf("%s register %s status=%d", s.Role, sid, reg.status)
		}

		// Request steer on a session advertising only aside to hit api.resolveDeliveryTarget's does-not-advertise branch.
		cmtBody, _ := json.Marshal(map[string]any{
			"body":     "P05 resolve error comment @" + sid,
			"delivery": "steer",
			"mentions": []map[string]any{
				{"target": "session:" + sid},
			},
		})
		cAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/comments", Body: string(cmtBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-re-cmt-" + s.Role + "-" + tc.name),
		})
		if cAns.status != http.StatusCreated {
			t.Fatalf("%s %s create comment status=%d", s.Role, tc.name, cAns.status)
		}
		var res obs
		var cOut struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(cAns.body, &cOut) == nil && cOut.ID != "" {
			var p *string
			_ = s.Pool.QueryRow(context.Background(),
				`SELECT resolve_error FROM comment_deliveries WHERE comment_id = $1 ORDER BY attempt ASC LIMIT 1`, cOut.ID).Scan(&p)
			if p != nil {
				res.commentResolveErr = *p
			}
		}

		msgBody, _ := json.Marshal(map[string]any{
			"body":     "P05 resolve error message",
			"target":   "session:" + sid,
			"delivery": "steer",
		})
		mAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(msgBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-re-msg-" + s.Role + "-" + tc.name),
		})
		if mAns.status != http.StatusCreated {
			t.Fatalf("%s %s create message status=%d", s.Role, tc.name, mAns.status)
		}
		var mOut struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(mAns.body, &mOut) == nil && mOut.ID != "" {
			var p *string
			_ = s.Pool.QueryRow(context.Background(),
				`SELECT error FROM message_deliveries WHERE message_id = $1 ORDER BY attempt ASC LIMIT 1`, mOut.ID).Scan(&p)
			if p != nil {
				res.msgDeliveryErr = *p
			}
			var rErr *string
			_ = s.Pool.QueryRow(context.Background(),
				`SELECT payload->>'error' FROM events WHERE type = 'message.delivery' AND payload->>'message_id' = $1 ORDER BY id DESC LIMIT 1`,
				mOut.ID).Scan(&rErr)
			if rErr != nil {
				res.receiptPayloadErr = *rErr
			}
		}

		regGet := r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		var info struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(regGet.body, &info)
		res.storedTitle = info.Title
		return res
	}

	hIssue := r4NativeCreateIssue(t, head, "P05 resolve error H")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P05 resolve error B")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P05 resolve error W")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if warn != nil {
				_ = probe(t, warn, wIssue, tc)
			}
			var bObs obs
			if base != nil {
				bObs = probe(t, base, bIssue, tc)
			}
			hObs := probe(t, head, hIssue, tc)
			if hObs.storedTitle != tc.title {
				t.Errorf("H %s: listener session title was mutated", tc.name)
			}
			if hObs.commentResolveErr == "" || hObs.msgDeliveryErr == "" {
				t.Fatalf("H %s: expected non-empty does-not-advertise errors (comment=%q msg=%q)", tc.name, hObs.commentResolveErr, hObs.msgDeliveryErr)
			}
			if tc.hasLoneCR {
				wantTitle := r4NativeLoneCRLineFeeds(tc.title)
				for label, got := range map[string]string{
					"comment_deliveries.resolve_error": hObs.commentResolveErr,
					"message_deliveries.error":         hObs.msgDeliveryErr,
					"receipt.payload.error":            hObs.receiptPayloadErr,
				} {
					if got == "" {
						continue
					}
					if r4NativeHoldsLoneCR(got) || !strings.Contains(got, wantTitle) {
						t.Errorf("H %s %s: did not convert lone CR to LF in title component", tc.name, label)
					}
				}
				if base != nil {
					if r4NativeLoneCRLineFeeds(bObs.commentResolveErr) != hObs.commentResolveErr {
						t.Errorf("H %s: comment_deliveries.resolve_error differs from exact lone-CR-to-LF transform of B", tc.name)
					}
					if r4NativeLoneCRLineFeeds(bObs.msgDeliveryErr) != hObs.msgDeliveryErr {
						t.Errorf("H %s: message_deliveries.error differs from exact lone-CR-to-LF transform of B", tc.name)
					}
				}
			} else if base != nil {
				if hObs.commentResolveErr != bObs.commentResolveErr || hObs.msgDeliveryErr != bObs.msgDeliveryErr {
					t.Errorf("H %s control changed non-lone-CR does-not-advertise error relative to B", tc.name)
				}
			}
		})
	}
}

func r4NativeCaseDeliveryTitleReceiptProducers(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}

	type receiptCase struct {
		name      string
		title     string
		hasLoneCR bool
	}
	cases := []receiptCase{
		{name: "lone-cr", title: "RCPTITAA\rRCPTITBB", hasLoneCR: true},
		{name: "mixed-cr-crlf", title: "RCPMXAA\rRCPMXMID\r\nRCPMXBB", hasLoneCR: true},
		{name: "ordinary", title: "RCPORDAA-clean-RCPORDBB", hasLoneCR: false},
		{name: "lf", title: "RCPLFAA\nRCPLFBB", hasLoneCR: false},
		{name: "crlf", title: "RCPCLAA\r\nRCPCLBB", hasLoneCR: false},
		{name: "literal", title: `RCPBSAA\rRCPBSBB`, hasLoneCR: false},
	}

	type receiptObs struct {
		normalTitle   string
		immFailTitle  string
		strandedTitle string
		answeredTitle string
	}

	readAttemptReceiptTitle := func(t *testing.T, s *identifierRoleStack, msgID string, attempt int) string {
		t.Helper()
		var p *string
		r4NativeWaitUntil(t, 10*time.Second, s.Role+" message.delivery receipt for "+msgID, func() bool {
			err := s.Pool.QueryRow(context.Background(),
				`SELECT payload->>'title' FROM events WHERE type = 'message.delivery' AND payload->>'message_id' = $1 AND (payload->>'attempt')::int = $2 ORDER BY id ASC LIMIT 1`,
				msgID, attempt).Scan(&p)
			return err == nil && p != nil
		})
		return *p
	}

	probe := func(t *testing.T, s *identifierRoleStack, issueKey string, tc receiptCase) receiptObs {
		t.Helper()
		sid := "r4-p05-rcp-" + tc.name
		reg := r4NativeRegisterSession(t, s, sid, map[string]any{
			"title":        tc.title,
			"capabilities": []string{"aside"},
		})
		if reg.status != http.StatusOK {
			t.Fatalf("%s register %s status=%d", s.Role, sid, reg.status)
		}

		okBody, _ := json.Marshal(map[string]any{"body": "normal delivery " + tc.name, "target": "session:" + sid, "delivery": "aside"})
		okAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(okBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-rcp-ok-" + s.Role + "-" + tc.name),
		})
		if okAns.status != http.StatusCreated {
			t.Fatalf("%s %s create normal message status=%d", s.Role, tc.name, okAns.status)
		}
		var okOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(okAns.body, &okOut)
		normalTitle := readAttemptReceiptTitle(t, s, okOut.ID, 1)

		failBody, _ := json.Marshal(map[string]any{"body": "immediate failure " + tc.name, "target": "session:" + sid, "delivery": "steer"})
		failAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(failBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-rcp-fail-" + s.Role + "-" + tc.name),
		})
		if failAns.status != http.StatusCreated {
			t.Fatalf("%s %s create immediate-failure message status=%d", s.Role, tc.name, failAns.status)
		}
		var failOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(failAns.body, &failOut)
		immFailTitle := readAttemptReceiptTitle(t, s, failOut.ID, 1)

		// Stage a stranded attempt with a different mode so retry supersedes it via recordPendingMessageDelivery.
		strandBody, _ := json.Marshal(map[string]any{"body": "stranded delivery " + tc.name, "target": "session:" + sid, "delivery": "aside"})
		strandAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(strandBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-rcp-str-" + s.Role + "-" + tc.name),
		})
		if strandAns.status != http.StatusCreated {
			t.Fatalf("%s %s create stranded message status=%d", s.Role, tc.name, strandAns.status)
		}
		var strandOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(strandAns.body, &strandOut)
		if _, err := s.Pool.Exec(context.Background(), `
			UPDATE message_deliveries
			SET state = 'pending', delivery = 'btw', error = NULL, envelope_id = NULL, claimed_at = now() - interval '5 minutes'
			WHERE message_id = $1 AND attempt = 1
		`, strandOut.ID); err != nil {
			t.Fatalf("%s stage stranded attempt: %v", s.Role, err)
		}
		if _, err := s.Pool.Exec(context.Background(), `
			DELETE FROM events WHERE type = 'message.delivery' AND payload->>'message_id' = $1
		`, strandOut.ID); err != nil {
			t.Fatalf("%s clear old delivery receipt: %v", s.Role, err)
		}
		retryBody, _ := json.Marshal(map[string]any{"delivery": "aside"})
		retryAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/messages/" + strandOut.ID + "/deliveries", Body: string(retryBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-rcp-retry-" + s.Role + "-" + tc.name),
		})
		if retryAns.status != http.StatusCreated {
			t.Fatalf("%s %s retry stranded message status=%d", s.Role, tc.name, retryAns.status)
		}
		strandedTitle := readAttemptReceiptTitle(t, s, strandOut.ID, 1)

		return receiptObs{
			normalTitle:   normalTitle,
			immFailTitle:  immFailTitle,
			strandedTitle: strandedTitle,
		}
	}

	probeAnswered := func(t *testing.T, role string, input identifierRoleInput, tc receiptCase) string {
		t.Helper()
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:  role + "-p05-ans-" + tc.name,
			Input: input,
			Rig:   h.Rig,
		})
		defer eph.stop(t)
		issueKey := r4NativeCreateIssue(t, eph.Stack, "P05 answered "+role+" "+tc.name)
		sid := "r4-p05-ans-" + tc.name
		if reg := r4NativeRegisterSession(t, eph.Stack, sid, map[string]any{
			"title":        tc.title,
			"capabilities": []string{"aside"},
		}); reg.status != http.StatusOK {
			t.Fatalf("%s register %s status=%d", role, sid, reg.status)
		}
		arrived := make(chan struct{}, 1)
		release := make(chan struct{})
		eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
				select {
				case arrived <- struct{}{}:
				default:
				}
				<-release
			}
			return false
		})
		msgDone := make(chan httpAnswer, 1)
		go func() {
			body, _ := json.Marshal(map[string]any{"body": "answered race " + tc.name, "target": "session:" + sid, "delivery": "aside"})
			ans, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(body),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-ans-msg-" + role + "-" + tc.name),
			})
			msgDone <- ans
		}()
		select {
		case <-arrived:
		case <-time.After(10 * time.Second):
			close(release)
			t.Fatalf("%s answered-settlement send never reached proxy", role)
		}
		var msgID string
		r4NativeWaitUntil(t, 5*time.Second, role+" pending message row for answered settlement", func() bool {
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT message_id FROM message_deliveries WHERE session_id = $1 AND state = 'pending' ORDER BY created_at DESC LIMIT 1`,
				sid).Scan(&msgID)
			return err == nil && msgID != ""
		})
		repBody, _ := json.Marshal(map[string]any{
			"actor":   map[string]string{"kind": "session", "id": sid},
			"attempt": 1,
			"body":    "session reply before send settled",
		})
		repAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/messages/" + msgID + "/reply", Body: string(repBody),
			Credential: credSharedAgent, UserAgent: h.nextUserAgent("p05-ans-rep-" + role + "-" + tc.name),
		})
		if repAns.status < 200 || repAns.status >= 300 {
			close(release)
			t.Fatalf("%s answered-settlement reply status=%d", role, repAns.status)
		}
		eph.ListenerProxy.SetIntercept(nil)
		close(release)
		<-msgDone
		return readAttemptReceiptTitle(t, eph.Stack, msgID, 1)
	}

	hIssue := r4NativeCreateIssue(t, head, "P05 receipt H")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P05 receipt B")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P05 receipt W")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if warn != nil {
				_ = probe(t, warn, wIssue, tc)
			}
			var bObs receiptObs
			if base != nil {
				bObs = probe(t, base, bIssue, tc)
				if tc.hasLoneCR || tc.name == "ordinary" {
					bObs.answeredTitle = probeAnswered(t, "B", h.Inputs.Base, tc)
				}
			}
			hObs := probe(t, head, hIssue, tc)
			if tc.hasLoneCR || tc.name == "ordinary" {
				hObs.answeredTitle = probeAnswered(t, "H", h.Inputs.Head, tc)
			}
			wantTitle := tc.title
			if tc.hasLoneCR {
				wantTitle = r4NativeLoneCRLineFeeds(tc.title)
			}
			check := map[string]string{
				"normal":            hObs.normalTitle,
				"immediate-failure": hObs.immFailTitle,
				"stranded":          hObs.strandedTitle,
			}
			if tc.hasLoneCR || tc.name == "ordinary" {
				check["answered"] = hObs.answeredTitle
			}
			for label, got := range check {
				if got != wantTitle {
					t.Errorf("H %s receipt %s payload.title mismatch (has_lone_cr=%v got_sha=%s want_sha=%s)",
						tc.name, label, tc.hasLoneCR, sha256HexString(got)[:12], sha256HexString(wantTitle)[:12])
				}
			}
			if !tc.hasLoneCR && base != nil {
				if hObs.normalTitle != bObs.normalTitle || hObs.immFailTitle != bObs.immFailTitle || hObs.strandedTitle != bObs.strandedTitle || hObs.answeredTitle != bObs.answeredTitle {
					t.Errorf("H %s control changed non-lone-CR receipt payload.title relative to B", tc.name)
				}
			}
		})
	}
}
