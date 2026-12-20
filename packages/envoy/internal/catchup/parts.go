package catchup

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type contextRuleError struct{ word string }

func (e *contextRuleError) Error() string { return "context change refused: " + e.word }

func contextRule(word string) error { return &contextRuleError{word: word} }

func contextRefusal(change string, err error) native.ContextRefusal {
	word := native.ContextRefusalUnavailable
	var rule *contextRuleError
	var refusal *refusedError
	switch {
	case errors.As(err, &rule):
		word = rule.word
	case errors.As(err, &refusal):
		word = string(refusal.refusal.Code)
	}
	retry := uint64(0)
	if word == native.ContextRefusalUnavailable || word == native.ContextRefusalTransferPending {
		retry = listenerwire.CatchupUnavailableRetryAfterMs
	}
	return native.ContextRefusal{Change: change, Refused: word, RetryAfterMs: retry}
}

func contextKind(verb listenerwire.CatchupVerb) (string, error) {
	switch verb {
	case listenerwire.CatchupVerbRegister:
		return native.ContextChangeRegistration, nil
	case listenerwire.CatchupVerbFollow:
		return native.ContextChangeFollow, nil
	case listenerwire.CatchupVerbUnfollow:
		return native.ContextChangeUnfollow, nil
	case listenerwire.CatchupVerbRetire:
		return native.ContextChangeRetirement, nil
	}
	return "", fmt.Errorf("%s is not a context-change verb", verb)
}

func (s *Service) contextPart(ctx context.Context, sid, cid string, verb listenerwire.CatchupVerb, request native.ContextPartRequest) (native.ContextPartAnswer, error) {
	kind, err := contextKind(verb)
	if err != nil {
		return native.ContextPartAnswer{}, err
	}
	var conn *bus.Client
	if kind != native.ContextChangeRegistration {
		if conn, err = s.pinned(); err != nil {
			return native.ContextPartAnswer{}, err
		}
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			return native.ContextPartAnswer{}, err
		}
		if !h.registered() {
			return native.ContextPartAnswer{}, h.unregisteredRefusal()
		}
	}
	if err := validateContextPart(sid, request); err != nil {
		return native.ContextPartAnswer{}, err
	}
	if kind == native.ContextChangeRegistration {
		if err := s.prepareRegistrationHead(ctx, sid, cid); err != nil {
			return native.ContextPartAnswer{}, err
		}
		if conn, err = s.pinned(); err != nil {
			return native.ContextPartAnswer{}, err
		}
	}
	var stored uint64
	for _, item := range request.Items {
		var key string
		switch item.Kind {
		case native.ContextPartTopicText:
			topic, err := listenerwire.DecodeCatchupTopicText(item.Bytes)
			if err != nil {
				return native.ContextPartAnswer{}, err
			}
			if refusal := topicRefusal(sid, []string{topic}); refusal != nil {
				return native.ContextPartAnswer{}, refusal
			}
			digest, err := native.TopicDigest(topic)
			if err != nil {
				return native.ContextPartAnswer{}, err
			}
			key, err = native.ContextTopicKey(sid, cid, digest)
			if err != nil {
				return native.ContextPartAnswer{}, err
			}
		case native.ContextPartStagedAuthorityPart:
			if len(item.Bytes) == 0 || len(item.Bytes) > listenerwire.CatchupAuthorityPartMaxBytes {
				return native.ContextPartAnswer{}, contextRule(native.ContextRefusalAuthorityMismatch)
			}
			key, err = native.ContextStagedKey(sid, cid, request.Change, item.Index)
			if err != nil {
				return native.ContextPartAnswer{}, err
			}
		default:
			return native.ContextPartAnswer{}, fmt.Errorf("unknown context part kind %q", item.Kind)
		}
		if err := s.ensureChangeKey(ctx, conn, sid, cid, kind == native.ContextChangeRegistration, key, item.Bytes); err != nil {
			return native.ContextPartAnswer{}, err
		}
		stored++
	}
	return native.ContextPartAnswer{Change: request.Change, Stored: stored}, nil
}

