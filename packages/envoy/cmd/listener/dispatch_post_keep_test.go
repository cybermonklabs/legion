package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

var deliveredPost = listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c"}

func dispatchRolePublish(role string) listenerwire.PublishRequest {
	post := deliveredPost
	return listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{
			Source: "dispatch", Message: "For the role's first holder",
			Payload: new(`{"delivery":{"attempt":1,"mode":"btw"}}`), IdempotencyKey: deliveredPost.ID + ":btw",
			ExpectsReply: json.RawMessage(`"optional"`),
		},
		Topic:        contracts.RoleTopicPrefix + role,
		Keep:         new(true),
		DispatchPost: &post,
	}
}

func publishAs(handler http.Handler, body []byte, authorize string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", bytes.NewReader(body))
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Content-Type", "application/json")
	if authorize != "" {
		request.Header.Set("Authorization", authorize)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func refusedForDispatchPost(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	requireRefusalNaming(t, what, response.Code, response.Body.String(), http.StatusForbidden, dispatchPostField)
}

func TestADispatchDeliveryToARolesFirstHolderIsKeptOnDispatchsPrincipalAlone(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	useDispatchPrincipal(d, rigDispatchPrincipal)
	withLegionAgent(t, d, legionAgentEntry("ses_post_other_role", "INFRA-300", "reviewer"))
	wakes := reportWakes(t, d)
	role := legionclaim.RoleToken("infra", "INFRA-301", "planner")
	control := legionclaim.RoleToken("infra", "INFRA-302", "planner")

	broker := ciphertokentest.NewStubBroker(t)
	accountFile := filepath.Join(t.TempDir(), "listener-account-token")
	if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the listener's own account token: %v", err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: broker.Server.URL, AccountTokenFile: accountFile, Origin: listenerBrokerOrigin})
	if err := tokens.open(t.Context(), d.client.Conn, 1); err != nil {
		t.Fatalf("open the spent-proof bucket: %v", err)
	}
	issuer := newClusterIssuer(t)
	routes := http.NewServeMux()
	routes.Handle("/v1/messages/publish", publishHandler(d, listenerRigLogger(t, "listener")))
	listener := apiAuth(listenerAPIAuth{
		token:    rigSharedToken,
		verifier: issuer.verifier,
		accounts: []string{rigDispatchPrincipal, listenerListedSubject},
		brokers:  tokens,
		logger:   listenerRigLogger(t, "listener auth"),
	}, routes)
	dispatchToken := issuer.token(t, rigDispatchPrincipal)
	body, err := json.Marshal(dispatchRolePublish(role))
	if err != nil {
		t.Fatal(err)
	}

	const brokerSession = "ses_post_broker_caller"
	caller := ciphertokentest.NewCaller(t)
	broker.Says("session-broker-token", sessionAnswer(brokerSession, "ada@example.com", caller.JKT()))
	fromSession := httptest.NewRecorder()
	listener.ServeHTTP(fromSession, brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", "session-broker-token", string(body)))
	refusedForDispatchPost(t, "the publish from a session's broker token", fromSession)
	refusedForDispatchPost(t, "the publish on the shared token", publishAs(listener, body, "Bearer "+rigSharedToken))
	refusedForDispatchPost(t, "the publish from another service's identity token",
		publishAs(listener, body, "Bearer "+issuer.token(t, listenerListedSubject)))
	unconfigured := *d
	useDispatchPrincipal(&unconfigured, "")
	unconfiguredRoutes := http.NewServeMux()
	unconfiguredRoutes.Handle("/v1/messages/publish", publishHandler(&unconfigured, listenerRigLogger(t, "unconfigured listener")))
	refusedForDispatchPost(t, "the publish on Dispatch's token to a listener that names no Dispatch principal",
		publishAs(apiAuth(listenerAPIAuth{verifier: issuer.verifier, logger: listenerRigLogger(t, "unconfigured listener auth")}, unconfiguredRoutes),
			body, "Bearer "+dispatchToken))
	assertNothingKept(t, client, role)

	unnamed := dispatchRolePublish(control)
	unnamed.DispatchPost = nil
	plain, err := json.Marshal(unnamed)
	if err != nil {
		t.Fatal(err)
	}
	refused := publishAs(listener, plain, "Bearer "+dispatchToken)
	requireRefusalNaming(t, "Dispatch's publish under source dispatch naming no post", refused.Code, refused.Body.String(), http.StatusBadRequest, "source")
	assertNothingKept(t, client, control)

	unnamed.Source = "agent"
	asAgent, err := json.Marshal(unnamed)
	if err != nil {
		t.Fatal(err)
	}
	if refused := publishAs(listener, asAgent, "Bearer "+dispatchToken); refused.Code != http.StatusNotFound {
		t.Fatalf("control: Dispatch's publish as agent naming no post and no source session: status %d body %s, want 404", refused.Code, refused.Body.String())
	}
	assertNothingKept(t, client, control)

	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, server.URL+"/v1/messages/publish", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
	request.Header.Set("Authorization", "Bearer "+dispatchToken)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("Dispatch's publish for the role's first holder: %v", err)
	}
	answered, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read the answer to Dispatch's publish for the role's first holder: %v", err)
	}
	var result listenerwire.PublishResponse
	if err := json.Unmarshal(answered, &result); response.StatusCode != http.StatusAccepted || err != nil ||
		!result.Kept || result.KeptUntil == 0 || result.EventID == "" {
		t.Fatalf("Dispatch's publish for the role's first holder: status %d body %s (%v); want 202 kept, naming the copy and kept_until",
			response.StatusCode, answered, err)
	}
	kept := waitForKeptRoleMessage(t, client, role, result.EventID)
	if kept.Source != "dispatch" || kept.SourceSession != "" || kept.SourceEventID != bus.DispatchPostEventID(deliveredPost) {
		t.Fatalf("the kept copy is from %q, session %q, source event %q; want Dispatch's, naming no session and the post %q",
			kept.Source, kept.SourceSession, kept.SourceEventID, bus.DispatchPostEventID(deliveredPost))
	}
	ctx := testwait.Context(t)
	keptCopy, err := client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read role %s's kept copy: %v", role, err)
	}
	awaitWake(t, wakes, wakeKindRole, role)
	if reports := storedRoleWakes(t, client, role); reports != 1 {
		t.Fatalf("the stream holds %d role_message wake reports for %s on %s, want the keep's one", reports, role, bus.LegionWakeTopic)
	}

	const holder = "ses_post_first_holder"
	frames := startStandIn(t, testnats.URL(t), holder)
	if err := d.sessions.Put(holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"aside", "btw", "steer"}}); err != nil {
		t.Fatalf("register the role's first holder: %v", err)
	}
	claim := func(what string) {
		t.Helper()
		if claimed := postRoleClaim(roleSetHandler(d, "test-machine", logging.New("test")), holder, role, "", false); claimed.Code != http.StatusOK {
			t.Fatalf("%s claim of %s: status %d, body %s", what, role, claimed.Code, claimed.Body.String())
		}
	}
	claim("first")
	forwarded := expectFrames(t, frames, 1)[0]
	if forwarded.EventID != result.EventID || forwarded.SourceEventID != kept.SourceEventID {
		t.Fatalf("the first holder received event %s (source event %s), want the kept %s", forwarded.EventID, forwarded.SourceEventID, result.EventID)
	}
	awaitKeptHandoversIdle(t, d.delivery, role)
	cursor, err := client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor: %v", role, err)
	}
	if cursor.Cursor.Kept < keptCopy.Sequence || cursor.Cursor.Claiming != 0 {
		t.Fatalf("role %s's drain cursor after the first claim's handover is %+v, want it past the kept copy at %d with no claim outstanding",
			role, cursor.Cursor, keptCopy.Sequence)
	}
	claim("second")
	awaitKeptHandoversIdle(t, d.delivery, role)
	if count := storedForwards(t, client, contracts.LegacyAgentSubject(holder)); count != 1 {
		t.Fatalf("the stream holds %d messages on %s's agent subject after two claims of %s, want the one forward of the kept copy", count, holder, role)
	}
	noFurtherFrame(t, client.Conn, holder, frames)
}

