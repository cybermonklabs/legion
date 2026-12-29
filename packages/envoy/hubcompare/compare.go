// Package hubcompare compares local JetStream copies without reading messages or moving leaders.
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
type State struct {
	First      uint64
	Last       uint64
	Messages   uint64
	MaxAge     time.Duration
	Unreadable string
}

func (s State) figures() ([4]uint64, error) {
	if s.Unreadable != "" {
		return [4]uint64{}, errors.New(s.Unreadable)
	}
	if s.MaxAge < 0 {
		return [4]uint64{}, errors.New("negative max_age")
	}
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

type interval struct{ low, high uint64 }

// Pair retains the comparison evidence of one store on two server processes.
// Its zero value is ready for the first observation; discard it on either process's restart.
type Pair struct {
	began         time.Time
	ranges        [2][4]interval
	nearest       uint64
	ageHole       bool
	equalEndsHole bool
	passed        bool
}

// Observe passes equal figures immediately, or overlapping ranges after at least one minute.
// For an age-limited store the closest observed ends must also explain its count difference.
func (p *Pair) Observe(at time.Time, left, right State) (bool, error) {
	return p.observe(at, left, right, false)
}

func (p *Pair) observe(at time.Time, left, right State, atLeast bool) (bool, error) {
	a, err := left.figures()
	if err != nil {
		return false, fmt.Errorf("first server: %w", err)
	}
	b, err := right.figures()
	if err != nil {
		return false, fmt.Errorf("second server: %w", err)
	}
	if left.MaxAge != right.MaxAge {
		return false, errors.New("max_age differs between servers")
	}
	if p.passed {
		return true, nil
	}
	if a == b {
		p.passed = true
		return true, nil
	}
	if p.began.IsZero() {
		p.began = at
		p.nearest = math.MaxUint64
		for server, figures := range [2][4]uint64{a, b} {
			for i, n := range figures {
				p.ranges[server][i] = interval{n, n}
			}
		}
	} else {
		if at.Before(p.began) {
			return false, errors.New("observation time moved backwards")
		}
		for server, figures := range [2][4]uint64{a, b} {
			for i, n := range figures {
				r := &p.ranges[server][i]
				r.low = min(r.low, n)
				r.high = max(r.high, n)
			}
		}
	}
	if a[0] == b[0] && a[1] == b[1] && a[2] != b[2] {
		p.equalEndsHole = true
	}
	ends := add(distance(a[0], b[0]), distance(a[1], b[1]))
	if ends <= p.nearest {
		hole := distance(a[2], b[2]) > ends
		if ends < p.nearest {
			p.ageHole = hole
		} else {
			p.ageHole = p.ageHole || hole
		}
		p.nearest = ends
	}
	if at.Sub(p.began) < time.Minute {
		return false, nil
	}
	if atLeast {
		if p.ranges[0][2].high < p.ranges[1][2].low || p.ranges[0][0].low > p.ranges[1][0].high {
			return false, nil
		}
		p.passed = true
		return true, nil
	}
	if p.equalEndsHole || (left.MaxAge > 0 && p.ageHole) {
		return false, nil
	}
	for i := range a {
		if p.ranges[0][i].high < p.ranges[1][i].low || p.ranges[1][i].high < p.ranges[0][i].low {
			return false, nil
		}
	}
	p.passed = true
	return true, nil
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

// Comparison retains independent store passes, with restart fencing defined by its observation method.
type Comparison struct {
	servers [2]string
	starts  [2]time.Time
	pairs   map[Store]*Pair
	atLeast bool
}

// Reset discards all passes and observed ranges.
func (c *Comparison) Reset() { *c = Comparison{} }

// Observe compares all stores named by either complete reading, naming unreadable and absent stores.
func (c *Comparison) Observe(at time.Time, left, right Reading) []Unmet {
	return c.observe(at, left, right, false)
}

// ObserveAtLeast requires the candidate's highest count to reach the reference's lowest and
// its lowest first sequence not to exceed the reference's highest over at least one minute.
// Equal figures pass immediately. Candidate restarts cancel passes; reference restarts only
// clear unfinished ranges. Call Reset when another required surviving server restarts.
func (c *Comparison) ObserveAtLeast(at time.Time, candidate, reference Reading) []Unmet {
	return c.observe(at, candidate, reference, true)
}

func (c *Comparison) observe(at time.Time, left, right Reading, atLeast bool) []Unmet {
	if left.Server == "" || right.Server == "" || left.Server == right.Server || left.Start.IsZero() || right.Start.IsZero() {
		c.Reset()
		return []Unmet{{Reason: "two distinct server identities and process start times are required"}}
	}
	servers := [2]string{left.Server, right.Server}
	starts := [2]time.Time{left.Start, right.Start}
	if c.servers != servers || !c.starts[0].Equal(starts[0]) || c.atLeast != atLeast || (!atLeast && !c.starts[1].Equal(starts[1])) {
		c.Reset()
		c.servers, c.starts, c.atLeast = servers, starts, atLeast
		c.pairs = make(map[Store]*Pair)
	} else if !c.starts[1].Equal(starts[1]) {
		for store, pair := range c.pairs {
			if !pair.passed {
				delete(c.pairs, store)
			}
		}
		c.starts = starts
	}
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
	var unmet []Unmet
	for _, store := range stores {
		a, haveLeft := left.Stores[store]
		b, haveRight := right.Stores[store]
		if !haveLeft || !haveRight {
			delete(c.pairs, store)
			unmet = append(unmet, Unmet{store, "store is missing from one server"})
			continue
		}
		pair := c.pairs[store]
		if pair == nil {
			pair = &Pair{}
			c.pairs[store] = pair
		}
		passed, err := pair.observe(at, a, b, atLeast)
		if err != nil {
			delete(c.pairs, store)
			unmet = append(unmet, Unmet{store, err.Error()})
		} else if !passed {
			reason := "local first, last, messages and gap have not passed"
			if atLeast {
				reason = "candidate count or first sequence has not passed the reference"
			}
			unmet = append(unmet, Unmet{store, reason})
		}
	}
	for store := range c.pairs {
		if _, exists := left.Stores[store]; !exists {
			delete(c.pairs, store)
		}
	}
	return unmet
}
