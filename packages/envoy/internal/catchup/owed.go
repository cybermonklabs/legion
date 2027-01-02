package catchup

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/calls"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

const (
	looksAtOnce = 16
	lookEvery   = time.Minute
	unheardFor  = 5 * time.Minute

	owedTooLong  = 15 * time.Minute
	sayOwedEvery = 10 * time.Minute
)

type owed struct {
	places chan struct{}

	mu       sync.Mutex
	sessions map[string]*owedLook
	said     map[string]time.Time
}

type owedLook struct {
	mailboxID string
	behind    map[string]uint64
	found     *calls.Owed
	at        time.Time
	heard     time.Time
	age       time.Duration
	underWay  bool
}

func newOwed() *owed {
	return &owed{places: make(chan struct{}, looksAtOnce), sessions: map[string]*owedLook{}, said: map[string]time.Time{}}
}

func (s *Service) watchOwed(p *logins, sid string, request native.HeartbeatRequest, mail native.HeartbeatMail) {
	if at := s.owed.hears(sid, request.Mail, mail, s.clock.Now()); at != nil {
		p.underWay.Go(func() { s.look(p, sid, at) })
	}
}

func (s *Service) look(p *logins, sid string, at *owedLook) {
	now := s.clock.Now()
	ctx, cancel := clock.WithShownTimeout(s.clock, context.Background(), mailLimit)
	defer cancel()
	found, err := unlessEnded(ctx, func() (*calls.Owed, error) {
		defer func() { <-s.owed.places }()
		programs, err := s.programs(ctx, p, sid, at.mailboxID)
		if err != nil {
			return nil, err
		}
		return s.calls.OldestOwed(ctx, p.conns(), sid, programs)
	}, nil)
	if err != nil {
		s.sayAtTimes("owed_unread", "catch-up could not see for how long a session's mail has waited", "session", sid, "error", err)
	}
	if waits := s.owed.saw(sid, at, found, err, now); waits != nil {
		s.logger.Error("a session's mail waits although its host could take it", "session", sid, "mailbox", waits.Mailbox, "seq", waits.Seq, "stored_at", waits.StoredAt)
	}
}

func (s *Service) programs(ctx context.Context, p *logins, sid, mailboxID string) ([]map[string]uint64, error) {
	js, err := jetstream.New(p.store.Conn)
	if err != nil {
		return nil, err
	}
	heard, err := stores.Request(ctx, p.store.Conn, s.requestPlaces, stores.HeartbeatMail, func() (presence.SessionPresence, error) {
		return presence.ReadSession(ctx, js, sid)
	})
	if err != nil {
		return nil, err
	}
	var programs []map[string]uint64
	now := s.clock.Now()
	for _, program := range heard.Entries {
		if program.Record == nil || program.Record.Mail == nil || program.Age(now) > session.LiveWindow {
			continue
		}
		programs = append(programs, hasOf(program.Record.Mail.MailboxID, program.Record.Mail.AtHost, mailboxID))
	}
	return programs, nil
}

func hasOf(named string, atHost map[string]uint64, mailboxID string) map[string]uint64 {
	if named != mailboxID {
		return nil
	}
	return atHost
}

func (o *owed) hears(sid string, request *native.HeartbeatMailRequest, mail native.HeartbeatMail, now time.Time) *owedLook {
	o.mu.Lock()
	defer o.mu.Unlock()
	at := o.sessions[sid]
	if mail.State != native.HeartbeatMailStateKnown {
		if at != nil {
			at.heard = now
		}
		return nil
	}
	has, behind := hasOf(request.MailboxID, request.AtHost, mail.MailboxID), map[string]uint64{}
	for mailbox, newest := range mail.Newest {
		if newest > has[mailbox] {
			behind[mailbox] = has[mailbox]
		}
	}
	if len(behind) == 0 {
		delete(o.sessions, sid)
		return nil
	}
	if at == nil || at.mailboxID != mail.MailboxID || now.Sub(at.heard) > unheardFor {
		o.sessions[sid] = &owedLook{mailboxID: mail.MailboxID, behind: behind, at: now, heard: now}
		return nil
	}
	at.heard = now
	if at.underWay || now.Sub(at.at) < lookEvery {
		return nil
	}
	select {
	case o.places <- struct{}{}:
		at.underWay = true
		return at
	default:
		return nil
	}
}

func (o *owed) saw(sid string, at *owedLook, found *calls.Owed, err error, now time.Time) (say *calls.Owed) {
	o.mu.Lock()
	defer o.mu.Unlock()
	at.underWay = false
	if err != nil || o.sessions[sid] != at {
		return nil
	}
	if found == nil {
		delete(o.sessions, sid)
		return nil
	}
	at.age = 0
	if behind, seen := at.behind[found.Mailbox]; seen && behind == found.Behind {
		if at.found != nil && at.found.StoredAt.Before(found.StoredAt) {
			found = at.found
		}
		at.age = now.Sub(found.StoredAt)
	}
	at.found, at.behind, at.at = found, map[string]uint64{found.Mailbox: found.Behind}, now
	if at.age <= owedTooLong || now.Sub(o.said[sid]) < sayOwedEvery {
		return nil
	}
	o.said[sid] = now
	return found
}

func (o *owed) oldest(now time.Time) (age time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	maps.DeleteFunc(o.said, func(_ string, said time.Time) bool { return now.Sub(said) >= sayOwedEvery })
	for sid, at := range o.sessions {
		if now.Sub(at.heard) > unheardFor {
			delete(o.sessions, sid)
			continue
		}
		age = max(age, at.age)
	}
	return age
}