func storedRoleWakes(t *testing.T, client *bus.Client, role string) int {
	t.Helper()
	reports, err := readStored(testwait.Context(t), client, bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("read the wake reports: %v", err)
	}
	count := 0
	for _, stored := range reports {
		if wakeNamed(wakeReportIn(t, &natsgo.Msg{Data: stored.Data}), wakeKindRole, role) {
			count++
		}
	}
	return count
}
func TestRefuseDispatchPostRejectsInvalidPublishesWith400(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	useDispatchPrincipal(d, rigDispatchPrincipal)
	withLegionAgent(t, d, legionAgentEntry("ses_post_400_other_role", "INFRA-310", "reviewer"))
	publish := func(t *testing.T, request listenerwire.PublishRequest) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		r := postJSON("/v1/messages/publish", string(body))
		r = r.WithContext(withVerifiedPrincipal(r.Context(), rigDispatchPrincipal))
		recorder := httptest.NewRecorder()
		publishHandler(d, listenerRigLogger(t, "listener")).ServeHTTP(recorder, r)
		return recorder
	}

	control := legionclaim.RoleToken("infra", "INFRA-311", "planner")
	answered := publish(t, dispatchRolePublish(control))
	var kept listenerwire.PublishResponse
	if err := json.Unmarshal(answered.Body.Bytes(), &kept); answered.Code != http.StatusAccepted || err != nil || !kept.Kept {
		t.Fatalf("control: Dispatch's delivery for the role's first holder: status %d body %s (%v); want 202 kept", answered.Code, answered.Body.String(), err)
	}
	waitForKeptRoleMessage(t, client, control, kept.EventID)

	for i, row := range []struct {
		name   string
		change func(*listenerwire.PublishRequest)
	}{
		{"a topic that is not a role's", func(p *listenerwire.PublishRequest) { p.Topic = contracts.AgentTopicPrefix + "ses_post_400_target" }},
		{"a source other than dispatch", func(p *listenerwire.PublishRequest) { p.Source = "agent" }},
		{"a source_session named", func(p *listenerwire.PublishRequest) { p.SourceSession = "ses_post_400_sender" }},
		{"a post that is no comment or message", func(p *listenerwire.PublishRequest) {
			p.DispatchPost = &listenerwire.DispatchPost{Kind: "issue", ID: deliveredPost.ID}
		}},
		{"a post whose id is no UUID in lower case", func(p *listenerwire.PublishRequest) {
			p.DispatchPost = &listenerwire.DispatchPost{Kind: deliveredPost.Kind, ID: strings.ToUpper(deliveredPost.ID)}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			role := legionclaim.RoleToken("infra", fmt.Sprintf("INFRA-%d", 312+i), "planner")
			request := dispatchRolePublish(role)
			row.change(&request)
			refused := publish(t, request)
			var refusal listenerwire.APIError
			if err := json.Unmarshal(refused.Body.Bytes(), &refusal); refused.Code != http.StatusBadRequest || err != nil ||
				!slices.Equal(refusal.Expected, []string{"dispatch_post"}) {
				t.Fatalf("status %d body %s (%v); want 400 naming the field dispatch_post", refused.Code, refused.Body.String(), err)
			}
			assertNothingKept(t, client, role)
		})
	}
}

