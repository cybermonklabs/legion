//go:build testhooks && natslive

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestProbeLastWhatWasServedWhileTheReadsFailed(t *testing.T) {
	t.Parallel()
	p := newProbe(t, listenertest.Binary(t, listenertest.Build{}))
	l := p.listener(t, "probe-served")
	l.waitHealthy(t)
	p.scanned(t, l)
	const again, zero, moved, witness = "ses_p_later_again", "ses_p_later_zero", "ses_p_later_native", "ses_p_witness"
	for _, session := range []string{again, zero, moved, witness} {
		p.client(t, session)
	}
	p.failReads()
	p.wants(t, "the witness", l, witness, onlyOld, 200, "")
	for _, session := range []string{again, zero, moved} {
		p.wants(t, "while the reads fail, only the paths cannot be read", l, session, onlyOld, 200, "")
		p.hears(t, session, "while the reads fail")
	}
	p.answerReads()
	p.scanned(t, l)
	time.Sleep(25 * time.Second)

	tryAgain := says{StoredPath: "none", PathProblem: "try_again"}
	made := p.consumer(t, again)
	p.wants(t, "readable again, none with try_again: a heartbeat", l, again, tryAgain, 200, "")
	p.hears(t, again, "after that heartbeat")
	p.wants(t, "readable again, none with try_again: other topics", l, again, tryAgain, 503, "path_unknown", probeMore)
	p.hears(t, again, "after the refusal")
	if now := p.consumer(t, again); made == nil || now == nil || !now.Created.Equal(made.Created) {
		t.Errorf("WRONG the consumer was %+v and is %+v", made, now)
	}
	p.wants(t, "readable again, none with the number 0: a heartbeat", l, zero, never, 200, "")
	p.hears(t, zero, "after that heartbeat")
	p.wants(t, "readable again, none with the number 0: other topics", l, zero, never, 200, "", probeMore)
	p.hears(t, zero, "after the other topics")

	since := time.Now()
	p.wants(t, "readable again, native: a heartbeat", l, moved, isNative, 503, "path_elsewhere")
	if !p.stops(t, l, moved, since) {
		t.Errorf("WRONG the delivery of %s still runs 65 s after its heartbeat at native", moved)
	}
	p.silent(t, moved, witness, "after the heartbeat at native")
}

func TestProbeLastCreatesStayUnansweredUntilTheMoveHasEnded(t *testing.T) {
	t.Parallel()
	p := newProbe(t, listenertest.Binary(t, listenertest.Build{}))
	l := p.listener(t, "probe-unanswered")
	l.waitHealthy(t)
	p.scanned(t, l)
	const session, witness = "ses_p_unanswered", "ses_p_witness"
	for _, s := range []string{session, witness} {
		p.client(t, s)
		p.wants(t, "served: "+s, l, s, never, 200, "")
		p.hears(t, s, "first")
	}
	name := p.consumer(t, session).Name
	var held []*testnats.Withheld
	for _, subject := range []string{"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name, "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name + "." + contracts.LegacyAgentSubject(session), "$JS.API.CONSUMER.DURABLE.CREATE." + bus.Stream + "." + name} {
		held = append(held, p.proxy.Withhold(subject, ""))
	}
	count := func() (n int) {
		for _, w := range held {
			n += int(w.Count())
		}
		return n
	}
	p.proxy.ForgetClients()
	for until := time.Now().Add(80 * time.Second); count() == 0 && time.Now().Before(until); {
		time.Sleep(100 * time.Millisecond)
	}
	if count() == 0 {
		t.Fatal("no restart made the consumer anew")
	}
	p.failReads()
	p.records.put(t, session, moveOpen)
	t.Logf("the first create is held, a consumer stands: %t; now each read fails and the move is open", p.consumer(t, session) != nil)
	time.Sleep(45 * time.Second)
	p.records.put(t, session, moveEnded(native.SideNative, false))
	t.Logf("the move has ended on the new side; %d creates were held until now", count())
	for _, w := range held {
		w.Drop()
	}
	for until := time.Now().Add(75 * time.Second); time.Now().Before(until); time.Sleep(time.Second) {
		if info := p.consumer(t, session); info != nil {
			t.Errorf("WRONG the consumer %s stands beside the new side, made %s", info.Name, info.Created)
			break
		}
	}
	p.wants(t, "a heartbeat at native while the reads fail", l, session, isNative, 503, "path_unknown|path_elsewhere")
	p.none(t, session)
	p.answerReads()
	time.Sleep(25 * time.Second)
	p.none(t, session)
	p.silent(t, session, witness, "once the records can be read")
}
