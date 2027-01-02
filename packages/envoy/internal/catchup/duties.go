package catchup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/duties"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/oldmail"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/program"
)

const (
	dutyRenewal = "renewal"
	dutyLists   = stores.DutyLists
	dutyLooks   = "looks"
	dutyBacklog = "backlog"
)

func (s *Service) keepDuties(ctx context.Context) {
	holder := make([]byte, 16)
	_, _ = rand.Read(holder)
	settings := duties.Settings{
		Clock:  s.clock,
		Logger: s.logger,
		Places: s.requestPlaces,
		Holder: hex.EncodeToString(holder),
		Hold: func() (stores.Conns, func()) {
			p, release := s.hold()
			return p.conns(), release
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
	kept.Go(func() {
		s.keepDuty(ctx, settings, dutyRenewal, duties.Renewal(s.clock, s.keeper, s.seen, s.calls.NamesStand, s.takeOffInTurn))
	})
	kept.Go(func() { s.keepDuty(ctx, settings, dutyLists, duties.Comparison(s.clock, s.keeper, serving)) })
	kept.Go(func() { s.keepDuty(ctx, settings, dutyLooks, duties.Looks(s.clock, s.calls.GoThrough, serving)) })
	if s.settings.OldMailBytes != 0 {
		kept.Go(func() { s.keepDuty(ctx, settings, dutyBacklog, s.readOldMail) })
	} else {
		s.logger.Info("catch-up reads no old mail in this replica, since " + oldMailMemorySetting + " is not set")
	}
	kept.Go(func() { s.wanted.Renew(ctx, settings, s.keeper, s.seen) })
	kept.Wait()
}

func (s *Service) takeOffInTurn(ctx context.Context, session string) (took bool, err error) {
	p, release := s.hold()
	defer release()
	if !program.Named(session) || p.serving(ctx) != nil {
		return false, nil
	}
	return s.calls.TakeOff(ctx, p.conns(), session)
}

func (s *Service) readOldMail(ctx context.Context, _ func() (*stores.Store, error), _ *duties.Held) error {
	p, release := s.hold()
	defer release()
	stop, err := s.takesHandedOn(p)
	if err != nil {
		return err
	}
	defer stop()
	return s.old.Read(ctx, p.conns())
}

func (s *Service) oldMailSilent(err error) {
	s.series.cases.Inc(string(oldmail.ReaderSilent))
	s.sayAtTimes(string(oldmail.ReaderSilent), "catch-up has found what an operator has to know", "case", string(oldmail.ReaderSilent), "error", err)
}

func (s *Service) seen(ctx context.Context, sid string) (lists.Attendance, error) {
	heard, known, err := s.heard(ctx, sid)
	if err != nil {
		return lists.Attendance{}, err
	}
	return lists.Attendance{Present: heard.StateAt(s.clock.Now()) == session.Live || !known, Last: heard.Last}, nil
}

func (s *Service) seenOf(ctx context.Context, sid string) (mailrules.PresenceFacts, time.Time) {
	heard, known, err := s.heard(ctx, sid)
	if err != nil {
		return mailrules.PresenceFacts{Unread: true}, time.Time{}
	}
	return presenceFacts(heard, known, s.clock.Now()), heard.Last
}

func presenceFacts(heard presence.Seen, absenceKnown bool, now time.Time) mailrules.PresenceFacts {
	live := heard.StateAt(now) == session.Live
	return mailrules.PresenceFacts{Live: live, Unread: !live && !absenceKnown}
}

func (s *Service) heard(ctx context.Context, sid string) (heard presence.Seen, absenceKnown bool, err error) {
	p, release := s.hold()
	defer release()
	ctx, cancel := clock.WithShownTimeout(s.clock, ctx, storeTimeout)
	defer cancel()
	js, err := jetstream.New(p.store.Conn)
	if err != nil {
		return heard, false, err
	}
	service, err := s.lastServiceRecord(ctx, p.store.Conn)
	if err != nil {
		return heard, false, err
	}
	heard, err = stores.Request(ctx, p.store.Conn, s.requestPlaces, stores.Duties, func() (presence.Seen, error) {
		return presence.ReadSeen(ctx, js, sid)
	})
	return heard, err == nil && service.AbsenceKnown(s.clock.Now()), err
}
