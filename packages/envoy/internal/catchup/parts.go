package catchup

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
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
		for {
			h, err := s.readHead(ctx, conn, sid, cid)
			if err != nil {
				return native.ContextPartAnswer{}, err
			}
			if h.registered() {
				break
			}
			if err := s.unregisteredAnswer(ctx, conn, h); !errors.Is(err, errHeadMoved) {
				return native.ContextPartAnswer{}, err
			}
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
	registration := kind == native.ContextChangeRegistration
	follows := registration || kind == native.ContextChangeFollow
	var stored uint64
	for _, item := range request.Items {
		var store func() error
		switch item.Kind {
		case native.ContextPartTopicText:
			topic, err := listenerwire.DecodeCatchupTopicText(item.Bytes)
			if err != nil {
				return native.ContextPartAnswer{}, err
			}
			if refusal := topicRefusal(sid, []string{topic}); refusal != nil {
				return native.ContextPartAnswer{}, refusal
			}
			if follows {
				store = func() error { return s.storeTopic(ctx, conn, sid, cid, topic, 0, false) }
				break
			}
			digest, err := native.TopicDigest(topic)
			if err != nil {
				return native.ContextPartAnswer{}, err
			}
			key, err := native.ContextTopicKey(sid, cid, digest)
			if err != nil {
				return native.ContextPartAnswer{}, err
			}
			store = func() error { return s.ensureKey(ctx, conn, sid, cid, key, item.Bytes, 0) }
		case native.ContextPartStagedAuthorityPart:
			if len(item.Bytes) == 0 || len(item.Bytes) > listenerwire.CatchupAuthorityPartMaxBytes {
				return native.ContextPartAnswer{}, contextRule(native.ContextRefusalAuthorityMismatch)
			}
			key, err := native.ContextStagedKey(sid, cid, request.Change, item.Index)
			if err != nil {
				return native.ContextPartAnswer{}, err
			}
			store = func() error { return s.ensureKey(ctx, conn, sid, cid, key, item.Bytes, 0) }
		default:
			return native.ContextPartAnswer{}, fmt.Errorf("unknown context part kind %q", item.Kind)
		}
		if err := s.ensureChangeKey(ctx, conn, sid, cid, registration, store); err != nil {
			return native.ContextPartAnswer{}, err
		}
		stored++
	}
	return native.ContextPartAnswer{Change: request.Change, Stored: stored}, nil
}

// manifestTexts is the topic of each text request follows, read from the key its part requests
// stored at the leader, each checked against its key's digest: text_missing where a text is not
// held or does not hash to its digest. It stores nothing: the change's step 1 and step 2 store the
// texts again, after the read that decides the change.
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
		topics = append(topics, topic)
	}
	return topics, nil
}

// stagedAuthority is the scope, read_only and projects that request's staged authority parts
// encode, read in order at the leader: authority_missing where a part is not held, and
// authority_mismatch where they do not hash to the context. It stores nothing: the registration's
// step 1 stores the authority parts, whose bytes are the staged parts', since the encoding of an
// authority into its parts is fixed.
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
	return scope, readOnly, projects, nil
}

// manifestRequest is request with the scope and topics of manifest, a registration's, read from what
// its part requests stored (stagedAuthority, manifestTexts).
func (s *Service) manifestRequest(ctx context.Context, conn *bus.Client, sid, cid string, request listenerwire.CatchupRegisterRequest, manifest native.ContextManifest) (listenerwire.CatchupRegisterRequest, error) {
	scope, readOnly, projects, err := s.stagedAuthority(ctx, conn, sid, cid, manifest)
	if err != nil {
		return request, err
	}
	topics, err := s.manifestTexts(ctx, conn, sid, cid, manifest)
	if err != nil {
		return request, err
	}
	request.Scope, request.ReadOnly, request.Projects, request.Topics = scope, readOnly, projects, topics
	return request, nil
}

