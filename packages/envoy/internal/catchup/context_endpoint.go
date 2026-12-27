package catchup

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type contextServiceError struct{ word string }

func (e *contextServiceError) Error() string { return e.word }

type contextTurn struct {
	ready    chan struct{}
	requests int
}

func (s *Service) takeContextTurn(ctx context.Context, key string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.turnMu.Lock()
	if s.turns == nil {
		s.turns = make(map[string]*contextTurn)
	}
	turn := s.turns[key]
	if turn == nil {
		turn = &contextTurn{ready: make(chan struct{}, 1)}
		turn.ready <- struct{}{}
		s.turns[key] = turn
	}
	turn.requests++
	s.turnMu.Unlock()
	drop := func() {
		s.turnMu.Lock()
		turn.requests--
		if turn.requests == 0 {
			delete(s.turns, key)
		}
		s.turnMu.Unlock()
	}
	select {
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	case <-turn.ready:
		if err := ctx.Err(); err != nil {
			turn.ready <- struct{}{}
			drop()
			return nil, err
		}
		return func() {
			turn.ready <- struct{}{}
			drop()
		}, nil
	}
}

type headWriteDeadlineKey struct{}

func headWriteError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Value(headWriteDeadlineKey{}).(time.Time); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func (s *Service) headWriteBound(ctx context.Context) context.Context {
	return context.WithValue(ctx, headWriteDeadlineKey{}, time.Now().Add(s.settings.RequestTime))
}

func headWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Value(headWriteDeadlineKey{}).(time.Time); ok {
		if current, bounded := ctx.Deadline(); bounded && !current.After(deadline) {
			return ctx, func() {}
		}
		return context.WithDeadline(ctx, deadline)
	}
	return ctx, func() {}
}

func (s *Service) contextEndpoint(verb listenerwire.CatchupVerb) func(context.Context, *bus.ServiceRequest) error {
	return func(ctx context.Context, req *bus.ServiceRequest) error {
		arrived := time.Now()
		sid, cid, ok := sessionContext(req.Subject(), verb)
		if !ok || len(req.Data()) == 0 || len(req.Data()) > native.ContextPartRequestMaxBytes {
			return s.answerError(ctx, req, badRequestCode, string(listenerwire.CatchupRefusalBadRequest))
		}
		key, err := native.ContextCkey(sid, cid)
		if err != nil {
			return s.answerError(ctx, req, badRequestCode, string(listenerwire.CatchupRefusalBadRequest))
		}
		queued, cancelQueue := context.WithDeadline(ctx, arrived.Add(s.settings.RequestTime))
		release, turnErr := s.takeContextTurn(queued, key)
		cancelQueue()
		if turnErr == nil {
			defer release()
			var cancel context.CancelFunc
			ctx = s.headWriteBound(ctx)
			ctx, cancel = headWriteContext(ctx)
			defer cancel()
			if s.hooks.changeStarted != nil {
				s.hooks.changeStarted(ctx, sid, cid)
			}
			if s.hooks.changeEnded != nil {
				defer s.hooks.changeEnded(ctx, sid, cid)
			}
		}
		ctx, budgetRequest, _ := s.beginContextBudgetRequest(ctx, sid, cid)
		defer func() { budgetRequest.finish(time.Now()) }()
		var change string
		var body []byte
		err = turnErr
		if req.Data()[0] == native.ContextChangeVersion {
			if verb == listenerwire.CatchupVerbRetire {
				return s.answerError(ctx, req, badRequestCode, string(listenerwire.CatchupRefusalBadRequest))
			}
			request, decodeErr := native.DecodeContextPartRequest(req.Data())
			if decodeErr != nil {
				return s.answerError(ctx, req, badRequestCode, string(listenerwire.CatchupRefusalBadRequest))
			}
			change = request.Change
			var answer native.ContextPartAnswer
			if err == nil {
				answer, err = s.contextPart(ctx, sid, cid, verb, request)
			}
			if err == nil {
				body, err = native.EncodeContextPartAnswer(answer)
			}
		} else if request, decodeErr := native.DecodeContextManifest(req.Data()); decodeErr == nil {
			kind, _ := contextKind(verb)
			if request.Kind != kind || verb == listenerwire.CatchupVerbRetire && (len(request.Topics) != 0 || request.Parts != 0) {
				return s.answerError(ctx, req, badRequestCode, string(listenerwire.CatchupRefusalBadRequest))
			}
			change = request.Change
			var commit native.ContextCommitAnswer
			var registration *listenerwire.CatchupRegisterResult
			if err == nil {
				commit, registration, err = s.contextManifest(ctx, sid, cid, verb, request)
			}
			if err == nil {
				if registration != nil {
					body, err = listenerwire.EncodeCatchup(*registration)
				} else {
					body, err = native.EncodeContextCommitAnswer(commit)
				}
			}
		} else {
			if err == nil {
				change, body, err = s.singleContextChange(ctx, sid, cid, verb, req.Data())
			} else {
				var identity struct {
					Change string `json:"change"`
				}
				if json.Unmarshal(req.Data(), &identity) == nil {
					change = identity.Change
				}
			}
		}
		if err != nil {
			var serviceError *contextServiceError
			if errors.As(err, &serviceError) {
				return s.answerError(ctx, req, badRequestCode, serviceError.word)
			}
			var refused *refusedError
			if errors.As(err, &refused) {
				switch refused.refusal.Code {
				case listenerwire.CatchupRefusalBadRequest, listenerwire.CatchupRefusalRestrictedLane:
					return s.answerError(ctx, req, badRequestCode, string(refused.refusal.Code))
				}
			}
			if change == "" {
				return s.answerError(ctx, req, badRequestCode, string(listenerwire.CatchupRefusalBadRequest))
			}
			if challenged := (*challengedError)(nil); errors.As(err, &challenged) {
				body, err = native.EncodeContextChallenge(challenged.challenge)
				if err != nil {
					return err
				}
				budgetRequest.finish(time.Now())
				return s.answerRequest(ctx, req, body, nil)
			}
			var rule *contextRuleError
			if !errors.As(err, &rule) && !errors.As(err, &refused) {
				s.logger.Warn("catch-up answers a context change unavailable", "subject", req.Subject(), "change", change, "error", err)
			}
			s.countUnavailableAnswer(err)
			refusal := contextRefusal(change, err)
			if refusal.Refused == native.ContextRefusalUnavailable && budgetRequest.storeInFlight() {
				refusal.RetryAfterMs = max(refusal.RetryAfterMs, uint64(s.inFlightRetry()/time.Millisecond))
			}
			body, err = native.EncodeContextRefusal(refusal)
			if err != nil {
				return err
			}
		}
		budgetRequest.finish(time.Now())
		return s.answerRequest(ctx, req, body, nil)
	}
}

