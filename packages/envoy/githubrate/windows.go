package githubrate

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// Window is one live window of an installation's counter as a Counter holds it (Snapshot): the
// largest used count GitHub's answers named in it, its limit, its latest reset, and the program's
// own calls in it by caller kind.
type Window struct {
	Used, Limit int
	Reset       time.Time
	Own         map[string]int
	// first is the window's first reset, which identifies it across drift (Resets.Read). A Window no
	// Counter made has none, and is matched by its reset.
	first time.Time
}

// counterKey is one counter of one installation: the key of that counter's live windows.
type counterKey struct {
	installation, counter string
}

// counted is one GitHub window of one counter: its first reset, which bounds the resets that are
// its own (ResetDrift), its latest reset, which ends it, its largest used count and its limit, its
// own calls by caller kind, and for a GraphQL window the largest used count its counted answers
// named (ownUsed), and by caller kind the points their rises measured and the point bound of those
// that had none to rise from, each map nil until it holds a kind.
type counted struct {
	first, reset time.Time
	used, limit  int
	byKind       map[string]int
	ownUsed      int
	points       map[string]int
	bound        map[string]int
}

// observe takes one answer of installation's resource counter, read at now, into the window it
// names. It answers that window (nil where the answer counts in none) and whether the answer
// counts. The caller holds c.mu.
//
// An answer goes to the live window whose first reset lies within ResetDrift of its reset
// (nearest), and opens a window of its own where none does and its reset is still ahead. An answer
// that names no window opens none: an idle answer (used 0) moves nothing and counts in the window
// its reset matches, else in the only live window, else in none; an answer with no reset counts in
// the only live window, else in none; and a non-idle answer whose reset has passed counts in none.
func (c *Counter) observe(installation, resource string, answer Bucket, now time.Time) (w *counted, accepted bool) {
	key := counterKey{installation: installation, counter: resource}
	live := c.live(key, now)
	switch {
	case answer.Used == 0: // idle: moves nothing, opens nothing
		if w = nearest(live, answer.Reset); w == nil && len(live) == 1 {
			w = live[0]
		}
		return w, true
	case answer.Reset.IsZero(): // no reset: only the one live window takes it
		if len(live) != 1 {
			return nil, false
		}
		w = live[0]
	case !answer.Reset.After(now):
		return nil, false
	default:
		if w = nearest(live, answer.Reset); w == nil {
			w = &counted{first: answer.Reset, byKind: map[string]int{}}
			c.counts[key] = append(live, w)
		}
		if answer.Reset.After(w.reset) {
			w.reset = answer.Reset
		}
	}
	w.used = max(w.used, answer.Used)
	if answer.Limit > 0 {
		w.limit = answer.Limit
	}
	return w, true
}

// live is key's windows whose reset is still ahead of now, in the order they opened. It drops
// every other window from the Counter, so a window leaves at its own reset. The caller holds c.mu.
func (c *Counter) live(key counterKey, now time.Time) []*counted {
	windows := c.counts[key]
	kept := slices.DeleteFunc(windows, func(w *counted) bool { return !w.reset.After(now) })
	switch {
	case len(kept) == 0:
		delete(c.counts, key)
		return nil
	case len(kept) < len(windows):
		c.counts[key] = kept
	}
	return kept
}

// nearest is the window of live whose first reset lies within ResetDrift of reset either way, the
// nearest where two do and the earlier first reset on a tie; nil for a zero reset or no such
// window.
func nearest(live []*counted, reset time.Time) *counted {
	if reset.IsZero() {
		return nil
	}
	var best *counted
	var bestDistance time.Duration
	for _, w := range live {
		distance := w.first.Sub(reset).Abs()
		if distance > ResetDrift {
			continue
		}
		if best == nil || distance < bestDistance || (distance == bestDistance && w.first.Before(best.first)) {
			best, bestDistance = w, distance
		}
	}
	return best
}