// contextManifest commits the change request's manifest names, the last request of a change in
// parts. A registration's is register's, which reads its topics and authority once the class lets
// it commit, so a manifest that meets a recovery state copies no staged part and stores no text.
// A follow's and an unfollow's first read decides a context with no registration as unregistered
// does, and answers a change it finds committed; a read fence that a newer head refused reads the
// head again. A follow then reads its texts, and both commit through their step 2 (changeTopics,
// manifestUnfollow).
func (s *Service) contextManifest(ctx context.Context, sid, cid string, verb listenerwire.CatchupVerb, request native.ContextManifest) (native.ContextCommitAnswer, *listenerwire.CatchupRegisterResult, error) {
	kind, err := contextKind(verb)
	if err != nil || request.Kind != kind {
		return native.ContextCommitAnswer{}, nil, fmt.Errorf("context manifest kind %s does not match verb %s", request.Kind, verb)
	}
	switch kind {
	case native.ContextChangeRetirement:
		commit, err := s.retire(ctx, sid, cid, request.Change)
		return commit, nil, err
	case native.ContextChangeRegistration:
		result, err := s.register(ctx, sid, cid, listenerwire.CatchupRegisterRequest{Change: request.Change, Acknowledges: request.Acknowledges}, &request)
		return result.Commit, &result, err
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
		if !h.registered() {
			commit, err := s.unregistered(ctx, conn, h, request.Change, false)
			if errors.Is(err, errHeadMoved) {
				continue
			}
			return commit, nil, err
		}
		landed, err := s.awaitLanding(ctx, conn, h, landingStep2)
		if err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
		if landed.stale {
			continue
		}
		commit, found, err := s.committedChange(ctx, conn, h, request.Change, nil)
		if err = s.fencedUnknown(ctx, conn, h, err); errors.Is(err, errHeadMoved) {
			continue
		}
		if err != nil || found {
			return commit, nil, err
		}
		break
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

// manifestUnfollow commits request's unfollow of the digests it names through its step 2
// (changeStep2), as changeTopics commits an unfollow; each turn of its loop is an attempt on the
// pinned connection standing at the turn's start.
func (s *Service) manifestUnfollow(ctx context.Context, sid, cid string, request native.ContextManifest) (native.ContextCommitAnswer, *listenerwire.CatchupRegisterResult, error) {
	digests := make([]string, 0, len(request.Topics))
	for _, topic := range request.Topics {
		digests = append(digests, topic.Digest)
	}
	for {
		conn, err := s.pinned()
		if err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
		decided, err := s.changeStep2(ctx, conn, sid, cid, request.Change, false)
		if err != nil || decided.answered {
			return decided.commit, nil, err
		}
		if decided.again {
			continue
		}
		h := decided.c.head
		if err := s.answerNoLiveHead(ctx, conn, s.refreshTexts(ctx, conn, sid, cid, digests, h.revision)); errors.Is(err, errHeadMoved) {
			continue
		} else if err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
		value := h.kept()
		value.StatusBefore, value.Collect, value.Retirement = value.Status, nil, nil
		value.Follows = slices.Clone(value.Follows)
		value.Change = listenerwire.CatchupHeadChange{ID: request.Change, Identity: listenerwire.CatchupHeadIdentity{Origin: decided.c.landed.origin}, Kind: listenerwire.CatchupChangeUnfollow, Topics: make([]listenerwire.CatchupHeadTouch, 0, len(request.Topics))}
		for _, topic := range request.Topics {
			value.Change.Topics = append(value.Change.Topics, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: topic.Digest}, B: slices.Contains(h.value.Follows, topic.Digest)})
			value.Follows = slices.DeleteFunc(value.Follows, func(digest string) bool { return digest == topic.Digest })
		}
		if commit, done, err := s.commitChange(ctx, conn, h, value, writeOrdinary, &decided.c.class.Pair); done || err != nil {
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
// where the key holds neither a value nor a creation record, after the session's transfer gate, for
// a part request of a registration, which stores what it carries under that record and does not
// classify; each turn of its loop is an attempt on the pinned connection standing at the turn's
// start.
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
		slots, _, err := s.readSlots(ctx, conn, sid)
		if err != nil {
			return err
		}
		if _, err := s.admitTransfer(ctx, conn, sid, gate, slots); err != nil {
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
		if _, err := s.createHead(ctx, conn, h); !errors.Is(err, errHeadMoved) {
			return err
		}
	}
}
