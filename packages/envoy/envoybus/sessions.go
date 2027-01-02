package envoybus

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const dispatchCallWindow = 5 * time.Second

// ErrUnavailable says that an operation has no answer, and never that there is nobody. Err keeps the
// cause, so that a caller tells a *presence.Refused, a missing right or bucket, from an outage.
type ErrUnavailable struct {
	Reason     string
	RetryAfter time.Duration
	Err        error
}

func (e *ErrUnavailable) Error() string {
	return fmt.Sprintf("envoy: unavailable (%s): %v", e.Reason, e.Err)
}
func (e *ErrUnavailable) Unwrap() error { return e.Err }

// ErrMayHaveActed is a Resolve after which the endpoint may have handed the message off or reported a
// wake: it went out and has no readable answer, or the endpoint does not know whether the stream took
// the hand-off.
type ErrMayHaveActed struct{ Err error }

func (e *ErrMayHaveActed) Error() string { return "envoy: resolve may have acted: " + e.Err.Error() }
func (e *ErrMayHaveActed) Unwrap() error { return e.Err }

// ErrBadRequest is a request that the endpoint refuses, also for a message that the listener's send
// route would refuse. A repeat is refused too.
type ErrBadRequest struct{ Words string }

func (e *ErrBadRequest) Error() string { return "envoy: bad request: " + e.Words }

// DispatchSessions asks the listeners' endpoints for Dispatch and reads who is present. Each operation
// ends with its ctx or after 5 seconds, whichever comes first, and Present has that one limit for all
// its ids. A request past the server's max payload is ErrTooLarge and never leaves.
type DispatchSessions struct {
	requester         *bus.EndpointRequester
	subjects          map[string]string
	mu                sync.Mutex
	presenceState     ReplyState
	presenceWords     string
	presenceConfirmed bool
}

// ConnectDispatchSessions connects in the background, as Dispatch's identity. It refuses an empty
// inboxPrefix: the listener drops a request whose reply is not under Dispatch's own prefix.
func ConnectDispatchSessions(name string, urls []string, environment func(string) (string, bool), inboxPrefix, identity string, options ...bus.DialOption) (*DispatchSessions, error) {
	subjects := make(map[string]string)
	for _, endpoint := range native.DispatchEndpoints() {
		subject, err := native.DispatchEndpointSubject(endpoint, identity)
		if err != nil {
			return nil, err
		}
		subjects[endpoint] = subject
	}
	requester, err := bus.ConnectEndpointRequester(name, urls, environment, inboxPrefix, options...)
	if err != nil {
		return nil, err
	}
	return &DispatchSessions{requester: requester, subjects: subjects, presenceState: RepliesPending}, nil
}

// ReplyState, AwaitReplies, WasConfirmed and Close mean what they mean for RoleService.
func (s *DispatchSessions) ReplyState() (ReplyState, string) {
	state, words := s.requester.ReplyState()
	return ReplyState(state), words
}

func (s *DispatchSessions) AwaitReplies(ctx context.Context) error {
	return s.requester.AwaitReplies(ctx)
}

func (s *DispatchSessions) Close() { s.requester.Close() }

func (s *DispatchSessions) WasConfirmed() bool { return s.requester.WasConfirmed() }

// PresenceState says whether Dispatch may read the presence records: RepliesPending before the first
// answer, RepliesConfirmed after a read, and RepliesRefused, with the words, after a *presence.Refused.
// An outage says nothing about the right, so it leaves the state.
func (s *DispatchSessions) PresenceState() (ReplyState, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.presenceState, s.presenceWords
}

func (s *DispatchSessions) PresenceWasConfirmed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.presenceConfirmed
}

func (s *DispatchSessions) setPresenceState(err error) {
	var refused *presence.Refused
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err == nil:
		s.presenceState, s.presenceWords, s.presenceConfirmed = RepliesConfirmed, "", true
	case errors.As(err, &refused):
		s.presenceState, s.presenceWords = RepliesRefused, refused.Error()
	}
}

func unavailable(err error) error {
	return &ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: err}
}

