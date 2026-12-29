package envoybus

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const dispatchCallWindow = 5 * time.Second

// ErrUnavailable is a request that could not be served. Its cause retains presence refusals.
type ErrUnavailable struct {
	Reason     string
	RetryAfter time.Duration
	Err        error
}

func (e *ErrUnavailable) Error() string {
	return fmt.Sprintf("envoy: unavailable (%s): %v", e.Reason, e.Err)
}
func (e *ErrUnavailable) Unwrap() error { return e.Err }

// ErrMayHaveActed is a Resolve whose endpoint may have acted without a readable answer.
type ErrMayHaveActed struct{ Err error }

func (e *ErrMayHaveActed) Error() string { return "envoy: resolve may have acted: " + e.Err.Error() }
func (e *ErrMayHaveActed) Unwrap() error { return e.Err }

// ErrBadRequest is an endpoint's refusal of its request.
type ErrBadRequest struct{ Words string }

func (e *ErrBadRequest) Error() string { return "envoy: bad request: " + e.Words }

// DispatchSessions owns Dispatch's endpoint and presence-read connection.
type DispatchSessions struct {
	requester         *bus.Requester
	subjects          map[string]string
	mu                sync.Mutex
	presenceState     ReplyState
	presenceWords     string
	presenceConfirmed bool
}

// ConnectDispatchSessions opens one background connection under Dispatch's endpoint reply prefix.
func ConnectDispatchSessions(name string, urls []string, environment func(string) (string, bool), inboxPrefix, identity string) (*DispatchSessions, error) {
	subjects := make(map[string]string)
	for _, endpoint := range native.DispatchEndpoints() {
		subject, err := native.DispatchEndpointSubject(endpoint, identity)
		if err != nil {
			return nil, err
		}
		subjects[endpoint] = subject
	}
	requester, err := bus.ConnectRequester(name, urls, environment, inboxPrefix)
	if err != nil {
		return nil, err
	}
	return &DispatchSessions{requester: requester, subjects: subjects, presenceState: RepliesPending}, nil
}

// ReplyState reports admission of the current connection's reply prefix.
func (s *DispatchSessions) ReplyState() (ReplyState, string) {
	state, words := s.requester.ReplyState()
	return ReplyState(state), words
}

// AwaitReplies waits for an admitted or refused reply prefix.
func (s *DispatchSessions) AwaitReplies(ctx context.Context) error {
	return s.requester.AwaitReplies(ctx)
}

// Close ends waiting requests and closes the connection.
func (s *DispatchSessions) Close() { s.requester.Close() }

// WasConfirmed reports whether replies were ever admitted during this client's life.
func (s *DispatchSessions) WasConfirmed() bool { return s.requester.WasConfirmed() }

// PresenceState reports the last answered presence read, retaining it through outages.
func (s *DispatchSessions) PresenceState() (ReplyState, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.presenceState, s.presenceWords
}

// PresenceWasConfirmed reports whether a presence read ever succeeded.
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

func callDispatch[T any](ctx context.Context, s *DispatchSessions, endpoint string, request any, acts bool, decode func([]byte) (T, error), verdict func(T) error) (answer T, err error) {
	ctx, cancel := context.WithTimeout(ctx, dispatchCallWindow)
	defer cancel()
	body, err := json.Marshal(request)
	if err != nil {
		return answer, &ErrBadRequest{Words: err.Error()}
	}
	_, reply, err := s.requester.Request(ctx, s.subjects[endpoint], body)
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
		if errors.As(err, &unavailable) || errors.As(err, &bad) {
			var zero T
			return zero, err
		}
	} else if errors.Is(err, bus.ErrTooLarge) {
		return answer, err
	} else if errors.Is(err, bus.ErrNobodyListens) || errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, bus.ErrReconnecting) || errors.Is(err, bus.ErrRoomsClosed) || bus.RequestUnsent(err) {
		return answer, unavailable(err)
	}
	var zero T
	if acts {
		return zero, &ErrMayHaveActed{Err: err}
	}
	return zero, unavailable(err)
}

// Follows lists the interest rows that follow subject.
func (s *DispatchSessions) Follows(ctx context.Context, subject string) ([]listenerwire.InterestRow, error) {
	request := listenerwire.InterestsListRequest{RequestID: rand.Text(), Subject: subject}
	answer, err := callDispatch(ctx, s, native.DispatchEndpointInterestsList, request, false, listenerwire.DecodeInterestsListAnswer, func(a listenerwire.InterestsListAnswer) error {
		return dispatchAnswerError(request.RequestID, a.RequestID, a.Outcome, a.Reason, a.Error, a.RetryAfterMs)
	})
	return answer.Interests, err
}

// Unfollow removes topics from the session's follows under asker's authority.
func (s *DispatchSessions) Unfollow(ctx context.Context, session string, topics []string, asker listenerwire.UnfollowAsker) ([]string, error) {
	request := listenerwire.InterestsUnfollowRequest{RequestID: rand.Text(), SessionID: session, Topics: topics, Asker: asker}
	answer, err := callDispatch(ctx, s, native.DispatchEndpointInterestsUnfollow, request, false, listenerwire.DecodeInterestsUnfollowAnswer, func(a listenerwire.InterestsUnfollowAnswer) error {
		return dispatchAnswerError(request.RequestID, a.RequestID, a.Outcome, a.Reason, a.Error, a.RetryAfterMs)
	})
	return answer.Removed, err
}

