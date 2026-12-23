//go:build e2e

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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

func r4NativePathEscapedSlotPerm(ruleID, path, rawSlot, words string) identifierR4Permission {
	escaped := url.PathEscape(rawSlot)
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
			if strings.Contains(want, escaped) {
				want = strings.ReplaceAll(want, escaped, words)
			}
			if strings.Contains(want, rawSlot) {
				want = strings.ReplaceAll(want, rawSlot, words)
			}
			if want == bVal {
				return fmt.Errorf("B value contains neither raw nor escaped slot (b_sha=%s)", sha256HexString(bVal)[:16])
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

func r4NativeExactStringPerm(ruleID, path string, transform func(bVal string) (string, error)) identifierR4Permission {
	return identifierR4Permission{
		RuleID: ruleID,
		Path:   path,
		Check: func(left, right any) error {
			bVal, bOK := left.(string)
			hVal, hOK := right.(string)
			if !bOK || !hOK {
				return fmt.Errorf("expected string values, got left=%T right=%T", left, right)
			}
			want, err := transform(bVal)
			if err != nil {
				return err
			}
			if hVal == bVal {
				return fmt.Errorf("H equals B without R4 protection (sha=%s)", sha256HexString(hVal)[:16])
			}
			if hVal != want {
				return fmt.Errorf("H differs from expected R4 transform (b_sha=%s h_sha=%s want_sha=%s)",
					sha256HexString(bVal)[:16], sha256HexString(hVal)[:16], sha256HexString(want)[:16])
			}
			return nil
		},
	}
}

// r4NativeComposedCopies permits, in cfg, which compares right's attempt set with left's, H's value
// wherever transform changes B's: at each attempt row's and receipt's error, resolve_error,
// payload.error and payload.title, and each delivery intent's last_error, at each copy of one in
// the rows a window of left changed (r4WindowCopies), and in each notification of that window that
// carries one at $.payload.error or $.payload.title (r4EffectCopiesOf). Each must be exactly
// transform of B's value, and H's equal to B's fails, so a change that composes two rules reaches
// every copy as a single rule's change does (r4NativeAttemptComparison). It answers the error of a
// window whose two sides hold different numbers of such notifications.
func r4NativeComposedCopies(cfg *r4ComparisonConfig, left, right r4NativeAttemptSet, ruleID string, transform func(string) string) error {
	derive := func(bVal string) (string, error) { return transform(bVal), nil }
	check := r4NativeExactStringPerm(ruleID, "", derive).Check
	fields := []string{"error", "resolve_error", "last_error", "payload.error", "payload.title"}
	for table, rows := range left.obs.Tables {
		for _, row := range rows {
			for _, field := range fields {
				values, name := row.Columns, field
				if suffix, nested := strings.CutPrefix(field, "payload."); nested {
					values, _ = row.Columns["payload"].(map[string]any)
					name = suffix
				}
				if value, ok := values[name].(string); ok && transform(value) != value {
					cfg.TablePermissions = append(cfg.TablePermissions, r4TablePermission{RuleID: ruleID, Location: r4TableLocation(table, row.Key, field), Check: check})
				}
			}
		}
	}
	sources := map[string][]r4EffectCopySource{}
	for _, c := range r4WindowCopies(left.obs, right.obs, []string{"message_deliveries", "delivery_intents", "events"}, fields...) {
		if value, _ := c.value.(string); transform(value) != value {
			cfg.TablePermissions = append(cfg.TablePermissions, r4TablePermission{RuleID: ruleID, Location: c.location(), Check: check})
			sources[c.answer] = append(sources[c.answer], r4EffectCopySource{RuleID: ruleID, Stored: c.location(), Transform: derive})
		}
	}
	for _, answer := range slices.Sorted(maps.Keys(sources)) {
		copies, err := r4EffectCopiesOf(left.obs, right.obs, answer, sources[answer], r4EventPayloadError, r4EventPayloadTitle)
		if err != nil {
			return err
		}
		cfg.EffectCopies = append(cfg.EffectCopies, copies...)
	}
	return nil
}

// r4OutputsCompareAttemptSetsLogged is r4NativeCompareAttemptSets with each side's request logs
// compared beside its attempt rows, their generated IDs bound through the attempt comparison's
// binder, and the logs' controls run on the pair the head is compared with: B and H, or in
// production mode, which runs no B (b nil), W and the head. W's role stack numbers its events
// apart from the other build's, so a comparison of W first binds each window's events rows by the
// item they name (r4BindWindowEvents). Under raw, the rehearsal's expectation, the head is held to
// B with no conversion permitted (r4NativeAssertHead).
func r4OutputsCompareAttemptSetsLogged(t *testing.T, raw bool, caseID string, w, b *r4NativeAttemptSet, hd r4NativeAttemptSet, wLogs, bLogs, hLogs r4OutputsSideLogs, ruleID, slot string, kind r4TransformKind) {
	t.Helper()
	if b == nil {
		var wObs *r4Observation
		var wh r4ComparisonConfig
		if w != nil {
			o := r4OutputsWithLogs(w.obs, wLogs)
			wObs = &o
			wh = r4NativeAttemptComparison(t, *w, hd, ruleID, slot, kind)
			r4OutputsSideConfig(t, &wh, wLogs, hLogs, true)
			r4BindWindowEvents(wh.IDBinder, w.obs, hd.obs)
		}
		r4NativeAssertHead(t, raw, caseID, wObs, nil, r4OutputsWithLogs(hd.obs, hLogs), r4ComparisonConfig{}, wh)
		if w != nil {
			r4OutputsLogControls(t, caseID, wLogs.logs, hLogs.logs, wh.IDBinder)
		}
		return
	}
	bh := r4NativeAttemptComparison(t, *b, hd, ruleID, slot, kind)
	r4OutputsSideConfig(t, &bh, bLogs, hLogs, true)
	var wObs *r4Observation
	var wb r4ComparisonConfig
	if w != nil {
		o := r4OutputsWithLogs(w.obs, wLogs)
		wObs = &o
		wb = r4NativeAttemptWToB(t, *w, *b)
		r4OutputsSideConfig(t, &wb, wLogs, bLogs, false)
		r4BindWindowEvents(wb.IDBinder, w.obs, b.obs)
	}
	bObs := r4OutputsWithLogs(b.obs, bLogs)
	r4NativeAssertHead(t, raw, caseID, wObs, &bObs, r4OutputsWithLogs(hd.obs, hLogs), wb, bh)
	r4OutputsLogControls(t, caseID, bLogs.logs, hLogs.logs, bh.IDBinder)
}

func r4NativeCaseClientTargetOutages(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("CTOUT") {
		t.Run(form.name, func(t *testing.T) { r4NativeClientTargetOutagesForm(t, h, form) })
	}
}

func r4NativeClientTargetOutagesForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	leftTok, rightTk, badID := form.left, form.right, form.value

	// Acquire a closed loopback port so Dispatch hits a genuine connection-refused ErrUnreachable path.
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closedLn.Addr().String()
	_ = closedLn.Close()

	runUnreachable := func(t *testing.T, role string, input identifierRoleInput) (r4Observation, []string, r4OutputsSideLogs, identifierBuiltRequest) {
		t.Helper()
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:           role + "-d04-unreach",
			Input:          input,
			Rig:            h.Rig,
			NoListener:     true,
			CustomEnvoyURL: "http://" + closedAddr,
		})
		defer eph.stop(t)

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D04 unreachable")
		start := time.Now().UTC()
		req := identifierBuiltRequest{
			Method:     http.MethodDelete,
			Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + url.PathEscape(badID),
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("d04-unreach-" + role),
		}
		ans, obsAns, logs, reqLog := r4OutputsSendLogged(t, eph.Stack, req, "/api/v1/issues/{key}/subscribers/{session_id}")
		if ans.status != http.StatusServiceUnavailable {
			t.Fatalf("%s unreachable status=%d, want 503", role, ans.status)
		}
		side := newR4OutputsSideLogs()
		side.logs["unsub"] = reqLog
		side.id("issues.key", issueKey)
		return r4OutputsWithLogs(r4Observation{
			Role:    role,
			Answers: map[string]identifierObservedAnswer{"unsub": obsAns},
			Window:  identifierTimeWindow{Start: start, End: time.Now().UTC()},
		}, side), logs, side, req
	}

	raw := r4ExpectsRaw(h)
	var wUnreach, bUnreach *r4Observation
	var wUnreachSide, bUnreachSide r4OutputsSideLogs
	var bUnreachLogs []string
	// The head is compared with B, or in production mode, which runs no B, with W.
	var leftSide r4OutputsSideLogs
	if identifierRunsWarning(h) {
		wObs, _, wSide, _ := runUnreachable(t, "W", h.Inputs.Warning)
		wUnreach, wUnreachSide, leftSide = &wObs, wSide, wSide
	}
	if identifierRunsBase(h) {
		bObs, bLogs, bSide, _ := runUnreachable(t, "B", h.Inputs.Base)
		bUnreach, bUnreachLogs, bUnreachSide, leftSide = &bObs, bLogs, bSide, bSide
	}
	hUnreach, hUnreachLogs, hUnreachSide, hUnreachReq := runUnreachable(t, "H", h.Inputs.Head)
	_, hUnreachErr := r4NativeJSONErrorField(t, hUnreach.Answers["unsub"].Body)
	if r4NativeHoldsLoneCR(badID) {
		var bAns identifierObservedAnswer
		if bUnreach != nil {
			bAns = bUnreach.Answers["unsub"]
		}
		if raw {
			r4NativeRequireRawError(t, "H unreachable GET target diagnostic", "D04", bAns.Body, hUnreach.Answers["unsub"].Body)
		} else if !strings.Contains(hUnreachErr, r4NativeLoneCRWords) {
			t.Errorf("H unreachable: GET target diagnostic did not replace lone-CR ID with LoneCRWords")
		}
		r4NativeAssertShown(t, raw, "r4/client-target/unreachable", "D04",
			r4NativeShown{body: bAns.Body, header: bAns.Header, lines: bUnreachLogs},
			r4NativeShown{body: hUnreach.Answers["unsub"].Body, header: hUnreach.Answers["unsub"].Header, lines: hUnreachLogs},
			[]identifierSideTokenPair{{FieldID: "session_id", Left: leftTok, Right: rightTk}}, nil)
	}
	// A v1 refusal whose {session_id} holds a lone CR answers the route's unfilled successor Link.
	const unfilledLink = `</api/v2>; rel="successor-version"; title="DELETE /api/v2/issues/{key}/subscribers/{session_id}"`
	var wb r4ComparisonConfig
	bh := r4ComparisonConfig{
		AnswerConfigs: map[string]identifierComparisonConfig{
			"unsub": {R4Permissions: []identifierR4Permission{
				r4NativePathEscapedSlotPerm("D04", "$.error", badID, r4NativeLoneCRWords),
			}},
		},
		Permitted: []r4PermittedTransform{
			{RuleID: "D08", Location: r4HeaderLocation("unsub", "Link"), Kind: r4TransformUnfilledSuccessorLink, Expected: unfilledLink},
		},
	}
	switch {
	case bUnreach == nil:
		r4OutputsRequireRequestLog(t, "H r4/client-target/unreachable", hUnreachSide.logs["unsub"])
	case wUnreach != nil:
		r4OutputsSideConfig(t, &wb, wUnreachSide, bUnreachSide, false)
	}
	r4OutputsSideConfig(t, &bh, leftSide, hUnreachSide, true)
	r4NativeFormTriple(t, raw, form, "r4/client-target/unreachable", wUnreach, bUnreach, hUnreach, r4WToBLoneCR(wb, hUnreachReq), bh)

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

	type outageRunObs struct {
		obsByStatus      map[string]r4Observation
		sidesByStatus    map[string]r4OutputsSideLogs
		outboundByStatus map[string][]string
		logsByStatus     map[string][]string
		intReqByStatus   map[string]identifierBuiltRequest
		native           r4NativeLogs
		retryCount503    int
		retryCountMal200 int
		err503           string
		errMal200        string
		// setups is each seed message's answer, compared with the first status's answers, and
		// setupPlans the attempts the seeds' own delivery mode and session make B record for each.
		setups     map[string]identifierObservedAnswer
		setupPlans map[string][]identifierWToBPlannedAttempt
		// retryStubbed is, by status, whether the case's stub answered every interest read of that
		// status's send_retry in place of the listener (r4NativeFaultProxy.StubbedInterestReads).
		retryStubbed map[string]bool
		// predicted is, by answer, the write_recipients the case's inputs predict for each seed
		// message, and retryPlans and retryPredicted, by status, that status's send_retry's
		// (r4NativeOutageRetry).
		predicted, retryPredicted map[string]identifierWToBPrediction
		retryPlans                map[string][]identifierWToBPlannedAttempt
	}

	runOutages := func(t *testing.T, role string, input identifierRoleInput) outageRunObs {
		t.Helper()
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:     role + "-d04-outage",
			Input:    input,
			Rig:      h.Rig,
			ExtraEnv: map[string]string{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": "1s"},
		})
		defer eph.stop(t)
		mark := r4NativeLogMarkOf(eph.Stack)

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D04 outages")

		// Seed stored claim holder and delivery session_id so Interest, readSessionInfo and Successors build their GET targets from stored identifiers.
		claimIssue := r4NativeCreateIssue(t, eph.Stack, "D04 stored claim")
		claimActor, _ := json.Marshal(map[string]string{"kind": "session", "id": badID})
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE issues SET claimed_by = $1::jsonb, claimed_at = now() WHERE key = $2`,
			string(claimActor), claimIssue); err != nil {
			t.Fatalf("%s seed stored lone-CR claim: %v", role, err)
		}

		cleanSid, seedCapabilities, seedDelivery := "r4-d04-seed-clean", []string{"aside"}, "aside"
		r4NativeRegisterSession(t, eph.Stack, cleanSid, map[string]any{"capabilities": seedCapabilities})
		setups := map[string]identifierObservedAnswer{}
		setupPlans := map[string][]identifierWToBPlannedAttempt{}
		predicted := map[string]identifierWToBPrediction{}
		seedMsg := func(tag string) string {
			mb, _ := json.Marshal(map[string]any{"body": "D04 " + tag, "target": "session:" + cleanSid, "delivery": seedDelivery})
			ma, observed := r4NativeSetupSend(t, eph.Stack, "seed "+tag+" message", http.StatusCreated, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(mb),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d04-seed-" + tag + "-" + role),
			})
			setups["setup:"+tag] = observed
			plan := r4NativeListenerAttempt(1, seedDelivery, seedCapabilities)
			setupPlans["setup:"+tag] = []identifierWToBPlannedAttempt{plan}
			var out struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(ma.body, &out)
			// B resolves the session the case registered, whose listener keeps the copy.
			predicted["setup:"+tag] = r4NativeMessageWritePrediction(out.ID, true, "session:"+cleanSid, cleanSid, plan)
			return out.ID
		}
		sendMsgID := seedMsg("send-target")
		succMsgID := seedMsg("succ-target")
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE message_deliveries SET session_id = $1 WHERE message_id = $2`, badID, succMsgID); err != nil {
			t.Fatalf("%s seed stored lone-CR delivery session_id: %v", role, err)
		}

		out := outageRunObs{
			obsByStatus:      map[string]r4Observation{},
			sidesByStatus:    map[string]r4OutputsSideLogs{},
			outboundByStatus: map[string][]string{},
			logsByStatus:     map[string][]string{},
			intReqByStatus:   map[string]identifierBuiltRequest{},
			setups:           setups,
			setupPlans:       setupPlans,
			retryStubbed:     map[string]bool{},
			predicted:        predicted,
			retryPredicted:   map[string]identifierWToBPrediction{},
			retryPlans:       map[string][]identifierWToBPlannedAttempt{},
		}
		// Each status's send_retry opens the send-target message's next attempt.
		retryAttempt := int64(1)

		for _, tc := range outageStatuses {
			eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasPrefix(r.URL.Path, "/v1/registry/"+cleanSid) {
					return false
				}
				if strings.HasPrefix(r.URL.Path, "/v1/interests/") ||
					strings.HasPrefix(r.URL.Path, "/v1/registry/") ||
					strings.HasPrefix(r.URL.Path, "/v1/roles/") ||
					strings.HasSuffix(r.URL.Path, "/successors") ||
					(r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send") {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
					return true
				}
				return false
			})

			start := time.Now().UTC()
			beforeCalls := len(eph.ListenerProxy.Calls())
			side := newR4OutputsSideLogs()
			side.id("issues.key", issueKey)
			side.id("issues.key", claimIssue)
			side.id("messages.id", succMsgID)
			side.id("messages.id", sendMsgID)

			intReq := identifierBuiltRequest{
				Method:     http.MethodDelete,
				Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + url.PathEscape(badID),
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("d04-int-" + role + "-" + tc.name),
			}
			out.intReqByStatus[tc.name] = intReq
			intAns, intObs, intLogs, intLog := r4OutputsSendLogged(t, eph.Stack, intReq, "/api/v1/issues/{key}/subscribers/{session_id}")
			side.logs["interest"] = intLog

			claimBody, _ := json.Marshal(map[string]any{"actor": map[string]string{"kind": "session", "id": "r4-d04-contender"}})
			regAns, regObs, regLogs, regLog := r4OutputsSendLogged(t, eph.Stack, identifierBuiltRequest{
				Method:     http.MethodPost,
				Path:       "/api/v1/issues/" + claimIssue + "/claim",
				Body:       string(claimBody),
				Credential: credSharedAgent,
				UserAgent:  h.nextUserAgent("d04-reg-" + role + "-" + tc.name),
			}, "/api/v1/issues/{key}/claim")
			side.logs["registry"] = regLog

			repBody, _ := json.Marshal(map[string]any{
				"actor":   map[string]string{"kind": "session", "id": "r4-d04-other-replier"},
				"attempt": 1,
				"body":    "D04 successors outage probe",
			})
			succAns, succObs, succLogs, succLog := r4OutputsSendLogged(t, eph.Stack, identifierBuiltRequest{
				Method:     http.MethodPost,
				Path:       "/api/v2/messages/" + succMsgID + "/replies",
				Body:       string(repBody),
				Credential: credSharedAgent,
				UserAgent:  h.nextUserAgent("d04-succ-" + role + "-" + tc.name),
			}, "/api/v2/messages/{id}/replies")
			side.logs["successors"] = succLog

			calls := eph.ListenerProxy.Calls()[beforeCalls:]
			paths := make([]string, 0, len(calls))
			for _, c := range calls {
				paths = append(paths, c.Method+" "+c.Path)
			}

			var roleObs identifierObservedAnswer
			var roleLogs []string
			if tc.name == "503" || tc.name == "malformed-200" {
				sendsBefore := eph.Stack.Probes.ListenerProxy.sendRequests.Load()
				callsBefore := len(eph.ListenerProxy.Calls())
				retryBody, _ := json.Marshal(map[string]any{"delivery": "aside"})
				_, rObs, rLogs, rLog := r4OutputsSendLogged(t, eph.Stack, identifierBuiltRequest{
					Method:     http.MethodPost,
					Path:       "/api/v1/messages/" + sendMsgID + "/deliveries",
					Body:       string(retryBody),
					Credential: credPersonCookie,
					UserAgent:  h.nextUserAgent("d04-send-" + role + "-" + tc.name),
				}, "/api/v1/messages/{id}/deliveries")
				roleObs = rObs
				roleLogs = rLogs
				side.logs["send_retry"] = rLog
				out.retryStubbed[tc.name] = eph.ListenerProxy.StubbedInterestReads(callsBefore)
				retryAttempt++
				out.retryPlans[tc.name], out.retryPredicted[tc.name] = r4NativeOutageRetry(sendMsgID, cleanSid, retryAttempt, !tc.malformed, out.retryStubbed[tc.name])
				// B's relay sends the Retry's attempt after the answer: an outage status again a second
				// after each failure until the intent's bound, which the case drives to its give-up once
				// the relay sent it again, and the malformed 200 once (r4NativeOutageRetry). The sends
				// and the stored error are read once the relay is done with the attempt.
				given := r4NativeGiveUp{messageID: sendMsgID, attempt: retryAttempt}
				if tc.malformed {
					r4NativeAwaitRelayFailure(t, eph.Stack, "outage "+tc.name+" send_retry", given)
				} else {
					given.minTries = r4NativeResendTries
					r4NativeDriveRelayGiveUp(t, eph.Stack, "outage "+tc.name+" send_retry", given)
				}
				sendCalls := int(eph.Stack.Probes.ListenerProxy.sendRequests.Load() - sendsBefore)
				var dbErr *string
				_ = eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT error FROM message_deliveries WHERE message_id = $1 ORDER BY attempt DESC LIMIT 1`, sendMsgID).Scan(&dbErr)
				errTxt := ""
				if dbErr != nil {
					errTxt = *dbErr
				}
				if tc.name == "503" {
					out.retryCount503 = sendCalls
					out.err503 = errTxt
				} else {
					out.retryCountMal200 = sendCalls
					out.errMal200 = errTxt
				}
			}
			if len(paths) < 3 {
				t.Fatalf("%s outage %s saw only %d outbound proxy calls, want >=3", role, tc.name, len(paths))
			}

			if intAns.status != http.StatusServiceUnavailable || regAns.status != http.StatusServiceUnavailable || succAns.status != http.StatusServiceUnavailable {
				t.Fatalf("%s outage %s statuses int=%d reg=%d succ=%d, want 503/503/503",
					role, tc.name, intAns.status, regAns.status, succAns.status)
			}
			answers := map[string]identifierObservedAnswer{
				"interest":   intObs,
				"registry":   regObs,
				"successors": succObs,
			}
			if tc.name == "503" || tc.name == "malformed-200" {
				answers["send_retry"] = roleObs
			}
			out.obsByStatus[tc.name] = r4Observation{
				Role:    role,
				Answers: answers,
				Window:  identifierTimeWindow{Start: start, End: time.Now().UTC()},
			}
			out.outboundByStatus[tc.name] = paths
			out.sidesByStatus[tc.name] = side
			var combinedLogs []string
			combinedLogs = append(combinedLogs, intLogs...)
			combinedLogs = append(combinedLogs, regLogs...)
			combinedLogs = append(combinedLogs, succLogs...)
			combinedLogs = append(combinedLogs, roleLogs...)
			out.logsByStatus[tc.name] = combinedLogs
		}
		eph.ListenerProxy.SetIntercept(nil)
		out.native = mark.collect(t, nil, r4NativeListenerLog(r4NativeLogSend, "target_session", cleanSid, badID))
		return out
	}

	// The head is compared with B, or in production mode, which runs no B, with W.
	var wRes, bRes *outageRunObs
	var left outageRunObs
	var leftRole string
	if identifierRunsWarning(h) {
		w := runOutages(t, "W", h.Inputs.Warning)
		wRes, left, leftRole = &w, w, "W"
	}
	if identifierRunsBase(h) {
		b := runOutages(t, "B", h.Inputs.Base)
		bRes, left, leftRole = &b, b, "B"
	}
	hRes := runOutages(t, "H", h.Inputs.Head)

	// ErrUnreachable (an outage status) is sent again, inside W's take-over window and by B's and H's
	// relay a second after its failure; ErrUnavailable (an answer that does not decode) settles after
	// one send.
	if hRes.retryCount503 < 2 {
		t.Errorf("H D04 ErrUnreachable (503 send) was not sent again inside the takeover window (sends=%d, want >=2)", hRes.retryCount503)
	}
	if hRes.retryCountMal200 != 1 {
		t.Errorf("H D04 ErrUnavailable (undecodable 200 send) was sent again (sends=%d, want 1)", hRes.retryCountMal200)
	}
	if bRes != nil && (bRes.retryCount503 < 2 || bRes.retryCountMal200 != 1) {
		t.Errorf("B D04 typed-error send classification control failed (outage_sends=%d undecodable_sends=%d)", bRes.retryCount503, bRes.retryCountMal200)
	}
	if wRes != nil && (wRes.retryCount503 < 2 || wRes.retryCountMal200 != 1) {
		t.Errorf("W D04 typed-error send classification control failed (outage_sends=%d undecodable_sends=%d)", wRes.retryCount503, wRes.retryCountMal200)
	}

	tokens := []identifierSideTokenPair{{FieldID: "target_id", Left: leftTok, Right: rightTk}}
	if !r4NativeHoldsLoneCR(badID) {
		tokens = nil
	}
	for _, tc := range outageStatuses {
		hObs := hRes.obsByStatus[tc.name]
		var bObs r4Observation
		var bLines []string
		if bRes != nil {
			bObs, bLines = bRes.obsByStatus[tc.name], bRes.logsByStatus[tc.name]
		}
		for name, ans := range hObs.Answers {
			caseID := "r4/client-target/outage-" + tc.name + "/" + name
			bAns := bObs.Answers[name]
			if name != "send_retry" && r4NativeHoldsLoneCR(badID) {
				if raw {
					r4NativeRequireRawError(t, "H outage "+tc.name+" "+name+" GET target diagnostic", "D04", bAns.Body, ans.Body)
				} else if _, errMsg := r4NativeJSONErrorField(t, ans.Body); !strings.Contains(errMsg, r4NativeLoneCRWords) {
					t.Errorf("H outage %s %s: GET target diagnostic did not protect lone-CR ID with LoneCRWords", tc.name, name)
				}
			}
			r4NativeAssertShown(t, raw, caseID, "D04", r4NativeShown{body: bAns.Body, header: bAns.Header}, r4NativeShown{body: ans.Body, header: ans.Header}, tokens, nil)
		}
		r4NativeAssertShown(t, raw, "r4/client-target/outage-"+tc.name+"/logs", "D04", r4NativeShown{lines: bLines}, r4NativeShown{lines: hRes.logsByStatus[tc.name]}, tokens, nil)

		if bRes != nil && !slices.Equal(bRes.outboundByStatus[tc.name], hRes.outboundByStatus[tc.name]) {
			t.Errorf("outage %s: H outbound proxy requests %v differ from B %v", tc.name, hRes.outboundByStatus[tc.name], bRes.outboundByStatus[tc.name])
		}
		bAnsCfg := map[string]identifierComparisonConfig{
			"interest":   {R4Permissions: []identifierR4Permission{r4NativePathEscapedSlotPerm("D04", "$.error", badID, r4NativeLoneCRWords)}},
			"registry":   {R4Permissions: []identifierR4Permission{r4NativePathEscapedSlotPerm("D04", "$.error", badID, r4NativeLoneCRWords)}},
			"successors": {R4Permissions: []identifierR4Permission{r4NativePathEscapedSlotPerm("D04", "$.error", badID, r4NativeLoneCRWords)}},
		}
		// send_retry's message_id and created_at are per-stack generated values, which its own
		// window binds (r4NativeBindAnswerValues), and so are the seed messages' the first status
		// compares beside its answers.
		pick := func(role string, run outageRunObs) r4Observation {
			all := run.obsByStatus[tc.name]
			obs := r4Observation{
				Role: role,
				Answers: map[string]identifierObservedAnswer{
					"interest":   all.Answers["interest"],
					"registry":   all.Answers["registry"],
					"successors": all.Answers["successors"],
				},
				Window: all.Window,
			}
			if retry, ok := all.Answers["send_retry"]; ok {
				obs.Answers["send_retry"] = retry
			}
			if tc.name == outageStatuses[0].name {
				maps.Copy(obs.Answers, run.setups)
			}
			return r4OutputsWithLogs(obs, run.sidesByStatus[tc.name])
		}
		var wCmp *r4Observation
		if wRes != nil {
			w := pick("W", *wRes)
			wCmp = &w
		}
		var wb r4ComparisonConfig
		bh := r4ComparisonConfig{AnswerConfigs: bAnsCfg, Permitted: []r4PermittedTransform{
			{RuleID: "D08", Location: r4HeaderLocation("interest", "Link"), Kind: r4TransformUnfilledSuccessorLink, Expected: unfilledLink},
		}}
		var bCmp *r4Observation
		if bRes != nil {
			if wRes != nil {
				r4OutputsSideConfig(t, &wb, wRes.sidesByStatus[tc.name], bRes.sidesByStatus[tc.name], false)
			}
			b := pick("B", *bRes)
			bCmp = &b
			plans, predicted := maps.Clone(bRes.setupPlans), maps.Clone(bRes.predicted)
			if retry, ok := bRes.retryPredicted[tc.name]; ok {
				plans["send_retry"], predicted["send_retry"] = bRes.retryPlans[tc.name], retry
			}
			wb = r4NativeOutageWToB(wb, plans, predicted, bRes.retryStubbed[tc.name])
		} else {
			for name, log := range hRes.sidesByStatus[tc.name].logs {
				r4OutputsRequireRequestLog(t, "H r4/client-target/outage-"+tc.name+"/"+name, log)
			}
		}
		hCmp := pick("H", hRes)
		r4OutputsSideConfig(t, &bh, left.sidesByStatus[tc.name], hRes.sidesByStatus[tc.name], true)
		if wCmp != nil && bCmp != nil {
			r4NativeBindAnswerValues(&wb, *wCmp, *bCmp)
		}
		r4NativeBindAnswerValues(&bh, *cmp.Or(bCmp, wCmp), hCmp)
		r4NativeFormTriple(t, raw, form, "r4/client-target/outage-"+tc.name, wCmp, bCmp, hCmp, r4WToBLoneCR(wb, hRes.intReqByStatus[tc.name]), bh)
		r4OutputsLogControls(t, "r4/client-target/outage-"+tc.name+"/"+form.name, left.sidesByStatus[tc.name].logs, hRes.sidesByStatus[tc.name].logs, bh.IDBinder)
	}
	var wNative, bNative *r4NativeLogs
	if wRes != nil {
		wNative = &wRes.native
	}
	if bRes != nil {
		bNative = &bRes.native
	}
	r4NativeLogCompare(t, raw, "r4/client-target/outages/"+form.name, wNative, bNative, hRes.native, nil)
	if hRes.err503 != left.err503 || hRes.errMal200 != left.errMal200 {
		t.Errorf("H D04 clean role-target diagnostics changed relative to %s", leftRole)
	}
}

// listener-reason's postAndWaitErr windows each hold the message's send and the wait for the settled
// attempt's error; its role windows, d27-rnk-pref's and d27-rnk-bare's, also hold the wait for the
// attempt to await the role holder and the aged retry's send. On W a send the stand-in refuses with
// a failure W holds retryable (retryableDeliveryFailure, internal/dispatch/api/envoy_resolve.go:279
// at W 6cece6d2) runs W's listener take-over retry, whose last try starts at most
// r4ListenerTakeoverWindow after its first (takeoverRetry.again, :397 at W) and is answered at
// once: the prefixed role_not_kept reason, and d27-ms's 503 maybe_stored, which W's listener client
// takes as unreachable (internal/dispatch/envoy/client.go:1226-1227 at W) and the send records as
// storeUnconfirmedText (api/comment_delivery.go:175 and :271 at W). The bare reason is no such
// failure, so each of its sends is one try. On B and H each try is one send, and the relay tries
// role_not_kept and maybe_stored again after the request (intentMayRetry and intentShouldRetry,
// api/relay_intent.go:336-359 at B d00d0711 and H): a role window waits for its attempt to await
// the holder, ages it, and waits for the relay to settle it and then the Retry's attempt, aged the
// same way (r4NativeAwaitRelayFailure); d27-ms's window drives its attempt to the relay's give-up
// once the relay sent it again (r4NativeDriveRelayGiveUp).
const (
	// r4ListenerTakeoverWindow is W's listenerTakeoverWindow (envoy_resolve.go:246 at W), which only
	// DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW replaces (cmd/dispatch/boot_config_testing.go:29), and
	// this case's stack leaves it unset.
	r4ListenerTakeoverWindow   = 12 * time.Second
	r4ListenerReasonHolderWait = 10 * time.Second
	r4ListenerReasonErrorWait  = 25 * time.Second
	// r4ListenerReasonRoleWindowBound covers a role window's steps, on W its two sends and two
	// waits, 59 s, and on B and H its two answers, its holder wait and two relay settles, 36 s, and
	// the window's own snapshots.
	r4ListenerReasonRoleWindowBound = 60 * time.Second
	// r4ListenerReasonMaybeStoredWindowBound covers d27-ms's window, on W its send and its error
	// wait, 37 s, and on B and H its answer and the drive to the relay's give-up, 36 s, and the
	// window's own snapshots.
	r4ListenerReasonMaybeStoredWindowBound = 40 * time.Second
)

// r4NativeRoleHolderWaitSQL reads, for message $1, whether its attempt 1 stands pending with no send
// of it under way (r4NativeAttemptIdleSQL): unclaimed, as W leaves an attempt that waits for a role
// holder, or claimed by B's relay while its intent waits for a later try.
func r4NativeRoleHolderWaitSQL(t *testing.T, pool r4FactReader) string {
	t.Helper()
	return `SELECT d.state = 'pending' AND ` + r4NativeAttemptIdleSQL(t, pool) + ` FROM message_deliveries d WHERE d.message_id = $1 AND d.attempt = 1`
}

// r4ListenerReasonAppLaunch is the budget of a launch of listener-reason's App process up to the
// case's next step: the process's boot to /healthz, its alignment and the App's first rate reading,
// which r4AwaitRateReading waits 30 s for at most; then, after the stack's first launch, the
// sign-in, the seed project, the idle duties' leases and the case's issue, and after a restart the
// wait for the started process's registration and its takes of the stopped one's holds
// (restartHandedOver), each at its first poll where the stopped one released or lapsed the hold.
const r4ListenerReasonAppLaunch = time.Minute

// r4ListenerReasonAppSteps are listener-reason's steps on its stack with the GitHub App, in the
// order the case runs them, for the case's reasons, in order, and its longs long 500 windows. A
// reason's three windows, its subscriber delete's, its message's and the message's retry's, are one
// step, so a process a restart launches serves a reason's delete first, as the stack's first
// process does. The first role window's step also holds the setup of the role keys and sessions
// the role windows need, whose relay subscription waits 5 s at most for its flush. Each window
// counts at its bound.
func r4ListenerReasonAppSteps(reasons []string, longs int) []r4AppGroupStep {
	var steps []r4AppGroupStep
	for _, reason := range reasons {
		steps = append(steps, r4AppGroupStep{name: reason, budget: 3 * identifierWindowSpanBound})
	}
	steps = append(steps,
		r4AppGroupStep{name: "d27-rnk-pref", budget: 5*time.Second + r4ListenerReasonRoleWindowBound},
		r4AppGroupStep{name: "d27-rnk-bare", budget: r4ListenerReasonRoleWindowBound},
		r4AppGroupStep{name: "d27-ms", budget: r4ListenerReasonMaybeStoredWindowBound},
		r4AppGroupStep{name: "resumed", budget: identifierWindowSpanBound},
	)
	for range longs {
		steps = append(steps, r4AppGroupStep{name: "long-500", budget: identifierWindowSpanBound})
	}
	return append(steps, r4AppGroupStep{name: "long-503", budget: identifierWindowSpanBound})
}

// TestIdentifierListenerReasonWindowsWaitOnlyForAReportWithinTheirBound holds each bound
// listener-reason's postAndWaitErr windows name, the role windows' (r4ListenerReasonRoleWindowBound)
// and d27-ms's (r4ListenerReasonMaybeStoredWindowBound), to the steps it covers, which outlast the
// default bound, and the settle that readies such a window to a listener_ready report due within
// that bound plus identifierReadyLeadMargin: it waits for one due then, and for none due a second
// later or minutes off, past the window's end.
func TestIdentifierListenerReasonWindowsWaitOnlyForAReportWithinTheirBound(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	lastFor := func(dueIn time.Duration) time.Time { return now.Add(dueIn - idRefListenerReadyInterval) }
	for _, c := range []struct {
		window       string
		bound, steps time.Duration
	}{
		{"role", r4ListenerReasonRoleWindowBound, 2*r4ListenerTakeoverWindow + r4ListenerReasonHolderWait + r4ListenerReasonErrorWait},
		{"role on B and H", r4ListenerReasonRoleWindowBound, 2*r4NativeRelayAnswerWait + r4ListenerReasonHolderWait + 2*r4NativeRelaySettleBound(1)},
		{"d27-ms", r4ListenerReasonMaybeStoredWindowBound, r4ListenerTakeoverWindow + r4ListenerReasonErrorWait},
		{"d27-ms on B and H", r4ListenerReasonMaybeStoredWindowBound,
			r4NativeRelayAnswerWait + r4NativeRelayTriesBound(r4NativeResendTries) + r4NativeRelaySettleBound(r4NativeResendTries)},
	} {
		if c.bound < c.steps {
			t.Errorf("the %s window bound %s does not cover its steps, %s", c.window, c.bound, c.steps)
		}
		if c.steps <= identifierWindowSpanBound {
			t.Errorf("the %s window's steps, %s, fit the default bound %s, which needs no longer one", c.window, c.steps, identifierWindowSpanBound)
		}
		lead := identifierSettleReadyLead(false, c.bound)
		edge := c.bound + identifierReadyLeadMargin
		if until, owed := identifierListenerReadyOwed(lastFor(edge), now, lead); !owed || until != edge {
			t.Errorf("the %s window's settle does not wait for a report due at its bound plus the margin, %s: owed=%t until=%s", c.window, edge, owed, until)
		}
		for _, dueIn := range []time.Duration{edge + time.Second, idRefListenerReadyInterval - 30*time.Second} {
			if _, owed := identifierListenerReadyOwed(lastFor(dueIn), now, lead); owed {
				t.Errorf("the %s window's settle waits for a report due in %s, past its bound plus the margin, %s", c.window, dueIn, edge)
			}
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
			name: "control-lf", rawReason: "OPAQLFAA\nOPAQLFBB",
			wantProj: "OPAQLFAA\nOPAQLFBB",
		},
		{
			name: "mixed-cr-crlf", rawReason: "envoy listener: OPAQMXAA\rMID\r\nOPAQMXBB",
			wantProj: "envoy listener: " + r4NativeLoneCRWords,
			leftTok:  "OPAQMXAA", rightTok: "OPAQMXBB", hasLoneCR: true,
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

	type reasonCaseObs struct {
		msgErr         string
		retryRespErr   string
		retryDBErr     string
		writeEnvoyObs  identifierObservedAnswer
		writeEnvoyLogs []string
		writeEnvoyLog  r4OutputsSideLogs
		logs           []string
		// The R4 windows of the message the reason reaches and of its retry, each through the
		// attempt's stored error, the answers of those two requests, and by answer the
		// write_recipients the case's inputs predict for them (r4NativeListenerReasonPredictions).
		messageEffects, retryEffects *identifierRequestEffectDelta
		messageObs, retryObs         identifierObservedAnswer
		predicted                    map[string]identifierWToBPrediction
	}
	const (
		rnkPrefL = "RNKOPAA"
		rnkPrefR = "RNKOPBB"
		rnkBareL = "RNKBRAA"
		rnkBareR = "RNKBRBB"
	)
	type agedRetryObs struct {
		msgID      string
		agedAt     time.Time
		answeredAt time.Time
		retryObs   identifierObservedAnswer
		row        r4TableRow
		window     identifierTimeWindow
		retryLog   r4OutputsRequestLog
		recipients expectedWriteRecipients
	}
	type d27RoleObs struct {
		reasons           map[string]reasonCaseObs
		rnkPrefErr        string
		rnkBareErr        string
		rnkPrefAged       agedRetryObs
		rnkBareAged       agedRetryObs
		rnkPrefCalls      int
		rnkBareCalls      int
		msErr             string
		msCalls           int
		resumedState      string
		resumedPinnedSess string
		resumedSendCalls  int
		long500Errs       map[string]string
		long503Err        string
		prcloseWarnLine   string
		prcloseWindow     identifierTimeWindow
		// prcloseIssue is the prclose issue as each side's API read it before the advance step,
		// whose answer and window copy its created_at and primary_artifact_id.
		prcloseIssue r4NativeIssueRead
		native       r4NativeLogs
		// windows holds the R4 window of each request whose outcome the case compares by its
		// stored text, each through the state the case waits for; predicted, by answer, the
		// write_recipients the case's inputs predict for each window's write, plans the attempts
		// they plan for a window whose message goes to a session, and nested, by window, the
		// answers whose requests run inside that window (the role_not_kept windows' aged Retry).
		windows   r4Observation
		predicted map[string]identifierWToBPrediction
		plans     map[string][]identifierWToBPlannedAttempt
		nested    map[string][]string
	}

	longCases := map[string]string{
		"ordinary": strings.Repeat("safe-reason-chunk-", 5000),
		"lf":       strings.Repeat("safe-lf-chunk-\n", 5000),
		"crlf":     strings.Repeat("safe-crlf-chunk-\r\n", 4500),
		"literal":  strings.Repeat(`safe-lit-chunk-\r`, 5000),
	}
	reasons := make([]string, len(cases))
	for i, tc := range cases {
		reasons[i] = tc.name
	}
	// Planned once, from budgets alone, so W, B and H restart their App process before the same step.
	appPlan, err := r4PlanAppGroup(r4ListenerReasonAppLaunch, r4ListenerReasonAppLaunch, r4ListenerReasonAppSteps(reasons, len(longCases)))
	if err != nil {
		t.Fatalf("listener-reason App group plan: %v", err)
	}

	raw := r4ExpectsRaw(h)

	probe := func(t *testing.T, role string, input identifierRoleInput) d27RoleObs {
		t.Helper()
		gh := r4NativeStartGitHubStandIn(t, "acme/d27-prclose")
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d27",
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv:        map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "1h"},
		})
		defer eph.stop(t)
		mark := r4NativeLogMarkOf(eph.Stack)
		app := appPlan.run()
		appStep := func(name string) {
			t.Helper()
			restart, line, err := app.before(name, time.Since(eph.Stack.githubWindowStart))
			if err != nil {
				t.Fatalf("%s listener-reason App group: %v", role, err)
			}
			if !restart {
				return
			}
			t.Logf("App entry group r4/listener-reason role=%s %s", eph.Stack.Role, line)
			record, err := eph.restartHandedOver(t)
			if err != nil {
				t.Fatalf("%s listener-reason App process restart before %s: %v", role, name, err)
			}
			t.Logf("r4/listener-reason role=%s: %s", eph.Stack.Role, record)
		}

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D27 opaque reasons")
		out := d27RoleObs{
			reasons:     map[string]reasonCaseObs{},
			long500Errs: map[string]string{},
			windows:     r4Observation{Role: role},
			predicted:   map[string]identifierWToBPrediction{},
			plans:       map[string][]identifierWToBPlannedAttempt{},
			nested:      map[string][]string{},
		}

		for _, tc := range cases {
			appStep(tc.name)
			sid := "r4-d27-" + tc.name
			eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodGet && (strings.HasPrefix(r.URL.Path, "/v1/registry/"+sid) || strings.HasPrefix(r.URL.Path, "/v1/interests/"+sid)) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": tc.rawReason})
					return true
				}
				return false
			})

			weAns, weObs, weLogs, weLog := r4OutputsSendLogged(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodDelete, Path: "/api/v1/issues/" + issueKey + "/subscribers/" + sid,
				Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d27-we-" + role + "-" + tc.name),
			}, "/api/v1/issues/{key}/subscribers/{session_id}")
			weSide := newR4OutputsSideLogs()
			weSide.logs["we"] = weLog
			weSide.id("issues.key", issueKey)
			if weAns.status != http.StatusServiceUnavailable {
				t.Fatalf("%s %s writeEnvoyError status=%d, want 503", role, tc.name, weAns.status)
			}

			msgBody, _ := json.Marshal(map[string]any{
				"body":     "D27 opaque reason message",
				"target":   "session:" + sid,
				"delivery": "aside",
			})
			messageWindow := beginR4Window(t, eph.Stack.Pool, role+" reason message")
			ans, messageObs, logs := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(msgBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d27-" + role + "-" + tc.name),
			})
			if ans.status != http.StatusCreated {
				t.Fatalf("%s %s create message status=%d", role, tc.name, ans.status)
			}
			var created struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(ans.body, &created)
			// B's relay tries the stub's 503 again until the intent's bound
			// (r4NativeListenerReasonPlans): the case drives it to give the attempt up.
			r4NativeDriveRelayGiveUp(t, eph.Stack, tc.name+" message", r4NativeGiveUp{messageID: created.ID, attempt: 1, minTries: 1})
			var errText *string
			r4NativeWaitUntil(t, 10*time.Second, role+" "+tc.name+" message_deliveries.error", func() bool {
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT error FROM message_deliveries WHERE message_id = $1 ORDER BY attempt ASC LIMIT 1`,
					created.ID).Scan(&errText) == nil && errText != nil && *errText != ""
			})
			messageEffects := messageWindow.end(t)

			retryBody, _ := json.Marshal(map[string]any{"delivery": "aside"})
			retryWindow := beginR4Window(t, eph.Stack.Pool, role+" reason retry")
			retryAns, retryObs, retryLogs := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/messages/" + created.ID + "/deliveries", Body: string(retryBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d27-retry-" + role + "-" + tc.name),
			})
			if retryAns.status != http.StatusCreated {
				t.Fatalf("%s %s retry message status=%d", role, tc.name, retryAns.status)
			}
			var retryResp struct {
				Error *string `json:"error"`
			}
			_ = json.Unmarshal(retryAns.body, &retryResp)
			// W answers the Retry's failed attempt with its error; B and H answer it pending, their
			// relay trying the stub's 503 again (r4NativeListenerReasonPlans).
			if !r4NativeRelays(t, eph.Stack.Pool) && (retryResp.Error == nil || *retryResp.Error == "") {
				t.Fatalf("%s %s message Retry response missing error field", role, tc.name)
			}
			var retryRespErr string
			if retryResp.Error != nil {
				retryRespErr = *retryResp.Error
			}
			r4NativeDriveRelayGiveUp(t, eph.Stack, tc.name+" retry", r4NativeGiveUp{messageID: created.ID, attempt: 2, minTries: 1})
			var retryDBPtr *string
			if err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT error FROM message_deliveries WHERE message_id = $1 AND attempt = 2`,
				created.ID).Scan(&retryDBPtr); err != nil || retryDBPtr == nil || *retryDBPtr == "" {
				t.Fatalf("%s %s message Retry attempt 2 DB error missing: %v", role, tc.name, err)
			}
			retryEffects := retryWindow.end(t)

			out.reasons[tc.name] = reasonCaseObs{
				msgErr:         *errText,
				retryRespErr:   retryRespErr,
				retryDBErr:     *retryDBPtr,
				writeEnvoyObs:  weObs,
				writeEnvoyLogs: weLogs,
				writeEnvoyLog:  weSide,
				logs:           append(logs, retryLogs...),
				messageEffects: messageEffects,
				retryEffects:   retryEffects,
				messageObs:     messageObs,
				retryObs:       retryObs,
				predicted:      r4NativeListenerReasonPredictions(created.ID, sid),
			}
		}

		const (
			msL        = "MSOPAA"
			msR        = "MSOPBB"
			rnkPrefSid = "r4-d27-rnk-pref-session"
			rnkBareSid = "r4-d27-rnk-bare-session"
			msSid      = "r4-d27-ms-session"
			resumedSid = "r4-d27-resumed-session"
		)
		appStep("d27-rnk-pref")
		// Consumer delivery needs a relay subscriber; without one the native probe reports a stopped session.
		relay, err := eph.Stack.Probes.NATSConn.Subscribe(bus.DeliverSubject(resumedSid), func(msg *natsgo.Msg) {
			if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
				_ = msg.Respond(nil)
			}
		})
		if err != nil {
			t.Fatalf("%s subscribe resumed session relay: %v", role, err)
		}
		defer relay.Unsubscribe()
		if err := eph.Stack.Probes.NATSConn.FlushTimeout(5 * time.Second); err != nil {
			t.Fatalf("%s flush resumed session relay: %v", role, err)
		}
		for _, sid := range []string{rnkPrefSid, rnkBareSid, msSid, resumedSid} {
			if reg := r4NativeRegisterSession(t, eph.Stack, sid, map[string]any{"capabilities": []string{"aside"}}); reg.status != http.StatusOK {
				t.Fatalf("%s register %s status=%d", role, sid, reg.status)
			}
		}
		for roleName, sid := range map[string]string{
			"r4-d27-rnk-pref-role": rnkPrefSid,
			"r4-d27-rnk-bare-role": rnkBareSid,
			"r4-d27-ms-role":       msSid,
		} {
			r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
				"holder_session_id": sid,
				"claimed_at":        time.Now().UnixMilli(),
			})
		}

		var rnkPrefCalls, rnkBareCalls, msCalls, resumedCalls atomic.Int64
		eph.ListenerProxy.SetIntercept(r4AnswersInPlace(t, eph.Stack, func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
				raw, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(strings.NewReader(string(raw)))
				var req struct {
					TargetSession string `json:"target_session"`
				}
				_ = json.Unmarshal(raw, &req)
				switch req.TargetSession {
				case rnkPrefSid:
					rnkPrefCalls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]string{
						"code":  "role_not_kept",
						"error": "envoy listener: " + rnkPrefL + "\r" + rnkPrefR,
					})
					return true
				case rnkBareSid:
					rnkBareCalls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]string{
						"code":  "role_not_kept",
						"error": rnkBareL + "\r" + rnkBareR,
					})
					return true
				case msSid:
					msCalls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					_ = json.NewEncoder(w).Encode(map[string]string{
						"code":  "maybe_stored",
						"error": msL + "\r" + msR,
					})
					return true
				case resumedSid:
					if resumedCalls.Add(1) == 1 {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusNotFound)
						_ = json.NewEncoder(w).Encode(map[string]string{
							"error": "no live session RESUMAA\rRESUMBB",
						})
						return true
					}
					return false
				}
			}
			return false
		}))

		// postAndWaitErr sends a message to target, a role whose claim the case seeded for holder,
		// whose send the stub refuses (r4NativeListenerReasonRoleAttempt).
		postAndWaitErr := func(target, holder, tag, rowKey, retryAnswer string, roleNotKept bool, counter *atomic.Int64) (string, int, agedRetryObs) {
			body, _ := json.Marshal(map[string]any{"body": tag, "target": target, "delivery": "aside"})
			bound := r4ListenerReasonMaybeStoredWindowBound
			if roleNotKept {
				bound = r4ListenerReasonRoleWindowBound
			}
			window := beginR4WindowWithin(t, eph.Stack.Pool, role+" "+tag, bound)
			a, aObs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(body),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent(tag + "-" + role),
			})
			if a.status != http.StatusCreated {
				t.Fatalf("%s %s create status=%d", role, tag, a.status)
			}
			var outID struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(a.body, &outID)
			firstCalls := int(counter.Load())
			var aged agedRetryObs
			if roleNotKept {
				waitSQL := r4NativeRoleHolderWaitSQL(t, eph.Stack.Pool)
				r4NativeWaitUntil(t, r4ListenerReasonHolderWait, role+" "+tag+" awaiting role holder", func() bool {
					var waits bool
					return eph.Stack.Pool.QueryRow(context.Background(), waitSQL, outID.ID).Scan(&waits) == nil && waits
				})
				firstCalls = int(counter.Load())
				// Age created_at past roleHolderWait = roleholder.KeptRoleWindow, which W's Retry
				// (awaitRoleHolder, api/message_delivery.go:973-981 at W) and B's relay
				// (intentShouldRetry, api/relay_intent.go:340-343 at B d00d0711 and H) read by
				// Postgres's clock with no test hook, identically on every side before the compared retry.
				var agedCreatedAt time.Time
				if err := eph.Stack.Pool.QueryRow(context.Background(),
					`UPDATE message_deliveries SET created_at = now() - interval '2 hours' WHERE message_id = $1 AND attempt = 1 RETURNING created_at`, outID.ID).Scan(&agedCreatedAt); err != nil {
					t.Fatalf("%s %s age role_not_kept attempt: %v", role, tag, err)
				}
				// B's relay keeps the aged attempt claimed, so a Retry now would open attempt 2
				// beside it (recordPendingMessageDelivery, api/message_delivery.go:410-460 at B
				// d00d0711), whose newer intent keeps attempt 1's from the relay's pass
				// (newerPendingIntentSQL, outbox/intents.go:107-124); its next try finds the hour
				// passed and settles it failed, as W's Retry does.
				r4NativeAwaitRelayFailure(t, eph.Stack, tag+" aged attempt", r4NativeGiveUp{messageID: outID.ID, attempt: 1})
				retryStart := time.Now().UTC()
				eventsBefore := r4NativeEventsHighWater(t, eph.Stack)
				retryBody, _ := json.Marshal(map[string]any{"delivery": "aside"})
				retryReq := identifierBuiltRequest{
					Method: http.MethodPost, Path: "/api/v2/messages/" + outID.ID + "/deliveries", Body: string(retryBody),
					Credential: credPersonCookie, UserAgent: h.nextUserAgent(tag + "-settle-" + role),
				}
				rAns, rObs, _, rLog := r4OutputsSendLogged(t, eph.Stack, retryReq, "/api/v2/messages/{id}/deliveries")
				aged.retryLog = rLog
				if rAns.status != http.StatusCreated {
					t.Fatalf("%s %s aged retry status=%d", role, tag, rAns.status)
				}
				aged.msgID = outID.ID
				aged.agedAt = agedCreatedAt
				aged.retryObs = rObs
				aged.window = identifierTimeWindow{Start: retryStart, End: time.Now().UTC()}
				aged.recipients = r4NativeRetryWriteRecipients(t, eph.Stack, outID.ID, strings.TrimPrefix(target, "role:"), eventsBefore)
				var answered struct {
					Attempt int64 `json:"attempt"`
				}
				if err := json.Unmarshal(rAns.body, &answered); err != nil {
					t.Fatalf("%s %s decode the aged retry's attempt: %v", role, tag, err)
				}
				if err := eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT created_at FROM message_deliveries WHERE message_id = $1 AND attempt = $2`, outID.ID, answered.Attempt).Scan(&aged.answeredAt); err != nil {
					t.Fatalf("%s %s read the commit time of the attempt the aged retry answered: %v", role, tag, err)
				}
				// On B and H the Retry opens attempt 2, which meets role_not_kept again and which the
				// relay would try for an hour: aged as attempt 1 was, its next try fails it inside the
				// window.
				if r4NativeRelays(t, eph.Stack.Pool) {
					var retried time.Time
					if err := eph.Stack.Pool.QueryRow(context.Background(),
						`UPDATE message_deliveries SET created_at = now() - interval '2 hours' WHERE message_id = $1 AND attempt = 2 AND state = 'pending' RETURNING created_at`, outID.ID).Scan(&retried); err != nil {
						t.Fatalf("%s %s age the Retry's role_not_kept attempt: %v", role, tag, err)
					}
					r4NativeAwaitRelayFailure(t, eph.Stack, tag+" Retry's aged attempt", r4NativeGiveUp{messageID: outID.ID, attempt: 2})
				}
				out.nested["window:"+tag] = []string{retryAnswer}
				out.predicted[retryAnswer] = r4NativeListenerReasonAgedRetry(outID.ID, target, holder)
			} else {
				// d27-ms's maybe_stored is a failure B's relay tries again until the intent's bound:
				// the case drives it to give the attempt up once it has sent it again.
				r4NativeDriveRelayGiveUp(t, eph.Stack, tag, r4NativeGiveUp{messageID: outID.ID, attempt: 1, minTries: r4NativeResendTries})
			}
			// The aged attempt 1, which W's Retry resumes and settles and B's relay settles before the
			// Retry opens its own, holds the error, as d27-ms's one attempt does.
			var errPtr *string
			var settledState string
			var settledCreatedAt time.Time
			r4NativeWaitUntil(t, r4ListenerReasonErrorWait, role+" "+tag+" message_deliveries.error", func() bool {
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT state, error, created_at FROM message_deliveries WHERE message_id = $1 AND attempt = 1`, outID.ID).Scan(&settledState, &errPtr, &settledCreatedAt) == nil && errPtr != nil && *errPtr != ""
			})
			r4NativeObserveWindowAnswer(&out.windows, tag, aObs, window.end(t))
			out.plans["window:"+tag], out.predicted["window:"+tag] = r4NativeMessagePlanFor(outID.ID, target, holder, r4NativeListenerReasonRoleAttempt())
			if roleNotKept {
				if !settledCreatedAt.Equal(aged.agedAt) {
					t.Errorf("%s %s settled created_at=%s, want aged %s", role, tag, settledCreatedAt.UTC().Format(time.RFC3339Nano), aged.agedAt.UTC().Format(time.RFC3339Nano))
				}
				aged.row = r4TableRow{
					Key: rowKey,
					Columns: map[string]any{
						"message_id": outID.ID,
						"state":      settledState,
						"error":      *errPtr,
						"created_at": settledCreatedAt.UTC().Format(time.RFC3339Nano),
					},
				}
			} else {
				firstCalls = int(counter.Load())
			}
			return *errPtr, firstCalls, aged
		}

		out.rnkPrefErr, out.rnkPrefCalls, out.rnkPrefAged = postAndWaitErr("role:r4-d27-rnk-pref-role", rnkPrefSid, "d27-rnk-pref", "route=rnk-pref", "rnk_pref_retry", true, &rnkPrefCalls)
		appStep("d27-rnk-bare")
		out.rnkBareErr, out.rnkBareCalls, out.rnkBareAged = postAndWaitErr("role:r4-d27-rnk-bare-role", rnkBareSid, "d27-rnk-bare", "route=rnk-bare", "rnk_bare_retry", true, &rnkBareCalls)
		appStep("d27-ms")
		out.msErr, out.msCalls, _ = postAndWaitErr("role:r4-d27-ms-role", msSid, "d27-ms", "", "", false, &msCalls)
		appStep("resumed")
		resBody, _ := json.Marshal(map[string]any{"body": "resumed attempt", "target": "session:" + resumedSid, "delivery": "aside"})
		resWindow := beginR4Window(t, eph.Stack.Pool, role+" resumed attempt")
		resAns, resObs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(resBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d27-resumed-" + role),
		})
		if resAns.status != http.StatusCreated {
			t.Fatalf("%s resumed message create status=%d", role, resAns.status)
		}
		var resID struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(resAns.body, &resID)
		r4NativeWaitUntil(t, 12*time.Second, role+" resumed attempt settles sent", func() bool {
			return eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT state, coalesce(session_id, '') FROM message_deliveries WHERE message_id = $1 ORDER BY attempt DESC LIMIT 1`,
				resID.ID).Scan(&out.resumedState, &out.resumedPinnedSess) == nil && out.resumedState == "sent"
		})
		r4NativeObserveWindowAnswer(&out.windows, "resumed", resObs, resWindow.end(t))
		// The stub refuses the first try as no live session, which B's relay tries again a second
		// later inside the take-over window (intentShouldRetry, internal/dispatch/api/relay_intent.go:
		// 345-352 at B d00d0711; retry.Delay, retry/retry.go:34-36), after the create's one-second
		// wait for the relay ended (relayOutcomeBound, api/delivery_intent_wait.go:14,81): the answer
		// names attempt 1 pending for resumedSid, and that later try sends it (the wait above).
		resumedPlan := identifierWToBPlannedAttempt{Attempt: 1, Delivery: "aside", State: "pending"}
		out.plans["window:resumed"] = []identifierWToBPlannedAttempt{resumedPlan}
		out.predicted["window:resumed"] = r4NativeMessageWritePrediction(resID.ID, true, "session:"+resumedSid, resumedSid, resumedPlan)
		out.resumedSendCalls = int(resumedCalls.Load())

		eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
			for name, reason := range longCases {
				if strings.HasPrefix(r.URL.Path, "/v1/interests/r4-long-500-"+name) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
					return true
				}
			}
			if strings.HasPrefix(r.URL.Path, "/v1/interests/r4-long-503") {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": longCases["ordinary"]})
				return true
			}
			return false
		})
		for name, reason := range longCases {
			appStep("long-500")
			window := beginR4Window(t, eph.Stack.Pool, role+" long 500")
			ans500, obs500, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodDelete, Path: "/api/v1/issues/" + issueKey + "/subscribers/r4-long-500-" + name,
				Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d27-long500-" + name + "-" + role),
			})
			r4NativeObserveWindowAnswer(&out.windows, "long-500-"+name, obs500, window.end(t))
			_, err500 := r4NativeJSONErrorField(t, ans500.body)
			if !strings.Contains(err500, reason) {
				t.Errorf("%s long 500 %s reason was unexpectedly truncated", role, name)
			}
			out.long500Errs[name] = err500
		}
		appStep("long-503")
		long503Window := beginR4Window(t, eph.Stack.Pool, role+" long 503")
		ans503, obs503, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
			Method: http.MethodDelete, Path: "/api/v1/issues/" + issueKey + "/subscribers/r4-long-503",
			Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d27-long503-" + role),
		})
		r4NativeObserveWindowAnswer(&out.windows, "long-503", obs503, long503Window.end(t))
		_, err503 := r4NativeJSONErrorField(t, ans503.body)
		if strings.Contains(err503, longCases["ordinary"]) {
			t.Errorf("%s 64 KiB 503 identity-body re-read unexpectedly decoded an oversized reason", role)
		}
		out.long503Err = err503
		line, err := app.end(time.Since(eph.Stack.githubWindowStart))
		if err != nil {
			t.Fatalf("%s listener-reason App group: %v", role, err)
		}
		t.Logf("App entry group r4/listener-reason role=%s %s", eph.Stack.Role, line)

		eph.ListenerProxy.SetIntercept(nil)
		sends := []string{rnkPrefSid, rnkBareSid, msSid, resumedSid}
		for _, tc := range cases {
			sends = append(sends, "r4-d27-"+tc.name)
		}
		out.native = mark.collect(t, nil, r4NativeListenerLog(r4NativeLogSend, "target_session", sends...))

		// The stack holds the delivery-reconcile lease as it holds every idle duty's, so each tick of
		// the reconcile, which ticks every second here (DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL,
		// boot_config_testing.go:34 at W 6cece6d2, :38 at B ccd91893 and H, set by
		// startup_delivery.go:45-46 at all three into RunJittered, whose ticks run leasedPass,
		// reconcile.go:166 and :177-178 at W, :168 and :179-180 at B and H), is skipped until the
		// prclose window gives the lease back for exactly one pass of the product's own loop
		// (r4OnePass).
		prCloseEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d27-prclose",
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s",
				"DISPATCH_CLOSE_PULL_REQUESTS":              "on",
			},
		})
		defer prCloseEph.stop(t)
		onePass := newR4OnePass(prCloseEph.Stack, "delivery-reconcile")
		prCloseEph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") {
				onePass.inPass()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "envoy listener: PRCLSAA\rPRCLSBB"})
				return true
			}
			return false
		})
		// Seed a priority-linked idle open PR claimed by a session so prclose's R2 idle check reads Envoy.Session.
		if ans := r4NativePutDeliverySettings(t, prCloseEph.Stack, "acme/d27-prclose", ".github/workflows/deploy.yml", ".github/workflows/pr-checks.yml"); ans.status != http.StatusOK {
			t.Fatalf("%s d27 prclose put delivery settings status=%d", role, ans.status)
		}
		prIssue := r4NativeCreateIssue(t, prCloseEph.Stack, "D27 prclose idle PR")
		prioBody, _ := json.Marshal(map[string]any{"id": "d27-prclose-prio", "title": "D27 priority"})
		_, prioObs := r4NativeSetupSend(t, prCloseEph.Stack, "priority for prclose", http.StatusCreated, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/priorities", Body: string(prioBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d27-prio-" + role),
		})
		issueRead, _, _ := prCloseEph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/issues/" + prIssue,
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d27-issue-read-" + role),
		})
		if issueRead.status != http.StatusOK {
			t.Fatalf("%s read the prclose issue status=%d", role, issueRead.status)
		}
		prcloseRead, err := r4NativeDecodeIssueRead(issueRead.body)
		if err != nil {
			t.Fatalf("%s read the prclose issue: %v", role, err)
		}
		out.prcloseIssue = prcloseRead
		advBody, _ := json.Marshal(map[string]any{"advances": []string{"d27-prclose-prio"}, "status": "in_progress"})
		_, advObs := r4NativeSetupSend(t, prCloseEph.Stack, "advance priority on prclose issue", http.StatusOK, identifierBuiltRequest{
			Method: http.MethodPatch, Path: "/api/v1/issues/" + prIssue, Body: string(advBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d27-adv-" + role),
		})
		if out.windows.Answers == nil {
			out.windows.Answers = map[string]identifierObservedAnswer{}
		}
		out.windows.Answers["setup:priority"], out.windows.Answers["setup:advance"] = prioObs, advObs
		// A person's priority and the person's status change of an issue that has no route and no
		// claim yet each reach nobody: one priority.updated and one issue.updated event.
		out.predicted["setup:priority"] = wtobPredictEvents(wtobPredictedEventOf("priority.updated"))
		out.predicted["setup:advance"] = wtobPredictEvents(wtobPredictedEventOf("issue.updated"))
		if _, err := prCloseEph.Stack.Pool.Exec(context.Background(), `
			UPDATE issues SET claimed_by = '{"kind":"session","id":"r4-d27-prclose-sess"}'::jsonb, claimed_at = now()
			WHERE key = $1
		`, prIssue); err != nil {
			t.Fatalf("%s seed working claim for prclose: %v", role, err)
		}
		// The head is seeded before the window: on B and H its insert marks the issue's check states
		// owed (check_states_owe_head), and the settle that appends the issue's check.state_changed
		// event and writes its check_state_sets and check_state_serials rows is then setup the
		// window's opening waits out (r4AwaitDuePasses), not an effect of the pass the window holds.
		if _, err := prCloseEph.Stack.Pool.Exec(context.Background(), `
			INSERT INTO pull_request_heads (repo, number, head_sha, state, issue_key, url, event_at)
			VALUES ('acme/d27-prclose', 42, '0123456789abcdef0123456789abcdef01234567', 'open', $1, 'https://github.com/acme/d27-prclose/pull/42', now() - interval '10 days')
		`, prIssue); err != nil {
			t.Fatalf("%s seed idle pull_request_heads for prclose: %v", role, err)
		}
		passMark := len(prCloseEph.Stack.Process.Output.String())
		prcloseWindow := beginR4Window(t, prCloseEph.Stack.Pool, role+" prclose pass")
		prcloseStart := time.Now().UTC().Add(-identifierWindowMargin)
		// Started inside the window, while the stack still holds the reconcile's lease, the record
		// holds the one pass the window gives the lease back for, and none of the passes the stack's
		// own loop ran as the process booted, before the stack held the lease (closeWindow).
		prclosePass := identifierReconcilePassStart(t, prCloseEph.Stack, identifierPassScopes{SearchRepo: gh.repo, Shown: r4NativeShownWorkflowPath(raw, role), Backfills: true}, gh)
		prclosePass.launched(prCloseEph.Stack)
		onePass.drive(t, role+" prclose")
		// The window's one pass logs this line as it reads the idle head.
		r4NativeWaitUntil(t, 20*time.Second, role+" prclose Envoy unavailable WARN logged", func() bool {
			for _, line := range strings.Split(prCloseEph.Stack.Process.Output.String(), "\n") {
				if strings.Contains(line, "dispatch pull request close: no more idle closes; cannot read session liveness") {
					out.prcloseWarnLine = line
					return true
				}
			}
			return false
		})
		out.prcloseWindow = identifierTimeWindow{Start: prcloseStart, End: time.Now().UTC().Add(identifierWindowMargin)}
		prCloseEph.ListenerProxy.SetIntercept(nil)
		r4ObserveWindow(&out.windows, "prclose", prcloseWindow.end(t))
		prclosePass.closeWindow()
		identifierObservePassWindow(t, &out.windows, "window:prclose", prclosePass, nil)
		passes := func() string { return prCloseEph.Stack.Process.Output.String()[passMark:] }
		r4NativeWaitUntil(t, 10*time.Second, role+" prclose pass's duty line", func() bool {
			return r4LeasedPassesIn(passes(), "delivery-reconcile") > 0
		})
		if err := r4OnePassIn(passes(), "delivery-reconcile"); err != nil {
			t.Errorf("%s prclose window: %v", role, err)
		}

		return out
	}

	// The head is compared with B, or in production mode, which runs no B, with W.
	var wOut, bOut *d27RoleObs
	var left d27RoleObs
	var leftRole string
	if identifierRunsWarning(h) {
		w := probe(t, "W", h.Inputs.Warning)
		wOut, left, leftRole = &w, w, "W"
	}
	if identifierRunsBase(h) {
		b := probe(t, "B", h.Inputs.Base)
		bOut, left, leftRole = &b, b, "B"
	}
	hOut := probe(t, "H", h.Inputs.Head)
	compareWriteEnvoyError := func(tc reasonCase, bh r4ComparisonConfig) {
		t.Helper()
		l, hd := left.reasons[tc.name], hOut.reasons[tc.name]
		observed := func(role string, c reasonCaseObs) r4Observation {
			obs := r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{"we": c.writeEnvoyObs, "message": c.messageObs, "retry": c.retryObs}}
			r4ObserveWindow(&obs, "message", c.messageEffects)
			r4ObserveWindow(&obs, "retry", c.retryEffects)
			return r4OutputsWithLogs(obs, c.writeEnvoyLog)
		}
		lObs, hObs := observed(leftRole, l), observed("H", hd)
		var wb r4ComparisonConfig
		var wObs, bObs *r4Observation
		if wOut != nil {
			o := observed("W", wOut.reasons[tc.name])
			wObs = &o
		}
		if bOut != nil {
			bObs = &lObs
			if wOut != nil {
				r4OutputsSideConfig(t, &wb, wOut.reasons[tc.name].writeEnvoyLog, l.writeEnvoyLog, false)
				r4BindWindows(&wb, *wObs, lObs)
				r4NativeBindAnswerValues(&wb, *wObs, lObs)
				wb = r4NativeListenerReasonWToB(wb, l.predicted)
			}
		}
		r4OutputsSideConfig(t, &bh, l.writeEnvoyLog, hd.writeEnvoyLog, true)
		r4BindWindows(&bh, lObs, hObs)
		r4NativeBindAnswerValues(&bh, lObs, hObs)
		if tc.hasLoneCR {
			// The attempt row and receipt each window wrote keep the reason as the answer does.
			project := func(bVal string) (string, error) {
				if !strings.Contains(bVal, tc.rawReason) {
					return "", fmt.Errorf("%s stored reason holds no raw reason", leftRole)
				}
				return strings.ReplaceAll(bVal, tc.rawReason, tc.wantProj), nil
			}
			var sources []r4EffectCopySource
			for _, c := range r4WindowCopies(lObs, hObs, []string{"message_deliveries", "delivery_intents", "events"}, "error", "last_error", "payload.error") {
				if value, _ := c.value.(string); strings.Contains(value, tc.rawReason) {
					bh.TablePermissions = append(bh.TablePermissions, r4TablePermission{RuleID: "D27", Location: c.location(), Check: r4NativeExactStringPerm("D27", "", project).Check})
					sources = append(sources, r4EffectCopySource{RuleID: "D27", Stored: c.location(), Transform: project})
				}
			}
			r4AddEffectCopies(t, &bh, lObs, hObs, sources, r4EventPayloadError)
			// The message and retry answers carry the reason as the attempt row does.
			for _, name := range []string{"message", "retry"} {
				body, err := decodeStrictJSON(lObs.Answers[name].Body)
				if err != nil {
					continue
				}
				answer := bh.AnswerConfigs[name]
				r4NativeEachText("$", body, func(path, text string) {
					if strings.Contains(text, tc.rawReason) {
						answer.R4Permissions = append(answer.R4Permissions, r4NativeExactStringPerm("D27", path, project))
					}
				})
				bh.AnswerConfigs[name] = answer
			}
		}
		caseID := "r4/listener-reason/" + tc.name + "/writeEnvoyError"
		r4NativeAssertHead(t, raw, caseID, wObs, bObs, hObs, wb, bh)
		r4OutputsLogControls(t, caseID, l.writeEnvoyLog.logs, hd.writeEnvoyLog.logs, bh.IDBinder)
	}
	for _, tc := range cases {
		hCase, lCase := hOut.reasons[tc.name], left.reasons[tc.name]
		if tc.hasLoneCR {
			tokens := []identifierSideTokenPair{{FieldID: "reason", Left: tc.leftTok, Right: tc.rightTok}}
			pairs := map[string][2]string{
				"message_deliveries.error": {lCase.msgErr, hCase.msgErr},
				"retry-attempt2.error":     {lCase.retryDBErr, hCase.retryDBErr},
			}
			// B and H answer the Retry pending with no error (r4NativeListenerReasonPlans).
			if lCase.retryRespErr != "" || hCase.retryRespErr != "" {
				pairs["retry-response.error"] = [2]string{lCase.retryRespErr, hCase.retryRespErr}
			}
			if raw {
				for label, pair := range pairs {
					r4RequireRaw(t, "H "+tc.name+" "+label, "D27", pair[0], pair[1])
				}
			} else {
				for label, pair := range pairs {
					got := pair[1]
					if !strings.Contains(got, tc.wantProj) {
						t.Errorf("H %s %s missing expected projection %q", tc.name, label, tc.wantProj)
					}
					if tc.leftTok != "" && strings.Contains(got, tc.leftTok) {
						t.Errorf("H %s %s leaked left side token", tc.name, label)
					}
					if tc.rightTok != "" && strings.Contains(got, tc.rightTok) {
						t.Errorf("H %s %s leaked right side token", tc.name, label)
					}
					if want := strings.ReplaceAll(pair[0], tc.rawReason, tc.wantProj); got != want {
						t.Errorf("H %s %s differs from exact qualified projection of %s (left_sha=%s h_sha=%s want_sha=%s)",
							tc.name, label, leftRole, sha256HexString(pair[0])[:12], sha256HexString(got)[:12], sha256HexString(want)[:12])
					}
				}
			}
			r4NativeAssertShown(t, raw, "r4/listener-reason/"+tc.name+"/writeEnvoyError", "D27",
				r4NativeShown{body: lCase.writeEnvoyObs.Body, header: lCase.writeEnvoyObs.Header, lines: lCase.writeEnvoyLogs},
				r4NativeShown{body: hCase.writeEnvoyObs.Body, header: hCase.writeEnvoyObs.Header, lines: hCase.writeEnvoyLogs}, tokens, nil)
			r4NativeAssertShown(t, raw, "r4/listener-reason/"+tc.name+"/logs", "D27", r4NativeShown{lines: lCase.logs}, r4NativeShown{lines: hCase.logs}, tokens, nil)
			compareWriteEnvoyError(tc, r4ComparisonConfig{
				AnswerConfigs: map[string]identifierComparisonConfig{
					"we": {R4Permissions: []identifierR4Permission{
						r4NativeExactStringPerm("D27", "$.error", func(bVal string) (string, error) {
							if !strings.Contains(bVal, tc.rawReason) {
								return "", fmt.Errorf("%s writeEnvoyError missing rawReason", leftRole)
							}
							return strings.ReplaceAll(bVal, tc.rawReason, tc.wantProj), nil
						}),
					}},
				},
			})
		} else {
			if hCase.msgErr != lCase.msgErr || hCase.retryRespErr != lCase.retryRespErr || hCase.retryDBErr != lCase.retryDBErr {
				t.Errorf("H %s control changed non-lone-CR opaque reason relative to %s", tc.name, leftRole)
			}
			compareWriteEnvoyError(tc, r4ComparisonConfig{})
		}
		if bOut == nil {
			r4OutputsRequireRequestLog(t, "H r4/listener-reason/"+tc.name+"/writeEnvoyError", hCase.writeEnvoyLog.logs["we"])
		}
	}

	if raw {
		r4RequireRaw(t, "H CodeRoleNotKept prefixed stored error", "D27", left.rnkPrefErr, hOut.rnkPrefErr)
		r4RequireRaw(t, "H CodeRoleNotKept bare stored error", "D27", left.rnkBareErr, hOut.rnkBareErr)
	} else {
		if hOut.rnkPrefErr != "envoy listener: "+r4NativeLoneCRWords {
			t.Errorf("H CodeRoleNotKept prefixed stored error=%q, want %q", hOut.rnkPrefErr, "envoy listener: "+r4NativeLoneCRWords)
		}
		if hOut.rnkBareErr != r4NativeLoneCRWords {
			t.Errorf("H CodeRoleNotKept bare stored error=%q, want %q", hOut.rnkBareErr, r4NativeLoneCRWords)
		}
	}
	if hOut.msErr != contracts.StoreUnconfirmedCause {
		t.Errorf("H CodeMaybeStored stored error=%q, want exact contracts.StoreUnconfirmedCause %q", hOut.msErr, contracts.StoreUnconfirmedCause)
	}
	// H's relay sends once per try and tries every role_not_kept answer again while the attempt is
	// younger than roleHolderWait, whatever its reason's prefix (intentMayRetry and
	// intentShouldRetry, internal/dispatch/api/relay_intent.go:336-359 at H): each role window counts
	// its send by the time its attempt waits for the holder.
	if hOut.rnkPrefCalls < 1 || hOut.rnkBareCalls < 1 {
		t.Errorf("H CodeRoleNotKept send counts prefCalls=%d bareCalls=%d, want each role window's send made before its attempt waits for the holder", hOut.rnkPrefCalls, hOut.rnkBareCalls)
	}
	if hOut.msCalls < 2 {
		t.Errorf("H CodeMaybeStored must retry under retryableDeliveryFailure (calls=%d, want >=2)", hOut.msCalls)
	}
	agedIDPaths := map[string]string{
		"$.message_id": "messages.id",
		"$.write_recipients.items[0].attempts[0].item_id": "messages.id",
	}
	agedLogs := func(out d27RoleObs) map[string]r4OutputsRequestLog {
		return map[string]r4OutputsRequestLog{"rnk_pref_retry": out.rnkPrefAged.retryLog, "rnk_bare_retry": out.rnkBareAged.retryLog}
	}
	agedObs := func(role string, out d27RoleObs) r4Observation {
		obs := r4Observation{
			Role: role,
			Answers: map[string]identifierObservedAnswer{
				"rnk_pref_retry": out.rnkPrefAged.retryObs,
				"rnk_bare_retry": out.rnkBareAged.retryObs,
			},
			Tables: map[string][]r4TableRow{
				"message_deliveries": {out.rnkPrefAged.row, out.rnkBareAged.row},
			},
			Window: identifierTimeWindow{Start: out.rnkPrefAged.window.Start, End: out.rnkBareAged.window.End},
		}
		r4OutputsObserveRequestLogs(&obs, agedLogs(out))
		return obs
	}
	// agedBinds are, for l and r, the created_at at(each aged Retry's observation) reads: the one the
	// fixture ages each role_not_kept attempt 1 to (agedAt), or that of the attempt each aged Retry
	// answered (answeredAt), attempt 1 on W, whose Retry settles it, and on B and H the Retry's own
	// attempt 2 (r4NativeListenerReasonAgedRetry).
	agedBinds := func(l, r d27RoleObs, at func(agedRetryObs) time.Time) (pref, bare identifierTimestampBinding) {
		aged := func(l, r agedRetryObs) identifierTimestampBinding {
			return identifierTimestampBinding{SourceColumn: "message_deliveries.created_at", LeftExpected: at(l), RightExpected: at(r), Preexisting: true}
		}
		return aged(l.rnkPrefAged, r.rnkPrefAged), aged(l.rnkBareAged, r.rnkBareAged)
	}
	// roleNotKeptCopies permits, at each copy of a role_not_kept reason in the rows a window of
	// left changed (an attempt's error and its receipt's), H's copy with the answer's slot written
	// as the whole-identifier words, as the answer and the attempt rows are; slots names each
	// answer's slot.
	roleNotKeptCopies := func(left, right r4Observation, slots map[string]string) []r4PermittedTransform {
		var out []r4PermittedTransform
		for _, c := range r4WindowCopies(left, right, []string{"message_deliveries", "delivery_intents", "events"}, "error", "last_error", "payload.error") {
			slot := slots[c.answer]
			if value, _ := c.value.(string); slot != "" && strings.Contains(value, slot) {
				out = append(out, r4PermittedTransform{RuleID: "D27", Location: c.location(), Kind: r4TransformWholeIdentifier, Slot: slot})
			}
		}
		return out
	}
	// agedConfig binds the aged retries' message ids and aged created_at of l and r, and what each
	// retry's own window needs bound from its side's capture (r4BindWindows): the created_at of the
	// message whose delivery frame the retry sends, which the window found before it.
	agedConfig := func(t *testing.T, l, r d27RoleObs) r4ComparisonConfig {
		t.Helper()
		binder := newIdentifierIDBinder()
		if err := binder.BindPair(l.rnkPrefAged.msgID, r.rnkPrefAged.msgID, "messages.id"); err != nil {
			t.Fatalf("bind d27 rnk-pref message id: %v", err)
		}
		if err := binder.BindPair(l.rnkBareAged.msgID, r.rnkBareAged.msgID, "messages.id"); err != nil {
			t.Fatalf("bind d27 rnk-bare message id: %v", err)
		}
		prefRow, bareRow := agedBinds(l, r, func(a agedRetryObs) time.Time { return a.agedAt })
		prefAnswer, bareAnswer := agedBinds(l, r, func(a agedRetryObs) time.Time { return a.answeredAt })
		cfg := r4ComparisonConfig{
			IDBinder: binder,
			AnswerConfigs: map[string]identifierComparisonConfig{
				"rnk_pref_retry": {IDPaths: agedIDPaths, TimestampPaths: map[string]identifierTimestampBinding{"$.created_at": prefAnswer}},
				"rnk_bare_retry": {IDPaths: agedIDPaths, TimestampPaths: map[string]identifierTimestampBinding{"$.created_at": bareAnswer}},
			},
			TableIDPaths: map[string]string{"message_deliveries.message_id": "messages.id"},
			TableTimestamps: map[string]identifierTimestampBinding{
				"table:message_deliveries[route=rnk-pref].created_at": prefRow,
				"table:message_deliveries[route=rnk-bare].created_at": bareRow,
			},
		}
		r4BindWindows(&cfg, agedObs("left", l), agedObs("right", r))
		return cfg
	}
	// Each aged Retry carries no Idempotency-Key, so the right side (B, or the head in production
	// mode, which runs no B) executes it afresh and WB-1's appended write_recipients applies, at
	// the value the fixture determines.
	wbAged := func(t *testing.T, w, r d27RoleObs) r4ComparisonConfig {
		t.Helper()
		cfg := agedConfig(t, w, r)
		r4OutputsRequestLogConfig(&cfg, agedLogs(w), agedLogs(r), false)
		return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
			c.Fixture.AnswerRecipients = map[string]expectedWriteRecipients{
				"rnk_pref_retry": r.rnkPrefAged.recipients,
				"rnk_bare_retry": r.rnkBareAged.recipients,
			}
		})
	}
	bhAged := func(t *testing.T, l, r d27RoleObs) r4ComparisonConfig {
		t.Helper()
		cfg := agedConfig(t, l, r)
		prefSlot, bareSlot := rnkPrefL+"\r"+rnkPrefR, rnkBareL+"\r"+rnkBareR
		cfg.Permitted = []r4PermittedTransform{
			{RuleID: "D27", Location: r4TableLocation("message_deliveries", "route=rnk-pref", "error"), Kind: r4TransformWholeIdentifier, Slot: prefSlot},
			{RuleID: "D27", Location: r4TableLocation("message_deliveries", "route=rnk-bare", "error"), Kind: r4TransformWholeIdentifier, Slot: bareSlot},
		}
		// B's and H's Retry answers its own attempt 2 pending with no error
		// (r4NativeListenerReasonAgedRetry); an answer that carries the reason keeps it as the
		// attempt row does.
		for _, retry := range []struct{ answer, slot string }{{"rnk_pref_retry", prefSlot}, {"rnk_bare_retry", bareSlot}} {
			var body struct {
				Error *string `json:"error"`
			}
			if obs := agedObs("left", l).Answers[retry.answer]; json.Unmarshal(obs.Body, &body) == nil && body.Error != nil {
				cfg.Permitted = append(cfg.Permitted, r4PermittedTransform{RuleID: "D27", Location: r4JSONLocation(retry.answer, "$.error"), Kind: r4TransformWholeIdentifier, Slot: retry.slot})
			}
		}
		copies := roleNotKeptCopies(agedObs("left", l), agedObs("right", r), map[string]string{"rnk_pref_retry": prefSlot, "rnk_bare_retry": bareSlot})
		cfg.Permitted = append(cfg.Permitted, copies...)
		r4AddEffectCopies(t, &cfg, agedObs("left", l), agedObs("right", r), r4PermitSources(copies), r4EventPayloadError)
		r4OutputsRequestLogConfig(&cfg, agedLogs(l), agedLogs(r), true)
		return cfg
	}
	var wAged, bAged *r4Observation
	var wb r4ComparisonConfig
	if wOut != nil {
		w := agedObs("W", *wOut)
		wAged = &w
	}
	if bOut != nil {
		b := agedObs("B", *bOut)
		bAged = &b
		if wOut != nil {
			wb = wbAged(t, *wOut, *bOut)
		}
	} else {
		wb = wbAged(t, *wOut, hOut)
		for _, log := range []r4OutputsRequestLog{hOut.rnkPrefAged.retryLog, hOut.rnkBareAged.retryLog} {
			r4OutputsRequireRequestLog(t, "H r4/listener-reason/role-not-kept/aged-retry", log)
		}
	}
	bh := bhAged(t, left, hOut)
	r4NativeAssertHead(t, raw, "r4/listener-reason/role-not-kept/aged-retry", wAged, bAged, agedObs("H", hOut), wb, bh)
	r4OutputsLogControls(t, "r4/listener-reason/role-not-kept/aged-retry", agedLogs(left), agedLogs(hOut), bh.IDBinder)

	// windowsConfig compares r's windows with l's: what each window needs bound from each side's
	// own capture (r4BindWindows); the created_at the fixture ages each role_not_kept attempt to,
	// inside its window; W-to-B, the write_recipients r's own inputs predict for each window's write;
	// and from B to H (toHead) each copy of a role_not_kept reason as the
	// whole-identifier words. The prclose pass stamps the idle head the fixture seeded before its
	// window (checked_at, attribution_rule), and that row binds as any row does: checked_at to each
	// side's capture window, each time the pass left unchanged as the pass found it, and every other
	// value exactly. The times that pass prints from its own clock, its runs backfills' through, its
	// merged search's window and its runs listings' created windows, bind through the pass each side
	// ran in that window (identifierDerivedConfig). The advance step's answer, and the rows and
	// notifications its window wrote, copy the prclose issue's created_at and primary_artifact_id,
	// which bind to each side's own read of the issue before the step (r4NativeBindIssueRead).
	windowsConfig := func(l, r d27RoleObs, toHead bool) r4ComparisonConfig {
		var cfg r4ComparisonConfig
		r4BindWindows(&cfg, l.windows, r.windows)
		if err := r4NativeBindIssueRead(&cfg, "setup:advance", l.prcloseIssue, r.prcloseIssue); err != nil {
			t.Fatal(err)
		}
		r4NativeBindAnswerValues(&cfg, l.windows, r.windows)
		identifierDerivedConfig(t, &cfg, &l.windows, &r.windows)
		pref, bare := agedBinds(l, r, func(a agedRetryObs) time.Time { return a.agedAt })
		for name, bind := range map[string]identifierTimestampBinding{
			"window:d27-rnk-pref": pref,
			"window:d27-rnk-bare": bare,
		} {
			answer := cfg.AnswerConfigs[name]
			answer.TimestampPaths = maps.Clone(answer.TimestampPaths)
			if answer.TimestampPaths == nil {
				answer.TimestampPaths = map[string]identifierTimestampBinding{}
			}
			answer.TimestampPaths["source:"+bind.SourceColumn] = bind
			cfg.AnswerConfigs[name] = answer
		}
		if !toHead {
			return r4NativeListenerReasonWindowsWToB(cfg, r.plans, r.predicted, r.nested)
		}
		cfg.Permitted = roleNotKeptCopies(l.windows, r.windows, map[string]string{
			"window:d27-rnk-pref": rnkPrefL + "\r" + rnkPrefR, "window:d27-rnk-bare": rnkBareL + "\r" + rnkBareR,
		})
		r4AddEffectCopies(t, &cfg, l.windows, r.windows, r4PermitSources(cfg.Permitted), r4EventPayloadError)
		return cfg
	}
	var wWindows, bWindows *r4Observation
	var wbWindows r4ComparisonConfig
	if wOut != nil {
		wWindows = &wOut.windows
	}
	if bOut != nil {
		bWindows = &bOut.windows
		if wOut != nil {
			wbWindows = windowsConfig(*wOut, *bOut, false)
		}
	}
	r4NativeAssertHead(t, raw, "r4/listener-reason/windows", wWindows, bWindows, hOut.windows, wbWindows, windowsConfig(left, hOut, true))

	var wNative, bNative *r4NativeLogs
	if wOut != nil {
		wNative = &wOut.native
	}
	if bOut != nil {
		bNative = &bOut.native
	}
	r4NativeLogCompare(t, raw, "r4/listener-reason", wNative, bNative, hOut.native, nil)
	// prclose logs this line once a pass; the first pass's line is compared, the case's prclose
	// reason taking its prefix-preserving projection from the left side to H.
	prclose := func(out d27RoleObs) r4NativeLogs {
		return r4NativeLogs{
			role: out.native.role, machine: out.native.machine, window: out.prcloseWindow,
			streams:   map[string][]r4LogEntry{"dispatch|" + parseSlogTextLine(out.prcloseWarnLine)["msg"]: parseR4LogEntries([]string{out.prcloseWarnLine}, out.prcloseWindow)},
			revisions: map[string]string{}, events: map[string]string{},
		}
	}
	leftPR := prclose(left)
	var wPR, bPR *r4NativeLogs
	if wOut != nil {
		w := prclose(*wOut)
		wPR = &w
	}
	if bOut != nil {
		bPR = &leftPR
	}
	r4NativeLogCompare(t, raw, "r4/listener-reason/prclose", wPR, bPR, prclose(hOut), r4NativeLogPermits(leftPR, "D27", "PRCLSAA\rPRCLSBB", r4TransformWholeIdentifier))
	if hOut.resumedState != "sent" || hOut.resumedPinnedSess != "r4-d27-resumed-session" || hOut.resumedSendCalls < 2 {
		t.Errorf("H resumed attempt failed to retry and pin session (state=%q pinned=%q calls=%d)",
			hOut.resumedState, hOut.resumedPinnedSess, hOut.resumedSendCalls)
	}
	prCloseFields := parseSlogTextLine(hOut.prcloseWarnLine)
	if raw {
		r4RequireRaw(t, "H prclose WARN error", "D27", parseSlogTextLine(left.prcloseWarnLine)["error"], prCloseFields["error"])
	} else if !strings.Contains(prCloseFields["error"], "envoy listener: "+r4NativeLoneCRWords) {
		t.Errorf("H prclose WARN error did not apply prefix-preserving projection")
	}
	r4NativeAssertShown(t, raw, "r4/listener-reason/prclose", "D27", r4NativeShown{lines: []string{left.prcloseWarnLine}}, r4NativeShown{lines: []string{hOut.prcloseWarnLine}},
		[]identifierSideTokenPair{{FieldID: "prclose_reason", Left: "PRCLSAA", Right: "PRCLSBB"}}, nil)

	if wOut != nil && bOut != nil {
		for _, tc := range cases {
			w, b := wOut.reasons[tc.name], bOut.reasons[tc.name]
			// B answers the Retry pending with no error (r4NativeListenerReasonPlans), which WB-83 holds;
			// the stored errors are the relay's give-up of the same failure.
			if w.msgErr != b.msgErr || w.retryDBErr != b.retryDBErr {
				t.Errorf("W/B %s listener reason attempt/retry differs outside the approved compatibility list", tc.name)
			}
		}
	}
	if hOut.rnkPrefCalls != left.rnkPrefCalls || hOut.rnkBareCalls != left.rnkBareCalls || hOut.msErr != left.msErr {
		t.Errorf("H CodeRoleNotKept/CodeMaybeStored classification differed from %s", leftRole)
	}
	for name, hLong := range hOut.long500Errs {
		if hLong != left.long500Errs[name] {
			t.Errorf("H long 500 %s differs from %s", name, leftRole)
		}
	}
	if hOut.long503Err != left.long503Err {
		t.Errorf("H 64 KiB 503 re-read differs from %s", leftRole)
	}
	if !raw {
		leftPRFields := parseSlogTextLine(left.prcloseWarnLine)
		wantPRErr := strings.ReplaceAll(leftPRFields["error"], "envoy listener: PRCLSAA\rPRCLSBB", "envoy listener: "+r4NativeLoneCRWords)
		if prCloseFields["error"] != wantPRErr {
			t.Errorf("H prclose WARN error differs from exact projection of %s", leftRole)
		}
	}
}

