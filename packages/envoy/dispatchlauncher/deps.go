package dispatchlauncher

import (
	"net/http"
	"time"
)

// Clock gives the time and the timers of every deadline, so tests move time themselves.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// Doer sends one HTTP exchange with the caller's own credential attached, and never sends it again by itself.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}
