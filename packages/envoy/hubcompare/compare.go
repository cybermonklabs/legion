// Package hubcompare compares local JetStream copies without reading messages or moving leaders.
//
// A comparison judges a store by the readings of the last minute and the newest reading
// that is at least a minute old. Older readings do not count, so a loss that begins late is seen.
// After more than a minute without a reading a store begins anew, so no pause stretches that minute.
//
// What an earlier reading showed ends once a later one does not confirm it. So a store also begins anew
// after a reading that is refused or that lacks the store on a server, and once its last sequence went back.
// Only a hole outlives those, until a later reading of the same store has equal figures.
// A store that was made again is another store, and nothing of the old one counts for it.
//
// Symmetric comparisons use first sequence, last sequence, message count and the gap
// last-first+1-messages. A store passes on its own, keeps its pass while each later minute
// agrees, and loses it once one does not. One reading in which every store has its pass is enough.
//
// Directional recovery comparisons ask less: a candidate's highest count must reach the
// reference's lowest, and its lowest first sequence must not exceed the reference's highest.
// There a store that has passed stays passed, over a pause too, unless something else makes it begin anew.
// Comparisons fence evidence by process start times, not by server names alone.
package hubcompare

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"
)

// Store identifies a stream inside its JetStream account.
type Store struct {
	Account string
	Name    string
}

// String gives an account-qualified store name.
func (s Store) String() string { return s.Account + "/" + s.Name }

// State is one server's local stream state and the configuration needed to classify it.
// NATS names a new Group each time a stream is made and gives every server the same one,
// so states with different groups are of different stores, and the group that one server gives
// tells which store a reading is of where the other gives none.
type State struct {
	First      uint64
	Last       uint64
	Messages   uint64
	MaxAge     time.Duration
	Group      string
	Unreadable string
}

func (s State) figures() ([4]uint64, error) {
	var width uint64
	if s.First <= s.Last {
		if s.First == 0 && (s.Last != 0 || s.Messages != 0) {
			return [4]uint64{}, errors.New("nonempty store has no first sequence")
		}
		if s.First != 0 {
			width = s.Last - s.First + 1
		}
	} else if s.Last == math.MaxUint64 || s.First != s.Last+1 || s.Messages != 0 {
		return [4]uint64{}, errors.New("invalid sequence interval")
	}
	if s.Messages > width {
		return [4]uint64{}, errors.New("message count exceeds sequence interval")
	}
	return [4]uint64{s.First, s.Last, s.Messages, width - s.Messages}, nil
}

func refusal(left, right State) error {
	for i, state := range []State{left, right} {
		_, err := state.figures()
		if state.Unreadable != "" {
			err = errors.New(state.Unreadable)
		} else if state.MaxAge < 0 {
			err = errors.New("negative max_age")
		}
		if err != nil {
			return fmt.Errorf("%s server: %w", [2]string{"first", "second"}[i], err)
		}
	}
	if left.Group != right.Group {
		return errors.New("the servers hold different stores of this name")
	}
	if left.MaxAge != right.MaxAge {
		return errors.New("max_age differs between servers")
	}
	return nil
}

type observation struct {
	at      time.Time
	figures [2][4]uint64
}

type window []observation

type evidence struct {
	group  string
	window window
	hole   bool
	passed bool
}

func (e *evidence) take(at time.Time, left, right State) error {
	if left.Group == right.Group && left.Group != "" {
		if e.group != "" && e.group != left.Group {
			*e = evidence{}
		}
		e.group = left.Group
	}
	a, leftErr := left.figures()
	b, rightErr := right.figures()
	oneStore := left.Group == right.Group || left.Group == "" || right.Group == ""
	if oneStore && leftErr == nil && rightErr == nil && a[0] == b[0] && a[1] == b[1] && a[2] != b[2] {
		e.group, e.hole = cmp.Or(left.Group, right.Group), true
	}
	err := refusal(left, right)
	if err == nil && len(e.window) != 0 {
		last := e.window[len(e.window)-1]
		if at.Before(last.at) {
			err = errors.New("observation time moved backwards")
		} else if a[1] < last.figures[0][1] || b[1] < last.figures[1][1] {
			e.forget()
		} else if at.Sub(last.at) > time.Minute {
			e.window = nil
		}
	}
	if err != nil {
		e.forget()
		return err
	}
	if a == b {
		e.hole = false
	}
	e.window = append(e.window, observation{at, [2][4]uint64{a, b}})
	for len(e.window) > 1 && at.Sub(e.window[1].at) >= time.Minute {
		e.window = e.window[1:]
	}
	return nil
}

func (e *evidence) forget() { e.window, e.passed = nil, false }