func r4NativeCaseClientRefusalLogConsumers(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("CLRID") {
		t.Run(form.name, func(t *testing.T) { r4NativeClientRefusalLogConsumersForm(t, h, form) })
	}
}

// planAnswered sets s's plans, predictions and nested answers to the answered-settlement case's:
// the create of message msgID to the session sid the case registered, in mode delivery, whose send
// the case holds until the session replies, so its answer names the attempt pending
// (r4NativeAnsweredAttempt); the session's reply, which appends message.answered and reaches the
// message's author, the person, in the Inbox; and the reply as nested in the create's window, where
// B reads the interests of the reply's message.answered (identifierWToBFixture.Nested).
func (s *r4NativeAttemptSet) planAnswered(msgID, sid, delivery string) {
	plan := r4NativeAnsweredAttempt(1, delivery)
	s.plans = map[string][]identifierWToBPlannedAttempt{"create": {plan}}
	s.predicted = map[string]identifierWToBPrediction{
		"create": r4NativeMessageWritePrediction(msgID, true, "session:"+sid, sid, plan),
		"reply":  wtobPredictEvents(wtobPredictedEventOf("message.answered")).Person(idRefPersonEmail),
	}
	s.nested = map[string][]string{"create": {"reply"}}
}

// r4NativeListenerReasonRoleAttempt is attempt 1 of a listener-reason message to a role whose
// claim the case seeded, whose send the stub refuses, as B's answer names it: role_not_kept leaves
// it waiting for a holder for an hour, and maybe_stored is a failure B's relay tries again until the
// intent's bound, so either way it is pending and owes no receipt (intentMayRetry and
// intentShouldRetry, internal/dispatch/api/relay_intent.go:336-359 at B d00d0711;
// retryableDeliveryFailure, api/envoy_resolve.go:144-156).
func r4NativeListenerReasonRoleAttempt() identifierWToBPlannedAttempt {
	return identifierWToBPlannedAttempt{Attempt: 1, Delivery: "aside", State: "pending"}
}