func dispatchAnswerError(id, echoed, outcome, reason, words string, retry int64) error {
	if echoed != id {
		return fmt.Errorf("answer request_id %q differs from %q", echoed, id)
	}
	switch outcome {
	case listenerwire.DispatchOutcomeUnavailable:
		return &ErrUnavailable{Reason: reason, RetryAfter: time.Duration(retry) * time.Millisecond, Err: errors.New(words)}
	case listenerwire.DispatchOutcomeBadRequest:
		return &ErrBadRequest{Words: words}
	}
	return nil
}

func callDispatch[T any](ctx context.Context, s *DispatchSessions, endpoint string, request any, acts bool, limitPassed func() bool, decode func([]byte) (T, error), verdict func(T) error) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, dispatchCallWindow)
	defer cancel()
	answer, err := askDispatch(ctx, s, endpoint, request, acts, limitPassed, decode, verdict)
	var unavailable *ErrUnavailable
	if !errors.As(err, &unavailable) || unavailable.Reason != listenerwire.DispatchUnavailableBusy {
		return answer, err
	}
	if clock.Real().Sleep(ctx, unavailable.RetryAfter) != nil {
		return answer, err
	}
	return askDispatch(ctx, s, endpoint, request, acts, limitPassed, decode, verdict)
}

func askDispatch[T any](ctx context.Context, s *DispatchSessions, endpoint string, request any, acts bool, limitPassed func() bool, decode func([]byte) (T, error), verdict func(T) error) (answer T, err error) {
	body, err := json.Marshal(request)
	if err != nil {
		return answer, &ErrBadRequest{Words: err.Error()}
	}
	_, reply, err := s.requester.Request(ctx, s.subjects[endpoint], body, limitPassed)
	if err == nil {
		answer, err = decode(reply.Data)
		if err == nil {
			err = verdict(answer)
		}
		if err == nil {
			return answer, nil
		}
		var unavailable *ErrUnavailable
		var bad *ErrBadRequest
		switch {
		case acts && errors.As(err, &unavailable) && unavailable.Reason == listenerwire.DispatchUnavailableMaybeStored:
			err = unavailable.Err
		case errors.As(err, &unavailable), errors.As(err, &bad):
			var zero T
			return zero, err
		}
	} else if errors.Is(err, bus.ErrTooLarge) {
		return answer, err
	} else if errors.Is(err, bus.ErrNobodyListens) || errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, bus.ErrReconnecting) || errors.Is(err, bus.ErrRoomsClosed) || errors.Is(err, bus.ErrRequestLimitPassed) || bus.RequestUnsent(err) {
		return answer, unavailable(err)
	}
	var zero T
	if acts {
		return zero, &ErrMayHaveActed{Err: err}
	}
	return zero, unavailable(err)
}

func (s *DispatchSessions) Follows(ctx context.Context, subject string) ([]listenerwire.InterestRow, error) {
	request := listenerwire.InterestsListRequest{RequestID: rand.Text(), Subject: subject}
	answer, err := callDispatch(ctx, s, native.DispatchEndpointInterestsList, request, false, nil, listenerwire.DecodeInterestsListAnswer, func(a listenerwire.InterestsListAnswer) error {
		return dispatchAnswerError(request.RequestID, a.RequestID, a.Outcome, a.Reason, a.Error, a.RetryAfterMs)
	})
	return answer.Interests, err
}

func (s *DispatchSessions) Unfollow(ctx context.Context, session string, topics []string, asker listenerwire.UnfollowAsker) ([]string, error) {
	request := listenerwire.InterestsUnfollowRequest{RequestID: rand.Text(), SessionID: session, Topics: topics, Asker: asker}
	answer, err := callDispatch(ctx, s, native.DispatchEndpointInterestsUnfollow, request, false, nil, listenerwire.DecodeInterestsUnfollowAnswer, func(a listenerwire.InterestsUnfollowAnswer) error {
		return dispatchAnswerError(request.RequestID, a.RequestID, a.Outcome, a.Reason, a.Error, a.RetryAfterMs)
	})
	return answer.Removed, err
}

