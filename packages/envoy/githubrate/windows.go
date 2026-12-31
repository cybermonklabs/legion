package githubrate

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// Window is one live counter window, as read by Snapshot or Windows.
type Window struct {
	Resource  string         `json:"resource"`
	Limit     int            `json:"limit"`
	Remaining int            `json:"remaining"`
	Used      int            `json:"used"`
	Reset     time.Time      `json:"reset"`
	Own       map[string]int `json:"-"`
	first     time.Time
}

type counterKey struct {
	installation, counter string
}

type counted struct {
	first, reset time.Time
	used, limit  int
	byKind       map[string]int
	ownUsed      int
	points       map[string]int
	bound        map[string]int
}

type resetUsed struct {
	reset       time.Time
	used, limit int
}

func (c *Counter) record(key counterKey, answer Bucket, now time.Time) {
	for k, held := range c.resets {
		if held = slices.DeleteFunc(held, func(r *resetUsed) bool { return !now.Before(r.reset) }); len(held) == 0 {
			delete(c.resets, k)
		} else {
			c.resets[k] = held
		}
	}
	if answer.Used <= 0 || !now.Before(answer.Reset) {
		return
	}
	r := ownReset(c.resets[key], answer.Reset)
	if r == nil {
		r = &resetUsed{reset: answer.Reset}
		c.resets[key] = append(c.resets[key], r)
	}
	r.used = max(r.used, answer.Used)
	if answer.Limit > 0 {
		r.limit = answer.Limit
	}
}

func ownReset(held []*resetUsed, reset time.Time) *resetUsed {
	if i := slices.IndexFunc(held, func(r *resetUsed) bool { return r.reset.Equal(reset) }); i >= 0 {
		return held[i]
	}
	return nil
}

func (c *Counter) resetBucket(key counterKey, reset time.Time, answer Bucket) Bucket {
	if r := ownReset(c.resets[key], reset); r != nil {
		return Bucket{Used: r.used, Limit: r.limit, Reset: reset}
	}
	if answer.Reset.Equal(reset) {
		return answer
	}
	return Bucket{Reset: reset}
}

func (c *Counter) observe(installation, resource string, answer Bucket, now time.Time) (w *counted, accepted bool) {
	key := counterKey{installation: installation, counter: resource}
	c.record(key, answer, now)
	live := c.live(key, now)
	switch {
	case answer.Used == 0:
		if w = nearest(live, answer.Reset); w == nil && len(live) == 1 {
			w = live[0]
		}
		return w, true
	case answer.Reset.IsZero():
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

// Observe records a reading in its scheduling window and returns the largest used count for
// the exact reset the answer names. An idle answer or one without a reset uses the scheduling
// window's reset when one applies. A passed reset carries only GitHub's own answer. A live
// window that uniquely matches that reset lets the reading finish without adding its count
// to the live window. A reading that supplies no reset needs exactly one live window.
func (c *Counter) Observe(installation, resource string, bucket Bucket) (Bucket, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := counterKey{installation: installation, counter: resource}
	if bucket.Limit <= 0 || bucket.Used < 0 {
		bucket = Bucket{Reset: bucket.Reset}
	}
	now := c.now()
	w, accepted := c.observe(installation, resource, bucket, now)
	if !accepted {
		if !bucket.Reset.IsZero() && !bucket.Reset.After(now) {
			if _, unique := anchor(c.counts[key], bucket.Reset); unique {
				return bucket, nil
			}
		}
		return bucket, fmt.Errorf("%s rate reading names reset %s, which has passed, or no reset while %d windows are live",
			resource, bucket.Reset.UTC().Format(time.RFC3339), len(c.counts[key]))
	}
	if w == nil {
		return bucket, nil
	}
	reset := w.reset
	if bucket.Used > 0 && !bucket.Reset.IsZero() {
		reset = bucket.Reset
	}
	return c.resetBucket(key, reset, bucket), nil
}

// Own is installation's own counts on each counter by caller kind, summed over every live window of
// that counter: empty, never nil, for a counter with no call counted in a live window.
func (c *Counter) Own(installation string) (core, graphql map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return OwnOf(c.windows(installation, Core, c.now())), OwnOf(c.windows(installation, GraphQL, c.now()))
}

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