// r4NativeListenerReasonWindowsWToB is cfg, the listener-reason windows' W-to-B comparison, with
// the attempts and write_recipients B's run planned and predicted, by answer, from its inputs: the
// d27 roles' messages (r4NativeListenerReasonRoleAttempt), the role_not_kept windows' aged Retry
// (r4NativeListenerReasonAgedRetry, nested in its window), the resumed session's message and the
// setup writes.
func r4NativeListenerReasonWindowsWToB(cfg r4ComparisonConfig, plans map[string][]identifierWToBPlannedAttempt, predicted map[string]identifierWToBPrediction, nested map[string][]string) r4ComparisonConfig {
	return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
		c.Fixture.AttemptPlans, c.Fixture.Predicted, c.Fixture.Nested = plans, predicted, nested
	})
}

// r4NativeListenerReasonAgedRetry is the write_recipients B names for the Retry of message msgID,
// whose role_not_kept attempt 1 to target the case aged past roleHolderWait and B's relay then
// settled failed (postAndWaitErr): the Retry opens attempt 2 for holder, which meets role_not_kept
// again and which the relay tries again for an hour, so the attempt is pending and the Retry, which
// appends no event, names nobody (recordPendingMessageDelivery,
// internal/dispatch/api/message_delivery.go:410-460; intentShouldRetry, api/relay_intent.go:340-343
// at B d00d0711; r4NativeMessageWritePrediction).
func r4NativeListenerReasonAgedRetry(msgID, target, holder string) identifierWToBPrediction {
	return r4NativeMessageWritePrediction(msgID, false, target, holder,
		r4NativePlannedFor(target, holder, identifierWToBPlannedAttempt{Attempt: 2, Delivery: "aside", State: "pending"})...)
}

