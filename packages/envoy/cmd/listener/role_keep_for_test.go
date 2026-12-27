package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

func messageRoutesMux(t *testing.T, d *listenerDeps, issuer clusterIssuer, tokens *brokerTokens) http.Handler {
	t.Helper()
	logger := listenerRigLogger(t, "role keep")
	routes := http.NewServeMux()
	routes.Handle("/v1/messages/publish", publishHandler(d, logger))
	routes.Handle("/v1/messages/send", sendHandler(d, logger))
	return apiAuth(listenerAPIAuth{
		token: rigSharedToken, verifier: issuer.verifier,
		accounts: []string{rigDispatchPrincipal, listenerListedSubject}, brokers: tokens, logger: logger,
	}, routes)
}

func postMessage(handler http.Handler, path, token string, body []byte) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/"+path, bytes.NewReader(body))
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	return answer
}

func requireFieldRefusal(t *testing.T, answer *httptest.ResponseRecorder, status int, field string) listenerwire.APIError {
	t.Helper()
	var refusal listenerwire.APIError
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || answer.Code != status || !slices.Equal(refusal.Expected, []string{field}) {
		t.Fatalf("response = %d %s (%v), want %d naming %s", answer.Code, answer.Body.String(), err, status, field)
	}
	return refusal
}

