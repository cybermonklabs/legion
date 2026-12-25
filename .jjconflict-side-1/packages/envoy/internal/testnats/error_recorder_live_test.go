//go:build natslive

package testnats

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// errorRecorder is t with each Errorf recorded rather than failing t.
type errorRecorder struct {
	testing.TB

	mu     sync.Mutex
	errors []string
}

func (r *errorRecorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *errorRecorder) Deadline() (time.Time, bool) {
	if timed, ok := r.TB.(interface{ Deadline() (time.Time, bool) }); ok {
		return timed.Deadline()
	}
	return time.Time{}, false
}

func (r *errorRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.errors...)
}