// r4NativeListenerReasonPlans is, by answer, the attempts a listener-reason tag's message to its
// session and that message's Retry make B record. The stub answers the session's registry read with
// the tag's reason under a 503, a listener outage, so B resolves no session, and its relay takes the
// failure as unreachable and tries each attempt again until the intent's bound (deliveryErrorText
// and retryableDeliveryFailure, internal/dispatch/api/envoy_resolve.go:129-135,144-156;
// intentShouldRetry, api/relay_intent.go:336-355 at B d00d0711): the message's attempt 1 and the
// Retry's attempt 2, which the Retry opens once the case drove attempt 1 to the relay's give-up
// (r4NativeDriveRelayGiveUp), are pending when each answer names them.
func r4NativeListenerReasonPlans() map[string][]identifierWToBPlannedAttempt {
	return map[string][]identifierWToBPlannedAttempt{
		"message": {{Attempt: 1, Delivery: "aside", State: "pending"}},
		"retry":   {{Attempt: 2, Delivery: "aside", State: "pending"}},
	}
}

// r4NativeListenerReasonPredictions is the write_recipients B's answers to a listener-reason tag's
// message messageID to session and to its Retry name for their plans (r4NativeListenerReasonPlans):
// the message's attempt with its message.created event, naming no session and owing no receipt, and
// for the Retry, whose attempt is pending and which appends no event, nobody
// (r4NativeMessageWritePrediction).
func r4NativeListenerReasonPredictions(messageID, session string) map[string]identifierWToBPrediction {
	target, plans := "session:"+session, r4NativeListenerReasonPlans()
	return map[string]identifierWToBPrediction{
		"message": r4NativeMessageWritePrediction(messageID, true, target, "", plans["message"]...),
		"retry":   r4NativeMessageWritePrediction(messageID, false, target, "", plans["retry"]...),
	}
}

