package nativeclient_test

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestCell6LateHoldWaitsForOldHostAfterRetirementAnswer(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	delivery := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(15, 10))))
	o, n := r.ctx, r.sibling
	r.step(nativeclient.ChangeScope{Now: r.now, From: o, To: nativeclient.ContextConfig{ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic}}})
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: n})
	reg := one[nativeclient.SendRegistration](t, effects)
	r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{RequestID: one[nativeclient.SendTail](t, effects).Request.RequestID, Result: &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: r.tail(), TailAt: r.now, Registration: tailRegistration(streamA, r.now)}}})
	retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: n, RequestID: reg.Request.RequestID, Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg.Request, 8, 3, r.now), MailboxStreamID: streamA}}))
	none[nativeclient.SendRoleCatchup](t, r.step(nativeclient.RoleHeld{Now: r.now, Context: n, Role: heldRole(1, 7, map[string]listenerwire.RoleClaimProject{roleProject: {HandledPosition: 10, ExpiryFloor: 10}})}))
	effects = r.retirementAnswer(retire, nil)
	none[nativeclient.Close](t, effects)
	none[nativeclient.SendRoleCatchup](t, effects)
	receipt := one[nativeclient.SendReceipt](t, r.host(delivery.Ticket, nativeclient.HostApplied))
	if receipt.Context != o || receipt.Request.ReceiptSeq != 15 {
		t.Fatalf("receipt %+v, want O's 15", receipt)
	}
	effects = r.answer(receipt, success(15, 15))
	if close := one[nativeclient.Close](t, effects); close.Context != o {
		t.Fatalf("close %+v, want O", close)
	}
	if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != n {
		t.Fatalf("read %+v, want N after handover", read)
	}
}
