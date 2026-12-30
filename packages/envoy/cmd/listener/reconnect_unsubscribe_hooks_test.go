//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARegistrationJudgesItsExpiredMailInsideItsTime(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name      string
		unchanged bool
	}{{"a full registration", false}, {"an unchanged heartbeat", true}} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			rig, proxy := expiryReadAheadRig(t)
			rig.join(t, expirySession)
			var standIn *sessionStandIn
			if path.unchanged {
				standIn = rig.attach(t, func(relayedFrame) []string { return []string{bus.RelayReplyReceived} })
				rig.comeBack(t, expiryReturn{})
			}
			lost := rig.store(t, contracts.LegacyAgentSubject(rig.sessionID))
			if standIn != nil {
				standIn.receive(t, 1)
			}
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			fake := clocktest.New(time.Now())
			start := fake.Now()
			rig.deps.clock = fake
			holdRecordRead := func() *testnats.Withheld {
				return proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.KnownSessionBucket, `"last_by_subj":"`+testnats.KVSubject(bus.KnownSessionBucket, rig.sessionID)+`"`)
			}
			records := make(chan *testnats.Withheld, 1)
			rig.deps.afterRegistrationUnlock = func(string) {
				fake.Advance(sendRequestBudget - time.Millisecond)
				if path.unchanged {
					records <- holdRecordRead()
				}
			}
			if !path.unchanged {
				rig.deps.consumers.beforeAnswer = func() { records <- holdRecordRead() }
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			body := rig.registration(t, expiryReturn{})
			go func() { answered <- rig.send(t, body) }()
			record := testwait.Receive(t, "the registration to spend its budget", records)
			t.Cleanup(record.Release)
			testwait.Receive(t, "the registration to check its record", record.Held())
			judged := holdRecordRead()
			t.Cleanup(judged.Release)
			fake.Advance(knownRecordWriteTimeout - 100*time.Millisecond)
			record.Release()
			if !path.unchanged {
				reconciled := judged
				testwait.Receive(t, "the registration to reconcile its record's topics", reconciled.Held())
				judged = holdRecordRead()
				t.Cleanup(judged.Release)
				reconciled.Release()
			}
			testwait.Receive(t, "the read of what the session is owed", judged.Held())
			fake.AwaitArmedAt(t, "the end of the registration's time for its expired mail", start.Add(sendRequestBudget+knownRecordWriteTimeout))
			fake.Set(start.Add(sendRequestBudget + knownRecordWriteTimeout))
			requireStatus(t, testwait.Receive(t, "the registration to answer", answered), http.StatusOK, "the registration whose expired mail was not judged in time")
			judged.Release()
			rig.deps.afterRegistrationUnlock = nil
			rig.deps.consumers.beforeAnswer = nil
			rig.deps.clock = clocktest.WithNow(clocktest.New(time.Now()), time.Now)
			rig.requireGaps(t, "at the next registration", expiryReturn{}, true, false)
		})
	}
}