// Resolve asks limitPassed, which can be nil, before each time that the request goes out. Where it holds,
// the error is an ErrUnavailable that wraps ErrLimitPassed.
func (s *DispatchSessions) Resolve(ctx context.Context, request listenerwire.SendsResolveRequest, limitPassed func() bool) (listenerwire.SendsResolveAnswer, error) {
	request.RequestID, request.ReadOnly = rand.Text(), false
	return s.resolve(ctx, request, request.RequestID, true, limitPassed)
}

func (s *DispatchSessions) Read(ctx context.Context, request listenerwire.SendsResolveReadRequest) (listenerwire.SendsResolveAnswer, error) {
	request.RequestID = rand.Text()
	switch request.ReadOnly {
	case listenerwire.ResolveReadSend:
		return s.resolve(ctx, request, request.RequestID, false, nil)
	case listenerwire.ResolveReadLiveMove, listenerwire.ResolveReadStoppedMove, listenerwire.ResolveReadStoppedMoveRegistration:
		if request.Project != nil {
			return listenerwire.SendsResolveAnswer{}, &ErrBadRequest{Words: "a read for a move names no project"}
		}
		move := listenerwire.SendsResolveMoveRequest{RequestID: request.RequestID, ReadOnly: request.ReadOnly, SessionID: request.SessionID}
		return s.resolve(ctx, move, request.RequestID, false, nil)
	default:
		return listenerwire.SendsResolveAnswer{}, &ErrBadRequest{Words: "a read must name send, live_move, stopped_move or stopped_move_registration"}
	}
}

func (s *DispatchSessions) resolve(ctx context.Context, request any, id string, acts bool, limitPassed func() bool) (listenerwire.SendsResolveAnswer, error) {
	return callDispatch(ctx, s, native.DispatchEndpointSendsResolve, request, acts, limitPassed, listenerwire.DecodeSendsResolveAnswer, func(a listenerwire.SendsResolveAnswer) error {
		err := dispatchAnswerError(id, a.RequestID, a.Outcome, a.Reason, a.Error, a.RetryAfterMs)
		if err != nil || !acts {
			return err
		}
		switch a.Outcome {
		case listenerwire.DispatchOutcomeConnected, listenerwire.DispatchOutcomeNoReceiver, listenerwire.DispatchOutcomeStopped, listenerwire.DispatchOutcomeHandedOff,
			listenerwire.DispatchOutcomeUnknown, listenerwire.DispatchOutcomeRefused, listenerwire.DispatchOutcomeOutsideProjects:
			return nil
		}
		return fmt.Errorf("the outcome %q answers no send", a.Outcome)
	})
}

func (s *DispatchSessions) Successors(ctx context.Context, session string) (listenerwire.SessionSuccessors, error) {
	request := listenerwire.SessionsSuccessorsRequest{RequestID: rand.Text(), SessionID: session}
	answer, err := callDispatch(ctx, s, native.DispatchEndpointSessionsSuccessors, request, false, nil, listenerwire.DecodeSessionsSuccessorsAnswer, func(a listenerwire.SessionsSuccessorsAnswer) error {
		return dispatchAnswerError(request.RequestID, a.RequestID, a.Outcome, a.Reason, a.Error, a.RetryAfterMs)
	})
	if err != nil {
		return listenerwire.SessionSuccessors{}, err
	}
	return *answer.Successors, nil
}

// Roles answers every session that the listener has registered, and every one that runs with no registration or
// that the listener had no time to probe, each with its roles. EverySession leaves out those without a
// registration, which have no presence record, and a registered one whose record could not be written.
func (s *DispatchSessions) Roles(ctx context.Context) (listenerwire.SessionsRolesAnswer, error) {
	request := listenerwire.SessionsRolesRequest{RequestID: rand.Text()}
	return callDispatch(ctx, s, native.DispatchEndpointSessionsRoles, request, false, nil, listenerwire.DecodeSessionsRolesAnswer, func(a listenerwire.SessionsRolesAnswer) error {
		return dispatchAnswerError(request.RequestID, a.RequestID, a.Outcome, a.Reason, a.Error, a.RetryAfterMs)
	})
}