func (s *Service) manifestTexts(ctx context.Context, conn *bus.Client, sid, cid string, request native.ContextManifest) ([]string, error) {
	var topics []string
	for _, touched := range request.Topics {
		if !touched.Follows {
			continue
		}
		key, err := native.ContextTopicKey(sid, cid, touched.Digest)
		if err != nil {
			return nil, err
		}
		msg, held, err := s.keyValue(ctx, conn, contextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key)
		if err != nil {
			return nil, err
		}
		if !held {
			return nil, contextRule(native.ContextRefusalTextMissing)
		}
		topic, err := listenerwire.DecodeCatchupTopicText(msg.Data)
		if err != nil {
			return nil, contextRule(native.ContextRefusalTextMissing)
		}
		if digest, err := native.TopicDigest(topic); err != nil || digest != touched.Digest {
			return nil, contextRule(native.ContextRefusalTextMissing)
		}
		if refusal := topicRefusal(sid, []string{topic}); refusal != nil {
			return nil, refusal
		}
		if err := s.ensureChangeKey(ctx, conn, sid, cid, request.Kind == native.ContextChangeRegistration, key, msg.Data); err != nil {
			return nil, err
		}
		topics = append(topics, topic)
	}
	return topics, nil
}

func (s *Service) stagedAuthority(ctx context.Context, conn *bus.Client, sid, cid string, request native.ContextManifest) (string, bool, []string, error) {
	var parts [][]byte
	// Read until the first absent part rather than allocating the untrusted manifest count.
	for n := uint64(0); n < request.Parts; n++ {
		key, err := native.ContextStagedKeySubject(sid, cid, request.Change, n)
		if err != nil {
			return "", false, nil, err
		}
		msg, held, err := s.keyValue(ctx, conn, contextRecordsStream, key)
		if err != nil {
			return "", false, nil, err
		}
		if !held {
			return "", false, nil, contextRule(native.ContextRefusalAuthorityMissing)
		}
		parts = append(parts, msg.Data)
	}
	scope, readOnly, projects, err := listenerwire.DecodeCatchupAuthorityParts(sid, cid, parts)
	if err != nil {
		return "", false, nil, contextRule(native.ContextRefusalAuthorityMismatch)
	}
	if err := s.prepareRegistrationHead(ctx, sid, cid); err != nil {
		return "", false, nil, err
	}
	for n, part := range parts {
		key, err := native.ContextAuthorityKey(sid, cid, uint64(n))
		if err != nil {
			return "", false, nil, err
		}
		if err := s.ensureChangeKey(ctx, conn, sid, cid, true, key, part); err != nil {
			return "", false, nil, err
		}
	}
	return scope, readOnly, projects, nil
}

func (s *Service) contextManifest(ctx context.Context, sid, cid string, verb listenerwire.CatchupVerb, request native.ContextManifest) (native.ContextCommitAnswer, *listenerwire.CatchupRegisterResult, error) {
	kind, err := contextKind(verb)
	if err != nil || request.Kind != kind {
		return native.ContextCommitAnswer{}, nil, fmt.Errorf("context manifest kind %s does not match verb %s", request.Kind, verb)
	}
	if kind == native.ContextChangeRetirement {
		commit, err := s.retire(ctx, sid, cid, request.Change)
		return commit, nil, err
	}
	var conn *bus.Client
	for {
		if conn, err = s.pinned(); err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
		if kind != native.ContextChangeRegistration && !h.registered() {
			commit, err := s.unregistered(ctx, conn, h, request.Change, false)
			return commit, nil, err
		}
		landed, err := s.awaitLanding(ctx, conn, h)
		if err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
		if landed.stale {
			continue
		}
		if h.value != nil && h.value.Lost == "" && !h.confirmed() {
			if _, err := s.confirm(ctx, conn, h, landed); err != nil && !errors.Is(err, errHeadMoved) {
				return native.ContextCommitAnswer{}, nil, err
			}
			continue
		}
		if kind == native.ContextChangeRegistration {
			_, subject, err := headSubjects(sid, cid)
			if err != nil {
				return native.ContextCommitAnswer{}, nil, err
			}
			reg, found, err := s.registrationOfChange(ctx, conn, h, subject, request.Change)
			if err != nil {
				return native.ContextCommitAnswer{}, nil, err
			}
			if found {
				result, err := s.registrationResult(ctx, conn, sid, request.Change, reg, capture{}, false)
				return result.Commit, &result, err
			}
		} else if commit, found, err := s.committedChange(ctx, conn, h, landed, request.Change); err != nil || found {
			return commit, nil, err
		}
		break
	}
	if kind == native.ContextChangeRegistration {
		scope, readOnly, projects, err := s.stagedAuthority(ctx, conn, sid, cid, request)
		if err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
		topics, err := s.manifestTexts(ctx, conn, sid, cid, request)
		if err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
		result, err := s.register(ctx, sid, cid, listenerwire.CatchupRegisterRequest{
			Change: request.Change, Scope: scope, ReadOnly: readOnly, Projects: projects, Topics: topics,
		})
		return result.Commit, &result, err
	}
	if kind == native.ContextChangeUnfollow {
		for _, touched := range request.Topics {
			if touched.Follows {
				return native.ContextCommitAnswer{}, nil, fmt.Errorf("unfollow manifest follows topic %s", touched.Digest)
			}
		}
		return s.manifestUnfollow(ctx, sid, cid, request)
	}
	if slices.ContainsFunc(request.Topics, func(topic native.ContextManifestTopic) bool { return !topic.Follows }) {
		return native.ContextCommitAnswer{}, nil, fmt.Errorf("follow manifest unfollows a topic")
	}
	topics, err := s.manifestTexts(ctx, conn, sid, cid, request)
	if err != nil {
		return native.ContextCommitAnswer{}, nil, err
	}
	commit, err := s.changeTopics(ctx, sid, cid, listenerwire.CatchupChangeFollow, request.Change, topics)
	return commit, nil, err
}

