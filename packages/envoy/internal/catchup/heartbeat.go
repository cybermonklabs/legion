package catchup

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/program"
)

const (
	writesAtOnce = 1024
	placeTimeout = time.Second
	waveEvery    = 50 * time.Millisecond

	retryAfterMin = time.Second
	retryAfterMax = 5 * time.Second
)

var errNoPlace = fmt.Errorf("%d other writes were under way for %s", writesAtOnce, placeTimeout)

var heartbeatPrefix = strings.TrimSuffix(natsgrant.CatchupHeartbeats, "*.*")

func (s *Service) take(p *logins, msg *nats.Msg) {
	s.inside <- struct{}{}
	p.underWay.Go(func() {
		outcome, answers := s.serve(p, msg)
		if answers == nil {
			s.series.heartbeats.Inc(outcome)
		}
		<-s.inside
		if answers != nil {
			s.series.heartbeats.Inc(answers())
		}
	})
}

func (s *Service) serve(p *logins, msg *nats.Msg) (outcome string, answers func() string) {
	sid, contextID, _ := strings.Cut(strings.TrimPrefix(msg.Subject, heartbeatPrefix), ".")
	var request native.HeartbeatRequest
	replies, err := native.SessionServiceReplyPrefix(sid, contextID)
	if err == nil {
		request, err = native.DecodeHeartbeatRequest(msg.Data, sid)
	}
	reply := replies + "." + request.RequestID
	if err != nil {
		s.logger.Warn("catch-up refuses a heartbeat", "session", sid, "error", err)
		if request.RequestID == "" {
			return outcomeNoRequestID, nil
		}
		return s.send(p, reply, native.HeartbeatAnswer{
			RequestID: request.RequestID,
			Refusal:   &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest},
		}), nil
	}
	if !s.takePlace() {
		s.failed(errNoPlace)
		s.sendAway(p, msg, reply, request.RequestID)
		return outcomeNoPlace, nil
	}
	defer func() { <-s.places }()
	select {
	case <-s.nextWave():
	case <-p.leaving:
	}
	takeMail(&request)
	answer := native.HeartbeatAnswer{RequestID: request.RequestID, Presence: native.HeartbeatPresenceStands}
	if request.Presence == nil {
		answer.Presence = native.HeartbeatPresenceEnded
	}
	if err := s.write(p, sid, request); err != nil {
		s.failed(err)
		return s.sendAway(p, msg, reply, request.RequestID), nil
	}
	if request.Mail == nil && request.Presence != nil && program.Named(sid) {
		p.underWay.Go(func() { s.takeOff(p, sid) })
	}
	hasMail := request.Mail != nil || request.MailFault != ""
	if !hasMail && !asksForNewer(request) {
		return s.send(p, reply, answer), nil
	}
	return "", func() string {
		newer := s.newerProcess(p, sid, request)
		if !hasMail {
			return s.send(p, reply, (<-newer).in(answer))
		}
		return s.sendWithMail(p, reply, sid, request, answer, newer)
	}
}

func (s *Service) takePlace() bool {
	select {
	case s.places <- struct{}{}:
		return true
	default:
	}
	timer := s.clock.NewTimer(placeTimeout)
	defer timer.Stop()
	select {
	case s.places <- struct{}{}:
		return true
	case <-timer.C():
		return false
	}
}

func (s *Service) nextWave() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wave == nil {
		wave := make(chan struct{})
		s.wave = wave
		s.clock.AfterFunc(waveEvery, func() {
			s.mu.Lock()
			s.wave = nil
			s.mu.Unlock()
			close(wave)
		})
	}
	return s.wave
}

func (s *Service) write(p *logins, sid string, request native.HeartbeatRequest) error {
	ctx, cancel := clock.WithShownTimeout(s.clock, context.Background(), storeTimeout)
	defer cancel()
	began := time.Now()
	defer func() { s.series.writes.Observe(time.Since(began).Seconds()) }()
	if request.Presence == nil {
		return presence.End(ctx, p.store.Conn, sid, request.End)
	}
	asked := s.clock.Now()
	if _, err := presence.Write(ctx, p.store.Conn, sid, *request.Presence); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if elapsed(s.presenceStoredAt, asked) > 0 {
		s.presenceStoredAt = asked
	}
	return nil
}

func (s *Service) failed(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failure = failure{at: s.clock.Now(), err: err}
}

func unavailable(requestID string) native.HeartbeatAnswer {
	wait := retryAfterMin + rand.N(retryAfterMax-retryAfterMin+1)
	return native.HeartbeatAnswer{
		RequestID: requestID,
		Refusal:   &native.HeartbeatRefusal{Code: native.HeartbeatRefusalUnavailable, RetryAfterMs: uint64(wait.Milliseconds())},
	}
}

func (s *Service) sendAway(p *logins, msg *nats.Msg, reply, requestID string) (outcome string) {
	if msg.Sub.Queue == "" {
		return string(native.HeartbeatRefusalUnavailable)
	}
	return s.send(p, reply, unavailable(requestID))
}

func (s *Service) send(p *logins, reply string, answer native.HeartbeatAnswer) (outcome string) {
	body, err := native.EncodeHeartbeatAnswer(answer)
	if err != nil {
		return outcomeNotSent
	}
	return s.publish(p, reply, answer, body)
}

func (s *Service) publish(p *logins, reply string, answer native.HeartbeatAnswer, body []byte) (outcome string) {
	if err := p.answer.Publish(reply, body); err != nil {
		return outcomeNotSent
	}
	if answer.Refusal != nil {
		return string(answer.Refusal.Code)
	}
	return string(answer.Presence)
}
