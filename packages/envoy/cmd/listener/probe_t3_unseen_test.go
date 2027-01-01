//go:build testhooks && natslive

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestProbeARecordThatOpensAfterTheReadsFailed(t *testing.T) {
	t.Parallel()
	p := newProbe(t, listenertest.Binary(t, listenertest.Build{}))
	l := p.listener(t, "probe-unseen")
	l.waitHealthy(t)
	p.scanned(t, l)
	const zero, runs, bare, witness = "ses_p_unseen_zero", "ses_p_unseen_runs", "ses_p_unseen_bare", "ses_p_witness"
	for _, session := range []string{zero, runs, bare, witness} {
		p.client(t, session)
	}
	p.wants(t, "the witness", l, witness, never, 200, "")
	p.wants(t, "served before its move", l, runs, never, 200, "")
	p.hears(t, runs, "before the reads fail")

	p.failReads()
	for _, session := range []string{zero, runs} {
		p.records.put(t, session, moveOpen)
	}
	p.wants(t, "open and not seen, the number 0, a first registration", l, zero, never, 200, "")
	p.hears(t, zero, "before the change, which the check allows")
	p.wants(t, "open and not seen, the number 0, served before", l, runs, never, 200, "", probeMore)
	p.hears(t, runs, "before the change, which the check allows")

	for _, session := range []string{zero, runs, bare} {
		p.records.put(t, session, moveEnded(native.SideNative, false))
	}
	for _, session := range []string{zero, runs} {
		p.wants(t, "after the change, at native, other topics", l, session, isNative, 503, "path_unknown|path_elsewhere", "notifications.slack.C1PROBE")
		p.mail(t, session, "after the change, while the reads fail")
	}
	code, reason, _ := p.registers(t, l, bare, noToken)
	t.Logf("KNOWN a session without a token that moved after the last whole scan: %d %s, and a consumer stands: %t", code, reason, p.consumer(t, bare) != nil)
	time.Sleep(3 * time.Second)
	for _, session := range []string{zero, runs} {
		t.Logf("after the change, while the reads fail: %s has a consumer %t and got %d frames in all", session, p.consumer(t, session) != nil, p.standIns[session].Frames())
	}

	p.answerReads()
	since := time.Now()
	for _, session := range []string{zero, runs, bare} {
		if !p.stops(t, l, session, since) {
			t.Errorf("WRONG %s is still served 65 s after the records can be read", session)
		}
		p.silent(t, session, witness, "once the records can be read")
	}
}
