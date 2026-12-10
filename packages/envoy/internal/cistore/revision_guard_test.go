package cistore

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestLegacyGuardStatisticsRefuseAnUnservableWatcher(t *testing.T) {
	loop := &RevisionLoop{watcher: &kvwatch.Watcher{}}
	if got, ok := loop.LegacyGuardStats(); ok || got != (LegacyGuardStats{}) {
		t.Fatalf("an unservable watcher answered %+v, %t; want no statistics", got, ok)
	}
}

// A second process reconstructs both guard classes and the oldest actionable age from the bucket,
// including a head whose partial read left Unreadable text without marking its guard unreadable.
func TestLegacyGuardStatisticsSurviveRestart(t *testing.T) {
	g, first, value := guardedByPass(t)
	g.partial(t, evidenceHeadOf(first), value.Seq-1, first)
	g.fake.Advance(12*time.Second + 750*time.Millisecond)
	second := first
	second.SHA = strings.Repeat("b", 40)
	g.legacyWrite(t, second)
	g.settleNothing(t, second, "the second guarded head")
	third := first
	third.SHA = strings.Repeat("c", 40)
	g.legacyWrite(t, third)
	g.settleNothing(t, third, "the unreadable guarded head")
	g.unreadable(t, evidenceHeadOf(third), evidenceOf(t, g.store, third).Seq)
	want := LegacyGuardStats{Heads: 2, OldestAgeSeconds: 12, UnreadableHeads: 1}
	g.assertGuardStats(t, want)

	restarted := openStore(t, g.conn, WithEvidenceBucket(g.handle), WithClock(stampsOn(t, g.fake)))
	ctx, cancel := context.WithCancel(context.Background())
	loop, err := StartRevisionLoop(ctx, restarted, RevisionLoopConfig{Clock: g.fake})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the reconstructed guard statistics loop to stop", loop.Done())
	})
	if err := loop.watcher.WaitComplete(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if got, ok := loop.LegacyGuardStats(); !ok || got != want {
		t.Fatalf("the restarted loop reconstructed %+v, servable %t; want %+v", got, ok, want)
	}
	g.assertGuardStats(t, want)
}

func TestLegacyGuardStatisticsClearWhenTheSeriesExpires(t *testing.T) {
	for _, path := range expiryPaths {
		t.Run(path.name, func(t *testing.T) {
			g, o, value := guardedByPass(t)
			g.unreadable(t, evidenceHeadOf(o), value.Seq)
			g.assertGuardStats(t, LegacyGuardStats{UnreadableHeads: 1})
			g.expire(t, path, o)
			// A purge leaves no watch marker; a fresh read must release the row it no longer finds.
			if err := g.loop.watcher.Rewatch(testwait.Context(t), g.conn); err != nil {
				t.Fatal(err)
			}
			if err := g.loop.watcher.WaitFollowing(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			g.assertGuardStats(t, LegacyGuardStats{})
		})
	}
}
