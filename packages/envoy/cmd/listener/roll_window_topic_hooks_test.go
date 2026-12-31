//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAPublishOnATopicASubjectAddedInsideTheRereadGapCapturesIsNotRefused(t *testing.T) {
	t.Parallel()
	const uncaptured = "notifications.lxspec.probe.gap"
	url := testnats.URL(t)
	rereads := clocktest.New(time.Now())
	rig, js := rollWindowRig(t, url, url, bus.WithSubjectsRereadClock(rereads), bus.WithStreamSubjectsRefresh(24*time.Hour))
	onStillClock(rig.deps, clocktest.New(time.Now()))
	if ended := rig.deps.client.SubjectsRereadEnded(); !ended.IsZero() {
		t.Fatalf("a read of the stream's subjects ended at %s before the row's first publish, on a reread clock that stands still: that publish would wait out a gap the clock never ends", ended)
	}

	if answer := publishOn(rig.mux, uncaptured); answer.Code != http.StatusBadRequest {
		t.Fatalf("a publish on %s, which no stream captures, was answered %d %s, want 400", uncaptured, answer.Code, answer.Body.String())
	}
	read := rig.deps.client.SubjectsRereadEnded()
	if read.IsZero() {
		t.Fatal("the refused publish ended no read of the stream's subjects; the row needs the read whose end the gap runs from")
	}
	addStreamSubject(t, js, rollNewerSubject)
	if rig.deps.client.DeployedStreamCaptures(rollTopic) {
		t.Fatalf("the listener judged %s captured before reading the subjects again; the row needs the subjects it read before the newer build's start", rollTopic)
	}

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- publishOn(rig.mux, rollTopic) }()
	gapEnd := read.Add(rollRereadGap)
	testwait.Until(t, "the publish to arm its wait out of the rest of the reread gap, to "+gapEnd.String(), func() ([]time.Time, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("a publish on %s asked inside %s of the listener's last read was answered %d %s before that gap ended: it did not wait out the gap",
				rollTopic, rollRereadGap, answer.Code, answer.Body.String())
		default:
		}
		armed := rereads.Armed()
		return armed, slices.ContainsFunc(armed, gapEnd.Equal)
	})
	rereads.Set(gapEnd)
	answer := testwait.Receive(t, "the publish on "+rollTopic+" to answer once the reread gap has passed", answered)
	if answer.Code != http.StatusOK {
		t.Fatalf("a publish on %s, which the subject the newer build added inside %s of the listener's last read captures, was answered %d %s: refused on the subjects that read held",
			rollTopic, rollRereadGap, answer.Code, answer.Body.String())
	}
	requireStored(t, js, rollTopic)
}