func (r *hourRig) keptForDispatch(l *hourListener, role, mode string) laneCopy {
	r.t.Helper()
	useDispatchPrincipal(l.route, rigDispatchPrincipal)
	body, err := json.Marshal(listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{
			Source: "dispatch", Message: "A person's message for the role's first holder",
			Payload: new(`{"delivery":{"attempt":1,"mode":"` + mode + `"}}`), IdempotencyKey: deliveredPost.ID + ":" + mode,
		},
		Topic:        contracts.RoleTopicPrefix + role,
		Keep:         new(true),
		DispatchPost: &deliveredPost,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
	recorder := httptest.NewRecorder()
	publishHandler(l.route, logging.New("test")).ServeHTTP(recorder, request)
	var answer hourAnswer
	if recorder.Code != http.StatusAccepted || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil || !answer.Kept {
		r.t.Fatalf("Dispatch's delivery to role %s: status %d, body %s; want 202 kept", role, recorder.Code, recorder.Body.String())
	}
	return r.copyOf(role, answer.EventID)
}

func assertDeliveryNoticeOf(t *testing.T, notices []storedNotice, role string, held laneCopy, forwardUnconfirmed bool) {
	t.Helper()
	if len(notices) != 1 {
		t.Fatalf("the stream holds %d expiry notices for role %s, want the delivery's one: %+v", len(notices), role, notices)
	}
	got := notices[0].notice
	if got.EventID != held.item.EventID || got.SourceEventID != bus.DispatchPostEventID(deliveredPost) || got.Role != role ||
		got.DedupeKey != held.item.DedupeKey || got.Sequence != held.sequence || got.KeptAt != held.stored.UnixMilli() {
		t.Fatalf("the expiry notice is %+v, want the copy %s at %d naming the post %q", got, held.item.EventID, held.sequence, bus.DispatchPostEventID(deliveredPost))
	}
	if got.ForwardUnconfirmed != forwardUnconfirmed {
		t.Fatalf("the expiry notice says forward_unconfirmed %t, want %t: %+v", got.ForwardUnconfirmed, forwardUnconfirmed, got)
	}
	if post, ok := bus.ParseDispatchPostEventID(got.SourceEventID); !ok || post != deliveredPost {
		t.Fatalf("the expiry notice's source event %q names %+v (%t), want the post %+v", got.SourceEventID, post, ok, deliveredPost)
	}
	if want := bus.KeptExpiryMsgID(role, held.sequence); notices[0].stored.MsgID != want {
		t.Fatalf("the expiry notice is stored under message id %q, want %q", notices[0].stored.MsgID, want)
	}
}

func assertNoticeCause(t *testing.T, notices []storedNotice, cause, mode string) {
	t.Helper()
	if len(notices) != 1 || notices[0].notice.Cause != cause || notices[0].notice.Mode != mode {
		t.Fatalf("the expiry notices are %+v, want one naming cause %q and mode %q", notices, cause, mode)
	}
}
func TestADispatchDeliverysKeptCopyEndsWithANoticeToDispatch(t *testing.T) {
	t.Parallel()
	t.Run("a the copy's hour ends: one notice naming the post, and no dead letter", func(t *testing.T) {
		rig := newHourRig(t)
		const role = "legion-tt-tt-1-implementer"
		noControllerCopy := rig.watchExpiryController("tt")
		held := rig.keptForDispatch(rig.listeners[0], role, "btw")
		if held.item.SourceSession != "" {
			t.Fatalf("the kept copy names source session %q, want none", held.item.SourceSession)
		}
		rig.sweep()
		if notices := rig.expiryNotices(role); len(notices) != 0 {
			t.Fatalf("inside the copy's hour the stream holds expiry notices %+v, want none", notices)
		}

		rig.moveClock(time.Hour + time.Minute)
		rig.sweep()
		rig.waitPassed(role, held.sequence)
		rig.waitReported(role, expiryNoticeLine, 1)
		rig.sweep()

		assertDeliveryNoticeOf(t, rig.expiryNotices(role), role, held, false)
		assertNoticeCause(t, rig.expiryNotices(role), listenerwire.KeptExpiryCauseExpired, "")
		if letters := rig.envoyLetters(); len(letters) != 0 {
			t.Fatalf("the stream holds dead letters %+v, want none", letters)
		}
		if stored := rig.count(expiryNoticesStored); stored != 1 {
			t.Fatalf("envoy_role_kept_expiry_notices_total counts %d stored, want one", stored)
		}
		if drops := rig.count(hourExpired); drops != 1 {
			t.Fatalf("%s is %d, want the one copy, kept by the listener", hourExpired, drops)
		}
		if lines := rig.lines(expiryNoticeLine, map[string]any{"role": role, "event_id": held.item.EventID}); len(lines) != 1 || lines[0]["kept_by"] != keptByListener {
			t.Fatalf("the notice lines are %v, want one naming kept_by %s", lines, keptByListener)
		}
		rig.checkNoLateExpiryDelivery(role, "ses_hour_dispatch_dropped_late_holder")
		noControllerCopy()
	})

	t.Run("b a copy no walk reached until its hour had ended more than an hour before is told to Dispatch all the same", func(t *testing.T) {
		rig := newHourRig(t)
		const role = "hour-delivery-stale"
		held := rig.keptForDispatch(rig.listeners[0], role, "btw")
		release, taken := rig.listeners[1].cfg.roleKeepDrains.hold(context.Background(), role)
		if !taken {
			t.Fatalf("take role %s's handover guard on the second listener", role)
		}
		defer release()
		awaitKeptHandoversIdle(t, &rig.listeners[0].cfg, role)
		rig.moveClock(3 * time.Hour)
		rig.sweep()
		rig.waitPassed(role, held.sequence)
		rig.waitReported(role, expiryNoticeLine, 1)
		rig.sweep()

		assertDeliveryNoticeOf(t, rig.expiryNotices(role), role, held, false)
		assertNoticeCause(t, rig.expiryNotices(role), listenerwire.KeptExpiryCauseExpired, "")
		if letters := rig.envoyLetters(); len(letters) != 0 {
			t.Fatalf("the stream holds dead letters %+v, want none", letters)
		}
		if drops := rig.count(hourExpiredStale); drops != 1 {
			t.Fatalf("%s is %d, want the stale copy counted once", hourExpiredStale, drops)
		}
	})

	t.Run("c a live holder that does not take the copy's delivery mode: one notice, nothing forwarded, no dead letter", func(t *testing.T) {
		rig := newHourRig(t)
		const (
			role   = "hour-delivery-mode"
			holder = "ses_hour_delivery_mode_holder"
		)
		held := rig.keptForDispatch(rig.listeners[0], role, "steer")
		rig.sweep()
		rig.claim(rig.listeners[1], holder, role,
			session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"btw"}})
		rig.waitPassed(role, held.sequence)
		rig.waitReported(role, expiryNoticeLine, 1)
		rig.sweep()

		assertDeliveryNoticeOf(t, rig.expiryNotices(role), role, held, false)
		assertNoticeCause(t, rig.expiryNotices(role), listenerwire.KeptExpiryCauseDeliveryMode, "steer")
		if lines := rig.lines(hourModeLine, map[string]any{"role": role, "event_id": held.item.EventID}); len(lines) != 1 {
			t.Fatalf("the copy's refusal for its delivery mode is logged %d times, want once: %v", len(lines), lines)
		}
		if stored := rig.envelopesOn(contracts.LegacyAgentSubject(holder)); len(stored) != 0 {
			t.Fatalf("the holder's agent subject holds %+v, want nothing", stored)
		}
		if letters := rig.envoyLetters(); len(letters) != 0 {
			t.Fatalf("the stream holds dead letters %+v, want none", letters)
		}
		if drops := rig.count(hourExpired); drops != 0 {
			t.Fatalf("%s is %d, want no expired copy: the copy ended inside its hour", hourExpired, drops)
		}
	})
}