// anchor is nearest's window for a hold (MatchesWindow): the window of live whose first reset lies
// within ResetDrift of reset and nearest to it, and unique false where another window's first reset
// lies as near, since a reset as near to two windows is neither's for a hold.
func anchor(live []*counted, reset time.Time) (w *counted, unique bool) {
	w = nearest(live, reset)
	if w == nil {
		return nil, false
	}
	distance := w.first.Sub(reset).Abs()
	for _, other := range live {
		if other != w && other.first.Sub(reset).Abs() == distance {
			return w, false
		}
	}
	return w, true
}

// Observe takes a reading's answer of installation's resource counter into the window it names
// (observe), as Transport takes any answer, and answers that window as the reading reports it: its
// largest used count, its limit, and the answer's own reset where the answer is non-idle and names
// one, so the reading's last-minute pass is scheduled there, else the window's reset. An idle
// answer that matches no window answers itself. Its only error is an answer that counts in no
// window: a reset that has passed, or no reset while other than one window is live.
func (c *Counter) Observe(installation, resource string, bucket Bucket) (Bucket, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w, accepted := c.observe(installation, resource, bucket, c.now())
	if !accepted {
		return bucket, fmt.Errorf("%s rate reading names reset %s, which has passed, or no reset while %d windows are live",
			resource, bucket.Reset.UTC().Format(time.RFC3339), len(c.counts[counterKey{installation: installation, counter: resource}]))
	}
	if w == nil {
		return bucket, nil
	}
	held := Bucket{Used: w.used, Limit: w.limit, Reset: w.reset}
	if bucket.Used > 0 && !bucket.Reset.IsZero() {
		held.Reset = bucket.Reset
	}
	return held, nil
}

// Own is installation's own counts on each counter by caller kind, summed over every live window of
// that counter: empty, never nil, for a counter with no call counted in a live window.
func (c *Counter) Own(installation string) (core, graphql map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return OwnOf(c.windows(installation, Core, c.now())), OwnOf(c.windows(installation, GraphQL, c.now()))
}

// points is the GraphQL points installation's own calls measured, and the point bound of those it
// could not measure, each by caller kind and summed over its live GraphQL windows at now: each
// empty, never nil, where no live window holds any. The caller holds c.mu.
func (c *Counter) points(installation string, now time.Time) (points, bound map[string]int) {
	points, bound = map[string]int{}, map[string]int{}
	for _, w := range c.live(counterKey{installation: installation, counter: GraphQL}, now) {
		for kind, spent := range w.points {
			points[kind] += spent
		}
		for kind, spent := range w.bound {
			bound[kind] += spent
		}
	}
	return points, bound
}

// windows is each live window of installation's counter, core or graphql, at now, ordered by
// reset, each with a copy of its own counts: empty, never nil, where no window is live. The caller
// holds c.mu.
func (c *Counter) windows(installation, counter string, now time.Time) []Window {
	live := c.live(counterKey{installation: installation, counter: counter}, now)
	windows := make([]Window, 0, len(live))
	for _, w := range live {
		windows = append(windows, Window{Used: w.used, Limit: w.limit, Reset: w.reset, Own: maps.Clone(w.byKind), first: w.first})
	}
	slices.SortStableFunc(windows, func(a, b Window) int { return a.Reset.Compare(b.Reset) })
	return windows
}

// Snapshot is installation's live windows of each counter, core and graphql, ordered by reset, each
// with a copy of the program's own calls in it by caller kind, and the GraphQL points its own calls
// measured and the point bound of those it could not measure in those GraphQL windows by caller
// kind (Transport), all read under one lock and at one moment, so a reading line's own counts,
// summed from these windows (OwnOf), are exactly the sums of the windows it writes beside them, and
// its points and bound are those of the calls they hold: no call counted between two reads can be
// in one and not the other. Each is empty, never nil, where none is. Only a registered installation
// token's answers hold a window, so the App's installation, app-<id>, and None always answer empty.
func (c *Counter) Snapshot(installation string) (core, graphql []Window, points, bound map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	points, bound = c.points(installation, now)
	return c.windows(installation, Core, now), c.windows(installation, GraphQL, now), points, bound
}

// OwnOf is the own calls by caller kind summed over windows: empty, never nil, where they hold none.
func OwnOf(windows []Window) map[string]int {
	sum := map[string]int{}
	for _, w := range windows {
		for kind, calls := range w.Own {
			sum[kind] += calls
		}
	}
	return sum
}