func requireNamesKeptCopy(t *testing.T, what string, answer *httptest.ResponseRecorder, stored bus.StoredMessage) {
	t.Helper()
	var held contracts.Envelope
	if err := json.Unmarshal(stored.Data, &held); err != nil {
		t.Fatalf("%s: decode the copy at %d on %s: %v", what, stored.Sequence, stored.Subject, err)
	}
	var named struct {
		EventID      string  `json:"event_id"`
		KeptSequence *uint64 `json:"kept_sequence"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &named); err != nil {
		t.Fatalf("%s: decode the answer %s: %v", what, answer.Body.String(), err)
	}
	if answer.Code != http.StatusAccepted || named.EventID != held.EventID || named.KeptSequence == nil || *named.KeptSequence != stored.Sequence {
		t.Errorf("%s = %d %s, want 202 naming the stored copy: event_id %s with kept_sequence %d",
			what, answer.Code, answer.Body.String(), held.EventID, stored.Sequence)
	}
}

func TestARoleSendKeepsForTheTimeItAsks(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	listener := rig.listeners[0]
	useDispatchPrincipal(listener.route, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	mux := messageRoutesMux(t, listener.route, issuer, nil)
	token := issuer.token(t, rigDispatchPrincipal)
	keyTakenMux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mux.ServeHTTP(w, readingKeyTaken(r)) })
	const target = "ses_keep_for_old_holder"

	for _, tc := range []struct {
		name, path string
		post       bool
	}{
		{name: "publish", path: "publish"},
		{name: "post", path: "publish", post: true},
		{name: "marked-send", path: "send"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, end := range []string{"forward", "expire"} {
				t.Run(end, func(t *testing.T) {
					rig.moveClock(0)
					role := "keep-for-" + tc.name + "-" + end
					key := role
					fields := map[string]any{"source": "dispatch", "message": "For the next holder", "keep_for": "3h", "idempotency_key": key}
					wantKey := bus.PublishDedupePrefix + key
					if tc.path == "send" {
						fields["role"], fields["target_session"] = role, target
						wantKey = contracts.AgentSendDedupeKey(target, key)
					} else {
						fields["topic"] = contracts.RoleTopicPrefix + role
					}
					if tc.post {
						fields["dispatch_post"] = deliveredPost
					}
					answer := postMessage(mux, tc.path, token, mustJSON(t, fields))
					var kept hourAnswer
					if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil || answer.Code != http.StatusAccepted || !kept.Kept || kept.DedupeKey != wantKey {
						t.Fatalf("keep response = %d %s (%v), want 202 kept under %s", answer.Code, answer.Body.String(), err, wantKey)
					}
					subject := "notifications.envoy.kept.for.180.role." + role
					cursorSubject := "notifications.envoy.kept.for.180.cursor." + role
					lane := keptLane{role: role, keepFor: 3 * time.Hour}
					copies := rig.stored(subject)
					if len(copies) != 1 {
						t.Fatalf("kept lane has %d copies, want one", len(copies))
					}
					if defaults := rig.stored("notifications.envoy.kept.role." + role); len(defaults) != 0 {
						t.Fatalf("the default lane has %d copies, want none", len(defaults))
					}
					readCursor := func() bus.KeptRoleCursor {
						t.Helper()
						stored, err := rig.client().ReadKeptRoleCursorAt(rig.ctx, role, cursorSubject)
						if err != nil {
							t.Fatalf("read the 180-minute lane's cursor: %v", err)
						}
						return stored.Cursor
					}
					copy := copies[0]
					requireNamesKeptCopy(t, "the first keep", answer, copy)
					if want := copy.Time.Add(3 * time.Hour).UnixMilli(); kept.KeptUntil != want {
						t.Fatalf("kept_until = %d, want %d (store time plus three hours)", kept.KeptUntil, want)
					}
					raw, err := rig.client().JS().GetMsg(bus.Stream, copy.Sequence)
					if err != nil {
						t.Fatalf("read kept copy headers: %v", err)
					}
					if got := raw.Header.Get(bus.KeptKeepForHeader); got != "3h0m0s" {
						t.Fatalf("Envoy-Keep-For = %q, want 3h0m0s", got)
					}
					if got := raw.Header.Get("Envoy-Keep-Key"); got != wantKey || copy.Keep.Key != wantKey {
						t.Fatalf("Envoy-Keep-Key = %q, decoded %q, want %q", got, copy.Keep.Key, wantKey)
					}
					rig.settle(role)
					rig.holdClock(copy.Time.Add(2*time.Hour + 30*time.Minute))
					sweep := newKeptRoleSweep()
					sweepAgain(t, listener.cfg, sweep)
					if cursor := readCursor(); sweep.from != copy.Sequence || cursor.Kept >= copy.Sequence || len(rig.expiryNotices(role)) != 0 {
						t.Fatalf("the sweep did not leave the walk at the copy still inside its keep: from %d, cursor %+v, copy %d", sweep.from, cursor, copy.Sequence)
					}
					if wakes, err := keptLaneWakesItsRole(rig.ctx, rig.client(), lane, copy.Sequence, rig.now(), 1); err != nil || !wakes {
						t.Fatalf("copy's wake at 2h30m = %t, %v; want true", wakes, err)
					}
					if wakes, err := keptLaneWakesItsRole(rig.ctx, rig.client(), lane, copy.Sequence, copy.Time.Add(2*time.Hour+41*time.Minute), 1); err != nil || wakes {
						t.Fatalf("copy's wake at 2h41m = %t, %v; want false", wakes, err)
					}
					if end == "forward" {
						holder := "ses_" + strings.ReplaceAll(role, "-", "_")
						frames := startStandIn(t, rig.uri, holder)
						rig.claim(listener, holder, role, liveRoleActEntry)
						if got := expectFrames(t, frames, 1)[0]; got.EventID != kept.EventID {
							t.Fatalf("holder received %s, want kept event %s", got.EventID, kept.EventID)
						}
						rig.settle(role)
						if passed := readCursor().Kept; passed < copy.Sequence {
							t.Fatalf("the 180-minute cursor passed %d, want it to pass copy %d", passed, copy.Sequence)
						}
						return
					}
					fields["keep_for"] = "30m"
					repeated := postMessage(mux, tc.path, token, mustJSON(t, fields))
					var repeat hourAnswer
					if err := json.Unmarshal(repeated.Body.Bytes(), &repeat); err != nil || repeated.Code != http.StatusAccepted || !repeat.Kept || repeat.KeptUntil != kept.KeptUntil || len(rig.stored(subject)) != 1 || len(rig.stored("notifications.envoy.kept.for.30.role."+role)) != 0 {
						t.Fatalf("repeat = %d %s (%v), want the first copy's keep ending at %d", repeated.Code, repeated.Body.String(), err, kept.KeptUntil)
					}
					if repeat.EventID == kept.EventID || strings.Contains(repeated.Body.String(), `"kept_sequence"`) {
						t.Errorf("a repeat that does not read key-taken answers = %s, want its own unstored event_id and no kept_sequence", repeated.Body.String())
					}
					requireNamesKeptCopy(t, "a repeat that reads key-taken answers", postMessage(keyTakenMux, tc.path, token, mustJSON(t, fields)), copy)
					rig.settle(role)
					expiredAt := copy.Time.Add(3*time.Hour + time.Minute)
					if tc.path == "send" {
						expiredAt = expiredAt.Add(time.Hour)
					}
					rig.holdClock(expiredAt)
					sweepAgain(t, listener.cfg, sweep)
					if stale := rig.lines(hourDropLine, map[string]any{"role": role, "stale": true}); len(stale) != 0 {
						t.Fatalf("timed copy was reported stale: %v", stale)
					}
					if cursor := readCursor(); cursor.Kept < copy.Sequence || cursor.Claiming != 0 {
						t.Fatalf("cursor after expiry = %+v, want the ended copy at %d passed", cursor, copy.Sequence)
					}
					notices := rig.expiryNotices(role)
					if len(notices) != 1 {
						t.Fatalf("expiry lane has %d notices, want one", len(notices))
					}
					notice := notices[0]
					wantKind := bus.KeptCopyDispatchKept
					if tc.post {
						wantKind = bus.KeptCopyDispatchDelivery
					}
					if n := notice.notice; n.KeepFor != "3h0m0s" || n.CopyKind() != wantKind || n.DedupeKey != copy.Keep.Key || n.Sequence != copy.Sequence || notice.stored.MsgID != bus.KeptExpiryMsgID(role, copy.Sequence) {
						t.Fatalf("expiry notice = %s, id %q; want key %s from the header at %d, kind %v, kept for 3h0m0s", notice.stored.Data, notice.stored.MsgID, copy.Keep.Key, copy.Sequence, wantKind)
					}
					rig.moveClock(0)
					renewed := postMessage(keyTakenMux, tc.path, token, mustJSON(t, fields))
					renewals := rig.stored("notifications.envoy.kept.for.30.role." + role)
					if len(renewals) != 1 || renewals[0].Sequence <= copy.Sequence {
						t.Fatalf("a keep after the first copy ended = %d %s and left %d copies on the 30-minute lane, want one new copy past %d",
							renewed.Code, renewed.Body.String(), len(renewals), copy.Sequence)
					}
					requireNamesKeptCopy(t, "a keep after the first copy ended", renewed, renewals[0])
					rig.settle(role)
					rig.holdClock(renewals[0].Time.Add(31 * time.Minute))
					sweepAgain(t, listener.cfg, sweep)
				})
			}
		})
	}

	t.Run("sweep warns one hour after the keep ends", func(t *testing.T) {
		rig.moveClock(0)
		const role = "keep-for-held-sweep"
		const laneSubject = "notifications.envoy.kept.for.180.role." + role
		publish := listener.cfg.keepPublish
		t.Cleanup(func() { listener.cfg.keepPublish = publish })
		var keepForSeen time.Duration
		listener.cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
			if subject == laneSubject {
				keepForSeen = keep.For
			}
			return publish(ctx, subject, item, msgID, keep)
		}
		answer := postMessage(mux, "publish", token, mustJSON(t, map[string]any{
			"topic": contracts.RoleTopicPrefix + role, "source": "dispatch", "message": "For the next holder", "keep_for": "3h",
		}))
		if answer.Code != http.StatusAccepted {
			t.Fatalf("publish = %d %s, want 202 kept", answer.Code, answer.Body.String())
		}
		if keepForSeen != 3*time.Hour {
			t.Fatalf("the keep publisher saw %s, want 3h", keepForSeen)
		}
		copies := rig.stored(laneSubject)
		if len(copies) != 1 {
			t.Fatalf("kept lane has %d copies, want one", len(copies))
		}
		copy := copies[0]
		rig.settle(role)
		if _, err := rig.client().PublishCursorAt(rig.ctx, "notifications.envoy.kept.for.180.cursor."+role, []byte("{"), 0); err != nil {
			t.Fatalf("write an unreadable 180-minute cursor: %v", err)
		}
		sweep := newKeptRoleSweep()
		warnings := func() []map[string]any {
			return linesIn(listener.harness.logs.String(), sweepHeldBackLine, map[string]any{"role": role, "level": "WARN"})
		}
		rig.holdClock(copy.Time.Add(2*time.Hour + time.Minute))
		sweepAgain(t, listener.cfg, sweep)
		if got := warnings(); len(got) != 0 {
			t.Fatalf("at 2h1m the sweep logged %v, want no WARN inside the three-hour keep", got)
		}
		rig.holdClock(copy.Time.Add(4*time.Hour + time.Minute))
		sweepAgain(t, listener.cfg, sweep)
		if got := warnings(); len(got) != 1 || got[0]["sequence"] != float64(copy.Sequence) || got[0]["keep_window"] != float64(3*time.Hour) {
			t.Fatalf("at 4h1m the sweep logged %v, want one WARN for the copy at %d with its 3h window", got, copy.Sequence)
		}
	})

	t.Run("a shorter keep does not warn before two hours", func(t *testing.T) {
		if got := keptCopySweepWarnAge(30 * time.Minute); got != 2*time.Hour {
			t.Fatalf("warn age for a 30m keep = %s, want 2h", got)
		}
	})

	t.Run("omitted duration", func(t *testing.T) {
		rig.moveClock(0)
		const role = "keep-for-default"
		answer := postMessage(mux, "publish", token, mustJSON(t, dispatchRolePublish(role)))
		var kept listenerwire.PublishResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil || answer.Code != http.StatusAccepted || !kept.Kept {
			t.Fatalf("default keep response = %d %s (%v), want 202 kept", answer.Code, answer.Body.String(), err)
		}
		copies := rig.stored(bus.KeptRoleSubject(role))
		if len(copies) != 1 {
			t.Fatalf("kept lane has %d copies, want one", len(copies))
		}
		copy := copies[0]
		if want := copy.Time.Add(time.Hour).UnixMilli(); kept.KeptUntil != want {
			t.Fatalf("default kept_until = %d, want %d (store time plus one hour)", kept.KeptUntil, want)
		}
		if copy.Keep.For != 0 || copy.Keep.Key != "" {
			t.Fatalf("default keep headers = %s, %q, want none", copy.Keep.For, copy.Keep.Key)
		}
	})
}

func TestAKeepForFromNeitherDispatchNorALegionDaemonIsRefused(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	useDispatchPrincipal(d, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	dispatchToken := issuer.token(t, rigDispatchPrincipal)
	otherToken := issuer.token(t, listenerListedSubject)
	broker := ciphertokentest.NewStubBroker(t)
	accountFile := filepath.Join(t.TempDir(), "listener-account-token")
	if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: broker.Server.URL, AccountTokenFile: accountFile, Origin: listenerBrokerOrigin})
	if err := tokens.open(t.Context(), client.Conn, 1); err != nil {
		t.Fatalf("open the spent-proof bucket: %v", err)
	}
	caller := ciphertokentest.NewCaller(t)
	broker.Says("session-broker-token", sessionAnswer("ses_keep_for_broker", "ada@example.com", caller.JKT()))
	mux := messageRoutesMux(t, d, issuer, tokens)
	unset := *d
	useDispatchPrincipal(&unset, "")
	unconfigured := messageRoutesMux(t, &unset, issuer, nil)

	const role = "keep-for-refused"
	const target = "ses_keep_for_refused"
	for _, path := range []string{"publish", "send"} {
		t.Run(path, func(t *testing.T) {
			fields := func() map[string]any {
				body := map[string]any{"source": "dispatch", "message": "For the next holder", "keep_for": "3h"}
				if path == "publish" {
					body["topic"] = contracts.RoleTopicPrefix + role
				} else {
					body["target_session"], body["role"] = target, role
				}
				return body
			}
			body := mustJSON(t, fields())
			fromBroker := httptest.NewRecorder()
			mux.ServeHTTP(fromBroker, brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/"+path, "session-broker-token", string(body)))
			requireFieldRefusal(t, fromBroker, http.StatusForbidden, "keep_for")
			for _, tc := range []struct {
				name, token string
				mux         http.Handler
			}{
				{name: "shared token", token: rigSharedToken, mux: mux},
				{name: "other verified principal", token: otherToken, mux: mux},
				{name: "no configured Dispatch principal", token: dispatchToken, mux: unconfigured},
			} {
				t.Run(tc.name, func(t *testing.T) {
					requireFieldRefusal(t, postMessage(tc.mux, path, tc.token, body), http.StatusForbidden, "keep_for")
				})
			}
			for _, value := range []string{"invalid", "0", "-1h", "90s", "3h1m"} {
				t.Run(value, func(t *testing.T) {
					request := fields()
					request["keep_for"] = value
					refused := requireFieldRefusal(t, postMessage(mux, path, dispatchToken, mustJSON(t, request)), http.StatusBadRequest, "keep_for")
					if !strings.Contains(refused.Error, "1m") || !strings.Contains(refused.Error, "3h") {
						t.Fatalf("duration refusal %q does not name the 1-minute and 3-hour bounds", refused.Error)
					}
				})
			}
			request := fields()
			request["keep_for"] = "invalid"
			if path == "publish" {
				request["topic"] = "notifications.team.keep-for-refused"
			} else {
				delete(request, "role")
			}
			body = mustJSON(t, request)
			requireFieldRefusal(t, postMessage(mux, path, otherToken, body), http.StatusForbidden, "keep_for")
			requireFieldRefusal(t, postMessage(mux, path, dispatchToken, body), http.StatusBadRequest, "keep_for")
		})
	}
	assertNothingKept(t, client, role)
}

func TestARolePublishWithConnectedOnlyRefusesWith409WhenNoLiveHolder(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	useDispatchPrincipal(d, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	mux := messageRoutesMux(t, d, issuer, nil)
	dispatchToken := issuer.token(t, rigDispatchPrincipal)
	const lapsedRole = "connected-only-lapsed"
	const liveRole = "connected-only-live"
	const holder = "ses_connected_only_holder"
	if _, _, err := d.registry.SetRole("ses_connected_only_lapsed", "test-machine", lapsedRole, false); err != nil {
		t.Fatalf("create the lapsed role's claim: %v", err)
	}
	frames := startStandIn(t, testnats.URL(t), holder)
	claimRoleFor(t, d.registry, d.sessions, holder, liveRole, nil)
	entry := legionAgentEntry("ses_connected_only_stopped", "INFRA-204", "tester")
	withLegionAgent(t, d, entry)
	wakes := reportWakes(t, d)
	publish := func(topic string, connectedOnly bool) *httptest.ResponseRecorder {
		return postMessage(mux, "publish", rigSharedToken, mustJSON(t, map[string]any{
			"topic": topic, "source": "agent", "source_session": "ses_connected_only_sender", "message": "For the running holder", "connected_only": connectedOnly,
		}))
	}
	marked := postMessage(mux, "send", dispatchToken, mustJSON(t, map[string]any{
		"role": entry.RoleToken, "target_session": entry.SessionID, "source": "dispatch", "message": "For the running holder", "connected_only": true,
	}))
	if marked.Code != http.StatusConflict {
		t.Fatalf("marked send = %d %s, want 409", marked.Code, marked.Body.String())
	}
	assertStopped := func(t *testing.T, role string, answer *httptest.ResponseRecorder) {
		t.Helper()
		var want listenerwire.APIError
		if err := json.Unmarshal(marked.Body.Bytes(), &want); err != nil {
			t.Fatal(err)
		}
		var got listenerwire.APIError
		if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil || answer.Code != marked.Code || got.Code != want.Code {
			t.Fatalf("publish = %d %s (%v), want 409 with code %q", answer.Code, answer.Body.String(), err, want.Code)
		}
		if strings.HasPrefix(got.Error, contracts.NoLiveSession) {
			t.Fatalf("publish error = %q. Dispatch retries failures that start with %q", got.Error, contracts.NoLiveSession)
		}
		assertNothingKept(t, client, role)
		requireNoWake(t, d.wakes, wakes, wakeKindRole, role)
	}
	for _, role := range []string{"connected-only-unclaimed", lapsedRole, entry.RoleToken} {
		t.Run(role, func(t *testing.T) {
			assertStopped(t, role, publish(contracts.RoleTopicPrefix+role, true))
		})
	}
	if count, _ := handoffs(t, client, entry.SessionID); count != 0 {
		t.Fatalf("stored %d hand-offs, want none with connected_only", count)
	}
	if answer := publish(contracts.RoleTopicPrefix+entry.RoleToken, false); answer.Code != http.StatusOK {
		t.Fatalf("publish without connected_only = %d %s, want 200 handed off", answer.Code, answer.Body.String())
	}
	if count, _ := handoffs(t, client, entry.SessionID); count != 1 {
		t.Fatalf("stored %d hand-offs after ordinary publish, want one", count)
	}
	if answer := publish(contracts.RoleTopicPrefix+liveRole, true); answer.Code != http.StatusOK {
		t.Fatalf("live holder's publish = %d %s, want 200", answer.Code, answer.Body.String())
	}
	if got := expectFrames(t, frames, 1)[0]; got.PayloadSummary != "For the running holder" {
		t.Fatalf("live holder received %q, want the connected_only publish", got.PayloadSummary)
	}
	assertNothingKept(t, client, liveRole)
	requireFieldRefusal(t, publish("notifications.team.connected-only", true), http.StatusBadRequest, "connected_only")
	t.Run("holder disappears during the forward", func(t *testing.T) {
		d.delivery.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
			if err := d.sessions.Delete(t.Context(), holder); err != nil {
				t.Fatalf("remove the holder's session: %v", err)
			}
			return bus.ErrUnacknowledged
		})
		assertStopped(t, liveRole, publish(contracts.RoleTopicPrefix+liveRole, true))
	})
}
