package daemon

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// FactMinuteLine is the message of the line the daemon writes once a minute about its facts in
// flight (logFactMinutes). The production check reads its project's lines by this text.
const FactMinuteLine = "trees: facts in flight over the last minute"

// minuteConsumers is what the minute line reads of the intake consumers (intake.Consumers).
type minuteConsumers interface {
	PrefixLag(ctx context.Context, now time.Time) map[string]float64
	TakeApplied() map[string]int
}

// logFactMinutes writes FactMinuteLine at INFO at every minute's end on clock, the daemon's own,
// until ctx ends. Its fields are the minute it covers and the build that wrote it, then what the
// barrier saw in that minute (treelock.Minute): peak, the greatest number of distinct trees whose
// facts held their keys at one instant; composedPeak, the most transactions holding a composed
// apply's locks at one instant; exclusiveWaits, the exclusive takes that waited 1 ms or more for
// the barrier; exclusiveWaitMaxSeconds, the longest of those;
// exclusiveWaitingOldestSeconds, the age of the oldest exclusive take still waiting at the
// minute's end, 0 when none waits; and exclusiveByType, an object from each fact type's name in
// package intake to the facts of that type that committed as an exclusive operation in that
// minute, by their scope or after a fallback, {} when none. Last is consumers, one group per
// durable consumer by its name
// with its prefixLagSeconds, the age at the minute's end of its oldest delivered message that has
// not finished (intake.Consumers.PrefixLag), and applied, the messages whose fact committed with a
// new processed_events mark in that minute (intake.Consumers.TakeApplied); a consumer that applied
// none writes 0, never leaves the field out. A minute the clock passed whole while the process
// did not run writes no line, so the lines name distinct minutes.
func logFactMinutes(ctx context.Context, clock supervise.Clock, consumers minuteConsumers, revision string, log *slog.Logger) {
	next := clock.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	for {
		reached := make(chan struct{})
		timer := clock.At(next, func() { close(reached) })
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-reached:
		}
		now := clock.Now().UTC()
		end := now.Truncate(time.Minute)
		writeFactMinute(ctx, log, end.Add(-time.Minute), now, revision, treelock.Minute(now), consumers)
		next = end.Add(time.Minute)
	}
}

// writeFactMinute writes one minute line for the minute that starts at minute, read at now.
func writeFactMinute(ctx context.Context, log *slog.Logger, minute, now time.Time, revision string, reading treelock.MinuteReading, consumers minuteConsumers) {
	lags, applied := consumers.PrefixLag(ctx, now), consumers.TakeApplied()
	groups := make([]any, 0, len(lags))
	for _, name := range slices.Sorted(maps.Keys(lags)) {
		groups = append(groups, slog.Group(name, "prefixLagSeconds", lags[name], "applied", applied[name]))
	}
	log.Info(FactMinuteLine,
		"minute", minute.Format(time.RFC3339),
		"revision", revision,
		"peak", reading.Peak,
		"composedPeak", reading.ComposedPeak,
		"exclusiveWaits", reading.ExclusiveWaits,
		"exclusiveWaitMaxSeconds", reading.ExclusiveWaitMax.Seconds(),
		"exclusiveWaitingOldestSeconds", reading.ExclusiveWaitingOldest.Seconds(),
		"exclusiveByType", reading.ExclusiveByType,
		slog.Group("consumers", groups...),
	)
}
