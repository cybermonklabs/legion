//go:build role_publishers_auth_clock

package main

import (
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// The publisher rig holds only the verifier's cache and address-bucket clock between exhaustion
// and the publisher's first response. Proof acceptance and broker-dated expiry stay on real time.
var publisherBrokerClock = rolePublishersAuthClock{at: time.Now()}

type rolePublishersAuthClock struct {
	mu     sync.Mutex
	held   bool
	at     time.Time
	offset time.Duration
}

func brokerTokenNow() func() time.Time { return publisherBrokerClock.now }

func (c *rolePublishersAuthClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nowLocked()
}

func (c *rolePublishersAuthClock) nowLocked() time.Time {
	if c.held {
		return c.at
	}
	if now := time.Now().Add(c.offset); now.After(c.at) {
		c.at = now
	}
	return c.at
}

func registerBrokerTokenClock(mux *http.ServeMux) {
	mux.HandleFunc("POST /__role_publishers/broker-clock/{action}", func(w http.ResponseWriter, r *http.Request) {
		c := &publisherBrokerClock
		c.mu.Lock()
		defer c.mu.Unlock()
		switch r.PathValue("action") {
		case "hold":
			if c.held {
				http.Error(w, "the broker clock is already held", http.StatusConflict)
				return
			}
			c.nowLocked()
			c.held = true
		case "release":
			if !c.held {
				http.Error(w, "the broker clock is not held", http.StatusConflict)
				return
			}
			// Give the emptied bucket at least one refill before following real time again.
			// Preserve any earlier offset so no reading can go backwards.
			real := time.Now()
			next := real.Add(c.offset)
			if minimum := c.at.Add(ciphertoken.DefaultAddressLimit.Every); next.Before(minimum) {
				next = minimum
			}
			c.at, c.offset, c.held = next, next.Sub(real), false
		default:
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Held        bool          `json:"held"`
			RefillNanos time.Duration `json:"refillNanos"`
		}{Held: c.held, RefillNanos: ciphertoken.DefaultAddressLimit.Every})
	})
}