// r4NativeListenerReasonWToB is cfg, a listener-reason tag's W-to-B comparison, with the attempts
// and write_recipients its inputs plan and predict (r4NativeListenerReasonPredictions).
func r4NativeListenerReasonWToB(cfg r4ComparisonConfig, predicted map[string]identifierWToBPrediction) r4ComparisonConfig {
	return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
		c.Fixture.AttemptPlans, c.Fixture.Predicted = r4NativeListenerReasonPlans(), predicted
	})
}

// r4NativeOutageRetry is the plan and write_recipients of the outage case's send_retry of message
// msgID, its attempt-th: B resolves session, whose registry the stub leaves to the listener, and the
// stub answers the send with the case's status. An outage status is unreachable, which B's relay
// tries again until the intent's bound, so the attempt is pending and the Retry, which appends no
// event, names nobody (r4NativeMessageWritePrediction); the malformed 200 is the listener's own
// answer, which settles the attempt failed with its receipt the one event
// (retryableDeliveryFailure, internal/dispatch/api/envoy_resolve.go:144-156; unavailableStatus,
// envoy/client.go:62-67 at B d00d0711). Where the stub answered every interest read of that
// receipt (stubbed), the audience is unknown.
func r4NativeOutageRetry(msgID, session string, attempt int64, outage, stubbed bool) ([]identifierWToBPlannedAttempt, identifierWToBPrediction) {
	plan := identifierWToBPlannedAttempt{Attempt: attempt, Delivery: "aside", State: "failed"}
	if outage {
		plan.State = "pending"
	}
	retry := r4NativeMessageWritePrediction(msgID, false, "session:"+session, session, plan)
	if stubbed {
		retry = retry.Unknown()
	}
	return []identifierWToBPlannedAttempt{plan}, retry
}

// r4NativeOutageWToB is cfg, the outage case's W-to-B comparison of one status, with what B's run
// gives WB-1: plans and predicted, by answer, for the seed messages and the status's send_retry
// (r4NativeOutageRetry), whose interest reads failed where the stub answered each one (stubbed).
func r4NativeOutageWToB(cfg r4ComparisonConfig, plans map[string][]identifierWToBPlannedAttempt, predicted map[string]identifierWToBPrediction, stubbed bool) r4ComparisonConfig {
	return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
		c.Fixture.AttemptPlans, c.Fixture.Predicted = plans, predicted
		if stubbed {
			c.Fixture.InterestReadsFailed = map[string]bool{"send_retry": true}
		}
	})
}

// r4NativeHandoverRecipients is the write_recipients the D31 handover comment's answer carries on
// B, built from the case's setup, never from B's answer or rows: the issue's creator's routed copy
// (outbox/recipients.go:45-55, outbox/write_recipients.go:100-103 at B), then the role the comment
// mentions, held by the session the case seeded as its holder, whose attempt 1 the comment's write
// opens pending in the comment's own mode (api/comment_create.go:1159-1161,
// api/write_recipients.go:236-413 at B). B's rows at the end of the window hold the attempt as its
// send left it, queued, and the send's comment.delivery event, which the write's answer predates.
// comment and event are the side's own comment id and comment.created event id.
func r4NativeHandoverRecipients(creator, role, holder, delivery, comment string, event int64) expectedWriteRecipients {
	return expectedWriteRecipients{Known: true, EventIDs: []int64{event}, Items: []expectedRecipientItem{
		{Kind: "session", ID: creator, State: "routed"},
		{Kind: "role", ID: role, State: "attempted", SessionID: &holder, Attempts: []expectedRecipientAttempt{{
			ItemID: comment, Target: "role:" + role, SessionID: &holder, State: "pending", Delivery: delivery, Attempt: 1,
		}}},
	}}
}

func r4NativeClientRefusalLogConsumersForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	leftTok, rightTok, badID := form.left, form.right, form.value
	reasonL, reasonR := strings.Replace(form.left, "CLRID", "CLRRS", 1), strings.Replace(form.right, "CLRID", "CLRRS", 1)
	reason := strings.ReplaceAll(form.value, "CLRID", "CLRRS")
	rawReason := "envoy listener: " + reason
	wantReason := rawReason
	if r4NativeHoldsLoneCR(reason) {
		wantReason = "envoy listener: " + r4NativeLoneCRWords
	}
	// The role the handover comment mentions and the session the case seeds as its holder: the
	// stack's role registry, the comment, the listener stand-in and WB-1's RoleRoutes all read them.
	handoverRole, handoverHolder := "r4-d31-handover-role", "r4-d31-target"
	// The mode the case's messages ask for, and the modes its target session advertises: the sends
	// and WB-1's planned attempts both read them.
	d31Delivery, d31Capabilities := "aside", []string{"aside"}

	type d31Obs struct {
		obs       r4Observation
		logs      []string
		reqLogs   map[string]r4OutputsRequestLog
		native    r4NativeLogs
		issueKey  string
		messageID string
		directID  string
		commentID string
		// commentEvent is the id of the handover comment's comment.created event in the side's own
		// events row, the one value of its WB-1 recipients the case cannot know before the write.
		commentEvent int64
	}

	probe := func(t *testing.T, role string, input identifierRoleInput) d31Obs {
		t.Helper()
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:  role + "-d31",
			Input: input,
			Rig:   h.Rig,
		})
		defer eph.stop(t)
		mark := r4NativeLogMarkOf(eph.Stack)

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D31 named consumers")
		start := time.Now().UTC()
		var allLogs []string
		reqLogs := map[string]r4OutputsRequestLog{}
		send := func(name string, req identifierBuiltRequest, pattern string) (httpAnswer, identifierObservedAnswer, []string) {
			ans, observed, lines, log := r4OutputsSendLogged(t, eph.Stack, req, pattern)
			reqLogs[name] = log
			return ans, observed, lines
		}

		eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasPrefix(r.URL.Path, "/v1/interests/") || strings.HasPrefix(r.URL.Path, "/v1/sessions") || strings.HasPrefix(r.URL.Path, "/v1/registry/") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": rawReason})
				return true
			}
			return false
		})
		subAns, subObs, subLogs := send("subscribers", identifierBuiltRequest{
			Method: http.MethodDelete, Path: "/api/v1/issues/" + issueKey + "/subscribers/r4-d31-sub",
			Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d31-sub-" + role),
		}, "/api/v1/issues/{key}/subscribers/{session_id}")
		if subAns.status != http.StatusServiceUnavailable {
			t.Fatalf("%s subscribers ENVOY_UNAVAILABLE status=%d, want 503", role, subAns.status)
		}
		allLogs = append(allLogs, subLogs...)

		bcastBody, _ := json.Marshal(map[string]any{
			"body":        "d31 broadcast check",
			"delivery":    "aside",
			"session_ids": []string{"r4-d31-sub"},
		})
		bcastAns, bcastObs, bcastLogs := send("broadcasts", identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/broadcasts", Body: string(bcastBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d31-bcast-" + role),
		}, "/api/v1/broadcasts")
		if bcastAns.status != http.StatusServiceUnavailable {
			t.Fatalf("%s broadcast registry outage status=%d, want 503", role, bcastAns.status)
		}
		allLogs = append(allLogs, bcastLogs...)

		eph.ListenerProxy.SetIntercept(nil)
		cleanSid := handoverHolder
		r4NativeRegisterSession(t, eph.Stack, cleanSid, map[string]any{"capabilities": d31Capabilities})
		r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", handoverRole, map[string]any{
			"holder_session_id": cleanSid,
			"claimed_at":        time.Now().UnixMilli(),
		})

		msgBody, _ := json.Marshal(map[string]any{"body": "d31 issue msg", "target": "session:" + cleanSid, "delivery": d31Delivery})
		mAns, mObs := r4NativeSetupSend(t, eph.Stack, "issue message", http.StatusCreated, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(msgBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d31-msg-" + role),
		})
		var msgOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(mAns.body, &msgOut)
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE message_deliveries SET session_id = $1 WHERE message_id = $2`, badID, msgOut.ID); err != nil {
			t.Fatalf("%s update message_deliveries.session_id: %v", role, err)
		}

		dmBody, _ := json.Marshal(map[string]any{"body": "d31 direct msg", "delivery": d31Delivery})
		dmAns, dmObs := r4NativeSetupSend(t, eph.Stack, "direct message", http.StatusCreated, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/agents/" + cleanSid + "/messages", Body: string(dmBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d31-dm-" + role),
		})
		var dmOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(dmAns.body, &dmOut)

		cmtBody, _ := json.Marshal(map[string]any{
			"body":     "d31 comment handover",
			"delivery": d31Delivery,
			"mentions": []map[string]any{{"target": "role:" + handoverRole}},
		})
		cAns, cObs := r4NativeSetupSend(t, eph.Stack, "handover comment", http.StatusCreated, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/comments", Body: string(cmtBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d31-cmt-" + role),
		})
		var cOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(cAns.body, &cOut)
		var cmtEvent int64
		if err := eph.Stack.Pool.QueryRow(context.Background(),
			`SELECT id FROM events WHERE issue_key = $1 AND type = 'comment.created' AND payload->>'id' = $2`, issueKey, cOut.ID).Scan(&cmtEvent); err != nil {
			t.Fatalf("%s find D31 handover comment's event: %v", role, err)
		}
		r4NativeWaitUntil(t, 10*time.Second, role+" handover comment mention settles taken", func() bool {
			var st string
			return eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT state FROM comment_deliveries WHERE comment_id = $1 AND attempt = 1`, cOut.ID).Scan(&st) == nil && (st == "sent" || st == "queued")
		})

		eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/successors") || strings.HasPrefix(r.URL.Path, "/v1/roles/"+handoverRole) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": rawReason})
				return true
			}
			return false
		})

		repBody, _ := json.Marshal(map[string]any{
			"actor":   map[string]string{"kind": "session", "id": "r4-d31-other-replier"},
			"attempt": 1,
			"body":    "reply hitting unavailable successors",
		})
		repUnavail, repUnavailObs, repUnavailLogs := send("reply_unavail", identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/messages/" + msgOut.ID + "/reply", Body: string(repBody),
			Credential: credSharedAgent, UserAgent: h.nextUserAgent("d31-rep-unavail-" + role),
		}, "/api/v1/messages/{id}/reply")
		if repUnavail.status != http.StatusServiceUnavailable {
			t.Fatalf("%s reply unavailable status=%d, want 503", role, repUnavail.status)
		}
		allLogs = append(allLogs, repUnavailLogs...)
		absent := map[string]bool{}
		// W predates three of these reads, so its answer there is an absence, not a baseline: the successor read of a direct conversation (internal/dispatch/api/messages.go readableThreadAs at 6cece6d2 answers THREAD_FORBIDDEN without threadReplacedSession), the comment-handover predecessor read (no commentDeliveryPredecessor at 6cece6d2), and read_pending (listenerwire.SessionSuccessors.ReadPending and its lookUpRoleHolderReply branch arrive after W).
		expectUnavailable := func(name string, ans httpAnswer) {
			if ans.status == http.StatusServiceUnavailable {
				return
			}
			if role == "W" {
				code, _ := r4NativeJSONErrorField(t, ans.body)
				t.Logf("w-absent: r4/client-refusal-log/named-consumers/%s/%s W status=%d code=%q", form.name, name, ans.status, code)
				absent[name] = true
				return
			}
			t.Fatalf("%s %s status=%d, want 503", role, name, ans.status)
		}

		dmUnavail, dmUnavailObs, dmUnavailLogs := send("dm_unavail", identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/messages/" + dmOut.ID + "?session=r4-d31-other-reader",
			Credential: credSharedAgent, UserAgent: h.nextUserAgent("d31-dm-unavail-" + role),
		}, "/api/v1/messages/{id}")
		expectUnavailable("dm_unavail", dmUnavail)
		allLogs = append(allLogs, dmUnavailLogs...)

		cmtHandover, cmtHandoverObs, cmtHandoverLogs := send("cmt_handover", identifierBuiltRequest{
			Method:     http.MethodGet,
			Path:       "/api/v1/comments/" + cOut.ID + "?delivery_session=" + idRefBrokerSession + "&delivery_target=role:" + handoverRole + "&delivery_attempt=1",
			Credential: credBrokerPerson,
			UserAgent:  h.nextUserAgent("d31-cmth-" + role),
		}, "/api/v1/comments/{id}")
		expectUnavailable("cmt_handover", cmtHandover)
		allLogs = append(allLogs, cmtHandoverLogs...)

		eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/successors") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `{"read_pending":true,"successors":[]}`)
				return true
			}
			return false
		})
		repPend, repPendObs, repPendLogs := send("reply_pending", identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/messages/" + msgOut.ID + "/reply", Body: string(repBody),
			Credential: credSharedAgent, UserAgent: h.nextUserAgent("d31-rep-pending-" + role),
		}, "/api/v1/messages/{id}/reply")
		expectUnavailable("reply_pending", repPend)
		allLogs = append(allLogs, repPendLogs...)

		dmPend, dmPendObs, dmPendLogs := send("dm_pending", identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/messages/" + dmOut.ID + "?session=r4-d31-other-reader",
			Credential: credSharedAgent, UserAgent: h.nextUserAgent("d31-dm-pending-" + role),
		}, "/api/v1/messages/{id}")
		expectUnavailable("dm_pending", dmPend)
		allLogs = append(allLogs, dmPendLogs...)

		eph.ListenerProxy.SetIntercept(nil)
		answers := map[string]identifierObservedAnswer{
			"subscribers":            subObs,
			"broadcasts":             bcastObs,
			"reply_unavail":          repUnavailObs,
			"dm_unavail":             dmUnavailObs,
			"cmt_handover":           cmtHandoverObs,
			"reply_pending":          repPendObs,
			"dm_pending":             dmPendObs,
			"setup:issue_message":    mObs,
			"setup:direct_message":   dmObs,
			"setup:handover_comment": cObs,
		}
		for name := range absent {
			delete(answers, name)
			delete(reqLogs, name)
		}
		out := d31Obs{
			obs: r4Observation{
				Role:    role,
				Answers: answers,
				Window:  identifierTimeWindow{Start: start, End: time.Now().UTC()},
			},
			logs:         allLogs,
			reqLogs:      reqLogs,
			issueKey:     issueKey,
			messageID:    msgOut.ID,
			directID:     dmOut.ID,
			commentID:    cOut.ID,
			commentEvent: cmtEvent,
		}
		r4OutputsObserveRequestLogs(&out.obs, reqLogs)
		out.native = mark.collect(t, nil,
			r4NativeListenerLog(r4NativeLogSend, "target_session", cleanSid),
			r4NativeListenerLog(r4NativeLogPublish, "topic", contracts.RoleTopicPrefix+handoverRole))
		return out
	}

	raw := r4ExpectsRaw(h)
	var wOut, bOut *d31Obs
	if identifierRunsWarning(h) {
		w := probe(t, "W", h.Inputs.Warning)
		wOut = &w
	}
	if identifierRunsBase(h) {
		b := probe(t, "B", h.Inputs.Base)
		bOut = &b
	}
	hOut := probe(t, "H", h.Inputs.Head)

	tokens := []identifierSideTokenPair{
		{FieldID: "attempt_session", Left: leftTok, Right: rightTok},
		{FieldID: "reason", Left: reasonL, Right: reasonR},
	}

	separatePerm := func(ruleID string) identifierR4Permission {
		return r4NativeExactStringPerm(ruleID, "$.error", func(bVal string) (string, error) {
			if !strings.Contains(bVal, badID) || !strings.Contains(bVal, rawReason) {
				return "", fmt.Errorf("B error did not contain both attemptSession and rawReason separately")
			}
			want := strings.ReplaceAll(bVal, badID, r4NativeLoneCRWords)
			want = strings.ReplaceAll(want, url.PathEscape(badID), r4NativeLoneCRWords)
			want = strings.ReplaceAll(want, rawReason, wantReason)
			return want, nil
		})
	}
	reasonOnlyPerm := func(ruleID string) identifierR4Permission {
		return r4NativeExactStringPerm(ruleID, "$.error", func(bVal string) (string, error) {
			if !strings.Contains(bVal, rawReason) {
				return "", fmt.Errorf("B error did not contain rawReason")
			}
			return strings.ReplaceAll(bVal, rawReason, wantReason), nil
		})
	}
	// pairIDs binds the caller resources l and r each made.
	pairIDs := func(t *testing.T, l, r d31Obs) *identifierIDBinder {
		t.Helper()
		binder := newIdentifierIDBinder()
		for _, pair := range []struct{ left, right, source string }{
			{l.messageID, r.messageID, "messages.id"},
			{l.directID, r.directID, "messages.id"},
			{l.commentID, r.commentID, "comments.id"},
			{l.issueKey, r.issueKey, "issues.key"},
		} {
			if err := binder.BindPair(pair.left, pair.right, pair.source); err != nil {
				t.Fatalf("bind %s-to-%s D31 caller resource: %v", l.obs.Role, r.obs.Role, err)
			}
		}
		return binder
	}
	// observedAs is r's observation of the reads w answered, which W's comparison is made on.
	observedAs := func(r, w d31Obs) (r4Observation, map[string]r4OutputsRequestLog) {
		obs := r.obs
		obs.Answers = map[string]identifierObservedAnswer{}
		logs := map[string]r4OutputsRequestLog{}
		for name := range w.obs.Answers {
			obs.Answers[name] = r.obs.Answers[name]
			if log, ok := r.reqLogs[name]; ok {
				logs[name] = log
			}
		}
		obs.Logs = nil
		r4OutputsObserveRequestLogs(&obs, logs)
		return obs, logs
	}
	headPerms := map[string]identifierComparisonConfig{
		"subscribers":   {R4Permissions: []identifierR4Permission{reasonOnlyPerm("D27")}},
		"broadcasts":    {R4Permissions: []identifierR4Permission{reasonOnlyPerm("D27")}},
		"cmt_handover":  {R4Permissions: []identifierR4Permission{reasonOnlyPerm("D31")}},
		"reply_unavail": {R4Permissions: []identifierR4Permission{separatePerm("D31")}},
		"dm_unavail":    {R4Permissions: []identifierR4Permission{reasonOnlyPerm("D31")}},
		"reply_pending": {R4Permissions: []identifierR4Permission{r4NativePathEscapedSlotPerm("D31", "$.error", badID, r4NativeLoneCRWords)}},
	}
	if r4NativeHoldsLoneCR(badID) {
		var bLines []string
		if bOut != nil {
			bLines = bOut.logs
		}
		for _, name := range slices.Sorted(maps.Keys(hOut.obs.Answers)) {
			rule := "D31"
			if perms := headPerms[name].R4Permissions; len(perms) != 0 {
				rule = perms[0].RuleID
			}
			var bShown r4NativeShown
			if bOut != nil {
				bAns := bOut.obs.Answers[name]
				bShown = r4NativeShown{body: bAns.Body, header: bAns.Header}
			}
			ans := hOut.obs.Answers[name]
			r4NativeAssertShown(t, raw, "r4/client-refusal-log/"+name, rule, bShown, r4NativeShown{body: ans.Body, header: ans.Header}, tokens, nil)
		}
		r4NativeAssertShown(t, raw, "r4/client-refusal-log/logs", "D27, D31", r4NativeShown{lines: bLines}, r4NativeShown{lines: hOut.logs}, tokens, nil)
	}
	caseID := "r4/client-refusal-log/named-consumers"
	var wNative, bNative *r4NativeLogs
	if wOut != nil {
		wNative = &wOut.native
	}
	if bOut != nil {
		if wOut != nil {
			bForW, bForWLogs := observedAs(*bOut, *wOut)
			wb := r4WithWToB(r4ComparisonConfig{IDBinder: pairIDs(t, *wOut, *bOut)}, func(c *identifierWToBObservationCase) {
				c.CaseID = caseID + "/" + form.name
				c.Fixture.RoleRoutes = map[string]identifierWToBRoleRoute{
					"setup:handover_comment": {Issue: bOut.issueKey, Role: handoverRole, Claim: wtobRoleClaimed, Holder: handoverHolder},
				}
				planned := []identifierWToBPlannedAttempt{r4NativeListenerAttempt(1, d31Delivery, d31Capabilities)}
				c.Fixture.AttemptPlans = map[string][]identifierWToBPlannedAttempt{"setup:issue_message": planned, "setup:direct_message": planned}
				c.Fixture.AnswerRecipients = map[string]expectedWriteRecipients{
					"setup:handover_comment": r4NativeHandoverRecipients(idRefSharedAgentSess, handoverRole, handoverHolder, d31Delivery, bOut.commentID, bOut.commentEvent),
				}
				// Both messages go to the holder the case registered, which B resolves to itself.
				target := "session:" + handoverHolder
				c.Fixture.Predicted = map[string]identifierWToBPrediction{
					"setup:issue_message":  r4NativeMessageWritePrediction(bOut.messageID, true, target, handoverHolder, planned...),
					"setup:direct_message": r4NativeMessageWritePrediction(bOut.directID, true, target, handoverHolder, planned...),
				}
			})
			r4OutputsRequestLogConfig(&wb, wOut.reqLogs, bForWLogs, false)
			r4BindWindows(&wb, wOut.obs, bForW)
			r4BindWindowEvents(wb.IDBinder, wOut.obs, bForW)
			r4NativeBindAnswerValues(&wb, wOut.obs, bForW)
			if wRes := compareR4WToB(wOut.obs, bForW, wb); !wRes.Equal {
				t.Errorf("%s/%s W-to-B complete comparison failed: %s", caseID, form.name, strings.Join(wRes.Differences, "; "))
			}
		}
		bh := r4ComparisonConfig{IDBinder: pairIDs(t, *bOut, hOut), AnswerConfigs: headPerms}
		r4OutputsRequestLogConfig(&bh, bOut.reqLogs, hOut.reqLogs, true)
		r4BindWindows(&bh, bOut.obs, hOut.obs)
		r4NativeBindAnswerValues(&bh, bOut.obs, hOut.obs)
		r4NativeFormTriple(t, raw, form, caseID, nil, &bOut.obs, hOut.obs, r4ComparisonConfig{}, bh)
		r4OutputsLogControls(t, caseID+"/"+form.name, bOut.reqLogs, hOut.reqLogs, bh.IDBinder)
		bNative = &bOut.native
	} else {
		// Production mode runs no B: the head's answers to the reads W answers are compared with
		// W's, under the head's permissions, and each read W predates is compared with nothing.
		hForW, hForWLogs := observedAs(hOut, *wOut)
		for name := range hOut.obs.Answers {
			if _, ok := wOut.obs.Answers[name]; !ok {
				r4NativeHeadUncompared(t, caseID+"/"+form.name+"/"+name, "W predates the read and production mode runs no B")
			}
		}
		wh := r4ComparisonConfig{IDBinder: pairIDs(t, *wOut, hOut), AnswerConfigs: headPerms}
		r4OutputsRequestLogConfig(&wh, wOut.reqLogs, hForWLogs, true)
		r4BindWindows(&wh, wOut.obs, hForW)
		r4BindWindowEvents(wh.IDBinder, wOut.obs, hForW)
		r4NativeBindAnswerValues(&wh, wOut.obs, hForW)
		r4NativeFormTriple(t, raw, form, caseID, &wOut.obs, nil, hForW, r4ComparisonConfig{}, wh)
		r4OutputsLogControls(t, caseID+"/"+form.name, wOut.reqLogs, hForWLogs, wh.IDBinder)
		for name, log := range hOut.reqLogs {
			r4OutputsRequireRequestLog(t, "H "+caseID+"/"+form.name+"/"+name, log)
		}
	}
	r4NativeLogCompare(t, raw, caseID+"/"+form.name, wNative, bNative, hOut.native, nil)
}