func (r *hourRig) writeForwardClaim(role string, seq uint64) {
	r.t.Helper()
	current, err := r.client().ReadKeptRoleCursor(r.ctx, role)
	if err != nil {
		r.t.Fatalf("read role %s's drain cursor: %v", role, err)
	}
	body, err := json.Marshal(bus.KeptRoleCursor{Kept: current.Cursor.Kept, Claiming: seq})
	if err != nil {
		r.t.Fatalf("encode the forward's claim: %v", err)
	}
	if _, err := r.client().PublishCursorAt(r.ctx, bus.KeptRoleCursorSubject(role), body, current.Sequence); err != nil {
		r.t.Fatalf("write the forward's claim of the copy at %d: %v", seq, err)
	}
}

func TestADeliverysNoticeKeepsWhatItsClaimSaidWhenAnotherWalkTakesTheClaimOver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refused bool
		forward bool
		claim   string
	}{
		{"the hour ends on a copy no walk claimed", false, false, "expired"},
		{"the hour ends on a copy whose forward was claimed", false, true, "expired_unconfirmed"},
		{"the holder refuses the mode of a copy no walk claimed", true, false, "delivery_mode"},
		{"the holder refuses the mode of a copy whose forward was claimed", true, true, "delivery_mode_unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newHourRig(t)
			const (
				role   = "hour-delivery-claimed"
				holder = "ses_hour_delivery_claimed_holder"
			)
			mode := "btw"
			if tc.refused {
				mode = "steer"
			}
			held := rig.keptForDispatch(rig.listeners[0], role, mode)
			rig.settle(role)
			listener := rig.listeners[1]
			clk := listener.driveClock(t)
			failed := make(chan struct{})
			seam := failingOnce(role, func() { close(failed) })
			seam.installExpiryNotices(t, rig)
			release, taken := rig.listeners[0].cfg.roleKeepDrains.hold(context.Background(), role)
			if !taken {
				t.Fatalf("take role %s's handover guard on the first listener", role)
			}
			defer release()
			if tc.forward {
				rig.writeForwardClaim(role, held.sequence)
			}
			if tc.refused {
				rig.holdClock(held.stored.Add(30 * time.Minute))
			} else {
				rig.holdClock(held.stored.Add(time.Hour + time.Minute))
			}
			var pass <-chan error
			if tc.refused {
				rig.sweep()
				rig.claim(listener, holder, role,
					session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"btw"}})
			} else {
				pass = rig.startPass(1)
			}
			testwait.Receive(t, "the first expiry notice publish, which fails", failed)
			passHandoverPause(t, clk, roleKeepDrainRetryPause)
			if pass != nil {
				testwait.Receive(t, "the second listener's pass to finish after the retry", pass)
			} else {
				awaitKeptHandoversIdle(t, &listener.cfg, role)
			}
			rig.waitPassed(role, held.sequence)
			rig.waitReported(role, expiryNoticeLine, 1)
			rig.sweep()

			assertDeliveryNoticeOf(t, rig.expiryNotices(role), role, held, tc.forward)
			for i, call := range seam.assertTakenOver(t, "expiry notice", held, 0) {
				if call.cursor.DeadLetter != tc.claim {
					t.Fatalf("call %d of the notice's publish found the claim %+v, want its dead_letter to be %q", i+1, call.cursor, tc.claim)
				}
			}
			expired, stale := rig.count(hourExpired), rig.count(hourExpiredStale)
			drops := rig.lines(hourDropLine, map[string]any{"role": role})
			if tc.refused && (expired != 0 || stale != 0 || len(drops) != 0) {
				t.Fatalf("a delivery mode refusal taken over counts %d expired and %d stale copies and logs %d drop lines %v, want none: the copy ended inside its hour",
					expired, stale, len(drops), drops)
			}
			if !tc.refused && (expired != 1 || stale != 0 || len(drops) != 1) {
				t.Fatalf("an expired copy counts %d expired and %d stale copies and logs %d drop lines %v, want one expired copy and one line",
					expired, stale, len(drops), drops)
			}
		})
	}
}