func (w window) latest() (left, right [4]uint64) {
	figures := w[len(w)-1].figures
	return figures[0], figures[1]
}

func (w window) spansMinute() bool { return w[len(w)-1].at.Sub(w[0].at) >= time.Minute }

func (w window) ranges() (low, high [2][4]uint64) {
	low, high = w[0].figures, w[0].figures
	for _, seen := range w[1:] {
		for server, figures := range seen.figures {
			for i, n := range figures {
				low[server][i] = min(low[server][i], n)
				high[server][i] = max(high[server][i], n)
			}
		}
	}
	return low, high
}

type rule interface {
	Observe(at time.Time, left, right State) (bool, error)
	forget()
}

// Pair judges one store on two server processes.
// Its zero value is ready for the first observation; discard it on either process's restart.
type Pair struct{ evidence }

// Observe reports whether the last minute's readings, this one included, agree.
// They do where one of them has equal figures. Otherwise they must span a minute, each figure's ranges
// must overlap, and for an age-limited store the closest ends must explain the difference in count;
// among equally close readings the smallest difference counts.
// A reading with equal ends and another count holds the store until a later one is equal, however old it is
// and also where that reading was refused.
func (p *Pair) Observe(at time.Time, left, right State) (bool, error) {
	if err := p.take(at, left, right); err != nil || p.hole {
		return false, err
	}
	nearest, difference := uint64(math.MaxUint64), uint64(0)
	for _, seen := range p.window {
		a, b := seen.figures[0], seen.figures[1]
		ends, count := add(distance(a[0], b[0]), distance(a[1], b[1])), distance(a[2], b[2])
		if ends < nearest || ends == nearest && count < difference {
			nearest, difference = ends, count
		}
	}
	if nearest == 0 {
		return true, nil
	}
	if !p.window.spansMinute() || left.MaxAge > 0 && difference > nearest {
		return false, nil
	}
	low, high := p.window.ranges()
	for i := range low[0] {
		if high[0][i] < low[1][i] || high[1][i] < low[0][i] {
			return false, nil
		}
	}
	return true, nil
}

type reach struct{ evidence }

func (r *reach) Observe(at time.Time, candidate, reference State) (bool, error) {
	if err := r.take(at, candidate, reference); err != nil {
		return false, err
	}
	if a, b := r.window.latest(); a == b {
		r.passed = true
	}
	if !r.passed && r.window.spansMinute() {
		low, high := r.window.ranges()
		r.passed = high[0][2] >= low[1][2] && low[0][0] <= high[1][0]
	}
	return r.passed, nil
}

func distance(a, b uint64) uint64 {
	if a > b {
		return a - b
	}
	return b - a
}

func add(a, b uint64) uint64 {
	if math.MaxUint64-a < b {
		return math.MaxUint64
	}
	return a + b
}

// Reading is a complete local inventory, fenced by the server process's start time.
type Reading struct {
	Server string
	Start  time.Time
	Stores map[Store]State
}

// Unmet names a store and the evidence that has not passed.
type Unmet struct {
	Store  Store
	Reason string
}

// Comparison judges each store on its own, with restart fencing defined by its observation method.
type Comparison struct {
	servers [2]string
	starts  [2]time.Time
	rules   map[Store]rule
	atLeast bool
}

// Reset discards all readings and passes.
func (c *Comparison) Reset() { *c = Comparison{} }

// Observe compares all stores named by either complete reading, naming unreadable and absent stores.
// No unmet store means that every store has its pass in this reading.
func (c *Comparison) Observe(at time.Time, left, right Reading) []Unmet {
	return c.observe(at, left, right, false)
}

// ObserveAtLeast requires the candidate's highest count to reach the reference's lowest and
// its lowest first sequence not to exceed the reference's highest within the last minute's readings.
// Equal figures pass immediately. Candidate restarts cancel passes; reference restarts only clear
// unfinished ranges, since a damaged reference can come back with a shorter store.
// Call Reset when another required surviving server restarts.
func (c *Comparison) ObserveAtLeast(at time.Time, candidate, reference Reading) []Unmet {
	return c.observe(at, candidate, reference, true)
}

