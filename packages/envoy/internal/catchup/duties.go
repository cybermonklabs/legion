package catchup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/duties"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

const (
	dutyRenewal = "renewal"
	dutyLists   = stores.DutyLists
)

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
		Unread: func(name string, err error) {
			s.sayAtTimes("duty_unread", "catch-up cannot tell who holds a duty", "duty", name, "error", err)
		},
	}
	serving := func(ctx context.Context) error { return s.standing().serving(ctx) }
	var kept sync.WaitGroup
	kept.Go(func() { s.keepDuty(ctx, settings, dutyRenewal, duties.Renewal(s.clock, s.keeper, s.seen)) })
	kept.Go(func() { s.keepDuty(ctx, settings, dutyLists, duties.Comparison(s.clock, s.keeper, serving)) })
	kept.Go(func() { s.wanted.Renew(ctx, settings, s.keeper, s.seen) })
	kept.Wait()
}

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
