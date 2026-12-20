package catchup

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type contextServiceError struct{ word string }

func (e *contextServiceError) Error() string { return e.word }

func (s *Service) contextEndpoint(verb listenerwire.CatchupVerb) func(context.Context, *bus.ServiceRequest) error {
	return func(ctx context.Context, req *bus.ServiceRequest) error {
		if req.Reply() == "" {
			return nil
		}
		sid, cid, ok := sessionContext(req.Subject(), verb)
		if !ok || len(req.Data()) == 0 || len(req.Data()) > native.ContextPartRequestMaxBytes {
			return req.Error(badRequestCode, string(listenerwire.CatchupRefusalBadRequest), nil)
		}
		ctx, cancel := context.WithTimeout(ctx, s.operationWait())
		defer cancel()
		var change string
		var body []byte
		var err error
		if req.Data()[0] == native.ContextChangeVersion {
			if verb == listenerwire.CatchupVerbRetire {
				return req.Error(badRequestCode, string(listenerwire.CatchupRefusalBadRequest), nil)
			}
			request, decodeErr := native.DecodeContextPartRequest(req.Data())
			if decodeErr != nil {
				return req.Error(badRequestCode, string(listenerwire.CatchupRefusalBadRequest), nil)
			}
			change = request.Change
			var answer native.ContextPartAnswer
			answer, err = s.contextPart(ctx, sid, cid, verb, request)
			if err == nil {
				body, err = native.EncodeContextPartAnswer(answer)
			}
		} else if request, decodeErr := native.DecodeContextManifest(req.Data()); decodeErr == nil {
			kind, _ := contextKind(verb)
			if request.Kind != kind || verb == listenerwire.CatchupVerbRetire && (len(request.Topics) != 0 || request.Parts != 0) {
				return req.Error(badRequestCode, string(listenerwire.CatchupRefusalBadRequest), nil)
			}
			change = request.Change
			var commit native.ContextCommitAnswer
			var registration *listenerwire.CatchupRegisterResult
			commit, registration, err = s.contextManifest(ctx, sid, cid, verb, request)
			if err == nil {
				if registration != nil {
					body, err = listenerwire.EncodeCatchup(*registration)
				} else {
					body, err = native.EncodeContextCommitAnswer(commit)
				}
			}
		} else {
			change, body, err = s.singleContextChange(ctx, sid, cid, verb, req.Data())
		}
		if err != nil {
			var serviceError *contextServiceError
			if errors.As(err, &serviceError) {
				return req.Error(badRequestCode, serviceError.word, nil)
			}
			var refused *refusedError
			if errors.As(err, &refused) {
				switch refused.refusal.Code {
				case listenerwire.CatchupRefusalBadRequest, listenerwire.CatchupRefusalRestrictedLane:
					return req.Error(badRequestCode, string(refused.refusal.Code), nil)
				}
			}
			if change == "" {
				return req.Error(badRequestCode, string(listenerwire.CatchupRefusalBadRequest), nil)
			}
			if challenged := (*challengedError)(nil); errors.As(err, &challenged) {
				body, err = native.EncodeContextChallenge(challenged.challenge)
				if err != nil {
					return err
				}
				return req.Respond(body, nil)
			}
			var rule *contextRuleError
			if !errors.As(err, &rule) && !errors.As(err, &refused) {
				s.logger.Warn("catch-up answers a context change unavailable", "subject", req.Subject(), "change", change, "error", err)
			}
			body, err = native.EncodeContextRefusal(contextRefusal(change, err))
			if err != nil {
				return err
			}
		}
		return req.Respond(body, nil)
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
		commit, err := s.changeTopics(ctx, sid, cid, listenerwire.CatchupChangeFollow, request.Change, request.Topics)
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
		commit, err := s.changeTopics(ctx, sid, cid, listenerwire.CatchupChangeUnfollow, request.Change, request.Topics)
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