func r4NativeCaseDeliveryTitleResolveError(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)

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
		commentReadErr    string
		msgCreateErr      string
		msgDeliveryErr    string
		msgReadErr        string
		receiptPayloadErr string
		storedTitle       string
		attempts          r4NativeAttemptSet
		logs              r4OutputsSideLogs
		native            r4NativeLogs
		// registry is the listener's registry answer for the case's session, machine its listener's
		// machine id, and registered the epoch milliseconds from the session's registration to that
		// read's end.
		registry   identifierObservedAnswer
		machine    string
		registered [2]int64
	}

	probe := func(t *testing.T, s *identifierRoleStack, issueKey string, tc titleCase) obs {
		t.Helper()
		mark := r4NativeLogMarkOf(s)
		side := newR4OutputsSideLogs()
		side.id("issues.key", issueKey)
		sid := "r4-p05-re-" + tc.name
		// The session advertises capabilities and the comment and message ask for delivery, which
		// it does not advertise: api.resolveDeliveryTarget's does-not-advertise branch.
		capabilities, delivery := []string{"aside"}, "steer"
		registeredAt := time.Now().UTC()
		reg := r4NativeRegisterSession(t, s, sid, map[string]any{
			"title":        tc.title,
			"capabilities": capabilities,
		})
		if reg.status != http.StatusOK {
			t.Fatalf("%s register %s status=%d", s.Role, sid, reg.status)
		}

		start := time.Now().UTC()
		sendsBefore := s.Probes.ListenerProxy.sendRequests.Load()
		cmtBody, _ := json.Marshal(map[string]any{
			"body":     "P05 resolve error comment @" + sid,
			"delivery": delivery,
			"mentions": []map[string]any{{"target": "session:" + sid}},
		})
		// B's and H's comment answer reads the mention's attempt as it stands, which the relay
		// settles after the commit: the hold orders that read after the relay's receipt
		// (r4NativeCommentAttempt).
		settled := r4NativeHoldMentionAnswer(t, h, s, issueKey, "session:"+sid, "p05-re-"+tc.name)
		cAns, cObs, _, cLog := r4OutputsSendLogged(t, s, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/comments", Body: string(cmtBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-re-cmt-" + s.Role + "-" + tc.name),
		}, "/api/v1/issues/{key}/comments")
		if cAns.status != http.StatusCreated {
			t.Fatalf("%s %s create comment status=%d", s.Role, tc.name, cAns.status)
		}
		var res obs
		var cOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(cAns.body, &cOut)
		settled(cOut.ID)
		// W writes the attempt's resolve_error before the create answers; B and H commit the attempt
		// unresolved, and the relay, which the intent's insert wakes (delivery_intents_notify,
		// store/migrations/20261222210717_delivery_intents.up.sql:84-92 at d00d0711), writes it as it
		// settles the attempt in its first pass (api/relay_comment_intent.go:178-181 at d00d0711).
		var cPtr *string
		r4NativeWaitUntil(t, 10*time.Second, s.Role+" "+tc.name+" comment_deliveries.resolve_error", func() bool {
			return s.Pool.QueryRow(context.Background(),
				`SELECT resolve_error FROM comment_deliveries WHERE comment_id = $1 ORDER BY attempt ASC LIMIT 1`, cOut.ID).Scan(&cPtr) == nil &&
				cPtr != nil && *cPtr != ""
		})
		res.commentResolveErr = *cPtr

		cReadAns, cReadObs, _, cReadLog := r4OutputsSendLogged(t, s, identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/comments/" + cOut.ID,
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-re-cmtrd-" + s.Role + "-" + tc.name),
		}, "/api/v1/comments/{id}")
		var cRead struct {
			Comment struct {
				Deliveries []struct {
					ResolveError *string `json:"resolve_error"`
				} `json:"deliveries"`
			} `json:"comment"`
		}
		if json.Unmarshal(cReadAns.body, &cRead) != nil || len(cRead.Comment.Deliveries) == 0 || cRead.Comment.Deliveries[0].ResolveError == nil || *cRead.Comment.Deliveries[0].ResolveError == "" {
			t.Fatalf("%s %s GET comment missing comment.deliveries[0].resolve_error", s.Role, tc.name)
		}
		res.commentReadErr = *cRead.Comment.Deliveries[0].ResolveError

		msgBody, _ := json.Marshal(map[string]any{
			"body":     "P05 resolve error message",
			"target":   "session:" + sid,
			"delivery": delivery,
		})
		mAns, mObs, _, mLog := r4OutputsSendLogged(t, s, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(msgBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-re-msg-" + s.Role + "-" + tc.name),
		}, "/api/v1/issues/{key}/messages")
		if mAns.status != http.StatusCreated {
			t.Fatalf("%s %s create message status=%d", s.Role, tc.name, mAns.status)
		}
		var mOut struct {
			ID         string `json:"id"`
			Deliveries []struct {
				Error *string `json:"error"`
			} `json:"deliveries"`
		}
		_ = json.Unmarshal(mAns.body, &mOut)
		if len(mOut.Deliveries) == 0 || mOut.Deliveries[0].Error == nil || *mOut.Deliveries[0].Error == "" {
			t.Fatalf("%s %s POST message response missing deliveries[0].error", s.Role, tc.name)
		}
		res.msgCreateErr = *mOut.Deliveries[0].Error

		var mPtr, rPtr *string
		if err := s.Pool.QueryRow(context.Background(),
			`SELECT error FROM message_deliveries WHERE message_id = $1 ORDER BY attempt ASC LIMIT 1`, mOut.ID).Scan(&mPtr); err != nil || mPtr == nil || *mPtr == "" {
			t.Fatalf("%s %s missing message_deliveries.error: %v", s.Role, tc.name, err)
		}
		res.msgDeliveryErr = *mPtr

		r4NativeWaitUntil(t, 10*time.Second, s.Role+" "+tc.name+" receipt payload.error", func() bool {
			return s.Pool.QueryRow(context.Background(),
				`SELECT payload->>'error' FROM events WHERE type = 'message.delivery' AND payload->>'message_id' = $1 ORDER BY id DESC LIMIT 1`,
				mOut.ID).Scan(&rPtr) == nil && rPtr != nil && *rPtr != ""
		})
		res.receiptPayloadErr = *rPtr

		mReadAns, mReadObs, _, mReadLog := r4OutputsSendLogged(t, s, identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/messages/" + mOut.ID,
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-re-msgrd-" + s.Role + "-" + tc.name),
		}, "/api/v1/messages/{id}")
		var mRead struct {
			Message struct {
				Deliveries []struct {
					Error *string `json:"error"`
				} `json:"deliveries"`
			} `json:"message"`
		}
		if json.Unmarshal(mReadAns.body, &mRead) != nil || len(mRead.Message.Deliveries) == 0 || mRead.Message.Deliveries[0].Error == nil || *mRead.Message.Deliveries[0].Error == "" {
			t.Fatalf("%s %s GET message missing message.deliveries[0].error", s.Role, tc.name)
		}
		res.msgReadErr = *mRead.Message.Deliveries[0].Error

		regGet, regObs := r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		var info struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(regGet.body, &info)
		res.storedTitle = info.Title
		res.attempts = r4NativeCaptureAttemptSet(t, s, cOut.ID, mOut.ID, start, sendsBefore)
		res.attempts.obs.Answers = map[string]identifierObservedAnswer{
			"comment_create": cObs, "comment_read": cReadObs, "message_create": mObs, "message_read": mReadObs,
		}
		commentPlan, messagePlan := r4NativeCommentAttempt(1, delivery, capabilities), r4NativeListenerAttempt(1, delivery, capabilities)
		res.attempts.plans = map[string][]identifierWToBPlannedAttempt{
			"comment_create": {commentPlan},
			"message_create": {messagePlan},
		}
		// B resolves the session the case registered, on an issue r4NativeCreateIssue made, whose
		// creator a person's comment reaches as a routed session.
		res.attempts.predicted = map[string]identifierWToBPrediction{
			"comment_create": r4NativeCommentWritePrediction(cOut.ID, []string{idRefSharedAgentSess}, "session:"+sid, sid, commentPlan),
			"message_create": r4NativeMessageWritePrediction(mOut.ID, true, "session:"+sid, sid, messagePlan),
		}
		res.registry, res.machine = regObs, "idref-"+strings.ToLower(s.Role)
		res.registered = [2]int64{registeredAt.UnixMilli(), regObs.Window.End.UnixMilli()}
		side.logs["comment_create"], side.logs["comment_read"] = cLog, cReadLog
		side.logs["message_create"], side.logs["message_read"] = mLog, mReadLog
		side.id("comments.id", cOut.ID)
		side.id("messages.id", mOut.ID)
		res.logs = side
		res.native = mark.collect(t, nil, r4NativeListenerLog(r4NativeLogSend, "target_session", sid))
		return res
	}

	hIssue := r4NativeCreateIssue(t, head, "P05 resolve error")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P05 resolve error")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P05 resolve error")
	}
	// A comment writes its author's person graph node where the stack holds none yet, and only the
	// earlier cases on a shared role stack decide whether it does; one comment as that person on
	// each side before the first window leaves every window finding the node.
	for _, seed := range []struct {
		s     *identifierRoleStack
		issue string
	}{{warn, wIssue}, {base, bIssue}, {head, hIssue}} {
		if seed.s == nil {
			continue
		}
		body, _ := json.Marshal(map[string]any{"body": "P05 resolve error person seed"})
		ans, _, _ := seed.s.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + seed.issue + "/comments", Body: string(body),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-re-person-seed-" + seed.s.Role),
		})
		if ans.status != http.StatusCreated {
			t.Fatalf("%s seed the person's comment: status=%d", seed.s.Role, ans.status)
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The head is compared with B, or in production mode, which runs no B, with W.
			var wObs, bObs *obs
			var left obs
			var leftRole string
			if warn != nil {
				wo := probe(t, warn, wIssue, tc)
				wObs, left, leftRole = &wo, wo, "W"
			}
			if base != nil {
				bo := probe(t, base, bIssue, tc)
				bObs, left, leftRole = &bo, bo, "B"
			}
			hObs := probe(t, head, hIssue, tc)
			caseID := "r4/delivery-title/resolve-error/" + tc.name
			var wAttempts, bAttempts *r4NativeAttemptSet
			var wLogs, bLogs r4OutputsSideLogs
			var wNative, bNative *r4NativeLogs
			if wObs != nil {
				wAttempts, wLogs, wNative = &wObs.attempts, wObs.logs, &wObs.native
			}
			if bObs != nil {
				bAttempts, bLogs, bNative = &bObs.attempts, bObs.logs, &bObs.native
			} else {
				for name, log := range hObs.logs.logs {
					r4OutputsRequireRequestLog(t, "H "+caseID+"/"+name, log)
				}
			}
			r4OutputsCompareAttemptSetsLogged(t, raw, caseID, wAttempts, bAttempts, hObs.attempts, wLogs, bLogs, hObs.logs, "D28", tc.title, r4TransformLoneCRToLF)
			// The listener's registry answer holds the title as the session registered it, which no
			// build of Dispatch writes, so it compares exactly; its machine id and times are each side's
			// own listener's.
			registry := func(role string, o *obs) *r4Observation {
				if o == nil {
					return nil
				}
				return &r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{"registry": o.registry}}
			}
			registryConfig := func(l, r obs) r4ComparisonConfig {
				const machine = "listener ENVOY_MACHINE_ID"
				binder := newIdentifierIDBinder()
				if err := binder.BindPair(l.machine, r.machine, machine); err != nil {
					t.Fatalf("bind the listeners' machine ids: %v", err)
				}
				within := r4NotRemovableWithin("epoch milliseconds from its session's registration to the read", l.registered, r.registered)
				return r4ComparisonConfig{IDBinder: binder, AnswerConfigs: map[string]identifierComparisonConfig{"registry": {
					IDBinder: binder, IDPaths: map[string]string{"$.machine_id": machine},
					TimestampPaths: map[string]identifierTimestampBinding{"$.updated_at": {Derived: within}, "$.last_seen": {Derived: within}},
				}}}
			}
			var registryWB r4ComparisonConfig
			if wObs != nil && bObs != nil {
				registryWB = registryConfig(*wObs, *bObs)
			}
			r4NativeAssertHead(t, raw, caseID+"/registry", registry("W", wObs), registry("B", bObs), *registry("H", &hObs), registryWB, registryConfig(left, hObs))
			r4NativeLogCompare(t, raw, caseID, wNative, bNative, hObs.native, nil)
			if hObs.storedTitle != tc.title {
				t.Errorf("H %s: listener session title was mutated", tc.name)
			}
			errs := map[string][2]string{
				"comment_deliveries.resolve_error": {left.commentResolveErr, hObs.commentResolveErr},
				"comment-read.resolve_error":       {left.commentReadErr, hObs.commentReadErr},
				"message-create.delivery.error":    {left.msgCreateErr, hObs.msgCreateErr},
				"message_deliveries.error":         {left.msgDeliveryErr, hObs.msgDeliveryErr},
				"message-read.delivery.error":      {left.msgReadErr, hObs.msgReadErr},
				"receipt.payload.error":            {left.receiptPayloadErr, hObs.receiptPayloadErr},
			}
			if tc.hasLoneCR && raw {
				for label, pair := range errs {
					r4RequireRaw(t, "H "+tc.name+" "+label, "D28", pair[0], pair[1])
				}
			} else if tc.hasLoneCR {
				wantTitle := r4NativeLoneCRLineFeeds(tc.title)
				for label, got := range map[string]string{
					"comment_deliveries.resolve_error": hObs.commentResolveErr,
					"comment-read.resolve_error":       hObs.commentReadErr,
					"message-create.delivery.error":    hObs.msgCreateErr,
					"message_deliveries.error":         hObs.msgDeliveryErr,
					"message-read.delivery.error":      hObs.msgReadErr,
					"receipt.payload.error":            hObs.receiptPayloadErr,
				} {
					if r4NativeHoldsLoneCR(got) || !strings.Contains(got, wantTitle) {
						t.Errorf("H %s %s: did not convert lone CR to LF in title component", tc.name, label)
					}
				}
				for label, pair := range errs {
					if r4NativeLoneCRLineFeeds(pair[0]) != pair[1] {
						t.Errorf("H %s %s differs from exact lone-CR-to-LF transform of %s", tc.name, label, leftRole)
					}
				}
			} else if hObs.commentResolveErr != left.commentResolveErr ||
				hObs.commentReadErr != left.commentReadErr ||
				hObs.msgCreateErr != left.msgCreateErr ||
				hObs.msgDeliveryErr != left.msgDeliveryErr ||
				hObs.msgReadErr != left.msgReadErr ||
				hObs.receiptPayloadErr != left.receiptPayloadErr {
				t.Errorf("H %s control changed non-lone-CR does-not-advertise error relative to %s", tc.name, leftRole)
			}
		})
	}

	t.Run("lone-cr-session-id-whole-identifier", func(t *testing.T) {
		const (
			sidL  = "D28SIDAA"
			sidR  = "D28SIDBB"
			badID = sidL + "\r" + sidR
			title = "D28TITAA\rD28TITBB"
		)
		// The session id is the protected identifier; H shows the title beside it with its lone CR
		// turned to LF, so the title's tokens are no leak.
		h.Rig.protectTokens(identifierSideTokenPair{FieldID: "session_id", Left: sidL, Right: sidR})
		type driven struct {
			err      string
			attempts r4NativeAttemptSet
			logs     r4OutputsSideLogs
			native   r4NativeLogs
		}
		driveSess := func(t *testing.T, role string, input identifierRoleInput) driven {
			t.Helper()
			eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:  role + "-d28-sid",
				Input: input,
				Rig:   h.Rig,
			})
			defer eph.stop(t)
			mark := r4NativeLogMarkOf(eph.Stack)
			issueKey := r4NativeCreateIssue(t, eph.Stack, "D28 lone-CR sid")
			cleanSid, seedCapabilities, seedDelivery := "r4-d28-seed-clean", []string{"aside"}, "aside"
			r4NativeRegisterSession(t, eph.Stack, cleanSid, map[string]any{"capabilities": seedCapabilities})
			mb, _ := json.Marshal(map[string]any{"body": "D28 seed", "target": "session:" + cleanSid, "delivery": seedDelivery})
			ma, maObs := r4NativeSetupSend(t, eph.Stack, "seed message", http.StatusCreated, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(mb),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d28-sid-seed-" + role),
			})
			var mOut struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(ma.body, &mOut)
			start := time.Now().UTC()
			sendsBefore := eph.Stack.Probes.ListenerProxy.sendRequests.Load()
			// The stub's registry answer gives the session the capabilities B checks the retry's mode
			// against, and the retry asks for retryDelivery.
			stubCapabilities, retryDelivery := []string{"aside"}, "steer"
			eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"session_id":   badID,
						"title":        title,
						"state":        "live",
						"capabilities": stubCapabilities,
					})
					return true
				}
				return false
			})
			defer eph.ListenerProxy.SetIntercept(nil)

			rb, _ := json.Marshal(map[string]any{"delivery": retryDelivery})
			ra, raObs, _, raLog := r4OutputsSendLogged(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/messages/" + mOut.ID + "/deliveries", Body: string(rb),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("d28-sid-retry-" + role),
			}, "/api/v1/messages/{id}/deliveries")
			if ra.status != http.StatusCreated {
				t.Fatalf("%s retry lone-CR sid message status=%d", role, ra.status)
			}
			var rOut struct {
				Error *string `json:"error"`
			}
			_ = json.Unmarshal(ra.body, &rOut)
			if rOut.Error == nil || *rOut.Error == "" {
				t.Fatalf("%s retry lone-CR sid message missing error", role)
			}
			side := newR4OutputsSideLogs()
			side.logs["retry"] = raLog
			side.id("messages.id", mOut.ID)
			attempts := r4NativeCaptureAttemptSet(t, eph.Stack, "", mOut.ID, start, sendsBefore)
			attempts.obs.Answers = map[string]identifierObservedAnswer{"setup:seed": maObs, "retry": raObs}
			seedPlan, retryPlan := r4NativeListenerAttempt(1, seedDelivery, seedCapabilities), r4NativeListenerAttempt(2, retryDelivery, stubCapabilities)
			attempts.plans = map[string][]identifierWToBPlannedAttempt{
				"setup:seed": {seedPlan},
				"retry":      {retryPlan},
			}
			// The seed resolves the session the case registered; the retry resolves the session the
			// stub's registry answer names, badID, which its attempt 2 records.
			target := "session:" + cleanSid
			attempts.predicted = map[string]identifierWToBPrediction{
				"setup:seed": r4NativeMessageWritePrediction(mOut.ID, true, target, cleanSid, seedPlan),
				"retry":      r4NativeMessageWritePrediction(mOut.ID, false, target, badID, retryPlan),
			}
			return driven{
				err: *rOut.Error, attempts: attempts, logs: side,
				native: mark.collect(t, nil, r4NativeListenerLog(r4NativeLogSend, "target_session", cleanSid, badID)),
			}
		}

		// The head is held to B, or in production mode, which runs no B, to W.
		var wOut, bOut *driven
		var left driven
		var leftRole string
		if identifierRunsWarning(h) {
			w := driveSess(t, "W", h.Inputs.Warning)
			wOut, left, leftRole = &w, w, "W"
		}
		if identifierRunsBase(h) {
			b := driveSess(t, "B", h.Inputs.Base)
			bOut, left, leftRole = &b, b, "B"
		}
		hOut := driveSess(t, "H", h.Inputs.Head)
		hErr, hAttempts := hOut.err, hOut.attempts
		if raw {
			r4RequireRaw(t, "H D28 lone-CR session ID + title error", "D28", left.err, hErr)
		} else {
			if !strings.Contains(hErr, r4NativeLoneCRWords) || strings.Contains(hErr, sidL) || strings.Contains(hErr, sidR) {
				t.Errorf("H D28 lone-CR session ID did not keep whole-identifier protection")
			}
			if !strings.Contains(hErr, r4NativeLoneCRLineFeeds(title)) || r4NativeHoldsLoneCR(hErr) {
				t.Errorf("H D28 title beside lone-CR session ID did not convert to LF")
			}
			want := strings.ReplaceAll(left.err, badID, r4NativeLoneCRWords)
			want = strings.ReplaceAll(want, title, r4NativeLoneCRLineFeeds(title))
			if hErr != want {
				t.Errorf("H D28 lone-CR session ID + title error differs from expected transform of %s", leftRole)
			}
		}
		if !strings.Contains(left.err, badID) {
			t.Errorf("%s D28 baseline did not name the listener's different stored session ID", leftRole)
		}
		composed := func(bVal string) string {
			return strings.ReplaceAll(strings.ReplaceAll(bVal, badID, r4NativeLoneCRWords), title, r4NativeLoneCRLineFeeds(title))
		}
		bh := r4NativeAttemptComparison(t, left.attempts, hAttempts, "", "", "")
		if err := r4NativeComposedCopies(&bh, left.attempts, hAttempts, "D28", composed); err != nil {
			t.Errorf("r4/delivery-title/resolve-error/lone-cr-session-id D28 copies: %v", err)
		}
		// The Retry answers its attempt row as the settle wrote or read it (message_delivery.go:836-842
		// and :865-868 at H), so its error is that row's, which D28 renders once (envoy_resolve.go:204
		// at H, :203 at B).
		if bh.AnswerConfigs == nil {
			bh.AnswerConfigs = map[string]identifierComparisonConfig{}
		}
		retry := bh.AnswerConfigs["retry"]
		retry.R4Permissions = append(retry.R4Permissions, r4NativeExactStringPerm("D28", "$.error", func(bVal string) (string, error) { return composed(bVal), nil }))
		bh.AnswerConfigs["retry"] = retry
		r4OutputsSideConfig(t, &bh, left.logs, hOut.logs, true)
		var wObs, bObs *r4Observation
		var wb r4ComparisonConfig
		var wNative, bNative *r4NativeLogs
		if wOut != nil {
			o := r4OutputsWithLogs(wOut.attempts.obs, wOut.logs)
			wObs, wNative = &o, &wOut.native
		}
		if bOut != nil {
			if wOut != nil {
				wb = r4NativeAttemptWToB(t, wOut.attempts, bOut.attempts)
				r4OutputsSideConfig(t, &wb, wOut.logs, bOut.logs, false)
			}
			o := r4OutputsWithLogs(bOut.attempts.obs, bOut.logs)
			bObs, bNative = &o, &bOut.native
		} else {
			r4OutputsRequireRequestLog(t, "H r4/delivery-title/resolve-error/lone-cr-session-id/retry", hOut.logs.logs["retry"])
		}
		caseID := "r4/delivery-title/resolve-error/lone-cr-session-id/attempts"
		r4NativeAssertHead(t, raw, caseID, wObs, bObs, r4OutputsWithLogs(hAttempts.obs, hOut.logs), wb, bh)
		r4OutputsLogControls(t, caseID, left.logs.logs, hOut.logs.logs, bh.IDBinder)
		r4NativeLogCompare(t, raw, "r4/delivery-title/resolve-error/lone-cr-session-id", wNative, bNative, hOut.native, nil)
	})
}

