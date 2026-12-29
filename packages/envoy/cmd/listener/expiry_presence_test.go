//go:build testhooks

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// An accepted registration tells of expired mail and then writes its session's presence. The notice ends before the
// presence has to, so neither takes the other's time: a presence that gets no answer leaves the notice in the same answer,
// and after a judgement that takes all of its time the presence is written.
func TestALossIsToldBeforeThePresenceIsWrittenAndNeitherTakesTheTimeOfTheOther(t *testing.T) {
	t.Parallel()
	const presence, judgement = "presence write", "judgement"
	for _, path := range []struct {
		name      string
		unchanged bool
	}{{"a full registration", false}, {"an unchanged heartbeat", true}} {
		for _, slow := range []string{presence, judgement} {
			t.Run(fmt.Sprintf("%s with a slow %s", path.name, slow), func(t *testing.T) {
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
				rig.deps.clock = fake
				records := keepPresence(t, rig.sessionConsumerRig)
				subject, err := native.PresenceKeySubject(rig.sessionID, "")
				if err != nil {
					t.Fatalf("name the session's presence record: %v", err)
				}
				budgetEnds := fake.Now().Add(sendRequestBudget)
				holdRecordRead := func() *testnats.Withheld {
					return proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.KnownSessionBucket, `"last_by_subj":"`+testnats.KVSubject(bus.KnownSessionBucket, rig.sessionID)+`"`)
				}
				unlocked := make(chan *testnats.Withheld, 1)
				rig.deps.afterRegistrationUnlock = func(string) {
					fake.Advance(sendRequestBudget - time.Millisecond)
					unlocked <- holdRecordRead()
				}
				answered := make(chan *httptest.ResponseRecorder, 1)
				body := rig.registration(t, expiryReturn{})
				go func() { answered <- rig.send(t, body) }()
				record := testwait.Receive(t, "the registration to spend its budget", unlocked)
				t.Cleanup(record.Release)
				testwait.Receive(t, "the registration to check its record", record.Held())
				hold := holdRecordRead
				if slow == presence {
					hold = func() *testnats.Withheld { return proxy.Withhold(subject, "") }
				}
				step := hold()
				t.Cleanup(step.Release)
				fake.Advance(knownRecordWriteTimeout - 100*time.Millisecond)
				begins := fake.Now()
				record.Release()
				testwait.Receive(t, "the "+slow+" to begin", step.Held())
				ends, tells := budgetEnds.Add(knownRecordWriteBound()), false
				written, failed := int64(1), int64(0)
				if slow == presence {
					tells = true
					ends = begins.Add(requestBoundAtLeast(presenceCallTimeout))
					if last := budgetEnds.Add(requestBoundAtLeast(presenceWriteAfterBudget)); last.Before(ends) {
						ends = last
					}
					written, failed = 0, 1
				}
				fake.AwaitArmedAt(t, "the end of the time of the "+slow, ends)
				fake.Set(ends)
				answer := testwait.Receive(t, "the registration to answer", answered)
				requireStatus(t, answer, http.StatusOK, "the registration with a slow "+slow)
				if told := expiryAnswerOf(t, answer); told.gap != tells {
					t.Fatalf("the registration with a slow %s tells of the loss: %t, want %t: %s", slow, told.gap, tells, told.raw)
				}
				records.requireOutcomes(t, "after the registration with a slow "+slow, written, failed, 0)
				step.Release()
				rig.deps.afterRegistrationUnlock = nil
				rig.deps.clock = clocktest.WithNow(clocktest.New(time.Now()), time.Now)
				rig.requireGaps(t, "at the next registrations", expiryReturn{}, !tells, false)
			})
		}
	}
}