func readPresences[T any](ctx context.Context, s *DispatchSessions, reopenRefused bool, read func(context.Context, bus.PresenceReader) (T, error)) (T, error) {
	return onPresenceConnection(ctx, s, read, func(ctx context.Context, conn bus.EndpointConnection, err error) {
		s.setPresenceState(err)
		var refused *presence.Refused
		if reopenRefused && errors.As(err, &refused) {
			_ = conn.Reopen(ctx)
		}
	})
}

func onPresenceConnection[T any](ctx context.Context, s *DispatchSessions, read func(context.Context, bus.PresenceReader) (T, error), heard func(context.Context, bus.EndpointConnection, error)) (result T, err error) {
	ctx, cancel := context.WithTimeout(ctx, dispatchCallWindow)
	defer cancel()
	conn, streams, life, stop, err := s.requester.PresenceConnection(ctx)
	if err != nil {
		return result, unavailable(err)
	}
	defer stop()
	// A missing right shows only once the read's own ctx has ended. At one common end Bounded would
	// answer the limit's error in its place.
	deadline, _ := ctx.Deadline()
	reading, cancelRead := context.WithDeadline(life, deadline.Add(-time.Until(deadline)/10))
	defer cancelRead()
	result, answered, err := bus.Bounded(life, conn.Conn(), func() (T, error) { return read(reading, streams) })
	if answered {
		heard(ctx, conn, err)
	}
	if err != nil {
		if !answered && ctx.Err() == nil && context.Cause(life) != nil {
			err = context.Cause(life)
		}
		var zero T
		return zero, unavailable(err)
	}
	return result, nil
}

// Present answers an id that fits no presence key as not present and does not ask for it: presence
// refuses such an id, and the rest of its group with it.
func (s *DispatchSessions) Present(ctx context.Context, ids []string) (map[string]presence.SessionPresence, error) {
	result := make(map[string]presence.SessionPresence, len(ids))
	valid := make([]string, 0, len(ids))
	for _, id := range ids {
		if native.ValidNativeSessionID(id) {
			valid = append(valid, id)
		} else {
			result[id] = presence.SessionPresence{SessionID: id}
		}
	}
	if len(valid) == 0 {
		return result, nil
	}
	return readPresences(ctx, s, false, func(ctx context.Context, streams bus.PresenceReader) (map[string]presence.SessionPresence, error) {
		for start := 0; start < len(valid); start += listenerwire.MaxSessionQueryIDs {
			end := min(start+listenerwire.MaxSessionQueryIDs, len(valid))
			group, err := presence.ReadSessions(ctx, streams, valid[start:end])
			if err != nil {
				return nil, err
			}
			for id, held := range group {
				result[id] = held
			}
		}
		return result, nil
	})
}

func (s *DispatchSessions) EverySession(ctx context.Context) ([]presence.SessionPresence, error) {
	return s.everySession(ctx, false)
}

func (s *DispatchSessions) everySession(ctx context.Context, reopenRefused bool) ([]presence.SessionPresence, error) {
	return readPresences(ctx, s, reopenRefused, func(ctx context.Context, streams bus.PresenceReader) ([]presence.SessionPresence, error) {
		return presence.ListSessions(ctx, streams, time.Now())
	})
}

// CheckPresence is EverySession without its rows. It reopens a refused connection before it answers:
// the auth service gives a connection its rights at the sign-in, so only a new one sees a right that
// came later.
func (s *DispatchSessions) CheckPresence(ctx context.Context) error {
	_, err := s.everySession(ctx, true)
	return err
}

// ReadServiceRecord is the record that the read service, which writes the presence of native sessions,
// keeps of itself. It leaves PresenceState as it is: a record that does not decode is a *presence.Refused
// too, and says nothing of Dispatch's right to read the presence.
func (s *DispatchSessions) ReadServiceRecord(ctx context.Context) (presence.ServiceRecord, error) {
	return onPresenceConnection(ctx, s, func(ctx context.Context, streams bus.PresenceReader) (presence.ServiceRecord, error) {
		return presence.ReadServiceRecord(ctx, streams, native.ReadServiceKey)
	}, func(context.Context, bus.EndpointConnection, error) {})
}