func r4NativeCaseDeliveryTitleReceiptProducers(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)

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

	type receiptPayload struct {
		Title     string  `json:"title"`
		SessionID string  `json:"session_id"`
		Target    string  `json:"target"`
		State     string  `json:"state"`
		Duplicate bool    `json:"duplicate"`
		Attempt   int     `json:"attempt"`
		Error     *string `json:"error"`
	}
	type receiptObs struct {
		normal           receiptPayload
		immFail          receiptPayload
		stranded         receiptPayload
		answered         receiptPayload
		normalAttempts   r4NativeAttemptSet
		immFailAttempts  r4NativeAttemptSet
		strandedAttempts r4NativeAttemptSet
		answeredAttempts r4NativeAttemptSet
		normalLogs       r4OutputsSideLogs
		immFailLogs      r4OutputsSideLogs
		strandedLogs     r4OutputsSideLogs
		answeredLogs     r4OutputsSideLogs
		native           r4NativeLogs
		answeredNative   r4NativeLogs
	}

	// readAttemptReceipt is the first message.delivery receipt of msgID's attempt past event after,
	// and its event id.
	readAttemptReceipt := func(t *testing.T, s *identifierRoleStack, msgID string, attempt int, after int64) (receiptPayload, int64) {
		t.Helper()
		var raw []byte
		var id int64
		r4NativeWaitUntil(t, 10*time.Second, s.Role+" message.delivery receipt for "+msgID, func() bool {
			err := s.Pool.QueryRow(context.Background(),
				`SELECT id, payload::text FROM events WHERE type = 'message.delivery' AND payload->>'message_id' = $1 AND (payload->>'attempt')::int = $2 AND id > $3 ORDER BY id ASC LIMIT 1`,
				msgID, attempt, after).Scan(&id, &raw)
			return err == nil && len(raw) > 0
		})
		var p receiptPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("%s decode receipt payload: %v", s.Role, err)
		}
		return p, id
	}

	probe := func(t *testing.T, s *identifierRoleStack, issueKey string, tc receiptCase) receiptObs {
		t.Helper()
		mark := r4NativeLogMarkOf(s)
		sides := [3]r4OutputsSideLogs{newR4OutputsSideLogs(), newR4OutputsSideLogs(), newR4OutputsSideLogs()}
		for _, side := range sides {
			side.id("issues.key", issueKey)
		}
		sid := "r4-p05-rcp-" + tc.name
		// The normal and stranded messages ask for a mode the session advertises, the immediate
		// failure for one it does not; the stranded attempt is staged in a third mode, which the
		// retry's supersedes.
		capabilities, okDelivery, failDelivery, stagedDelivery := []string{"aside"}, "aside", "steer", "btw"
		reg := r4NativeRegisterSession(t, s, sid, map[string]any{
			"title":        tc.title,
			"capabilities": capabilities,
		})
		if reg.status != http.StatusOK {
			t.Fatalf("%s register %s status=%d", s.Role, sid, reg.status)
		}
		normalStart := time.Now().UTC()
		normalSends := s.Probes.ListenerProxy.sendRequests.Load()
		okBody, _ := json.Marshal(map[string]any{"body": "normal delivery " + tc.name, "target": "session:" + sid, "delivery": okDelivery})
		okAns, okObs, _, okLog := r4OutputsSendLogged(t, s, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(okBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-rcp-ok-" + s.Role + "-" + tc.name),
		}, "/api/v1/issues/{key}/messages")
		if okAns.status != http.StatusCreated {
			t.Fatalf("%s %s create normal message status=%d", s.Role, tc.name, okAns.status)
		}
		var okOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(okAns.body, &okOut)
		sides[0].logs["create"] = okLog
		sides[0].id("messages.id", okOut.ID)
		normal, _ := readAttemptReceipt(t, s, okOut.ID, 1, 0)
		normalAttempts := r4NativeCaptureAttemptSet(t, s, "", okOut.ID, normalStart, normalSends)
		normalAttempts.obs.Answers = map[string]identifierObservedAnswer{"create": okObs}
		normalPlan := r4NativeListenerAttempt(1, okDelivery, capabilities)
		normalAttempts.plans = map[string][]identifierWToBPlannedAttempt{"create": {normalPlan}}
		// Each send resolves the session the case registered.
		normalAttempts.predicted = map[string]identifierWToBPrediction{"create": r4NativeMessageWritePrediction(okOut.ID, true, "session:"+sid, sid, normalPlan)}

		failStart := time.Now().UTC()
		failSends := s.Probes.ListenerProxy.sendRequests.Load()
		failBody, _ := json.Marshal(map[string]any{"body": "immediate failure " + tc.name, "target": "session:" + sid, "delivery": failDelivery})
		failAns, failObs, _, failLog := r4OutputsSendLogged(t, s, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(failBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-rcp-fail-" + s.Role + "-" + tc.name),
		}, "/api/v1/issues/{key}/messages")
		if failAns.status != http.StatusCreated {
			t.Fatalf("%s %s create immediate-failure message status=%d", s.Role, tc.name, failAns.status)
		}
		var failOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(failAns.body, &failOut)
		sides[1].logs["create"] = failLog
		sides[1].id("messages.id", failOut.ID)
		immFail, _ := readAttemptReceipt(t, s, failOut.ID, 1, 0)
		immFailAttempts := r4NativeCaptureAttemptSet(t, s, "", failOut.ID, failStart, failSends)
		immFailAttempts.obs.Answers = map[string]identifierObservedAnswer{"create": failObs}
		failPlan := r4NativeListenerAttempt(1, failDelivery, capabilities)
		immFailAttempts.plans = map[string][]identifierWToBPlannedAttempt{"create": {failPlan}}
		immFailAttempts.predicted = map[string]identifierWToBPrediction{"create": r4NativeMessageWritePrediction(failOut.ID, true, "session:"+sid, sid, failPlan)}

		// Stage a stranded attempt with a different mode so retry supersedes it via recordPendingMessageDelivery.
		strandBody, _ := json.Marshal(map[string]any{"body": "stranded delivery " + tc.name, "target": "session:" + sid, "delivery": okDelivery})
		strandAns, strandObs, _, strandLog := r4OutputsSendLogged(t, s, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(strandBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-rcp-str-" + s.Role + "-" + tc.name),
		}, "/api/v1/issues/{key}/messages")
		if strandAns.status != http.StatusCreated {
			t.Fatalf("%s %s create stranded message status=%d", s.Role, tc.name, strandAns.status)
		}
		var strandOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(strandAns.body, &strandOut)
		sides[2].logs["create"] = strandLog
		sides[2].id("messages.id", strandOut.ID)
		// The first send's receipt stays, since deleting an event behind the keyword fill's cursor
		// makes the fill start its pass over; the retry's receipts are read and captured past it.
		_, firstReceipt := readAttemptReceipt(t, s, strandOut.ID, 1, 0)
		if _, err := s.Pool.Exec(context.Background(), `
			UPDATE message_deliveries
			SET state = 'pending', delivery = $2, error = NULL, envelope_id = NULL, claimed_at = now() - interval '5 minutes'
			WHERE message_id = $1 AND attempt = 1
		`, strandOut.ID, stagedDelivery); err != nil {
			t.Fatalf("%s stage stranded attempt: %v", s.Role, err)
		}
		strandStart := time.Now().UTC()
		strandSends := s.Probes.ListenerProxy.sendRequests.Load()
		retryBody, _ := json.Marshal(map[string]any{"delivery": okDelivery})
		retryAns, retryObs, _, retryLog := r4OutputsSendLogged(t, s, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/messages/" + strandOut.ID + "/deliveries", Body: string(retryBody),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-rcp-retry-" + s.Role + "-" + tc.name),
		}, "/api/v1/messages/{id}/deliveries")
		if retryAns.status != http.StatusCreated {
			t.Fatalf("%s %s retry stranded message status=%d", s.Role, tc.name, retryAns.status)
		}
		sides[2].logs["retry"] = retryLog
		stranded, _ := readAttemptReceipt(t, s, strandOut.ID, 1, firstReceipt)
		strandedAttempts := r4NativeCaptureAttemptSetPast(t, s, "", strandOut.ID, strandStart, strandSends, firstReceipt)
		strandedAttempts.obs.Answers = map[string]identifierObservedAnswer{"create": strandObs, "retry": retryObs}
		strandPlan := r4NativeListenerAttempt(1, okDelivery, capabilities)
		retryPlans := []identifierWToBPlannedAttempt{r4NativeSupersededAttempt(1, stagedDelivery), r4NativeListenerAttempt(2, okDelivery, capabilities)}
		strandedAttempts.plans = map[string][]identifierWToBPlannedAttempt{
			"create": {strandPlan},
			"retry":  retryPlans,
		}
		// The retry settles the staged attempt as superseded, with that attempt's receipt, then sends
		// its own attempt 2.
		strandedAttempts.predicted = map[string]identifierWToBPrediction{
			"create": r4NativeMessageWritePrediction(strandOut.ID, true, "session:"+sid, sid, strandPlan),
			"retry":  r4NativeMessageWritePrediction(strandOut.ID, false, "session:"+sid, sid, retryPlans...),
		}

		return receiptObs{
			normal:           normal,
			immFail:          immFail,
			stranded:         stranded,
			normalAttempts:   normalAttempts,
			immFailAttempts:  immFailAttempts,
			strandedAttempts: strandedAttempts,
			normalLogs:       sides[0],
			immFailLogs:      sides[1],
			strandedLogs:     sides[2],
			native:           mark.collect(t, nil, r4NativeListenerLog(r4NativeLogSend, "target_session", sid)),
		}
	}

	type answeredObs struct {
		payload  receiptPayload
		attempts r4NativeAttemptSet
		logs     r4OutputsSideLogs
		native   r4NativeLogs
	}
	probeAnswered := func(t *testing.T, role string, input identifierRoleInput, tc receiptCase) answeredObs {
		t.Helper()
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:  role + "-p05-ans-" + tc.name,
			Input: input,
			Rig:   h.Rig,
		})
		defer eph.stop(t)
		mark := r4NativeLogMarkOf(eph.Stack)
		issueKey := r4NativeCreateIssue(t, eph.Stack, "P05 answered "+tc.name)
		sid := "r4-p05-ans-" + tc.name
		capabilities, delivery := []string{"aside"}, "aside"
		if reg := r4NativeRegisterSession(t, eph.Stack, sid, map[string]any{
			"title":        tc.title,
			"capabilities": capabilities,
		}); reg.status != http.StatusOK {
			t.Fatalf("%s register %s status=%d", role, sid, reg.status)
		}
		start := time.Now().UTC()
		sendsBefore := eph.Stack.Probes.ListenerProxy.sendRequests.Load()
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
		type sent struct {
			ans      httpAnswer
			observed identifierObservedAnswer
			lines    []string
		}
		msgDone := make(chan sent, 1)
		body, _ := json.Marshal(map[string]any{"body": "answered race " + tc.name, "target": "session:" + sid, "delivery": delivery})
		msgReq := identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(body),
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("p05-ans-msg-" + role + "-" + tc.name), SettleIdentity: true,
		}
		// The create is held at its send on another goroutine; its window opens and closes here.
		eph.Stack.settleIdentity(t, msgReq.Credential)
		msgWindow := beginR4Window(t, eph.Stack.Pool, role+" answered settlement message")
		go func() {
			ans, observed, lines := r4NativeObservedSend(t, eph.Stack, msgReq)
			msgDone <- sent{ans: ans, observed: observed, lines: lines}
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
		repAns, repObs, _, repLog := r4OutputsSendLogged(t, eph.Stack, identifierBuiltRequest{
			Method: http.MethodPost, Path: "/api/v1/messages/" + msgID + "/reply", Body: string(repBody),
			Credential: credSharedAgent, UserAgent: h.nextUserAgent("p05-ans-rep-" + role + "-" + tc.name),
		}, "/api/v1/messages/{id}/reply")
		if repAns.status < 200 || repAns.status >= 300 {
			close(release)
			t.Fatalf("%s answered-settlement reply status=%d", role, repAns.status)
		}
		eph.ListenerProxy.SetIntercept(nil)
		close(release)
		msg := <-msgDone
		msgEffects := msgWindow.end(t)
		side := newR4OutputsSideLogs()
		side.id("issues.key", issueKey)
		side.id("messages.id", msgID)
		side.logs["create"] = r4OutputsRequestLogOf(t, role, msgReq, msg.ans, msg.observed.Window, msg.lines)
		side.logs["reply"] = repLog
		attempts := r4NativeCaptureAttemptSet(t, eph.Stack, "", msgID, start, sendsBefore)
		attempts.obs.Answers = map[string]identifierObservedAnswer{"create": msg.observed, "reply": repObs}
		attempts.planAnswered(msgID, sid, delivery)
		r4ObserveWindow(&attempts.obs, "create", msgEffects)
		payload, _ := readAttemptReceipt(t, eph.Stack, msgID, 1, 0)
		return answeredObs{
			payload: payload, attempts: attempts,
			logs: side, native: mark.collect(t, nil, r4NativeListenerLog(r4NativeLogSend, "target_session", sid)),
		}
	}

	hIssue := r4NativeCreateIssue(t, head, "P05 receipt")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P05 receipt")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P05 receipt")
	}

	compareReceiptNonTitle := func(t *testing.T, label, leftRole string, bP, hP receiptPayload) {
		t.Helper()
		if hP.SessionID != bP.SessionID || hP.Target != bP.Target || hP.State != bP.State || hP.Duplicate != bP.Duplicate || hP.Attempt != bP.Attempt {
			t.Errorf("H receipt %s non-title fields changed vs %s (%s={%s,%s,%s,%v,%d} H={%s,%s,%s,%v,%d})",
				label, leftRole, leftRole, bP.SessionID, bP.Target, bP.State, bP.Duplicate, bP.Attempt,
				hP.SessionID, hP.Target, hP.State, hP.Duplicate, hP.Attempt)
		}
	}

	answered := func(t *testing.T, role string, input identifierRoleInput, tc receiptCase, into *receiptObs) {
		t.Helper()
		out := probeAnswered(t, role, input, tc)
		into.answered, into.answeredAttempts, into.answeredLogs, into.answeredNative = out.payload, out.attempts, out.logs, out.native
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withAnswered := tc.hasLoneCR || tc.name == "ordinary"
			// The head is compared with B, or in production mode, which runs no B, with W.
			var wObs, bObs *receiptObs
			var left receiptObs
			var leftRole string
			if warn != nil {
				wo := probe(t, warn, wIssue, tc)
				if withAnswered {
					answered(t, "W", h.Inputs.Warning, tc, &wo)
				}
				wObs, left, leftRole = &wo, wo, "W"
			}
			if base != nil {
				bo := probe(t, base, bIssue, tc)
				if withAnswered {
					answered(t, "B", h.Inputs.Base, tc, &bo)
				}
				bObs, left, leftRole = &bo, bo, "B"
			}
			hObs := probe(t, head, hIssue, tc)
			if withAnswered {
				answered(t, "H", h.Inputs.Head, tc, &hObs)
			}
			caseID := "r4/delivery-title/receipt/" + tc.name
			var wNorm, wFail, wStrand, wAns, bNorm, bFail, bStrand, bAns *r4NativeAttemptSet
			var wNative, wAnsNative, bNative, bAnsNative *r4NativeLogs
			var wLogs, bLogs receiptObs
			if wObs != nil {
				wNorm, wFail, wStrand, wAns = &wObs.normalAttempts, &wObs.immFailAttempts, &wObs.strandedAttempts, &wObs.answeredAttempts
				wNative, wAnsNative = &wObs.native, &wObs.answeredNative
				wLogs = *wObs
			}
			if bObs != nil {
				bNorm, bFail, bStrand, bAns = &bObs.normalAttempts, &bObs.immFailAttempts, &bObs.strandedAttempts, &bObs.answeredAttempts
				bNative, bAnsNative = &bObs.native, &bObs.answeredNative
				bLogs = *bObs
			} else {
				for producer, side := range map[string]r4OutputsSideLogs{"normal": hObs.normalLogs, "immediate-failure": hObs.immFailLogs, "stranded": hObs.strandedLogs, "answered": hObs.answeredLogs} {
					for name, log := range side.logs {
						r4OutputsRequireRequestLog(t, "H "+caseID+"/"+producer+"/"+name, log)
					}
				}
			}
			r4OutputsCompareAttemptSetsLogged(t, raw, caseID+"/normal", wNorm, bNorm, hObs.normalAttempts, wLogs.normalLogs, bLogs.normalLogs, hObs.normalLogs, "D28", tc.title, r4TransformLoneCRToLF)
			r4OutputsCompareAttemptSetsLogged(t, raw, caseID+"/immediate-failure", wFail, bFail, hObs.immFailAttempts, wLogs.immFailLogs, bLogs.immFailLogs, hObs.immFailLogs, "D28", tc.title, r4TransformLoneCRToLF)
			r4OutputsCompareAttemptSetsLogged(t, raw, caseID+"/stranded", wStrand, bStrand, hObs.strandedAttempts, wLogs.strandedLogs, bLogs.strandedLogs, hObs.strandedLogs, "D28", tc.title, r4TransformLoneCRToLF)
			r4NativeLogCompare(t, raw, caseID, wNative, bNative, hObs.native, nil)
			if withAnswered {
				r4OutputsCompareAttemptSetsLogged(t, raw, caseID+"/answered", wAns, bAns, hObs.answeredAttempts, wLogs.answeredLogs, bLogs.answeredLogs, hObs.answeredLogs, "D28", tc.title, r4TransformLoneCRToLF)
				r4NativeLogCompare(t, raw, caseID+"/answered", wAnsNative, bAnsNative, hObs.answeredNative, nil)
			}
			wantTitle := tc.title
			if tc.hasLoneCR {
				wantTitle = r4NativeLoneCRLineFeeds(tc.title)
			}
			pairs := map[string][2]receiptPayload{
				"normal":            {left.normal, hObs.normal},
				"immediate-failure": {left.immFail, hObs.immFail},
				"stranded":          {left.stranded, hObs.stranded},
			}
			if withAnswered {
				pairs["answered"] = [2]receiptPayload{left.answered, hObs.answered}
			}
			for label, pair := range pairs {
				bP, hP := pair[0], pair[1]
				if raw {
					r4RequireRaw(t, "H "+tc.name+" receipt "+label+" payload.title", "D28", bP.Title, hP.Title)
				} else if hP.Title != wantTitle {
					t.Errorf("H %s receipt %s payload.title mismatch (has_lone_cr=%v got_sha=%s want_sha=%s)",
						tc.name, label, tc.hasLoneCR, sha256HexString(hP.Title)[:12], sha256HexString(wantTitle)[:12])
				}
				compareReceiptNonTitle(t, tc.name+"/"+label, leftRole, bP, hP)
				if !tc.hasLoneCR && hP.Title != bP.Title {
					t.Errorf("H %s control changed non-lone-CR receipt %s payload.title relative to %s", tc.name, label, leftRole)
				}
				if label == "immediate-failure" {
					if hP.Error == nil || *hP.Error == "" || bP.Error == nil || *bP.Error == "" {
						t.Errorf("H %s immediate-failure receipt missing payload.error", tc.name)
					} else if tc.hasLoneCR && raw {
						r4RequireRaw(t, "H "+tc.name+" immediate-failure receipt payload.error", "D28", *bP.Error, *hP.Error)
					} else if tc.hasLoneCR && r4NativeLoneCRLineFeeds(*bP.Error) != *hP.Error {
						t.Errorf("H %s immediate-failure receipt payload.error differs from exact LF transform of %s", tc.name, leftRole)
					} else if !tc.hasLoneCR && *bP.Error != *hP.Error {
						t.Errorf("H %s control immediate-failure receipt payload.error changed relative to %s", tc.name, leftRole)
					}
				}
			}
		})
	}
}

// r4NativeIssueRead is an issue's created_at and primary_artifact_id as GET /api/v1/issues/{key}
// answered them, which a later step's answer and window copy from the issue's row. It reads them
// through the API, which every build serves, since W's issues row holds no primary_artifact_id.
type r4NativeIssueRead struct {
	CreatedAt  time.Time `json:"created_at"`
	ArtifactID string    `json:"primary_artifact_id"`
}

// r4NativeDecodeIssueRead is the issue read body holds, failing where it names no created_at or
// primary_artifact_id.
func r4NativeDecodeIssueRead(body []byte) (r4NativeIssueRead, error) {
	var read r4NativeIssueRead
	if err := json.Unmarshal(body, &read); err != nil {
		return read, fmt.Errorf("decode the issue read: %w", err)
	}
	if read.CreatedAt.IsZero() || read.ArtifactID == "" {
		return read, fmt.Errorf("the issue read names no created_at or primary_artifact_id")
	}
	return read, nil
}

// r4NativeBindIssueRead binds, in cfg, the copies that answer, and the rows and notifications its
// window wrote, hold of an older issue's created_at and primary_artifact_id to each side's own read
// of that issue (l, r): the artifact id pairs as artifacts.id, and the time as issues.created_at as
// that side's read found it. A side with no read fails, naming answer.
func r4NativeBindIssueRead(cfg *r4ComparisonConfig, answer string, l, r r4NativeIssueRead) error {
	if l.CreatedAt.IsZero() || l.ArtifactID == "" || r.CreatedAt.IsZero() || r.ArtifactID == "" {
		return fmt.Errorf("%s copies its issue's created_at and primary_artifact_id, and a side read no issue before it: left=%+v right=%+v", answer, l, r)
	}
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	if err := cfg.IDBinder.BindPair(l.ArtifactID, r.ArtifactID, "artifacts.id"); err != nil {
		return fmt.Errorf("%s: bind the issues' primary artifacts: %w", answer, err)
	}
	cfg.AnswerConfigs = maps.Clone(cfg.AnswerConfigs)
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	config := cfg.AnswerConfigs[answer]
	config.TimestampPaths = maps.Clone(config.TimestampPaths)
	if config.TimestampPaths == nil {
		config.TimestampPaths = map[string]identifierTimestampBinding{}
	}
	config.TimestampPaths["$.created_at"] = identifierTimestampBinding{SourceColumn: "issues.created_at", LeftExpected: l.CreatedAt, RightExpected: r.CreatedAt, Preexisting: true}
	cfg.AnswerConfigs[answer] = config
	return nil
}

// TestIdentifierR4NativeIssueReadBindsAnOlderIssuesCopies holds a step's answer that copies an
// older issue's created_at and primary_artifact_id to each side's own read of that issue
// (r4NativeBindIssueRead): the copies bind, a copy of another time stays a difference, and a side
// whose read was skipped fails by the answer's name.
func TestIdentifierR4NativeIssueReadBindsAnOlderIssuesCopies(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	lRead := r4NativeIssueRead{CreatedAt: at, ArtifactID: "0195d1a0-3242-7000-8000-0000000000a1"}
	rRead := r4NativeIssueRead{CreatedAt: at.Add(7*time.Minute + 123456*time.Microsecond), ArtifactID: "0195d1a0-3242-7000-8000-0000000000b2"}
	window := func(read r4NativeIssueRead) identifierTimeWindow {
		return identifierTimeWindow{Start: read.CreatedAt.Add(10 * time.Second), End: read.CreatedAt.Add(11 * time.Second)}
	}
	side := func(role string, copied r4NativeIssueRead, win identifierTimeWindow) r4Observation {
		body := fmt.Sprintf(`{"key":"IDRF-1","status":"in_progress","created_at":%q,"primary_artifact_id":%q}`, copied.CreatedAt.Format(time.RFC3339Nano), copied.ArtifactID)
		return r4Observation{Role: role, Window: win, Answers: map[string]identifierObservedAnswer{"setup:advance": {
			Method: http.MethodPatch, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(body), Window: win,
		}}}
	}
	compare := func(l, r r4Observation) identifierComparisonResult {
		cfg := r4ComparisonConfig{Mode: compareBToH}
		if err := r4NativeBindIssueRead(&cfg, "setup:advance", lRead, rRead); err != nil {
			t.Fatal(err)
		}
		r4NativeBindAnswerValues(&cfg, l, r)
		return compareR4Observations(l, r, cfg)
	}
	left := side("B", lRead, window(lRead))
	if res := compare(left, side("H", rRead, window(rRead))); !res.Equal {
		t.Fatalf("copies of each side's own issue read must bind: %v", res.Differences)
	}
	later := rRead
	later.CreatedAt = later.CreatedAt.Add(time.Second)
	if compare(left, side("H", later, window(rRead))).Equal {
		t.Error("a copy of another time than the side's issue read must stay a difference")
	}
	another := rRead
	another.ArtifactID = "0195d1a0-3242-7000-8000-0000000000c3"
	if compare(left, side("H", another, window(rRead))).Equal {
		t.Error("a copy of another artifact than the side's issue read must stay a difference")
	}
	err := r4NativeBindIssueRead(&r4ComparisonConfig{}, "setup:advance", lRead, r4NativeIssueRead{})
	if err == nil || !strings.Contains(err.Error(), "setup:advance") {
		t.Errorf("a side whose issue read was skipped must fail by the answer's name: %v", err)
	}
}
