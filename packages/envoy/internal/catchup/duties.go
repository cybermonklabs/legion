package catchup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/duties"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/presence"
)

const (
	dutyRenewal = "renewal"
	dutyLists   = "lists"
)

// keepDuties does what one replica at a time does for all sessions, whenever this replica is the one. The renewal asks
// no gate, since the lists would end after 72 hours without it.
func (s *Service) keepDuties(ctx context.Context) {
	holder := make([]byte, 16)
	_, _ = rand.Read(holder)
	settings := duties.Settings{
		Clock:  s.clock,
		Logger: s.logger,
		Places: s.requestPlaces,
		Holder: hex.EncodeToString(holder),
		Hold: func() (*nats.Conn, func()) {
			p, release := s.hold()
			return p.store.Conn, release
		},
		Holds: func(name string, held bool) {
			holds := 0.0
			if held {
				holds = 1
			} else if name == dutyLists {
				s.series.uncompared.Set(0)
			}
			s.series.dutyHeld.Set(holds, name)
		},
		Ran:  func(name string) { s.series.dutyLastRun.Set(float64(s.clock.Now().Unix()), name) },
		Open: func(sessions int) { s.series.uncompared.Set(float64(sessions)) },
	}
	serving := func(ctx context.Context) error { return s.standing().serving(ctx) }
	var kept sync.WaitGroup
	kept.Go(func() { s.keepDuty(ctx, settings, dutyRenewal, duties.Renewal(s.clock, s.keeper, s.seen)) })
	kept.Go(func() { s.keepDuty(ctx, settings, dutyLists, duties.Comparison(s.clock, s.keeper, serving)) })
	kept.Go(func() { s.wanted.Renew(ctx, settings, s.keeper, s.seen) })
	kept.Wait()
}

// seen tells when a session was last heard, and whether it counts as present: while its presence is live, and while the
// service was away itself, since a missing presence says nothing then. It must not count as present for longer. The
// store forgets a presence after an hour, and with it that the list has to be written once more after its session left.
func (s *Service) seen(ctx context.Context, sid string) (lists.Attendance, error) {
	p, release := s.hold()
	defer release()
	ctx, cancel := clock.WithShownTimeout(s.clock, ctx, storeTimeout)
	defer cancel()
	js, err := jetstream.New(p.store.Conn)
	if err != nil {
		return lists.Attendance{}, err
	}
	service, err := s.lastServiceRecord(ctx, p.store.Conn)
	if err != nil {
		return lists.Attendance{}, err
	}
	heard, err := stores.Request(ctx, p.store.Conn, s.requestPlaces, stores.Duties, func() (presence.Seen, error) {
		return presence.ReadSeen(ctx, js, sid)
	})
	if err != nil {
		return lists.Attendance{}, err
	}
	now := s.clock.Now()
	return lists.Attendance{Present: heard.StateAt(now) == session.Live || !service.AbsenceKnown(now), Last: heard.Last}, nil
}
