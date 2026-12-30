package catchup

import (
	"sync"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// AttendsFor is how long a replica attends without a break before it writes the service's own record: until
// each session whose heartbeat was lost in the break has asked again. Such a session waits
// native.HeartbeatAnswerWaitMs and pauses at most native.HeartbeatPauseMaxMs. LateAtMost is for the rest,
// since a heartbeat that arrives after the record comes too late.
const AttendsFor = (native.HeartbeatAnswerWaitMs+native.HeartbeatPauseMaxMs)*time.Millisecond + LateAtMost

// LateAtMost is for the time of a heartbeat on the wire and for a session's timer that fires late.
const LateAtMost = time.Second

const (
	noteEvery        = 5 * time.Second
	notesApartAtMost = 10 * time.Second
)

type attendance struct {
	asking sync.Mutex

	mu        sync.Mutex
	attending bool
	since     time.Time
	notedAt   time.Time
}

func (a *attendance) leave() {
	a.asking.Lock()
	defer a.asking.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attending = false
}

func (a *attendance) confirm(now func() time.Time, subscribed func() error) error {
	a.asking.Lock()
	defer a.asking.Unlock()
	if err := subscribed(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.attending {
		a.attending, a.since = true, now()
	}
	return nil
}

func (a *attendance) note(at time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if elapsed(a.notedAt, at) > notesApartAtMost {
		a.since = at
	}
	a.notedAt = at
}

// The monotonic clock stands still while the machine sleeps, and the wall clock can be set back.
func elapsed(from, to time.Time) time.Duration {
	return max(to.Sub(from), to.Round(0).Sub(from.Round(0)))
}

func (a *attendance) enoughIn(now time.Time) time.Duration {
	a.note(now)
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.attending {
		return AttendsFor
	}
	return a.since.Add(AttendsFor).Sub(now)
}
