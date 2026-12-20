package main

import (
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// roleHoldBound is the stream's duplicate window (contracts.DeliveryDuplicateWindow, 72 h) less the
// kept lane's hour (roleKeepWindow), on the listener's clock. Every forward of a message to its
// holder carries one Nats-Msg-Id, which the stream drops as a duplicate only inside that window,
// counted from when it stored the first, so a forward the stream stored while its answer was lost
// would be stored a second time by an attempt after the window.
//
// The role lane holds one message for further attempts this long, counted from when it took the
// message (roleHeld.since). No publish starts past it: each is judged by it where it starts - a
// held message's wait ending (hold), a forward its holder's worker takes from the queue (publish),
// and every pinned forward once more, after its holder's record is read (forwardPinnedOnceMore,
// settleBeforeTheDrop). A message past it goes to its end there (keepHeld, under
// roleKeptPastHoldBound): kept on its role's kept lane once no forward of it may be stored, or held
// without another forward while that forward's outcome is unknown, until the stop rule ends it.
//
// It is also the last age at which a withdrawn message's recovery may start a forward, counted
// from its issued_at (recoverRoleStoredFrame), so the replacement leaves the kept-copy hour for its
// recipient. A holder read, window construction or in-process answer cannot extend the bound; a
// start at the bound itself is allowed.
const roleHoldBound = contracts.DeliveryDuplicateWindow - roleKeepWindow

// errPastHoldBound means a native forward did not start because its message's hold bound passed.
var errPastHoldBound = errors.New("the message's hold bound passed before a forward")

// holdBound is the application-clock limit carried by every attempt of one message.
// Its zero value imposes no bound; equality permits the final send.
type holdBound struct {
	since time.Time
	now   func() time.Time
}

func (b holdBound) passed() bool {
	return !b.since.IsZero() && pastHoldBound(b.since, b.now())
}

func pastHoldBound(since, now time.Time) bool {
	return !since.IsZero() && now.After(since.Add(roleHoldBound))
}
