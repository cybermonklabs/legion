package api

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

// levelledRecorder keeps the records at level and above, as the server's handler does at the
// level DISPATCH_LOG_LEVEL names, so slog.Default().Enabled answers what it answers there.
type levelledRecorder struct {
	logtest.Recorder
	level slog.Level
}

func (r *levelledRecorder) Enabled(_ context.Context, level slog.Level) bool {
	return level >= r.level
}

// A recompute writes the line that times it (recomputeTrace) at info once it ended slowRecompute
// or more past its due moment, and at debug otherwise, so a server at info logs the slow ones and
// no other, and one at debug every one. The hub's clock stands still (newStillHubClock), so the
// marks a write left fall due at one instant and a recompute ends at the instant the clock stands
// at: the test moves the clock past the due moment by the lateness it wants, to the nanosecond,
// and waits for none. The recompute of the new view's subscribe is due as it is made, so it ends
// at its due moment and is never slow.
func TestTheHubLogsARecomputeThatEndedLateAtInfoAndEveryOtherAtDebug(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	cases := []struct {
		level slog.Level
		late  time.Duration
		// subscribe and change are the levels the lines of the subscribe's recompute and of the
		// change's were logged at, in the order logged.
		subscribe, change []slog.Level
	}{
		{slog.LevelInfo, slowRecompute - time.Nanosecond, nil, nil},
		{slog.LevelInfo, slowRecompute, nil, []slog.Level{slog.LevelInfo}},
		{slog.LevelDebug, slowRecompute - time.Nanosecond, []slog.Level{slog.LevelDebug}, []slog.Level{slog.LevelDebug}},
		{slog.LevelDebug, slowRecompute, []slog.Level{slog.LevelDebug}, []slog.Level{slog.LevelInfo}},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%v, %v after due", c.level, c.late), func(t *testing.T) {
			records := &levelledRecorder{level: c.level}
			logtest.SetDefault(t, records)
			clock := newStillHubClock()
			rig := newClockedHubRig(t, clock)
			seedHubSettings(t, rig.database)
			conn := newFakeLiveConn()
			rig.hub.Subscribe(conn, subscribeFrame("m", presetView(deliveryLiveTimeline, 7, "")))
			conn.snapshot(t, "m")
			rig.settle(t)
			// A merge marks the view dirty at the clock's instant, and it falls due viewQuiet on.
			upsertPR(t, rig.database, hubPR(1, clock.Now().Add(-time.Hour)))
			rig.hub.catchUpNow()
			clock.Advance(viewQuiet + c.late)
			conn.delta(t, "m")
			// Every recompute has ended, its lines written, once the hub has stopped.
			rig.stop()
			logged := map[string][]slog.Level{}
			for _, record := range records.Records() {
				if record.Message != "dispatch: delivery live hub timed a recompute" {
					continue
				}
				attrs := map[string]slog.Value{}
				record.Attrs(func(attr slog.Attr) bool {
					attrs[attr.Key] = attr.Value
					return true
				})
				if attrs["view"].String() != deliveryLiveTimeline {
					continue
				}
				cause := attrs["cause"].String()
				logged[cause] = append(logged[cause], record.Level)
				began, ended := attrs["began_unix_us"].Int64(), attrs["ended_unix_us"].Int64()
				if began <= 0 || ended < began {
					t.Errorf("the %s recompute's times: began_unix_us=%d ended_unix_us=%d, want a beginning and an end after it", cause, began, ended)
				}
			}
			for cause, want := range map[string][]slog.Level{deliveryCauseSubscribe: c.subscribe, deliveryCauseChange: c.change} {
				if got := logged[cause]; !slices.Equal(got, want) {
					t.Errorf("at %v with the clock %v past the due moment the %s recompute's times were logged at %v, want %v", c.level, c.late, cause, got, want)
				}
			}
		})
	}
}
