package intake

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// SharedOnlyMissWindow is how long after the daemon applies a shared-lane wake for one of its own
	// sessions the wake's project copy may still come. It covers the listener's own retries of a
	// wake whose project resolves late, 1, 2, 4 and 8 minutes after the wake was owed.
	SharedOnlyMissWindow = 15 * time.Minute
	// WakeLaneGateWindow is the window that the cut's per-project gate reads.
	WakeLaneGateWindow = 24 * time.Hour

	WakeLaneGatePass    = "pass"
	WakeLaneGateRefused = "refused"
	WakeLaneGateUnknown = "unknown"

	// SharedOnlyMissLine is the message of the log line each shared-only miss writes, which the
	// deployment's log-based alert matches.
	SharedOnlyMissLine = "intake: shared-only wake miss"
)

const (
	wakeLaneTick = 30 * time.Second
	// A tick this late is a daemon that stood still, so its reading of both lanes starts again.
	wakeLaneStallBound        = 2 * time.Minute
	wakeLaneMissesShown       = 64
	wakeLaneMissSessionsNamed = 5
)

// WakeLaneMiss is a wake the daemon applied from the shared lane for one of its own sessions, with
// no copy of the same event identity on its project lane within SharedOnlyMissWindow.
type WakeLaneMiss struct {
	Session   string
	EventID   string
	AppliedAt time.Time
}

// WakeLaneGate is the cut's per-project gate as this daemon reads its own window.
type WakeLaneGate struct {
	Verdict string
	Reason  string
}

// WakeLaneReading is what the daemon read of its two wake lanes in the gate's window: Misses holds
// the newest of the window's shared-only misses.
type WakeLaneReading struct {
	ProjectLane      string
	ReadingBothSince time.Time
	Window           time.Duration
	OwnLaneApplied   int
	SharedOnlyMisses int
	Misses           []WakeLaneMiss
	Gate             WakeLaneGate
}

type pendingWake struct {
	target  string
	applied time.Time
	due     time.Time
}

type wakeLanes struct {
	mu           sync.Mutex
	projectLane  string
	readingSince time.Time
	lastTick     time.Time
	pending      map[string]pendingWake
	projectSeen  map[string]time.Time
	ownLane      []time.Time
	misses       []WakeLaneMiss
}

func newWakeLanes() *wakeLanes {
	return &wakeLanes{pending: map[string]pendingWake{}, projectSeen: map[string]time.Time{}}
}

func wakeIdentity(source, eventID string) string { return source + "\x00" + eventID }

func (l *wakeLanes) reading(lane string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.projectLane, l.readingSince, l.lastTick = lane, at, at
}

func (l *wakeLanes) sharedApplied(identity, target string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.readingSince.IsZero() {
		return
	}
	// The project consumer can note its duplicate before the shared consumer notes the apply it
	// lost to.
	if _, seen := l.projectSeen[identity]; seen {
		delete(l.projectSeen, identity)
		l.ownLane = append(l.ownLane, at)
		return
	}
	l.pending[identity] = pendingWake{target: target, applied: at, due: at.Add(SharedOnlyMissWindow)}
}

func (l *wakeLanes) projectCopy(identity, target string, applied bool, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case applied:
		if target != "" {
			l.ownLane = append(l.ownLane, at)
		}
	default:
		if wake, ok := l.pending[identity]; ok {
			if at.After(wake.due) {
				return // The watcher still has to report the miss.
			}
			delete(l.pending, identity)
			l.ownLane = append(l.ownLane, at)
			return
		}
		l.projectSeen[identity] = at
	}
}

func (l *wakeLanes) tick(at time.Time) []WakeLaneMiss {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !at.After(l.lastTick) {
		return nil
	}
	if gap := at.Sub(l.lastTick); !l.readingSince.IsZero() && gap > wakeLaneStallBound {
		l.readingSince = at
		// A project copy that waited in the stream while the daemon stood still still gets its window.
		for identity, wake := range l.pending {
			wake.due = wake.due.Add(gap)
			l.pending[identity] = wake
		}
	}
	l.lastTick = at
	var missed []WakeLaneMiss
	for identity, wake := range l.pending {
		if at.Before(wake.due) {
			continue
		}
		delete(l.pending, identity)
		_, eventID, _ := strings.Cut(identity, "\x00")
		miss := WakeLaneMiss{Session: wake.target, EventID: eventID, AppliedAt: wake.applied}
		l.misses = append(l.misses, miss)
		missed = append(missed, miss)
	}
	for identity, seen := range l.projectSeen {
		if at.Sub(seen) >= SharedOnlyMissWindow {
			delete(l.projectSeen, identity)
		}
	}
	cutoff := at.Add(-WakeLaneGateWindow)
	l.ownLane = slices.DeleteFunc(l.ownLane, func(applied time.Time) bool { return applied.Before(cutoff) })
	l.misses = slices.DeleteFunc(l.misses, func(miss WakeLaneMiss) bool { return miss.AppliedAt.Before(cutoff) })
	return missed
}