func (s *Service) singleContextChange(ctx context.Context, sid, cid string, verb listenerwire.CatchupVerb, body []byte) (string, []byte, error) {
	switch verb {
	case listenerwire.CatchupVerbRegister:
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](body)
		if err != nil {
			if cut, past := pastTopicsBound[listenerwire.CatchupRegisterRequest](body, err); past {
				return cut.Change, nil, contextRule(native.ContextRefusalTooManyTopics)
			}
			return "", nil, refusedWith(listenerwire.CatchupRefusalBadRequest)
		}
		if hashed, err := native.ContextID(sid, request.Scope, request.ReadOnly, request.Projects); err != nil || hashed != cid {
			return request.Change, nil, contextRule(native.ContextRefusalAuthorityMismatch)
		}
		if refusal := topicRefusal(sid, request.Topics); refusal != nil {
			return request.Change, nil, refusal
		}
		result, err := s.register(ctx, sid, cid, request, nil)
		if err != nil {
			return request.Change, nil, err
		}
		encoded, err := listenerwire.EncodeCatchup(result)
		return request.Change, encoded, err
	case listenerwire.CatchupVerbFollow:
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupFollowRequest](body)
		if err != nil {
			if cut, past := pastTopicsBound[listenerwire.CatchupFollowRequest](body, err); past {
				return cut.Change, nil, contextRule(native.ContextRefusalTooManyTopics)
			}
			return "", nil, refusedWith(listenerwire.CatchupRefusalBadRequest)
		}
		if refusal := topicRefusal(sid, request.Topics); refusal != nil {
			return request.Change, nil, refusal
		}
		commit, err := s.changeTopics(ctx, sid, cid, listenerwire.CatchupChangeFollow, request.Change, request.Topics, false)
		if err != nil {
			return request.Change, nil, err
		}
		encoded, err := native.EncodeContextCommitAnswer(commit)
		return request.Change, encoded, err
	case listenerwire.CatchupVerbUnfollow:
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupUnfollowRequest](body)
		if err != nil {
			if cut, past := pastTopicsBound[listenerwire.CatchupUnfollowRequest](body, err); past {
				return cut.Change, nil, contextRule(native.ContextRefusalTooManyTopics)
			}
			return "", nil, refusedWith(listenerwire.CatchupRefusalBadRequest)
		}
		commit, err := s.changeTopics(ctx, sid, cid, listenerwire.CatchupChangeUnfollow, request.Change, request.Topics, false)
		if err != nil {
			return request.Change, nil, err
		}
		encoded, err := native.EncodeContextCommitAnswer(commit)
		return request.Change, encoded, err
	case listenerwire.CatchupVerbRetire:
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupRetireRequest](body)
		if err != nil {
			return "", nil, refusedWith(listenerwire.CatchupRefusalBadRequest)
		}
		commit, err := s.retire(ctx, sid, cid, request.Change)
		if err != nil {
			return request.Change, nil, err
		}
		encoded, err := native.EncodeContextCommitAnswer(commit)
		return request.Change, encoded, err
	}
	return "", nil, refusedWith(listenerwire.CatchupRefusalBadRequest)
}

// pastTopicsBound reports whether err, body's refusal as a Req, is its topics list past
// listenerwire.CatchupTopicsMax and nothing else: the codec refused a list past its bound
// (listenerwire.ErrCatchupListPastBound), and body decodes once its topics are cut to that bound,
// which it returns so. The codec stops at its first refusal, so the cut body is decoded whole to
// find any other.
func pastTopicsBound[Req listenerwire.CatchupWireType](body []byte, err error) (Req, bool) {
	var cut Req
	if !errors.Is(err, listenerwire.ErrCatchupListPastBound) {
		return cut, false
	}
	var fields map[string]json.RawMessage
	var topics []json.RawMessage
	if json.Unmarshal(body, &fields) != nil || json.Unmarshal(fields["topics"], &topics) != nil || len(topics) <= listenerwire.CatchupTopicsMax {
		return cut, false
	}
	within, err := json.Marshal(topics[:listenerwire.CatchupTopicsMax])
	if err != nil {
		return cut, false
	}
	fields["topics"] = within
	trimmed, err := json.Marshal(fields)
	if err != nil {
		return cut, false
	}
	cut, err = listenerwire.DecodeCatchup[Req](trimmed)
	return cut, err == nil
}
