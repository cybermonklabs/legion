package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/lanerepair"
)

const backfillStreamLimit = 1 << 20

func (r *backfillRig) limitStream() {
	r.t.Helper()
	info, err := r.js.StreamInfo(lanerepair.AnswersStream)
	if err != nil {
		r.t.Fatal(err)
	}
	config := info.Config
	config.MaxBytes, config.Discard = backfillStreamLimit, nats.DiscardNew
	if _, err := r.js.UpdateStream(&config); err != nil {
		r.t.Fatal(err)
	}
}

func (r *backfillRig) streamBytes() int {
	r.t.Helper()
	info, err := r.js.StreamInfo(lanerepair.AnswersStream)
	if err != nil {
		r.t.Fatal(err)
	}
	return int(info.State.Bytes)
}

func (r *backfillRig) fillStream(percent int) {
	r.t.Helper()
	const envelope = 100
	size := backfillStreamLimit*(2*percent+1)/200 - r.streamBytes() - envelope
	if _, err := r.js.Publish("notifications.github.acme.widgets.pull_request.opened", make([]byte, size)); err != nil {
		r.t.Fatal(err)
	}
	if got := r.streamBytes() * 100 / backfillStreamLimit; got != percent {
		r.t.Fatalf("the stream is filled to %d%%, want %d%%", got, percent)
	}
}

// The backfill brings back old events and nobody waits for it, so it stops at 55% of the limit of the
// stream that webhooks come in on, before the repair of lost objects does. It says both numbers, exits 1
// and records no full backfill while open heads are left. At 57% it reads no head, and a full run at
// 53% reads every one. Where the stream passes the line while a head is read, the run sends nothing
// more, and the next run reads the heads that are left.
func TestTheBackfillStopsWhereTheStreamOfTheAnswersFills(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.limitStream()
	rig.suspend(2, "cutover-prepare")
	rig.activate(3, "cutover-tested")
	activation := rig.moveLaneControl(3, time.Hour)
	rig.github.installation("acme", 7, 15000)
	for n := 1; n <= 3; n++ {
		sha, id, suite := backfillSHA(n), int64(100+n), int64(10+n)
		rig.openPR(n, sha)
		rig.storeRunAt(sha, id, suite, "build", activation.Add(-time.Hour))
		rig.github.head(sha, &fakeHead{
			runs:   []map[string]any{fakeRunAt(id, suite, sha, "build", otherCIApp, activation.Add(time.Minute), activation.Add(2*time.Minute))},
			suites: []map[string]any{fakeSuiteAt(suite, sha, 1, otherCIApp, activation.Add(time.Minute))},
		})
	}
	full := func() (int, string, int) {
		t.Helper()
		before := len(rig.github.seen())
		code, out := rig.run()
		var sent int
		for n := 1; n <= 3; n++ {
			sent += len(headRequests(rig.github.seen()[before:], backfillSHA(n)))
		}
		return code, out, sent
	}
	recorded := func() (done bool) {
		t.Helper()
		if err := rig.db.Pool.QueryRow(t.Context(), `select exists (select 1 from ci_lane_controls where backfill_completed_at is not null)`).Scan(&done); err != nil {
			t.Fatal(err)
		}
		return done
	}
	stopped := func(when, out string, code int) {
		t.Helper()
		if want := fmt.Sprintf("of its %d bytes, and a backfill stops at 55 %%", backfillStreamLimit); code != 1 || !strings.Contains(out, want) {
			t.Fatalf("%s the run exited %d, want 1 and %q:\n%s", when, code, want, out)
		}
		if line := lastLine(t, out); !strings.Contains(line.installations, "stopped") {
			t.Errorf("%s the last line names %q, want acme stopped", when, line.installations)
		}
		if recorded() {
			t.Errorf("%s a full backfill is recorded", when)
		}
	}

	rig.fillStream(57)
	code, out, sent := full()
	stopped("at 57%", out, code)
	if sent != 0 {
		t.Errorf("at 57%% the run sent %d requests for heads, want none", sent)
	}

	if err := rig.js.PurgeStream(lanerepair.AnswersStream); err != nil {
		t.Fatal(err)
	}
	head := backfillSHA(2)
	rig.github.onRequest = func(request backfillRequest) {
		if strings.Contains(request.path, head) && strings.HasSuffix(request.path, "/check-suites") {
			rig.fillStream(56)
		}
	}
	code, out, _ = full()
	stopped("while the second head is read", out, code)
	requests := rig.github.seen()
	if last := requests[len(requests)-1]; !strings.HasSuffix(last.path, head+"/check-suites") {
		t.Errorf("the run's last request is %v, want none after the line was passed", last)
	}

	rig.github.onRequest = nil
	if err := rig.js.PurgeStream(lanerepair.AnswersStream); err != nil {
		t.Fatal(err)
	}
	rig.fillStream(53)
	if code, out, _ := full(); code != 0 || !recorded() {
		t.Fatalf("at 53%% the run exited %d, want 0 and a full backfill recorded:\n%s", code, out)
	}
	for n := 1; n <= 3; n++ {
		if !rig.whole(backfillSHA(n)) {
			t.Errorf("head %d is not whole after the last run", n)
		}
	}
}
