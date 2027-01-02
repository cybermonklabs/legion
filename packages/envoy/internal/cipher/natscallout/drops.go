package natscallout

import (
	"sync/atomic"
	"time"
)

const (
	dropPastBounds = iota
	dropHubGaveUp
	dropUnopened
	dropUnreadable
	dropPendingLimit
	dropTooLarge
	dropReasons
)

var dropLabels = [dropReasons]string{"past_bounds", "hub_gave_up", "unopened", "not_a_request", "pending_limit", "too_large"}

const pastBoundsDetail = "past both bounds of this replica"

type drops struct {
	pending    [dropReasons]atomic.Int64
	first      [dropReasons]atomic.Pointer[string]
	subDropped int
}

func (d *drops) add(reason int) bool {
	d.pending[reason].Add(1)
	return d.first[reason].Load() == nil
}

func (d *drops) note(reason int, detail string) {
	d.first[reason].CompareAndSwap(nil, &detail)
}

func (s *Service) countDrops() {
	d := s.answer.drops
	dropped := 0
	for _, login := range s.logins {
		dropped += login.hub.countDropped()
	}
	if dropped > d.subDropped {
		d.pending[dropPendingLimit].Add(int64(dropped - d.subDropped))
		d.note(dropPendingLimit, "past the subscription's pending limits, dropped by nats.go on arrival")
		d.subDropped = dropped
	}
	for reason := range dropReasons {
		n := d.pending[reason].Swap(0)
		s.answer.deps.Metrics.dropped(dropLabels[reason], n)
		if n == 0 {
			continue
		}
		detail := ""
		if first := d.first[reason].Swap(nil); first != nil {
			detail = *first
		}
		s.answer.dropped.addCount(dropLabels[reason], n, detail)
	}
}

func (s *Service) countWhileRunning() {
	defer close(s.counted)
	ticker := time.NewTicker(s.settings.tick)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			s.countDrops()
		}
	}
}
