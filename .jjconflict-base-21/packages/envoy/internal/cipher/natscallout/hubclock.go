package natscallout

import (
	"sync"
	"time"
)

type hubClock struct {
	mu       sync.Mutex
	readings map[string]hubReading
}

type hubReading struct {
	issued int64
	at     time.Time
}

const hubReadingWindow = time.Minute

const hubWholeSeconds = 2

func newHubClock() *hubClock {
	return &hubClock{readings: make(map[string]hubReading)}
}

func (h *hubClock) gaveUp(server string, issued, expires int64, received, now time.Time) bool {
	own := hubReading{issued: issued, at: received}
	h.mu.Lock()
	best, ok := h.readings[server]
	if !ok || now.Sub(best.at) > hubReadingWindow || own.later(best) {
		best = own
		if !ok {
			h.forgetOld(now)
		}
		h.readings[server] = own
	}
	h.mu.Unlock()
	serverNow := float64(best.issued) + now.Sub(best.at).Seconds()
	return serverNow >= float64(expires+hubWholeSeconds)
}

func (r hubReading) later(other hubReading) bool {
	return float64(r.issued-other.issued) > r.at.Sub(other.at).Seconds()
}

func (h *hubClock) forgetOld(now time.Time) {
	for server, reading := range h.readings {
		if now.Sub(reading.at) > hubReadingWindow {
			delete(h.readings, server)
		}
	}
}