func TestADeliverysNoticeClaimIsTakenOverForTheReasonItWasMade(t *testing.T) {
	t.Parallel()
	const role = "delivery-claimed-role"
	stored := bus.StoredMessage{Sequence: 7, Time: time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)}
	data, err := json.Marshal(contracts.Envelope{
		EventID: "evt_delivery", Source: "dispatch", SourceEventID: bus.DispatchPostEventID(deliveredPost),
		DedupeKey: bus.PublishDedupePrefix + "claimed", Payload: `{"delivery":{"mode":"steer"}}`,
	})
	if err != nil {
		t.Fatalf("encode the copy: %v", err)
	}
	stored.Data = data
	forward := bus.KeptRoleCursor{Kept: 6, Claiming: 7}
	const refuser = "ses_delivery_claim_holder"
	judged := func(holder string, cursor bus.KeptRoleCursor, at time.Duration) keptCopyVerdict {
		return judgeKeptRoleCopy(listenerDeliveryHandlerConfig{}, role, holder, session.SessionEntry{Capabilities: []string{"btw"}}, stored,
			keptCopyClaimOf(cursor, stored.Sequence), func() time.Time { return stored.Time.Add(at) }, func(bus.MsgKey, string) bool { return false })
	}
	for _, tc := range []struct {
		name      string
		holder    string
		cursor    bus.KeptRoleCursor
		at        time.Duration
		reason    rolenotice.Reason
		forwarded bool
		reported  bool
		claim     string
	}{
		{"a copy no walk claimed, read after its hour", "", bus.KeptRoleCursor{Kept: 6}, time.Hour + time.Minute, rolenotice.Expired, false, true, "expired"},
		{"a forward's claim taken over after the hour", "", forward, time.Hour + time.Minute, rolenotice.Expired, true, true, "expired_unconfirmed"},
		{"a delivery mode claim taken over after the hour", "", bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: "delivery_mode"}, 3 * time.Hour, rolenotice.DeliveryMode, false, false, "delivery_mode"},
		{"a delivery mode claim of a forwarded copy taken over after the hour", "", bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: "delivery_mode_unconfirmed"}, 3 * time.Hour, rolenotice.DeliveryMode, true, false, "delivery_mode_unconfirmed"},
		{"a copy no walk claimed, read inside its hour for a holder that does not take its delivery mode", refuser, bus.KeptRoleCursor{Kept: 6}, 30 * time.Minute, rolenotice.DeliveryMode, false, true, "delivery_mode"},
		{"a forward's claim taken over inside the hour for a holder that does not take its delivery mode", refuser, forward, 30 * time.Minute, rolenotice.DeliveryMode, true, true, "delivery_mode_unconfirmed"},
	} {
		first := judged(tc.holder, tc.cursor, tc.at)
		if first.step != keptCopyExpiryNotice || first.drop.Reason != tc.reason || first.drop.Forwarded != tc.forwarded || (first.report != nil) != tc.reported {
			t.Fatalf("%s: judged %+v, want a notice for %s with forwarded %t and a report: %t", tc.name, first, tc.reason, tc.forwarded, tc.reported)
		}
		claimed := bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: claimReason(first.drop)}
		if claimed.DeadLetter != tc.claim {
			t.Fatalf("%s: the notice's claim names %q, want %q", tc.name, claimed.DeadLetter, tc.claim)
		}
		for _, at := range []time.Duration{59 * time.Minute, 3 * time.Hour} {
			again := judged("", claimed, at)
			if again.step != keptCopyExpiryNotice || again.drop.Reason != tc.reason || again.drop.Forwarded != tc.forwarded ||
				claimReason(again.drop) != tc.claim || (again.report != nil) != (tc.reason == rolenotice.Expired) {
				t.Fatalf("%s: its claim taken over by a clock %s after the keep is judged %+v, want a notice for %s with forwarded %t under the claim %q, reported only for an expired copy",
					tc.name, at, again, tc.reason, tc.forwarded, tc.claim)
			}
		}
	}
}

func TestAReleasedForwardClaimStillSaysItsForwardMayHaveReachedAHolder(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		role      string
		claimed   bool
		failure   error
		forwarded bool
		confirmed bool
	}{
		{"a forward's claim taken over, whose forward then fails", "released-forward-taken-over", true, bus.ErrReconnecting, true, false},
		{"a first forward whose answer did not come in time", "released-forward-late", false, bus.ErrForwardNotStored, true, false},
		{"a first forward lost with its connection after it was sent", "released-forward-lost", false, fmt.Errorf("bus: request: %w", bus.ErrRequestLostWithConnection), true, false},
		{"a first forward whose answer did not come in time, and a next one that is confirmed", "released-forward-confirmed", false, bus.ErrForwardNotStored, true, true},
		{"control: a first forward that never left", "released-forward-unsent", false, bus.ErrReconnecting, false, false},
		{"control: a first forward that the grant denied", "released-forward-denied", false, bus.ErrPublishDenied, false, false},
		{"control: a first forward that the stream refused", "released-forward-refused", false,
			fmt.Errorf("%w: %w", bus.ErrForwardNotStored, &natsgo.APIError{Code: 503, ErrorCode: 10077, Description: "maximum bytes exceeded"}), false, false},
	}
	for _, sender := range []string{"dispatch", "session"} {
		for _, tc := range rows {
			tc.role += "-" + sender
			t.Run(sender+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				harness := newListenerDeliveryHarness(t)
				const holder = "ses_released_forward_holder"
				item := listenerTestEnvelope(contracts.RoleTopicPrefix+tc.role, bus.PublishDedupePrefix+tc.role)
				want := bus.KeptCopySession
				item.SourceSession = "ses_released_forward_sender"
				if sender == "dispatch" {
					want = bus.KeptCopyDispatchDelivery
					item.Source, item.SourceEventID, item.SourceSession = "dispatch", bus.DispatchPostEventID(deliveredPost), ""
				}
				if kind := bus.ClassifyKeptCopy(item); kind != want {
					t.Fatalf("the copy is kind %d, want %d, a copy that %s answers for", kind, want, sender)
				}
				kept, err := keepRoleMessage(harness.config, tc.role, item, bus.Keep{})
				if err != nil {
					t.Fatalf("keep the copy: %v; the listener log says why:\n%s", err, harness.logs.String())
				}
				ctx := testwait.Context(t)
				if tc.claimed {
					claim := []byte(fmt.Sprintf(`{"kept":0,"claiming":%d}`, kept.sequence))
					if _, err := harness.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(tc.role), claim, 0); err != nil {
						t.Fatalf("write the forward's claim an ended walk left: %v", err)
					}
				}
				claimRoleWith(t, harness, holder, tc.role, liveRoleActEntry)
				walk := func(cfg listenerDeliveryHandlerConfig, forHolder string, at time.Duration) error {
					t.Helper()
					lane := keptLane{role: tc.role}
					head, err := readKeptLaneHead(ctx, harness.client, lane)
					if err != nil || !head.left {
						t.Fatalf("read role %s's kept lane head: %+v, %v; want the copy left on it", tc.role, head, err)
					}
					_, err = walkKeptRole(ctx, cfg, lane, forHolder, liveRoleActEntry, head, func() time.Time { return time.Now().Add(at) }, reportsInline)
					return err
				}

				failing := harness.config
				failing.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error { return tc.failure })
				if err := walk(failing, holder, bus.KeptRoleClaimWindow+time.Minute); !errors.Is(err, tc.failure) {
					t.Fatalf("the walk whose forward failed ended with %v, want the forward's failure %v", err, tc.failure)
				}
				released, err := harness.client.ReadKeptRoleCursor(ctx, tc.role)
				if err != nil {
					t.Fatalf("read role %s's drain cursor: %v", tc.role, err)
				}
				wantCursor := bus.KeptRoleCursor{}
				if tc.forwarded {
					wantCursor.ForwardUnconfirmed = kept.sequence
				}
				if released.Cursor != wantCursor {
					t.Errorf("the walk's release left the drain cursor %+v, want %+v: nothing claimed, and the copy named as one whose forward may have reached the holder exactly when the stream may hold that forward",
						released.Cursor, wantCursor)
				}

				if tc.confirmed {
					confirming := harness.config
					confirming.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error { return nil })
					if err := walk(confirming, holder, 0); err != nil {
						t.Fatalf("the walk whose forward is confirmed: %v", err)
					}
					if head, err := readKeptLaneHead(ctx, harness.client, keptLane{role: tc.role}); err != nil || head.left {
						t.Fatalf("after the confirmed forward the lane's head is %+v, %v; want nothing left that a letter or a notice could end", head, err)
					}
					return
				}

				var notices []bus.KeptCopyExpiry
				ending := harness.config
				ending.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
					t.Error("a walk after the copy's hour forwarded it")
					return nil
				})
				ending.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
					notices = append(notices, notice)
					return harness.client.PublishKeptCopyExpiry(ctx, notice)
				}
				var letters []string
				ending.publishDeadLetter = func(_ context.Context, _ string, letter contracts.Envelope, _ string) error {
					letters = append(letters, letter.Payload)
					return nil
				}
				if err := walk(ending, "", roleKeepWindow+time.Minute); err != nil {
					t.Fatalf("the walk after the copy's hour: %v\n%s", err, harness.logs.String())
				}
				if sender == "session" {
					says := hourExpiryExplained
					if tc.forwarded {
						says = "The message may have reached that session."
					}
					newKey := "To send the message again, send it as a new message with a new key."
					if len(letters) != 1 || len(notices) != 0 || !strings.Contains(letters[0], says) || !strings.Contains(letters[0], newKey) {
						t.Fatalf("the walk after the copy's hour sent the letters %q and the notices %+v, want one letter that says %q and %q", letters, notices, says, newKey)
					}
					return
				}
				if len(notices) != 1 || notices[0].Sequence != kept.sequence || notices[0].ForwardUnconfirmed != tc.forwarded {
					t.Fatalf("the walk after the copy's hour stored the notices %+v, want the one of the copy at %d with forward_unconfirmed %t",
						notices, kept.sequence, tc.forwarded)
				}
			})
		}
	}
}