func (c *Comparison) observe(at time.Time, left, right Reading, atLeast bool) []Unmet {
	if left.Server == "" || right.Server == "" || left.Server == right.Server || left.Start.IsZero() || right.Start.IsZero() {
		for _, judge := range c.rules {
			judge.forget()
		}
		return []Unmet{{Reason: "two distinct server identities and process start times are required"}}
	}
	servers := [2]string{left.Server, right.Server}
	starts := [2]time.Time{left.Start, right.Start}
	if c.servers != servers || !c.starts[0].Equal(starts[0]) || c.atLeast != atLeast || (!atLeast && !c.starts[1].Equal(starts[1])) {
		c.Reset()
		c.servers, c.starts, c.atLeast = servers, starts, atLeast
		c.rules = make(map[Store]rule)
	} else if !c.starts[1].Equal(starts[1]) {
		for _, judge := range c.rules {
			if judge, ok := judge.(*reach); ok {
				judge.window = nil
			}
		}
		c.starts = starts
	}
	stores := storesOf(left, right)
	var unmet []Unmet
	for _, store := range stores {
		a, haveLeft := left.Stores[store]
		b, haveRight := right.Stores[store]
		judge := c.rules[store]
		if judge == nil {
			judge = &Pair{}
			if atLeast {
				judge = &reach{}
			}
			c.rules[store] = judge
		}
		if !haveLeft || !haveRight {
			judge.forget()
			unmet = append(unmet, Unmet{store, "store is missing from one server; " + bothFigures(store, left, right)})
			continue
		}
		passed, err := judge.Observe(at, a, b)
		if err != nil {
			unmet = append(unmet, Unmet{store, fmt.Sprintf("%v; %s", err, bothFigures(store, left, right))})
		} else if !passed {
			reason := "local first, last, messages and gap have not passed"
			if atLeast {
				reason = "candidate count or first sequence has not passed the reference"
			}
			unmet = append(unmet, Unmet{store, reason + "; " + bothFigures(store, left, right)})
		}
	}
	for store, judge := range c.rules {
		if !slices.Contains(stores, store) {
			judge.forget()
		}
	}
	return unmet
}

// Differing adds each store whose comparison passed although this reading differs.
// A busy store can pass by its ranges although one server has stopped filling, and only its figures show that.
func Differing(unmet []Unmet, left, right Reading) []Unmet {
	named := unmet
	for _, store := range storesOf(left, right) {
		if left.Stores[store] == right.Stores[store] || slices.ContainsFunc(named, func(u Unmet) bool { return u.Store == store }) {
			continue
		}
		unmet = append(unmet, Unmet{store, "comparison passed, but this reading differs; " + bothFigures(store, left, right)})
	}
	return unmet
}

func serverBehind(before, now []Reading) string {
	if len(before) != 2 || len(now) != 2 {
		return ""
	}
	for i := range now {
		for store, is := range now[i].Stores {
			other, exists := now[1-i].Stores[store]
			if !exists {
				other = is
			}
			if refusal(is, other) != nil {
				return ""
			}
		}
		for store, was := range before[i].Stores {
			is, exists := now[i].Stores[store]
			if !exists || refusal(was, is) != nil || is.Last < was.Last || is.Last == was.Last && is.Messages > was.Messages {
				return ""
			}
		}
	}
	var behind [2]bool
	for i := range behind {
		for store, reached := range before[1-i].Stores {
			is, exists := now[i].Stores[store]
			was, existed := before[i].Stores[store]
			holds := now[1-i].Stores[store]
			still := existed && was.Last == is.Last && reached.Last == is.Last && holds.Last == is.Last
			behind[i] = behind[i] || !exists || is.Last < reached.Last || still && was.Messages < holds.Messages
		}
	}
	switch behind {
	case [2]bool{true, false}:
		return now[0].Server
	case [2]bool{false, true}:
		return now[1].Server
	}
	return ""
}

func storesOf(left, right Reading) []Store {
	stores := make([]Store, 0, len(left.Stores)+len(right.Stores))
	for store := range left.Stores {
		stores = append(stores, store)
	}
	for store := range right.Stores {
		if _, exists := left.Stores[store]; !exists {
			stores = append(stores, store)
		}
	}
	slices.SortFunc(stores, func(a, b Store) int {
		if order := cmp.Compare(a.Account, b.Account); order != 0 {
			return order
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return stores
}

func bothFigures(store Store, left, right Reading) string {
	a, haveLeft := left.Stores[store]
	b, haveRight := right.Stores[store]
	return fmt.Sprintf("%s: %s; %s: %s", left.Server, stateText(a, haveLeft), right.Server, stateText(b, haveRight))
}

func stateText(state State, present bool) string {
	if !present {
		return "unavailable"
	}
	if state.Unreadable != "" {
		return fmt.Sprintf("unavailable (%s)", state.Unreadable)
	}
	figures, err := state.figures()
	if err != nil {
		return fmt.Sprintf("first=%d last=%d messages=%d gap=unavailable (%v)", state.First, state.Last, state.Messages, err)
	}
	return fmt.Sprintf("first=%d last=%d messages=%d gap=%d", figures[0], figures[1], figures[2], figures[3])
}
