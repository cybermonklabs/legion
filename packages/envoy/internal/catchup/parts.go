package catchup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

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
	if word == native.ContextRefusalUnavailable {
		retry = *unavailableFor(err).RetryAfterMs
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
	ctx, budgetRequest, ownsBudget := s.beginContextBudgetRequest(ctx, sid, cid)
	if ownsBudget {
		defer func() { budgetRequest.finish(time.Now()) }()
	}
	if err := s.checkContextHold(ctx, sid, cid); err != nil {
		return native.ContextPartAnswer{}, err
	}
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
	items := onceEachTopic(request.Items)
	units, err := contextPartUnits(sid, cid, native.ContextPartRequest{Change: request.Change, Items: items}, follows)
	if err != nil {
		return native.ContextPartAnswer{}, err
	}
	if err := s.chargeContextStores(ctx, conn, sid, cid, units); err != nil {
		return native.ContextPartAnswer{}, err
	}
	var decided []topicDecision
	if follows && !budgetRefused(ctx) {
		var texts [][]topicKey
		for n, item := range items {
			if item.Kind == native.ContextPartTopicText {
				texts = append(texts, units[n].keys)
			}
		}
		if decided, err = s.topicBatches(ctx, conn, texts, false); err != nil {
			return native.ContextPartAnswer{}, err
		}
	}
	var headRevision uint64
	for n, item := range items {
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
				var first *topicDecision
				if decided != nil {
					first, decided = &decided[0], decided[1:]
				}
				store = func() error {
					err := s.storePartTopic(ctx, conn, sid, cid, topic, units[n].keys, &headRevision, first)
					first = nil
					return err
				}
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
			if len(item.Bytes) > listenerwire.CatchupAuthorityPartMaxBytes {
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
	}
	return native.ContextPartAnswer{Change: request.Change, Stored: uint64(len(request.Items))}, nil
}

// onceEachTopic is items with each topic text after the first item that names its topic left out,
// so a part that names a topic twice stores and pays for it once.
func onceEachTopic(items []native.ContextPartItem) []native.ContextPartItem {
	seen := make(map[string]bool)
	return slices.DeleteFunc(slices.Clone(items), func(item native.ContextPartItem) bool {
		if item.Kind != native.ContextPartTopicText {
			return false
		}
		topic, err := listenerwire.DecodeCatchupTopicText(item.Bytes)
		if err != nil {
			return false
		}
		repeated := seen[topic]
		seen[topic] = true
		return repeated
	})
}

// storePartTopic is a part request's store of the text of topic of context cid of session sid with
// its index keys, keys (storeTopic), under *headRevision, the head the request's last store of a
// text read, so that one read of the head serves each text of the request. Where that is 0 it
// reads the head (fencedHead) and stores under the head it finds. A store under a head an earlier
// store read that finds the head moved reads it once and stores again, as a store that read the
// head itself would have; one under the head it read itself answers errHeadMoved. first is what
// the request's reads of the keys decided for the first send (topicBatches), nil for none.
func (s *Service) storePartTopic(ctx context.Context, conn *bus.Client, sid, cid, topic string, keys []topicKey, headRevision *uint64, first *topicDecision) error {
	for {
		read := *headRevision == 0
		if read {
			revision, err := s.fencedHead(ctx, conn, sid, cid, "the text of "+topic, 0)
			if err != nil {
				return err
			}
			*headRevision = revision
		}
		err := s.storeTopic(ctx, conn, sid, cid, topic, keys, *headRevision, false, first)
		if err == nil {
			return nil
		}
		*headRevision, first = 0, nil
		if read || !errors.Is(err, errHeadMoved) {
			return err
		}
	}
}

// manifestTexts is the topic of each text request follows, read together from the keys its part
// requests stored at the leader (readContextKeys), each checked against its key's digest:
// text_missing where a text is not held or does not hash to its digest. It stores nothing: a
// follow's step 1 and step 2 store the texts again, after the read that decides the change, and a
// registration's step 2, whose step 1 rests on this read (register).
func (s *Service) manifestTexts(ctx context.Context, conn *bus.Client, sid, cid string, request native.ContextManifest) ([]string, error) {
	var digests, subjects []string
	for _, touched := range request.Topics {
		if !touched.Follows {
			continue
		}
		key, err := native.ContextTopicKey(sid, cid, touched.Digest)
		if err != nil {
			return nil, err
		}
		digests, subjects = append(digests, touched.Digest), append(subjects, "$KV."+native.ContextRecordsBucket+"."+key)
	}
	texts, err := s.readContextKeys(ctx, conn, subjects)
	if err != nil {
		return nil, err
	}
	var topics []string
	for n, text := range texts {
		if !text.held {
			return nil, contextRule(native.ContextRefusalTextMissing)
		}
		topic, err := listenerwire.DecodeCatchupTopicText(text.msg.Data)
		if err != nil {
			return nil, contextRule(native.ContextRefusalTextMissing)
		}
		if digest, err := native.TopicDigest(topic); err != nil || digest != digests[n] {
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
// encode, read in order at the leader, keyReadsInFlight at a time (readContextKeys):
// authority_missing where a part is not held, and authority_mismatch where they do not hash to the
// context. It stores nothing: the registration's step 1 stores the authority parts, whose bytes are
// the staged parts', since the encoding of an authority into its parts is fixed.
func (s *Service) stagedAuthority(ctx context.Context, conn *bus.Client, sid, cid string, request native.ContextManifest) (native.ContextAuthority, error) {
	var parts [][]byte
	// Read until the first absent part rather than allocating the untrusted manifest count.
	for from := uint64(0); from < request.Parts; from += keyReadsInFlight {
		subjects := make([]string, 0, min(request.Parts-from, keyReadsInFlight))
		for n := from; n < request.Parts && n < from+keyReadsInFlight; n++ {
			key, err := native.ContextStagedKeySubject(sid, cid, request.Change, n)
			if err != nil {
				return native.ContextAuthority{}, err
			}
			subjects = append(subjects, key)
		}
		read, err := s.readContextKeys(ctx, conn, subjects)
		if err != nil {
			return native.ContextAuthority{}, err
		}
		for _, part := range read {
			if !part.held {
				return native.ContextAuthority{}, contextRule(native.ContextRefusalAuthorityMissing)
			}
			parts = append(parts, part.msg.Data)
		}
	}
	authority, err := listenerwire.DecodeCatchupAuthorityParts(sid, cid, parts)
	if err != nil {
		return native.ContextAuthority{}, contextRule(native.ContextRefusalAuthorityMismatch)
	}
	return authority, nil
}

// manifestRequest is request with the authority and topics of manifest, a registration's, read from
// what its part requests stored (stagedAuthority, manifestTexts).
func (s *Service) manifestRequest(ctx context.Context, conn *bus.Client, sid, cid string, request listenerwire.CatchupRegisterRequest, manifest native.ContextManifest) (listenerwire.CatchupRegisterRequest, error) {
	authority, err := s.stagedAuthority(ctx, conn, sid, cid, manifest)
	if err != nil {
		return request, err
	}
	topics, err := s.manifestTexts(ctx, conn, sid, cid, manifest)
	if err != nil {
		return request, err
	}
	if err := request.SetAuthority(authority); err != nil {
		return request, err
	}
	request.Topics = topics
	return request, nil
}

// contextManifest commits the change request's manifest names, the last request of a change in
// parts. A registration's is register's, which reads its topics and authority once the class lets
// it go on, so a manifest that meets a recovery state copies no staged part and stores no text.
// A follow's and an unfollow's first read decides a context with no registration as unregistered
// does, and answers a change it finds committed; a read fence that a newer head refused reads the
// head again. A follow then reads its texts, and both commit through their step 2 (changeTopics,
// manifestUnfollow).
func (s *Service) contextManifest(ctx context.Context, sid, cid string, verb listenerwire.CatchupVerb, request native.ContextManifest) (native.ContextCommitAnswer, *listenerwire.CatchupRegisterResult, error) {
	kind, err := contextKind(verb)
	if err != nil || request.Kind != kind {
		return native.ContextCommitAnswer{}, nil, fmt.Errorf("context manifest kind %s does not match verb %s", request.Kind, verb)
	}
	if kind != native.ContextChangeRetirement {
		var ownsBudget bool
		var budgetRequest *contextBudgetRequest
		ctx, budgetRequest, ownsBudget = s.beginContextBudgetRequest(ctx, sid, cid)
		if ownsBudget {
			defer func() { budgetRequest.finish(time.Now()) }()
		}
		if err := s.checkContextHold(ctx, sid, cid); err != nil {
			return native.ContextCommitAnswer{}, nil, err
		}
	}
	switch kind {
	case native.ContextChangeRetirement:
		commit, err := s.retire(ctx, sid, cid, request.Change)
		return commit, nil, err
	case native.ContextChangeRegistration:
		result, err := s.register(ctx, sid, cid, listenerwire.CatchupRegisterRequest{Change: request.Change, ExpectsChange: request.ExpectsChange, Acknowledges: request.Acknowledges}, &request)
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
	commit, err := s.changeTopics(ctx, sid, cid, listenerwire.CatchupChangeFollow, request.Change, topics, false)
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
			len(item.Bytes) > listenerwire.CatchupAuthorityPartMaxBytes {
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
	s.sightMove(sid, gate)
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
