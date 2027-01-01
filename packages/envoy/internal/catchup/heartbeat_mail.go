package catchup

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/calls"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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

func (s *Service) sendWithMail(p *logins, reply, sid string, request native.HeartbeatRequest, answer native.HeartbeatAnswer) (outcome string) {
	mail, counted := s.mailStands(p, sid, request)
	answer.Mail = &mail
	body, err := native.EncodeHeartbeatAnswer(answer)
	if err != nil {
		s.logger.Error("catch-up has made a mail part of no valid form", "session", sid, "error", err)
		s.series.heartbeatMail.Inc(native.HeartbeatMailStateUnknown)
		mail = unknownMail(calls.Wait(err))
		return s.send(p, reply, answer)
	}
	s.series.heartbeatMail.Inc(counted)
	return s.publish(p, reply, answer, body)
}

func (s *Service) mailStands(p *logins, sid string, request native.HeartbeatRequest) (mail native.HeartbeatMail, counted string) {
	if request.MailFault != "" {
		s.logger.Warn("catch-up cannot use the mail part of a heartbeat", "session", sid, "error", request.MailFault)
		return unknownMail(faultWait, false), outcomeBadMail
	}
	select {
	case s.mailPlaces <- struct{}{}:
	default:
		return unknownMail(calls.Wait(errNoMailPlace)), outcomeNoPlace
	}
	ctx, cancel := clock.WithShownTimeout(s.clock, context.Background(), mailLimit)
	defer cancel()
	mail, err := unlessEnded(ctx, func() (native.HeartbeatMail, error) {
		defer func() { <-s.mailPlaces }()
		if err := s.askGate(ctx, p); err != nil {
			return native.HeartbeatMail{}, err
		}
		return s.calls.MailStands(ctx, p.store.Conn, sid)
	}, nil)
	if err != nil {
		return unknownMail(calls.Wait(err)), native.HeartbeatMailStateUnknown
	}
	return mail, mail.State
}

func unknownMail(after time.Duration, gapsFull bool) native.HeartbeatMail {
	return native.HeartbeatMail{State: native.HeartbeatMailStateUnknown, RetryAfterMs: uint64(after.Milliseconds()), GapsFull: gapsFull}
}
