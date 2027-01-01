//go:build testhooks

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
			spend := func() { fake.Advance(knownRecordWriteTimeout - 100*time.Millisecond) }
			rig.deps.afterRegistrationUnlock = func(string) {
				fake.Advance(sendRequestBudget - time.Millisecond)
				if path.unchanged {
					spend()
				}
			}
			holdRecordRead := func() *testnats.Withheld {
				return proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.KnownSessionBucket, `"last_by_subj":"`+testnats.KVSubject(bus.KnownSessionBucket, rig.sessionID)+`"`)
			}
			records := make(chan *testnats.Withheld, 1)
			if !path.unchanged {
				rig.deps.consumers.beforeAnswer = func() { records <- holdRecordRead() }
			}
			judgments := make(chan *testnats.Withheld, 1)
			rig.relays.beforeExpiryNotice = func(string) { judgments <- holdRecordRead() }
			answered := make(chan *httptest.ResponseRecorder, 1)
			body := rig.registration(t, expiryReturn{})
			go func() { answered <- rig.send(t, body) }()
			if !path.unchanged {
				record := testwait.Receive(t, "the registration to begin its record's write", records)
				t.Cleanup(record.Release)
				testwait.Receive(t, "the registration's first read of its record", record.Held())
				spend()
				record.Release()
			}
			judged := testwait.Receive(t, "the registration to judge its expired mail", judgments)
			t.Cleanup(judged.Release)
			testwait.Receive(t, "the read of what the session is owed", judged.Held())
			fake.AwaitArmedAt(t, "the end of the registration's time for its expired mail", start.Add(sendRequestBudget+knownRecordWriteTimeout))
			fake.Set(start.Add(sendRequestBudget + knownRecordWriteTimeout))
			requireStatus(t, testwait.Receive(t, "the registration to answer", answered), http.StatusOK, "the registration whose expired mail was not judged in time")
			judged.Release()
			rig.deps.afterRegistrationUnlock = nil
			rig.deps.consumers.beforeAnswer = nil
			rig.relays.beforeExpiryNotice = nil
			rig.deps.clock = clocktest.WithNow(clocktest.New(time.Now()), time.Now)
			rig.requireGaps(t, "at the next registration", expiryReturn{}, true, false)
		})
	}
}

func (rig *consumerCallCutRig) unsubscribeInOutage(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	fake := rig.clock
	arrived := fake.Now()
	ctx := testwait.Context(t)
	disconnected := make(chan struct{})
	rig.deps.consumers.afterStoredRowRead = sync.OnceFunc(func() {
		rig.proxy.Cut()
		select {
		case <-disconnected:
		case <-ctx.Done():
		}
	})
	info := make(chan struct{})
	sawInfo := sync.OnceFunc(func() { close(info) })
	rig.deps.consumers.consumers.SetInfoFault(func(string) error {
		sawInfo()
		return nil
	})
	defer rig.deps.consumers.consumers.SetInfoFault(nil)
	from := rig.harness.logs.Len()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		if answer := serveReconnectRequest(ctx, rig.sessionConsumerRig, http.MethodPost, "/v1/interests/unsubscribe", body); !testwait.PastGiveUp(ctx) {
			answered <- answer
		}
	}()
	waitConsumerConnectionEvent(t, rig.sessionConsumerRig, from, "envoy nats disconnected")
	close(disconnected)
	testwait.Receive(t, "the filter write to enter the consumer Info call", info)
	deadline := arrived.Add(sendRequestBudget)
	fake.AwaitArmedAt(t, "the unsubscribe route budget", deadline)
	fake.Set(deadline.Add(time.Nanosecond))
	answer := testwait.Receive(t, "the unsubscribe 503 after its budget ended", answered)
	rig.deps.consumers.afterStoredRowRead = nil
	return answer
}

