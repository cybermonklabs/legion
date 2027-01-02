package notify

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	sessionServiceWait  = 12 * time.Second
	sessionServicePause = 100 * time.Millisecond
)

// ErrSessionNotServed is a session that the listener's routes serve: no read service listens, the service does not hold
// the session, or the daemon's login may not ask it.
var ErrSessionNotServed = errors.New("the read service does not serve the session to this daemon")

// SessionService reads and stops sessions at Envoy's read service, over the daemon's own NATS connection.
type SessionService struct {
	connection func() *nats.Conn
	token      string
	replies    string
	outside    grantRefusals
}

// NewSessionService is the read service as the daemon of project asks it about sessions, over the connection that
// connection gives, which is nil while the daemon has none.
func NewSessionService(project string, connection func() *nats.Conn, now func() time.Time) (*SessionService, error) {
	token, err := listenerwire.LegionProjectToken(project)
	if err != nil {
		return nil, err
	}
	replies, err := native.DaemonSessionReplyPrefix(token)
	if err != nil {
		return nil, err
	}
	return &SessionService{connection: connection, token: token, replies: replies, outside: grantRefusals{now: now}}, nil
}

type sessionUndecided struct {
	retryAfter time.Duration
	err        error
}

func (e *sessionUndecided) Error() string { return e.err.Error() }

func (e *sessionUndecided) Unwrap() error { return e.err }

// ReadSessionRegistration says whether a live process of session is registered. Its error is ErrSessionNotServed where
// the listener's route has the answer. After any other error the daemon knows nothing of the session.
func (s *SessionService) ReadSessionRegistration(ctx context.Context, session string) (SessionRegistration, error) {
	live, absenceKnown, err := s.live(ctx, session)
	if err != nil {
		return SessionRegistration{}, fmt.Errorf("read the registration of session %s: %w", session, err)
	}
	if len(live) == 0 && !absenceKnown {
		return SessionRegistration{}, fmt.Errorf("read the registration of session %s: the read service holds no live process of it and does not know yet whether one is missing", session)
	}
	return SessionRegistration{Registered: len(live) > 0}, nil
}

// SessionStopped is what became of the live processes of a session: how many the service stopped, and the service's
// reason for each one that stays.
type SessionStopped struct {
	Stopped int
	Kept    []string
}

// StopEnded stops each live process of session that registered no later than endedAt, when the session's process ended.
// It reads the session again until the service decides or ctx ends. Its error is ErrSessionNotServed where the
// listener's route has the session. After any other error a stop can still take effect. A second process of session that
// still runs and registered by endedAt loses its record as well, until its next heartbeat writes it again.
func (s *SessionService) StopEnded(ctx context.Context, session string, endedAt time.Time) (SessionStopped, error) {
	var done SessionStopped
	for {
		var undecided *sessionUndecided
		switch err := s.stopLive(ctx, session, endedAt, &done); {
		case err == nil:
			return done, nil
		case !errors.As(err, &undecided):
			return done, fmt.Errorf("stop session %s: %w", session, err)
		}
		pause := time.NewTimer(max(undecided.retryAfter, sessionServicePause))
		select {
		case <-pause.C:
		case <-ctx.Done():
			pause.Stop()
			return done, fmt.Errorf("stop session %s: %w", session, undecided)
		}
	}
}

func (s *SessionService) stopLive(ctx context.Context, session string, endedAt time.Time, done *SessionStopped) error {
	live, _, err := s.live(ctx, session)
	if err != nil {
		return err
	}
	var open error
	done.Kept = nil
	for _, process := range live {
		if process.StoredAt.UnixMilli() > endedAt.UnixMilli() {
			done.Kept = append(done.Kept, native.DaemonStopRegisteredAfter)
			continue
		}
		stop, err := askSession(ctx, s, native.DaemonSessionStopVerb, func(id string) ([]byte, error) {
			return native.EncodeDaemonSessionStopRequest(native.DaemonSessionStopRequest{RequestID: id, Session: session,
				ClientInstanceID: process.ClientInstanceID, Revision: process.Revision, EndedAt: endedAt})
		}, native.DecodeDaemonSessionStopAnswer)
		switch {
		case errors.As(err, new(*sessionUndecided)):
			open = err
		case err != nil:
			return err
		case stop.Status == native.DaemonStopStopped:
			done.Stopped++
		case stop.Status == native.DaemonSessionNotHere:
			return ErrSessionNotServed
		case stop.Status == native.DaemonStopKept && stop.Reason == native.DaemonStopNewerWrite:
			open = &sessionUndecided{err: errors.New("the process registered again after the read")}
		case stop.Status == native.DaemonStopKept:
			done.Kept = append(done.Kept, stop.Reason)
		}
	}
	return open
}