func (l *wakeLanes) read(now time.Time) WakeLaneReading {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-WakeLaneGateWindow)
	reading := WakeLaneReading{ProjectLane: l.projectLane, ReadingBothSince: l.readingSince, Window: WakeLaneGateWindow}
	for _, applied := range l.ownLane {
		if !applied.Before(cutoff) {
			reading.OwnLaneApplied++
		}
	}
	var misses []WakeLaneMiss
	for _, miss := range l.misses {
		if !miss.AppliedAt.Before(cutoff) {
			misses = append(misses, miss)
		}
	}
	reading.SharedOnlyMisses = len(misses)
	reading.Misses = slices.Clone(misses[max(0, len(misses)-wakeLaneMissesShown):])
	reading.Gate = reading.gate(now)
	return reading
}

func (r WakeLaneReading) gate(now time.Time) WakeLaneGate {
	switch {
	case r.ProjectLane == "":
		return WakeLaneGate{Verdict: WakeLaneGateUnknown, Reason: "the daemon reads no project wake lane: it holds no committed wake trust record, so its project keeps the shared copy"}
	case r.ReadingBothSince.IsZero():
		return WakeLaneGate{Verdict: WakeLaneGateUnknown, Reason: "the daemon has opened its project wake durable " + r.ProjectLane + " and reads it not yet"}
	}
	var refusals []string
	if read := now.Sub(r.ReadingBothSince); read < r.Window {
		refusals = append(refusals, fmt.Sprintf("the daemon has been reading both lanes only since %s, %s of the %s window: it started or stood still inside the window",
			r.ReadingBothSince.UTC().Format(time.RFC3339), read.Round(time.Second), r.Window))
	}
	if r.SharedOnlyMisses > 0 {
		var sessions []string
		for _, miss := range slices.Backward(r.Misses) {
			if !slices.Contains(sessions, miss.Session) && len(sessions) < wakeLaneMissSessionsNamed {
				sessions = append(sessions, miss.Session)
			}
		}
		refusals = append(refusals, fmt.Sprintf("%d shared-only misses in the window, the newest of sessions %s", r.SharedOnlyMisses, strings.Join(sessions, ", ")))
	}
	if r.OwnLaneApplied == 0 {
		refusals = append(refusals, "no wake for its own sessions came on its project lane in the window: send one of its sessions a real wake")
	}
	if len(refusals) > 0 {
		return WakeLaneGate{Verdict: WakeLaneGateRefused, Reason: strings.Join(refusals, "; ")}
	}
	return WakeLaneGate{Verdict: WakeLaneGatePass, Reason: fmt.Sprintf("reading both lanes since %s, %d wakes for its own sessions came on its project lane and no shared-only miss in the %s window",
		r.ReadingBothSince.UTC().Format(time.RFC3339), r.OwnLaneApplied, r.Window)}
}

// WakeLanes reads the daemon's two wake lanes over the gate's window ending at now.
func (c *Consumers) WakeLanes(now time.Time) WakeLaneReading {
	return c.lanes.read(now)
}

func (r consumerRun) noteWake(subject string, decoded decodedMessage, reached string, applied bool) {
	wake, ok := decoded.Fact.(ListenerWake)
	if r.lanes == nil || !ok || wake.Kind == ListenerWakeReady {
		return
	}
	identity, now := wakeIdentity(decoded.Source, decoded.EventID), r.spec.Clock.Now()
	switch {
	case subject == legionWakeSubject:
		if applied && reached != "" {
			r.lanes.sharedApplied(identity, reached, now)
		}
	case r.projectWake != nil:
		r.lanes.projectCopy(identity, reached, applied, now)
	}
}

func (c *Consumers) watchWakeLanes(ctx context.Context) error {
	ticker := time.NewTicker(wakeLaneTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		for _, miss := range c.lanes.tick(c.spec.Clock.Now()) {
			c.spec.Logger.Warn(SharedOnlyMissLine, "project", c.spec.Project, "session", miss.Session, "event_id", miss.EventID,
				"applied_at", miss.AppliedAt.UTC().Format(time.RFC3339Nano), "window", SharedOnlyMissWindow.String())
		}
	}
}
