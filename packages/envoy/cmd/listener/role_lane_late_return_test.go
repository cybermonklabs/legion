package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// lateFrameWithdrawnFromTheReturningHolderReachesItOnce is F1-RETURN. The publish route
// withdraws its forward to a, stored late while the role was with b, by the production late mark
// (withdrawLateForward), on the kept lane of the frame's keep time: the default lane, or with
// keepFor the timed lane Dispatch's keep_for names. a's session consumer has not read the frame:
// a held the role through the listener that is gone. a then claims the role back, and the send's
// retry meets the withdrawn frame and forwards it past the mark. Only then does a's relay start,
// with a claim naming a: it must read the late frame's mark on that lane, acknowledge the frame
// with no send, and relay the forward past it, so a receives the message once.
func lateFrameWithdrawnFromTheReturningHolderReachesItOnce(t *testing.T, keepFor time.Duration) {
	t.Parallel()
	rig := newCrashRig(t)
	a, b, role, message := "ses_f1_return_a", "ses_f1_return_b", "f1-return", "a late frame withdrawn from a holder the role returns to"
	send := func(body string) *httptest.ResponseRecorder {
		return rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body)
	}
	var withdrawn lateWithdrawal
	if keepFor == 0 {
		rig.gone(b)
		withdrawn = withdrawLateForwardTo(t, rig, a, b, role, message)
	} else {
		a, b, role, message = a+"_timed", b+"_timed", role+"-timed", message+" on a timed lane"
		send = func(body string) *httptest.ResponseRecorder { return publishAsDispatch(rig, body) }
		rig.gone(b)
		withdrawn = withdrawLateKeptForwardTo(t, rig, a, b, role, message, keepFor)
	}
	rig.register(rig.away, a, "epoch-2")
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role }})
	rig.claim(rig.mux, a, role)
	rig.idle(rig.cfg(), role)
	answer := requireAnswered(t, "F1-RETURN: the retry of the late withdrawn frame", send(withdrawn.body), a)
	if past := pastForwards(t, rig, contracts.LegacyAgentSubject(a)); past != 1 {
		t.Fatalf("F1-RETURN: the retry answered 200 for %s while %s's subject holds %d forwards past the withdrawn frame, want 1", answer.EventID, a, past)
	}
	back := startSessionStandIn(t, rig.url, a, answerDone)
	rig.register(rig.mux, a, "epoch-3")
	frames := framesOf(rig.throughHandover(back, a, role), message)
	if len(frames) != 1 || frames[0].seq == withdrawn.seq {
		t.Fatalf("F1-RETURN: %s received the message %d times (frames %v), want once, by the forward past the mark: its relay sent the withdrawn late frame at sequence %d",
			a, len(frames), frameEvents(frames), withdrawn.seq)
	}
	awaitAcked(t, rig.consumers, a, max(withdrawn.seq, frames[0].seq))
}

// publishAsDispatch sends body, a /v1/messages/publish request, as Dispatch's verified principal,
// which alone may ask for keep_for.
func publishAsDispatch(rig *crashRig, body string) *httptest.ResponseRecorder {
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	request := postJSON("/v1/messages/publish", body)
	request = readingKeyTaken(request.WithContext(withVerifiedPrincipal(request.Context(), testDispatchPrincipal)))
	response := httptest.NewRecorder()
	rig.mux.ServeHTTP(response, request)
	return response
}

// withdrawLateKeptForwardTo is withdrawLateForwardTo for Dispatch's publish of message with
// keep_for keepFor, whose forward carries the keep headers, so its withdrawal mark lies on the
// role's lane for that keep time rather than the default kept lane.
func withdrawLateKeptForwardTo(t *testing.T, rig *crashRig, a, b, role, message string, keepFor time.Duration) lateWithdrawal {
	t.Helper()
	rig.gone(a)
	if recorder := rig.claimThrough(rig.away, a, role, lateForwardProcess); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s; want 200", a, role, recorder.Code, recorder.Body.String())
	}
	body := messageJSON(t, map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "dispatch", "message": message,
		"keep_for": keepFor.String(), "idempotency_key": uuid.NewString()}, nil)
	held, release := rig.holdForward(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- publishAsDispatch(rig, body) }()
	testwait.Receive(t, "the publish's forward to "+a+" passing its fence and waiting", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	release()
	first := testwait.Receive(t, "the held publish's answer once its forward was released", answered)
	var failure listenerwire.RoleSendFailure
	if err := json.Unmarshal(first.Body.Bytes(), &failure); err != nil || first.Code != http.StatusGatewayTimeout ||
		failure.Reason != string(sendDeliveryFailed) || failure.Holder != a || !strings.Contains(failure.Error, roles.ErrForwardStoredTooLate.Error()) {
		t.Fatalf("the held publish answered %d %s, want 504 delivery_failed naming %s and %q: the row withdraws nothing", first.Code, first.Body.String(), a, roles.ErrForwardStoredTooLate)
	}
	forward := rig.awaitStored(contracts.LegacyAgentSubject(a), failure.EventID, "the withdrawn forward on "+a+"'s own subject")
	lane := (keptLane{role: role, keepFor: keepFor}).subject()
	marks := countStoredMatching(t, rig.harness.client, lane, func(stored bus.StoredMessage) bool {
		frame, err := readRoleFrame(stored.Data)
		if err != nil {
			return false
		}
		item := frame.envelope()
		return item.EventID == failure.EventID && isWithdrawnFrame(item.DedupeKey, stored.MsgID, role)
	})
	if marks != 1 {
		t.Fatalf("%s holds %d withdrawal marks of %s, want 1: the row withdraws nothing on the timed lane", lane, marks, failure.EventID)
	}
	return lateWithdrawal{body: body, eventID: failure.EventID, seq: forward.seq}
}