func (s *SessionService) live(ctx context.Context, session string) (live []native.DaemonSessionEntry, absenceKnown bool, err error) {
	read, err := askSession(ctx, s, native.DaemonSessionReadVerb, func(id string) ([]byte, error) {
		return native.EncodeDaemonSessionReadRequest(native.DaemonSessionReadRequest{RequestID: id, Session: session})
	}, native.DecodeDaemonSessionReadAnswer)
	if err != nil {
		return nil, false, err
	}
	if read.Status == native.DaemonSessionNotHere {
		return nil, false, ErrSessionNotServed
	}
	return slices.DeleteFunc(read.Entries, func(e native.DaemonSessionEntry) bool { return e.Gone }), read.AbsenceKnown, nil
}

func askSession[T any](ctx context.Context, s *SessionService, verb string, encode func(id string) ([]byte, error),
	decode func(raw []byte) (native.SessionCallAnswer[T], error)) (*T, error) {
	subject, err := native.DaemonSessionSubject(verb, s.token)
	if err != nil {
		return nil, err
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(raw)
	request, err := encode(id)
	if err != nil {
		return nil, err
	}
	data, err := s.request(ctx, subject, s.replies+"."+id, request)
	if err != nil {
		return nil, err
	}
	answer, err := decode(data)
	switch refusal := answer.Refusal; {
	case err != nil:
		return nil, fmt.Errorf("the answer on %s cannot be read: %w", subject, err)
	case refusal != nil && refusal.Code == native.SessionCallRefusalUnavailable:
		return nil, &sessionUndecided{retryAfter: time.Duration(refusal.RetryAfterMs) * time.Millisecond,
			err: fmt.Errorf("the read service cannot answer on %s now", subject)}
	case refusal != nil:
		return nil, fmt.Errorf("the read service refused the daemon's request on %s: %s", subject, refusal.Code)
	}
	return answer.Result, nil
}

func (s *SessionService) request(ctx context.Context, subject, reply string, data []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, sessionServiceWait)
	defer cancel()
	silent := func(why error) error {
		return &sessionUndecided{err: fmt.Errorf("no answer came on %s: %w", subject, why)}
	}
	conn := s.connection()
	if conn == nil || !conn.IsConnected() {
		return nil, silent(nats.ErrDisconnected)
	}
	login := conn.Stats().Reconnects
	if refused := s.outside.standing(conn, subject); refused != nil {
		return nil, refused
	}
	before := conn.LastError()
	answers, err := conn.SubscribeSync(reply)
	if err != nil {
		return nil, silent(err)
	}
	defer func() { _ = answers.Unsubscribe() }()
	if err := conn.PublishMsg(&nats.Msg{Subject: subject, Reply: reply, Data: data}); err != nil {
		return nil, silent(err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		return nil, silent(err)
	}
	if refusal := conn.LastError(); !errors.Is(refusal, before) && outsideGrant(refusal, subject, reply) {
		refused := fmt.Errorf("%w: %w", ErrSessionNotServed, refusal)
		s.outside.keep(conn, login, subject, refused)
		return nil, refused
	}
	answer, err := answers.NextMsgWithContext(ctx)
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		return nil, fmt.Errorf("%w: %w on %s", ErrSessionNotServed, err, subject)
	case err != nil:
		return nil, silent(err)
	}
	return answer.Data, nil
}

func outsideGrant(refusal error, subjects ...string) bool {
	return errors.Is(refusal, nats.ErrPermissionViolation) && slices.ContainsFunc(subjects, func(subject string) bool {
		return strings.Contains(refusal.Error(), strconv.Quote(subject))
	})
}