// Resolve asks the endpoint to act on a send. An unreadable answer may follow an act.
func (s *DispatchSessions) Resolve(ctx context.Context, request listenerwire.SendsResolveRequest) (listenerwire.SendsResolveAnswer, error) {
	request.RequestID, request.ReadOnly = rand.Text(), false
	return s.resolve(ctx, request, request.RequestID, true)
}

// Read asks for a send, live-move or stopped-move reading without acting.
func (s *DispatchSessions) Read(ctx context.Context, request listenerwire.SendsResolveReadRequest) (listenerwire.SendsResolveAnswer, error) {
	request.RequestID = rand.Text()
	switch request.ReadOnly {
	case listenerwire.ResolveReadSend:
		return s.resolve(ctx, request, request.RequestID, false)
	case listenerwire.ResolveReadLiveMove, listenerwire.ResolveReadStoppedMove:
		move := listenerwire.SendsResolveMoveRequest{RequestID: request.RequestID, ReadOnly: request.ReadOnly, SessionID: request.SessionID}
		return s.resolve(ctx, move, request.RequestID, false)
	default:
		return listenerwire.SendsResolveAnswer{}, &ErrBadRequest{Words: "a read must name send, live_move or stopped_move"}
	}
}

func (s *DispatchSessions) resolve(ctx context.Context, request any, id string, acts bool) (listenerwire.SendsResolveAnswer, error) {
	return callDispatch(ctx, s, native.DispatchEndpointSendsResolve, request, acts, listenerwire.DecodeSendsResolveAnswer, func(a listenerwire.SendsResolveAnswer) error {
		return dispatchAnswerError(id, a.RequestID, a.Outcome, a.Reason, a.Error, a.RetryAfterMs)
	})
}

// Successors reads a session's successor chain.
func (s *DispatchSessions) Successors(ctx context.Context, session string) (listenerwire.SessionSuccessors, error) {
	request := listenerwire.SessionsSuccessorsRequest{RequestID: rand.Text(), SessionID: session}
	answer, err := callDispatch(ctx, s, native.DispatchEndpointSessionsSuccessors, request, false, listenerwire.DecodeSessionsSuccessorsAnswer, func(a listenerwire.SessionsSuccessorsAnswer) error {
		return dispatchAnswerError(request.RequestID, a.RequestID, a.Outcome, a.Reason, a.Error, a.RetryAfterMs)
	})
	if err != nil {
		return listenerwire.SessionSuccessors{}, err
	}
	return *answer.Successors, nil
}

// Roles lists the roles of every session that holds one.
func (s *DispatchSessions) Roles(ctx context.Context) ([]listenerwire.SessionRoles, error) {
	request := listenerwire.SessionsRolesRequest{RequestID: rand.Text()}
	answer, err := callDispatch(ctx, s, native.DispatchEndpointSessionsRoles, request, false, listenerwire.DecodeSessionsRolesAnswer, func(a listenerwire.SessionsRolesAnswer) error {
		return dispatchAnswerError(request.RequestID, a.RequestID, a.Outcome, a.Reason, a.Error, a.RetryAfterMs)
	})
	return answer.Sessions, err
}

func readPresences[T any](ctx context.Context, s *DispatchSessions, reopenRefused bool, read func(context.Context, bus.PresenceReader) (T, error)) (result T, err error) {
	ctx, cancel := context.WithTimeout(ctx, dispatchCallWindow)
	defer cancel()
	conn, streams, life, stop, err := s.requester.PresenceConnection(ctx)
	if err != nil {
		return result, unavailable(err)
	}
	defer stop()
	deadline, _ := ctx.Deadline()
	reading, cancelRead := context.WithDeadline(life, deadline.Add(-time.Until(deadline)/10))
	defer cancelRead()
	result, answered, err := bus.Bounded(life, conn.Conn(), func() (T, error) { return read(reading, streams) })
	if answered {
		s.setPresenceState(err)
		var refused *presence.Refused
		if reopenRefused && errors.As(err, &refused) {
			_ = conn.Reopen(ctx)
		}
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

// Present reads ids in groups of at most 200 under one deadline, with absent entries for invalid ids.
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

// EverySession lists all present sessions whose records have not aged out.
func (s *DispatchSessions) EverySession(ctx context.Context) ([]presence.SessionPresence, error) {
	return s.everySession(ctx, false)
}

func (s *DispatchSessions) everySession(ctx context.Context, reopenRefused bool) ([]presence.SessionPresence, error) {
	return readPresences(ctx, s, reopenRefused, func(ctx context.Context, streams bus.PresenceReader) ([]presence.SessionPresence, error) {
		return presence.ListSessions(ctx, streams, time.Now())
	})
}

// CheckPresence probes access and reopens a refused connection so its next sign-in sees new rights.
func (s *DispatchSessions) CheckPresence(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, dispatchCallWindow)
	defer cancel()
	_, err := s.everySession(ctx, true)
	return err
}