func TestAForwardWhoseNoticeFailsLeavesItsCopyUnconfirmed(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role, holder = "forward-notice-refused", "ses_forward_notice_refused_holder"
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+role)
	item.Source, item.SourceEventID, item.SourceSession = "dispatch", bus.DispatchPostEventID(deliveredPost), ""
	kept, err := keepRoleMessage(harness.config, role, item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep the copy: %v; the listener log says why:\n%s", err, harness.logs.String())
	}
	claimRoleWith(t, harness, holder, role, liveRoleActEntry)
	ctx := testwait.Context(t)
	lane := keptLane{role: role}
	head, err := readKeptLaneHead(ctx, harness.client, lane)
	if err != nil || !head.left {
		t.Fatalf("read role %s's kept lane head: %+v, %v; want the copy left on it", role, head, err)
	}
	refused := errors.New("the notice stream refused the publish")
	cfg := harness.config
	forwards := 0
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		forwards++
		return nil
	})
	cfg.publishForwarded = func(context.Context, bus.KeptCopyForwarded) error { return refused }
	result, err := walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, func() time.Time { return time.Now().Add(bus.KeptRoleClaimWindow + time.Minute) }, reportsInline)
	if forwards != 1 || !errors.Is(err, refused) || result.end != roleKeepDrainFailed || !result.unconfirmed {
		t.Fatalf("the walk whose forward landed and whose notice failed forwarded %d times and ended %+v, %v; want one forward, the notice's failure and a failed drain whose copy may have reached the holder",
			forwards, result, err)
	}
	released, err := harness.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor: %v", role, err)
	}
	if want := (bus.KeptRoleCursor{ForwardUnconfirmed: kept.sequence}); released.Cursor != want {
		t.Fatalf("the walk's release left the drain cursor %+v, want %+v: the copy named as one whose forward may have reached the holder", released.Cursor, want)
	}
}

