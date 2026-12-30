package lists

import (
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
)

const (
	missingFor = 10 * time.Minute
	missingMax = 1000
)

// missing is since when the log's leader has found nothing at a number. Each replica counts for itself, and a new
// process counts anew.
type missing struct {
	clock clock.Clock

	mu    sync.Mutex
	since map[mailrules.LogPosition]time.Time
	order []mailrules.LogPosition
}

func newMissing(c clock.Clock) *missing {
	return &missing{clock: c, since: make(map[mailrules.LogPosition]time.Time)}
}

// looked takes the result of one exact read at a number between the log's first and last one. It reports whether the
// leader has found nothing there for ten minutes. nil ends the count, bus.ErrNoMessage counts, and every other error
// changes nothing.
func (m *missing) looked(at mailrules.LogPosition, err error) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	first, counted := m.since[at]
	switch {
	case err == nil:
		if counted {
			delete(m.since, at)
			m.order = slices.DeleteFunc(m.order, func(each mailrules.LogPosition) bool { return each == at })
		}
		return false
	case !errors.Is(err, bus.ErrNoMessage):
		return false
	case counted:
		return m.clock.Now().Sub(first) >= missingFor
	}
	if len(m.order) == missingMax {
		delete(m.since, m.order[0])
		m.order = slices.Delete(m.order, 0, 1)
	}
	m.since[at] = m.clock.Now()
	m.order = append(m.order, at)
	return false
}
