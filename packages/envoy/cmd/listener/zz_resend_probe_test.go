package main

import (
	"net/http"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestProbeAPostSentAgainAfterItsCopyEndedIsKeptAgain(t *testing.T) {
	t.Parallel()
	hours := newHourRig(t)
	l := hours.listeners[0]
	const role = "pass-resend"
	met := metrics.New()
	rig := &passRig{pass: newRolePass(l.route, newRolePassGauge(met), newListenerRequests(met), logging.New("test"))}
	if err := rig.pass.subscribe(); err != nil {
		t.Fatalf("subscribe to the hand-overs: %v", err)
	}
	rig.service = testnats.Connect(t, hours.uri, natsgo.CustomInboxPrefix(natsgrant.RoleServiceInbox))
	t.Cleanup(rig.service.Close)

	item := passPost(role)
	rig.send(t, passOf(t, passDispatch(), item)).require(t, "the first try", http.StatusAccepted)
	hours.settle(role)
	hours.driveClocks()
	hours.moveClock(time.Hour + time.Minute)
	hours.sweepTogether()
	hours.waitReported(role, expiryNoticeLine, 1)
	hours.moveClock(0)

	answer := rig.send(t, passOf(t, passDispatch(), item)).require(t, "the second try, under the same key and event id", http.StatusAccepted)
	hours.settle(role)
	copies, notices := hours.laneCopies(role), hours.expiryNotices(role)
	for index, held := range copies {
		t.Logf("copy %d: sequence=%d event_id=%s dedupe_key=%s", index+1, held.sequence, held.item.EventID, held.item.DedupeKey)
	}
	for index, told := range notices {
		t.Logf("notice %d: event_id=%s copy_sequence=%d attempt=%d", index+1, told.notice.EventID, told.notice.Sequence, told.notice.Attempt)
	}
	t.Logf("the second try's answer: %s", answer.body)
	if len(copies) != 2 || len(notices) != 1 {
		t.Fatalf("the lane holds %d copies and %d notices, want the second copy kept beside the end of the first", len(copies), len(notices))
	}
	if copies[0].item.EventID != copies[1].item.EventID || notices[0].notice.EventID != copies[1].item.EventID ||
		notices[0].notice.Sequence != copies[0].sequence || answer.taken.EventID != copies[1].item.EventID {
		t.Fatal("the notice of the first copy's end can be told from the second copy by the event id")
	}
}