func TestACopysEndDeniedAfterASendThatMayHaveStoredItIsSentAgain(t *testing.T) {
	t.Parallel()
	denied := fmt.Errorf("%w: nats: Permissions Violation for Publish", bus.ErrPublishDenied)
	for _, sender := range []string{"dispatch", "session"} {
		for _, tc := range []struct {
			name    string
			failure error
			again   bool
		}{
			{"denied on a resend after a first send that may have stored it", fmt.Errorf("%w: %w", bus.ErrUnacknowledged, denied), true},
			{"control: denied outright", denied, false},
		} {
			t.Run(sender+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				harness := newListenerDeliveryHarness(t)
				role := "end-denied-" + sender
				if !tc.again {
					role += "-outright"
				}
				item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+role)
				item.SourceSession = "ses_end_denied_sender"
				if sender == "dispatch" {
					item.Source, item.SourceEventID, item.SourceSession = "dispatch", bus.DispatchPostEventID(deliveredPost), ""
				}
				kept, err := keepRoleMessage(harness.config, role, item, bus.Keep{})
				if err != nil {
					t.Fatalf("keep the copy: %v; the listener log says why:\n%s", err, harness.logs.String())
				}
				ctx := testwait.Context(t)
				lane := keptLane{role: role}
				var ends []uint64
				calls := 0
				cfg := harness.config
				cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
					t.Error("a walk after the copy's hour forwarded it")
					return nil
				})
				cfg.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
					if sender != "dispatch" {
						t.Errorf("the walk sent an expiry notice %+v for a copy that a session answers for", notice)
					}
					calls++
					if calls == 1 {
						return tc.failure
					}
					if err := harness.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
						return err
					}
					ends = append(ends, notice.Sequence)
					return nil
				}
				cfg.publishDeadLetter = func(ctx context.Context, topic string, letter contracts.Envelope, msgID string) error {
					if sender != "session" {
						t.Errorf("the walk sent a dead letter %+v for a copy that Dispatch answers for", letter)
					}
					calls++
					if calls == 1 {
						return tc.failure
					}
					if err := harness.client.PublishStoredAs(ctx, topic, letter, msgID); err != nil {
						return err
					}
					ends = append(ends, kept.sequence)
					return nil
				}
				walk := func() (roleKeepDrainResult, error) {
					t.Helper()
					head, err := readKeptLaneHead(ctx, harness.client, lane)
					if err != nil || !head.left {
						t.Fatalf("read role %s's kept lane head: %+v, %v; want the copy left on it", role, head, err)
					}
					return walkKeptRole(ctx, cfg, lane, "", liveRoleActEntry, head, func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) }, reportsInline)
				}
				result, err := walk()
				head, headErr := readKeptLaneHead(ctx, harness.client, lane)
				if headErr != nil {
					t.Fatalf("read role %s's kept lane head after the first walk: %v", role, headErr)
				}
				if !tc.again {
					if err != nil || head.left || calls != 1 {
						t.Fatalf("the walk whose end NATS denied outright ended %+v, %v, with the copy left %t after %d publishes; want the copy ended after one",
							result, err, head.left, calls)
					}
					return
				}
				if !errors.Is(err, bus.ErrUnacknowledged) || result.end != roleKeepDrainFailed || !head.left {
					t.Fatalf("the walk whose end was denied after a send that may have stored it ended %+v, %v, with the copy left %t; want a failed drain that leaves the copy to be ended again",
						result, err, head.left)
				}
				if _, err := walk(); err != nil {
					t.Fatalf("the walk after the denied end: %v\n%s", err, harness.logs.String())
				}
				if head, err := readKeptLaneHead(ctx, harness.client, lane); err != nil || head.left {
					t.Fatalf("after the end was sent again the lane's head is %+v, %v; want the copy ended", head, err)
				}
				if len(ends) != 1 || ends[0] != kept.sequence || calls != 2 {
					t.Fatalf("the walks sent %d ends and the stream acknowledged them for the copies %v, want two sends and the one end of the copy at %d", calls, ends, kept.sequence)
				}
				if sender != "dispatch" {
					subject := contracts.LegacyAgentSubject(item.SourceSession)
					letters, err := readStored(ctx, harness.client, subject)
					if err != nil {
						t.Fatalf("read the dead letters on %s: %v", subject, err)
					}
					var letter contracts.Envelope
					if len(letters) != 1 || json.Unmarshal(letters[0].Data, &letter) != nil || letter.Source != "envoy" || letter.SourceEventID != item.EventID {
						t.Fatalf("the stream holds %d messages on %s, the first %+v; want the one dead letter of the message %s", len(letters), subject, letter, item.EventID)
					}
					return
				}
				notices, err := readStored(ctx, harness.client, bus.KeptExpiredSubject(role))
				if err != nil {
					t.Fatalf("read role %s's expiry notices: %v", role, err)
				}
				var notice bus.KeptCopyExpiry
				if len(notices) != 1 || json.Unmarshal(notices[0].Data, &notice) != nil || notice.Sequence != kept.sequence {
					t.Fatalf("the stream holds %d expiry notices of role %s, the first %+v; want the one of the copy at %d", len(notices), role, notice, kept.sequence)
				}
			})
		}
	}
}

type storedForward struct {
	stored bus.StoredMessage
	notice bus.KeptCopyForwarded
}

func (r *hourRig) forwardNotices(role string) []storedForward {
	r.t.Helper()
	var found []storedForward
	for _, stored := range r.stored(bus.KeptForwardedSubject(role)) {
		held := storedForward{stored: stored}
		if err := json.Unmarshal(stored.Data, &held.notice); err != nil {
			r.t.Fatalf("decode the forward notice stored at %d: %v", stored.Sequence, err)
		}
		found = append(found, held)
	}
	return found
}

func (r *hourRig) rewindKeptCursor(role string, seq uint64) {
	r.t.Helper()
	current, err := r.client().ReadKeptRoleCursor(r.ctx, role)
	if err != nil {
		r.t.Fatalf("read role %s's drain cursor: %v", role, err)
	}
	body, err := json.Marshal(bus.KeptRoleCursor{Kept: seq - 1})
	if err != nil {
		r.t.Fatalf("encode the rewound cursor: %v", err)
	}
	if _, err := r.client().PublishCursorAt(r.ctx, bus.KeptRoleCursorSubject(role), body, current.Sequence); err != nil {
		r.t.Fatalf("rewind role %s's drain cursor to before %d: %v", role, seq, err)
	}
}

