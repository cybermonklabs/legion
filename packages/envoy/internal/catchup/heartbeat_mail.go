package catchup

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	mailPartsAtOnce = 4096
	mailLimit       = 4 * time.Second
)

var errNoMailPlace = fmt.Errorf("%d other mail parts were under way", mailPartsAtOnce)

func takeMail(request *native.HeartbeatRequest) {
	if request.Mail == nil {
		return
	}
	mail := native.PresenceMail(*request.Mail)
	if native.FitPresence(native.Presence{Mail: &mail}).Mail == nil {
		request.Mail, request.MailFault = nil, "native: heartbeat request: no presence can hold its mail"
		return
	}
	request.Presence.Mail = &mail
}

func (s *Service) sendWithMail(p *logins, reply, sid string, request native.HeartbeatRequest, answer native.HeartbeatAnswer, newer <-chan newerWord) (outcome string) {
	mail, read, counted := s.mailStands(p, sid, request)
	answer = (<-newer).in(answer)
	answer.Mail = &mail
	body, err := native.EncodeHeartbeatAnswer(answer)
	if err != nil {
		s.logger.Error("catch-up has made a mail part of no valid form", "session", sid, "error", err)
		s.series.heartbeatMail.Inc(native.HeartbeatMailStateUnknown)
		mail = mailAgain(err)
		return s.send(p, reply, answer)
	}
	s.series.heartbeatMail.Inc(counted)
	outcome = s.publish(p, reply, answer, body)
	if read != nil {
		p.underWay.Go(func() { s.followUp(p, read) })
	}
	s.watchOwed(p, sid, request, mail)
	return outcome
}

func (s *Service) followUp(p *logins, read *calls.Followed) {
	_ = s.besideTheAnswer(func(ctx context.Context) error { return s.calls.FollowUp(ctx, p.conns(), read) })
}

func (s *Service) takeOff(p *logins, sid string) {
	err := s.besideTheAnswer(func(ctx context.Context) error {
		if err := s.askGate(ctx, p); err != nil {
			return err
		}
		_, err := s.calls.TakeOff(ctx, p.conns(), sid)
		return err
	})
	if err != nil {
		s.series.takeOffsFailed.Inc()
	}
}

func (s *Service) besideTheAnswer(does func(context.Context) error) error {
	select {
	case s.mailPlaces <- struct{}{}:
	default:
		return errNoMailPlace
	}
	ctx, cancel := clock.WithShownTimeout(s.clock, context.Background(), mailLimit)
	defer cancel()
	_, err := unlessEnded(ctx, func() (struct{}, error) {
		defer func() { <-s.mailPlaces }()
		return struct{}{}, does(ctx)
	}, nil)
	return err
}

func (s *Service) mailStands(p *logins, sid string, request native.HeartbeatRequest) (mail native.HeartbeatMail, read *calls.Followed, counted string) {
	if request.MailFault != "" {
		s.logger.Warn("catch-up cannot use the mail part of a heartbeat", "session", sid, "error", request.MailFault)
		return unknownMail(faultWait), nil, outcomeBadMail
	}
	select {
	case s.mailPlaces <- struct{}{}:
	default:
		return mailAgain(errNoMailPlace), nil, outcomeNoPlace
	}
	ctx, cancel := clock.WithShownTimeout(s.clock, context.Background(), mailLimit)
	defer cancel()
	type stands struct {
		mail native.HeartbeatMail
		read *calls.Followed
	}
	got, err := unlessEnded(ctx, func() (got stands, err error) {
		defer func() { <-s.mailPlaces }()
		if err := s.askGate(ctx, p); err != nil {
			return got, err
		}
		got.mail, got.read, err = s.calls.MailStands(ctx, p.conns(), sid)
		return got, err
	}, nil)
	if err != nil {
		return mailAgain(err), nil, native.HeartbeatMailStateUnknown
	}
	return got.mail, got.read, got.mail.State
}

func mailAgain(err error) native.HeartbeatMail {
	after, _ := calls.Wait(err)
	return unknownMail(after)
}

func unknownMail(after time.Duration) native.HeartbeatMail {
	return native.HeartbeatMail{State: native.HeartbeatMailStateUnknown, RetryAfterMs: uint64(after.Milliseconds())}
}
