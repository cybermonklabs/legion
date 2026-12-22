package daemon

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestNoticeProofCanShortenKeepWithoutChangingTheDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		keep time.Duration
		want time.Duration
	}{
		{name: "default", want: time.Hour},
		{name: "two_minutes", keep: 2 * time.Minute, want: 2 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCoreRig(t, false, false)
			r.runner.noticeKeep = tc.keep
			const issue = "LEGION-1"
			architectClaimOn(t, r.sup, issue, supervise.StateWorking, "ses_arch")
			topic := architectTopic(t, issue)
			r.listener.unhold(topic)
			id := r.queue(issue, phaseFinished)
			key := fmt.Sprintf("legion/LEGION/outbox/%d/%d", id, rowCreatedAt(t, r.pool, id).UnixMicro())
			r.run()
			published := r.toldOnce(topic, phaseFinished.Kind)
			if got := r.listener.keepsTo(topic); !slices.Equal(got, []time.Duration{tc.want}) {
				t.Fatalf("requested keep durations = %v; want one publish with %s", got, tc.want)
			}
			r.after(tc.want - time.Millisecond)
			r.notOnItsIssue(issue)
			if got := r.listener.keepsTo(topic); len(got) != 1 {
				t.Fatalf("waiting for Envoy republished the kept notice: %v", got)
			}
			r.clock = r.clock.Add(time.Millisecond)
			r.report(intake.NoticeReportExpired, topic, published.key)
			if posts := r.dispatch.postsOn(issue); len(posts) != 1 {
				t.Fatalf("after expiry: %d issue posts, want one", len(posts))
			}
			_, alerts := r.alerts.state()
			if len(alerts) != 1 || alerts[0]["once_id"] != key {
				t.Fatalf("after expiry: alerts %+v, want one alert keyed to row %d", alerts, id)
			}
		})
	}
}

func TestShortNoticeKeepCapsAnEffectThatWaitedBeforePublishing(t *testing.T) {
	t.Parallel()
	const id = "outbox/1"
	sent := time.Now().Truncate(time.Millisecond)
	clock := sent
	runner := &outbox{now: func() time.Time { return clock }, noticeKeep: 2 * time.Minute}
	run := noticeRun{State: notice.State{Notices: []notice.Notice{{ID: id, Sent: core.Time(sent.UnixMilli())}}}}
	// The core asked for two minutes at sent, but the worker did not carry the effect out yet.
	effect := notice.Effect{ID: id, Kind: notice.Deliver, KeepFor: 120_000}
	clock = sent.Add(30 * time.Second)
	if got, ok := runner.noticeKeepAt(run, effect); !ok || got != time.Minute {
		t.Errorf("publishing after 30s asks for %s (allowed=%t), want one whole minute", got, ok)
	}
	clock = sent.Add(time.Minute + time.Millisecond)
	if got, ok := runner.noticeKeepAt(run, effect); ok || got != 0 {
		t.Errorf("publishing with less than one minute left asks for %s (allowed=%t), want no publish", got, ok)
	}
}