// The walk that forwards a copy of Dispatch's delivery of a post to the role's live holder stores
// one forward notice on the role's forward subject before it confirms the copy: it names the
// holder, the copy's envelope, the post and the copy's stream sequence, under the copy's own
// message id, which Dispatch's outbox settles the delivery's attempts delivered by. A copy the
// listener kept for a sender session, and a copy Dispatch's outbox kept, are forwarded and store no
// forward notice. A second walk over the same copy, whether it forwards the copy again or ends it as
// one the holder took already, passes the copy with the stream still holding the one notice, under
// the copy's own message id. With tellDispatchForwarded taken away, the walk stores no notice of a
// forward.
func TestADispatchDeliverysKeptCopyForwardedToAHolderSendsANoticeToDispatch(t *testing.T) {
	t.Parallel()
	holderEntry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"btw"}}

	t.Run("a Dispatch's delivery forwarded to the holder: one notice naming the holder", func(t *testing.T) {
		rig := newHourRig(t)
		const (
			role   = "forward-delivery-told"
			holder = "ses_forward_delivery_holder"
		)
		held := rig.keptForDispatch(rig.listeners[0], role, "btw")
		rig.sweep()
		if notices := rig.forwardNotices(role); len(notices) != 0 {
			t.Fatalf("with no holder the stream holds forward notices %+v, want none", notices)
		}
		rig.claim(rig.listeners[1], holder, role, holderEntry)
		rig.waitPassed(role, held.sequence)
		rig.waitReported(role, hourForwardLine, 1)

		if forwarded := rig.envelopesOn(contracts.LegacyAgentSubject(holder)); len(forwarded) != 1 || forwarded[0].SourceEventID != held.item.SourceEventID {
			t.Fatalf("the holder's agent subject holds %+v, want the one forward of the copy", forwarded)
		}
		notices := rig.forwardNotices(role)
		if len(notices) != 1 {
			t.Fatalf("the stream holds %d forward notices for role %s, want one: %+v", len(notices), role, notices)
		}
		want := bus.KeptCopyForwarded{
			NoticedCopy: bus.NoticedCopy{
				EventID: held.item.EventID, SourceEventID: bus.DispatchPostEventID(deliveredPost), Role: role,
				DedupeKey: held.item.DedupeKey, Sequence: held.sequence, KeptAt: held.stored.UnixMilli(),
			},
			Session: holder, ForwardedAt: notices[0].notice.ForwardedAt,
		}
		if notices[0].notice != want || want.ForwardedAt < want.KeptAt {
			t.Fatalf("the forward notice is %+v, want %+v forwarded at or after its keep", notices[0].notice, want)
		}
		if msgID := bus.KeptForwardedMsgID(role, held.sequence); notices[0].stored.MsgID != msgID {
			t.Fatalf("the forward notice is stored under message id %q, want %q", notices[0].stored.MsgID, msgID)
		}
		if expired := rig.expiryNotices(role); len(expired) != 0 {
			t.Fatalf("the stream holds expiry notices %+v, want none for a copy the holder took", expired)
		}
	})

	t.Run("b a sender's copy and an outbox copy are forwarded and store no forward notice", func(t *testing.T) {
		rig := newHourRig(t)
		const (
			role   = "forward-not-dispatch"
			holder = "ses_forward_not_dispatch_holder"
		)
		rig.kept(rig.listeners[0], roleMessage(role, "ses_forward_sender", "From a session"))
		outbox := rig.keep(role, outboxCopy(role, "", "From the outbox"))
		rig.sweep()
		rig.claim(rig.listeners[1], holder, role, holderEntry)
		rig.waitPassed(role, outbox.sequence)
		rig.waitReported(role, hourForwardLine, 2)

		if forwarded := rig.envelopesOn(contracts.LegacyAgentSubject(holder)); len(forwarded) != 2 {
			t.Fatalf("the holder's agent subject holds %+v, want both copies forwarded", forwarded)
		}
		if notices := rig.forwardNotices(role); len(notices) != 0 {
			t.Fatalf("the stream holds forward notices %+v, want none for copies Dispatch did not deliver", notices)
		}
	})

	t.Run("c a second walk over the copy leaves the stream holding one notice", func(t *testing.T) {
		rig := newHourRig(t)
		const (
			role   = "forward-delivery-again"
			holder = "ses_forward_delivery_again_holder"
		)
		held := rig.keptForDispatch(rig.listeners[0], role, "btw")
		rig.sweep()
		rig.claim(rig.listeners[1], holder, role, holderEntry)
		rig.waitPassed(role, held.sequence)
		if notices := rig.forwardNotices(role); len(notices) != 1 {
			t.Fatalf("after the first walk over the copy the stream holds forward notices %+v, want one", notices)
		}

		rig.rewindKeptCursor(role, held.sequence)
		rig.sweep()
		rig.waitPassed(role, held.sequence)

		if notices := rig.forwardNotices(role); len(notices) != 1 || notices[0].notice.Session != holder || notices[0].notice.Sequence != held.sequence {
			t.Fatalf("after two walks over the copy the stream holds forward notices %+v, want the one naming %s and %d", notices, holder, held.sequence)
		}
	})
}

// Every expiry notice names why its copy ended, from the drop the walk judged: the end of the hour,
// the delivery mode the holder does not advertise (with that mode, where the walk read it: a walk
// that took over another's claim of the drop knows no mode), a key the hub holds a message for
// another role under, and a copy the bus takes no room for with its header. Dispatch words the
// attempt's failure by it (model.KeptDeliveryFailure). With the cause taken away, every notice
// reads as the end of the hour, and the delivery mode, key conflict and too large rows fail.
func TestEachExpiryNoticeNamesWhyItsCopyEnded(t *testing.T) {
	t.Parallel()
	body, err := json.Marshal(contracts.Envelope{EventID: "evt_cause", Topic: contracts.RoleTopicPrefix + "cause-role", DedupeKey: "cause-key"})
	if err != nil {
		t.Fatal(err)
	}
	stored := bus.StoredMessage{Sequence: 9, Data: body, Time: time.Unix(60, 0)}
	var item contracts.Envelope
	if err := json.Unmarshal(body, &item); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		drop        rolenotice.Drop
		cause, mode string
	}{
		{"the copy's hour ended", rolenotice.Drop{Reason: rolenotice.Expired}, listenerwire.KeptExpiryCauseExpired, ""},
		{"the holder does not advertise the copy's mode", rolenotice.Drop{Reason: rolenotice.DeliveryMode, Holder: true, Mode: "steer"},
			listenerwire.KeptExpiryCauseDeliveryMode, "steer"},
		{"a walk took over the claim of a delivery mode drop", rolenotice.Drop{Reason: rolenotice.DeliveryMode}, listenerwire.KeptExpiryCauseDeliveryMode, ""},
		{"the hub holds a message for another role under the copy's id", rolenotice.Drop{Reason: rolenotice.KeyConflict, Forwarded: true},
			listenerwire.KeptExpiryCauseKeyConflict, ""},
		{"the copy is too large for the bus with its header", rolenotice.Drop{Reason: rolenotice.TooLarge},
			listenerwire.KeptExpiryCauseTooLarge, ""},
	} {
		notice := keptCopyExpiry("cause-role", stored, item, stored.Time.Add(time.Minute), tc.drop)
		if notice.Cause != tc.cause || notice.Mode != tc.mode || notice.ForwardUnconfirmed != tc.drop.Forwarded {
			t.Errorf("%s: the notice is %+v, want cause %q, mode %q and forward_unconfirmed %t", tc.name, notice, tc.cause, tc.mode, tc.drop.Forwarded)
		}
		encoded, err := json.Marshal(notice)
		if err != nil {
			t.Fatal(err)
		}
		var decoded bus.KeptCopyExpiry
		if err := json.Unmarshal(encoded, &decoded); err != nil || decoded != notice {
			t.Errorf("%s: the notice decodes as %+v (%v), want %+v", tc.name, decoded, err, notice)
		}
	}
	var earlier bus.KeptCopyExpiry
	if err := json.Unmarshal([]byte(`{"event_id":"evt_old","role":"cause-role","sequence":3}`), &earlier); err != nil || earlier.Cause != "" || earlier.Mode != "" {
		t.Errorf("an earlier listener's notice decodes as %+v (%v), want no cause and no mode", earlier, err)
	}
}