func (s *Service) manifestUnfollow(ctx context.Context, sid, cid string, request native.ContextManifest) (native.ContextCommitAnswer, *listenerwire.CatchupRegisterResult, error) {
	for {
		conn, err := s.pinned()
		if err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
		if !h.registered() {
			commit, err := s.unregistered(ctx, conn, h, request.Change, false)
			return commit, nil, err
		}
		landed, err := s.awaitLanding(ctx, conn, h)
		if err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
		if landed.stale {
			continue
		}
		if commit, found, err := s.committedChange(ctx, conn, h, landed, request.Change); found || err != nil {
			return commit, nil, err
		}
		if !h.confirmed() {
			if _, err := s.confirm(ctx, conn, h, landed); err != nil && !errors.Is(err, errHeadMoved) {
				return native.ContextCommitAnswer{}, nil, err
			}
			continue
		}
		digests := make([]string, 0, len(request.Topics))
		for _, topic := range request.Topics {
			digests = append(digests, topic.Digest)
		}
		if err := s.refreshTexts(ctx, conn, sid, cid, digests); err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
		value := *h.value
		value.StatusBefore, value.Collect, value.Retirement = value.Status, nil, nil
		value.Follows = slices.Clone(value.Follows)
		value.Change = listenerwire.CatchupHeadChange{ID: request.Change, Identity: listenerwire.CatchupHeadIdentity{Origin: landed.origin}, Kind: listenerwire.CatchupChangeUnfollow, Topics: make([]listenerwire.CatchupHeadTouch, 0, len(request.Topics))}
		for _, topic := range request.Topics {
			value.Change.Topics = append(value.Change.Topics, listenerwire.CatchupHeadTouch{T: topic.Digest, B: slices.Contains(h.value.Follows, topic.Digest)})
			value.Follows = slices.DeleteFunc(value.Follows, func(digest string) bool { return digest == topic.Digest })
		}
		if commit, done, err := s.commitChange(ctx, conn, h, value, softlimit.Ordinary); done || err != nil {
			return commit, nil, err
		}
	}
}

func validateContextPart(sid string, request native.ContextPartRequest) error {
	for _, item := range request.Items {
		if item.Kind == native.ContextPartTopicText {
			topic, err := listenerwire.DecodeCatchupTopicText(item.Bytes)
			if err != nil {
				return refusedWith(listenerwire.CatchupRefusalBadRequest)
			}
			if refusal := topicRefusal(sid, []string{topic}); refusal != nil {
				return refusal
			}
		} else if item.Kind != native.ContextPartStagedAuthorityPart ||
			len(item.Bytes) == 0 || len(item.Bytes) > listenerwire.CatchupAuthorityPartMaxBytes {
			return refusedWith(listenerwire.CatchupRefusalBadRequest)
		}
	}
	return nil
}

// prepareRegistrationHead stores the creation record in the head key of context cid of session sid
// where the key holds no value, after the session's transfer gate; each turn of its loop is an
// attempt on the pinned connection standing at the turn's start.
func (s *Service) prepareRegistrationHead(ctx context.Context, sid, cid string) error {
	gate, err := s.readProfile(ctx, sid)
	if err != nil {
		return err
	}
	if gate.moved {
		conn, err := s.pinned()
		if err != nil {
			return err
		}
		if _, err := s.admitTransfer(ctx, conn, sid, gate.transferID); err != nil {
			return err
		}
	}
	for {
		conn, err := s.pinned()
		if err != nil {
			return err
		}
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			return err
		}
		if h.value != nil || h.creation != nil {
			return nil
		}
		if err := s.createHead(ctx, conn, h); errors.Is(err, errHeadMoved) {
			continue
		} else {
			return err
		}
	}
}
