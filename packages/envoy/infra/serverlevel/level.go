// Package serverlevel says whether the three servers of the hub hold the same messages.
//
// Neither equal last numbers nor `current` shows it: a server that lost old messages still takes
// each new one, its leader calls its copy current, and its /healthz answers 200. So a Comparison
// reads each server's own copy of each store on that server's monitoring port, never the leader's
// view, and compares first numbers and counts.
//
// While clients write, the servers never show equal figures at one moment, since each reads later
// than the one before and each ends old messages at its own time. So a server counts as behind in a
// store only when, over a whole Window, its highest count is below another server's lowest, or its
// lowest first number is above another's highest. The measure does not show a loss smaller than what
// changes in that time, nor two servers that each lost as many messages from the middle. With the
// writers held nothing but age changes a store, and then it shows a loss of one message. So a
// comparison before a hold does not replace the one under it: each Run starts with no passes.
//
// Two differences are no loss. A server that started again alone drops at once the messages that are
// past their end, and the others drop them later (Comparison.LastBelow). And a clean stop can leave
// a message on one server alone, which the operator names (Accept).
package serverlevel

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	// Window is the time over which each judgement reads every server.
	Window = time.Minute
	// Interval is the pause between two readings of the servers.
	Interval = 10 * time.Second
	// BeforeHold is the limit of a comparison before a hold, with the clients writing.
	BeforeHold = 2 * time.Hour
	// UnderHold is the limit of a comparison under a hold, with the writers held.
	UnderHold = 10 * time.Minute
)

// serverCount is how many servers the hub has. A comparison of fewer would miss a loss that the
// servers it reads have in common.
const serverCount = 3

// Comparison compares the hub's servers, store by store, until each store has passed or the limit
// ends. The same comparison serves before a hold and under one: only Limit differs.
type Comparison struct {
	// Servers are the hub's three servers, by the names that Open takes.
	Servers []string
	// Open opens a server's monitoring port.
	Open Open
	// Clock gives the time and the pauses.
	Clock clock.Clock
	// Limit is how long the comparison goes on asking, BeforeHold or UnderHold.
	Limit time.Duration
	// LastBelow asks a store's leader for its last message below a number. Without it, a server that
	// started again alone counts as behind until the others have dropped the same messages.
	LastBelow LastBelow
	// Leftovers are the messages that Accept took as held by one server alone.
	Leftovers Leftovers
}

// LastBelow answers the message with the highest number below `below` in store's copy on its leader,
// or a Message with no Number where that copy holds none.
type LastBelow func(ctx context.Context, store Store, below uint64) (Message, error)

// Message is what ends a stored message: when it was stored and its own life.
type Message struct {
	Number uint64
	Stored time.Time
	// Life is the message's own life (Nats-TTL): 0 for none, and below 0 for one that never ends,
	// which outlasts the store's max_age too.
	Life time.Duration
}

// Store is one stream of the hub, a bucket's included.
type Store struct {
	Account string `json:"account"`
	Name    string `json:"name"`
}

// String is the store's name, after its account where that is not the global one.
func (s Store) String() string {
	if s.Account == "$G" {
		return s.Name
	}
	return s.Account + "/" + s.Name
}

// Copy is what one server's own copy of a store holds: its first and last number and its count.
type Copy struct {
	First, Last, Messages uint64
}

// Result is what a comparison found.
type Result struct {
	// Level is true only where every server was read, all report the same stores, and each store has
	// passed since the last start of any server.
	Level bool
	// Passes are the stores that passed, by name.
	Passes []Pass
	// Left are the stores that did not, by name.
	Left []Left
	// Unread are the servers that the last reading could not read. Nothing is known of what they hold.
	Unread []Unread
}

// Pass is one store found level, with the start time of each server that it was read from. It counts
// only while no server has started again since.
type Pass struct {
	Store  Store                `json:"store"`
	At     time.Time            `json:"at"`
	Starts map[string]time.Time `json:"starts"`
}

// Left is a store that did not pass. Behind is empty where no server was found behind in it: the
// servers could not all be read for a whole Window, or they do not report the same stores.
type Left struct {
	Store  Store
	Behind []Behind
}

// Behind is one server that is behind another in a store, with the last reading of both.
type Behind struct {
	Server, Than string
	// Absent: Server reports no such store, and Than does.
	Absent bool
	// Fewer: over the Window, Server's highest count is below Than's lowest.
	Fewer bool
	// Later: over the Window, Server's lowest first number is above Than's highest.
	Later bool
	// At is when the last reading ended.
	At                   time.Time
	Reading, ThanReading Copy
	// Age says why messages past their end do not explain the difference, for a server that started
	// again alone in a store whose messages end; else it is empty.
	Age string
}

// Unread is a server that could not be read, or that answered that it does not serve its stores.
type Unread struct {
	Server, Reason string
}
