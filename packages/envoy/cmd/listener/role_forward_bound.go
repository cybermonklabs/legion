package main

import (
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// roleHoldBound is the last age at which a withdrawn message's recovery may start a forward,
// counted from its issued_at on the listener's clock. The stream's duplicate window leaves the
// kept-copy hour for its recipient. A holder read, window construction or in-process answer
// cannot extend this bound; equality permits the final send.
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
