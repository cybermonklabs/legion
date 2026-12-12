package intake

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// e: the GitHub durable is lost and the stream's MaxAge drops the messages it missed; the gap is
// repaired once by the daemon's start read.
func testGitHubRetentionExpiry(t *testing.T) {
	t.Helper()
	r := newLossRig(t)
	config := r.stream.CachedInfo().Config
	config.MaxAge, config.Duplicates = 2*time.Second, time.Second
	stream, err := r.js.UpdateStream(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	r.stream = stream
	consumer := githubConsumerName(r.spec.Project)
	r.checkpoint(t, consumer, factMarks(), func() uint64 {
		return publish(t, r.js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1)).Sequence
	})
	if err := r.stream.DeleteConsumer(t.Context(), consumer); err != nil {
		t.Fatal(err)
	}
	for n := 2; n <= 3; n++ {
		publish(t, r.js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", n), pullRequestOpenedEnvelope(t, n))
	}
	testwait.Eventually(t, "the old GitHub messages expired by MaxAge", func() bool {
		info, err := r.stream.Info(t.Context())
		return err == nil && info.State.Msgs == 0 && info.State.FirstSeq >= 4
	})
	publish(t, r.js, "notifications.github.sjawhar.legion.pr.4", pullRequestOpenedEnvelope(t, 4))
	var calls atomic.Int32
	r.spec.RepairGitHub = func(context.Context) (string, error) { calls.Add(1); return "", nil }
	defer runConsumers(t, r.open(t), factMarks())()
	testwait.Eventually(t, "the GitHub coverage gap resolved", func() bool { return openGaps(t, r.pool, consumer) == 0 })
	if got := calls.Load(); got != 1 {
		t.Fatalf("GitHub repair calls = %d, want one", got)
	}
}

// aa: an idle filtered consumer still cannot lift a fence while its coverage gap is open.
func testGapBlocksIdleFence(t *testing.T) {
	t.Helper()
	r := newLossRig(t)
	handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, nil })
	r.checkpoint(t, r.name, handler, func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
	r.lose(t, r.name, func() uint64 {
		r.publishEvents(t, "CAPTURE-3", 4, 8)
		return publish(t, r.js, "notifications.unrelated.last", []byte(`{}`)).Sequence
	})
	position, err := r.open(t).DispatchPosition(t.Context())
	if err != nil || !position.Idle || !position.Gap || position.Reached(9) {
		t.Fatalf("idle position=%+v err=%v; want an idle unresolved gap and Reached(9)=false", position, err)
	}
}

// f: the listener-wake durable is lost past retention; its reports cannot be read again, so the
// gap resolves at once as given up, and its note says so.
func testWakeRetentionGap(t *testing.T) {
	t.Helper()
	r := newLossRig(t)
	r.open(t)
	consumer := wakeConsumerName(r.spec.Project)
	r.lose(t, consumer, func() uint64 {
		var last uint64
		for n := range 9 {
			last = publish(t, r.js, fmt.Sprintf("notifications.unrelated.%d", n), []byte(`{}`)).Sequence
		}
		return last
	})
	defer runConsumers(t, r.open(t))()
	testwait.Eventually(t, "the wake coverage gap resolved", func() bool { return openGaps(t, r.pool, consumer) == 0 })
	if !strings.Contains(r.logs.String(), "listener wake reports in a lost stream range cannot be re-read") {
		t.Fatalf("no wake-gap warning: %s", r.logs.String())
	}
	if note, givenUp := latestGap(t, r.pool, consumer); !givenUp || !strings.Contains(note, "8 lost stream messages cannot be read again") {
		t.Fatalf("the wake gap closed with note %q, given up %t; want it given up, its note counting the lost messages", note, givenUp)
	}
}