func TestAnUnsubscribeWhoseConsumerCallMeetsANATSReconnectFailsByName(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_unsubscribe_consumer_call"
		topic     = "notifications.team.unsubscribe-consumer-call"
	)
	rig := newConsumerCallCutRig(t)
	registerReconnectSession(t, rig.sessionConsumerRig, consumerRegistration(sessionID, "epoch-1", topic))
	recorder := rig.unsubscribeInOutage(t, unsubscribeBody(t, sessionID, topic))
	t.Logf("the unsubscribe whose consumer call met the reconnect answered %d %s", recorder.Code, strings.TrimSpace(recorder.Body.String()))
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), reconnectingReason+": context deadline exceeded") {
		t.Errorf("the unsubscribe answered %d %s, want 503 naming the reconnect at the route deadline", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(rig.harness.logs.String(), reconnectBufferRefusal) {
		t.Errorf("the listener logged %q, want the reconnect named instead", reconnectBufferRefusal)
	}
}

func TestTheRetryOfAnUnsubscribeThatEmptiedTheRecordAnswers200(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_unsubscribe_emptied_record"
		topic     = "notifications.team.unsubscribe-emptied-record"
	)
	rig := newConsumerCallCutRig(t)
	registerReconnectSession(t, rig.sessionConsumerRig, consumerRegistration(sessionID, "epoch-1", topic))
	get := func() *httptest.ResponseRecorder {
		return serveReconnectRoute(t, rig.sessionConsumerRig, http.MethodGet, "/v1/interests/"+sessionID, "")
	}
	read := get()
	if read.Code != http.StatusOK {
		t.Fatalf("GET /v1/interests/%s answered %d %s, want 200", sessionID, read.Code, read.Body.String())
	}
	var record struct {
		Topics []string `json:"topics"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &record); err != nil {
		t.Fatalf("decode the record %s: %v", read.Body.String(), err)
	}
	agentSubject := contracts.LegacyAgentSubject(sessionID)
	if !slices.Contains(record.Topics, agentSubject) || !slices.Contains(record.Topics, topic) {
		t.Fatalf("the record holds %v, want %s and %s among its topics", record.Topics, agentSubject, topic)
	}
	body := unsubscribeBody(t, sessionID, record.Topics...)

	first := rig.unsubscribeInOutage(t, body)
	t.Logf("the unsubscribe of every topic whose consumer call met the reconnect answered %d %s", first.Code, strings.TrimSpace(first.Body.String()))
	if first.Code != http.StatusServiceUnavailable || !strings.Contains(first.Body.String(), reconnectingReason) ||
		first.Header().Get("Retry-After") != "1" {
		t.Fatalf("the first attempt answered %d %s (Retry-After %q), want 503 naming %q with Retry-After 1",
			first.Code, first.Body.String(), first.Header().Get("Retry-After"), reconnectingReason)
	}
	if emptied := get(); emptied.Code != http.StatusOK || !strings.Contains(emptied.Body.String(), `"topics":[]`) {
		t.Fatalf("GET /v1/interests/%s after the first attempt answered %d %s, want 200 with topics []: that attempt emptied the record",
			sessionID, emptied.Code, emptied.Body.String())
	}
	rig.restore(t, sessionID)

	retry := serveReconnectRoute(t, rig.sessionConsumerRig, http.MethodPost, "/v1/interests/unsubscribe", body)
	t.Logf("the retry once NATS was back answered %d %s", retry.Code, strings.TrimSpace(retry.Body.String()))
	if retry.Code != http.StatusOK {
		t.Fatalf("the retry answered %d %s, want 200: the first attempt removed every topic", retry.Code, retry.Body.String())
	}
	var answer struct {
		Removed []string `json:"removed"`
	}
	if err := json.Unmarshal(retry.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the retry's answer %s: %v", retry.Body.String(), err)
	}
	if !slices.Equal(answer.Removed, record.Topics) {
		t.Errorf("the retry answered removed %v (%s), want the topics it named, %v: the record holds none of them",
			answer.Removed, retry.Body.String(), record.Topics)
	}
	if emptied := get(); emptied.Code != http.StatusOK || !strings.Contains(emptied.Body.String(), `"topics":[]`) {
		t.Errorf("GET /v1/interests/%s after the retry answered %d %s, want 200 with topics []", sessionID, emptied.Code, emptied.Body.String())
	}
}
