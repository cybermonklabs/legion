package catchup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// FollowsRefusalsSeries counts the followers reads' page requests a replica refused unavailable,
// by reason: rate, in_flight or bad_value.
const FollowsRefusalsSeries = "envoy_catchup_follows_refusals_total"

type followsAdmission struct {
	mu       sync.Mutex
	now      func() time.Time
	limiter  *ratelimit.Keyed
	active   map[string]bool
	refusals *metrics.Counter
}

func (s *Service) initFollows() {
	s.follows.now = time.Now
	s.follows.limiter = ratelimit.NewKeyed(ratelimit.PerSecond(s.settings.FollowsRate, s.settings.FollowsRate))
	s.follows.active = map[string]bool{}
	s.follows.refusals = s.registry.NewCounter(FollowsRefusalsSeries, "Followers page requests refused unavailable, by reason: rate, in_flight or bad_value.")
	for _, reason := range []string{"rate", "in_flight", "bad_value"} {
		s.follows.refusals.Declare([2]string{"reason", reason})
	}
}

func (s *Service) admitFollows(request listenerwire.CatchupDispatchFollowsRequest) (release func(), refusal *listenerwire.CatchupRefusal) {
	topic, _ := contracts.TopicOfForms(request.Forms)
	f := &s.follows
	f.mu.Lock()
	defer f.mu.Unlock()
	reason := ""
	if f.active[topic] {
		reason = "in_flight"
	} else if _, taken := f.limiter.TakeAt("", f.now()); !taken {
		reason = "rate"
	}
	if reason != "" {
		f.refusals.Inc([2]string{"reason", reason})
		return nil, unavailableRefusal()
	}
	f.active[topic] = true
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.active, topic)
	}, nil
}

func (s *Service) serveDispatchFollows(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupDispatchFollowsRequest) (listenerwire.CatchupDispatchFollowsAnswer, bool) {
	answer := listenerwire.CatchupDispatchFollowsAnswer{RequestID: request.RequestID}
	ctx, cancel := context.WithTimeout(ctx, s.operationWait())
	defer cancel()
	conn, err := s.pinned()
	if err == nil {
		answer.Result, err = s.dispatchFollowers(ctx, conn, request)
	}
	if err != nil {
		s.logger.Warn("catch-up answers Dispatch's followers read unavailable", "subject", req.Subject(), "request_id", request.RequestID, "error", err)
		answer.Result, answer.Refusal = nil, unavailableRefusal()
	}
	return answer, true
}

const followsReadsInFlight = 32

type followsCandidate struct {
	sid, cid string
	topics   map[string]string
}

func (s *Service) dispatchFollowers(ctx context.Context, conn *bus.Client, request listenerwire.CatchupDispatchFollowsRequest) (*listenerwire.CatchupDispatchFollowsPage, error) {
	readAll := func(count int, read func(context.Context, int) error) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var (
			wg     sync.WaitGroup
			once   sync.Once
			failed error
		)
		slots := make(chan struct{}, followsReadsInFlight)
	start:
		for i := range count {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				break start
			}
			if ctx.Err() != nil {
				<-slots
				break
			}
			wg.Go(func() {
				defer func() { <-slots }()
				if err := read(ctx, i); err != nil {
					once.Do(func() {
						failed = err
						cancel()
					})
				}
			})
		}
		wg.Wait()
		if failed != nil {
			return failed
		}
		return ctx.Err()
	}
	filters := map[string]string{}
	for _, form := range request.Forms {
		for at := strings.IndexByte(form, '.'); at >= 0; {
			topic := form[:at] + ".>"
			digest, err := native.TopicDigest(topic)
			if err != nil {
				return nil, err
			}
			filters[keyPrefix()+listenerwire.CatchupFollowerIndexKeyToken+"."+digest+".*"] = topic
			next := strings.IndexByte(form[at+1:], '.')
			if next < 0 {
				break
			}
			at += next + 1
		}
		topic := form + ".>"
		digest, err := native.TopicDigest(topic)
		if err != nil {
			return nil, err
		}
		filters[keyPrefix()+listenerwire.CatchupFollowerIndexKeyToken+"."+digest+".*"] = topic
	}
	filters[keyPrefix()+listenerwire.CatchupPatternIndexKeyToken+".>"] = ""
	candidates := map[string]*followsCandidate{}
	var ordered []*followsCandidate
	indexed := false
	for filter, topic := range filters {
		list := func() (bus.StreamStatus, error) { return conn.StreamStatus(ctx, contextRecordsStream, filter) }
		var listing bus.StreamStatus
		var err error
		if hook := s.hooks.followsListing; hook != nil {
			listing, err = hook(ctx, filter, list)
		} else {
			listing, err = list()
		}
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", filter, err)
		}
		subjects := make([]string, 0, len(listing.Subjects))
		for subject := range listing.Subjects {
			subjects = append(subjects, subject)
		}
		reads := make([]keyHeld, len(subjects))
		if err := readAll(len(subjects), func(ctx context.Context, i int) error {
			msg, read, err := s.readKey(ctx, conn, contextRecordsStream, subjects[i], ReadMissEnumeration)
			reads[i] = keyHeld{msg: msg, held: read == keyFound}
			return err
		}); err != nil {
			return nil, err
		}
		for i, subject := range subjects {
			if !reads[i].held {
				continue
			}
			msg := reads[i].msg
			key := strings.TrimPrefix(subject, keyPrefix())
			var sid, cid, matched string
			if topic == "" {
				sid, cid, matched, err = listenerwire.DecodeCatchupPatternIndex(key, msg.Data)
			} else {
				sid, cid, err = listenerwire.DecodeCatchupFollowerIndex(key, msg.Data)
				matched = topic
			}
			if err != nil {
				s.follows.refusals.Inc([2]string{"reason", "bad_value"})
				return nil, fmt.Errorf("decode follower index %s: %w", subject, err)
			}
			matches := false
			for _, form := range request.Forms {
				if routing.Match(matched, form+".marker") {
					matches = true
					break
				}
			}
			if !matches {
				continue
			}
			indexed = true
			if sid <= request.Cursor {
				continue
			}
			ckey, _ := native.ContextCkey(sid, cid)
			candidate := candidates[ckey]
			if candidate == nil {
				candidate = &followsCandidate{sid: sid, cid: cid, topics: map[string]string{}}
				candidates[ckey] = candidate
				ordered = append(ordered, candidate)
			}
			digest, _ := native.TopicDigest(matched)
			candidate.topics[digest] = matched
		}
	}
	var opening evidenceOpening
	if indexed {
		opening.read(ctx, conn)
		if opening.failure != nil {
			return nil, opening.failure
		}
		if opening.historyErr != nil {
			return nil, opening.historyErr
		}
		if opening.epochErr != nil {
			return nil, opening.epochErr
		}
		opening.selected = resolutionHistory(opening.history)
	}
	heads := make([]head, len(ordered))
	if err := readAll(len(ordered), func(ctx context.Context, i int) error {
		candidate := ordered[i]
		h, follows, err := s.followingHead(ctx, conn, candidate.sid, candidate.cid, opening)
		if err != nil {
			return err
		}
		if follows {
			heads[i] = h
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if indexed {
		notifications, err := conn.StreamStatus(ctx, bus.Stream, "")
		if err != nil {
			return nil, err
		}
		bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
		if err != nil {
			return nil, err
		}
		epoch, err := headEpochOf(bucket, notifications)
		if err != nil {
			return nil, err
		}
		if bucket.ID != opening.bucket.ID || notifications.ID != opening.notifications.ID || !opening.epoch.same(epoch) {
			return nil, errEpochChanged
		}
	}
	sessions := map[string]map[string]bool{}
	for i, candidate := range ordered {
		h := heads[i]
		if h.value == nil {
			continue
		}
		for digest, topic := range candidate.topics {
			if !slices.Contains(h.value.Follows, digest) {
				continue
			}
			if sessions[h.sid] == nil {
				sessions[h.sid] = map[string]bool{}
			}
			sessions[h.sid][topic] = true
		}
	}
	entries := make([]listenerwire.CatchupDispatchFollower, 0, len(sessions))
	own := func(topic string) bool {
		for _, form := range request.Forms {
			if topic == form+".>" {
				return true
			}
		}
		return false
	}
	for sid, topics := range sessions {
		entry := listenerwire.CatchupDispatchFollower{SessionID: sid, Topics: make([]string, 0, len(topics))}
		for topic := range topics {
			entry.Topics = append(entry.Topics, topic)
			entry.Removable = entry.Removable || own(topic)
		}
		slices.SortFunc(entry.Topics, func(a, b string) int {
			if own(a) != own(b) {
				if own(a) {
					return -1
				}
				return 1
			}
			return strings.Compare(a, b)
		})
		if len(entry.Topics) > listenerwire.CatchupDispatchFollowsTopicsMax {
			entry.More = uint64(len(entry.Topics) - listenerwire.CatchupDispatchFollowsTopicsMax)
			entry.Topics = entry.Topics[:listenerwire.CatchupDispatchFollowsTopicsMax]
		}
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b listenerwire.CatchupDispatchFollower) int { return strings.Compare(a.SessionID, b.SessionID) })
	return followsPage(request.RequestID, entries)
}

func (s *Service) followingHead(ctx context.Context, conn *bus.Client, sid, cid string, pageOpening evidenceOpening) (head, bool, error) {
	for {
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			return head{}, false, err
		}
		if h.value == nil {
			return h, false, nil
		}
		h.decodedValue = h.value
		opening, landed, err := s.followingOpening(ctx, conn, h, pageOpening)
		if err != nil {
			return head{}, false, err
		}
		epoch := opening.epoch
		if !landed {
			through, anchor, err := s.sourcedRevision(ctx, conn, epoch)
			if err != nil {
				return head{}, false, err
			}
			if anchor.seq != 0 {
				if through >= h.revision {
					continue
				}
				return h, h.registered(), nil
			}
			_, err = s.landedByReads(ctx, conn, h, epoch, landingFollows)
			if err == nil {
				err = errLandingUnproved
			}
			return head{}, false, err
		}
		c, stale, err := s.classifyHeadWithOpening(ctx, conn, h, s.now(), "", &opening)
		if err != nil {
			return head{}, false, err
		}
		if stale {
			continue
		}
		if c.class.Kind == ClassUnavailable {
			return head{}, false, fmt.Errorf("classify follower %s.%s: %s: %w", sid, cid, c.class.Resolution.Cause, c.failure)
		}
		if c.class.Kind != ClassRegistered {
			return h, false, nil
		}
		if !c.class.Confirms() {
			return h, true, nil
		}
		witnessed, err := s.settleClassified(ctx, conn, c)
		if errors.Is(err, errHeadMoved) {
			continue
		}
		if err != nil {
			return head{}, false, err
		}
		if _, err = s.landedByReads(ctx, conn, witnessed, epoch, landingFollows); err != nil {
			return head{}, false, err
		}
		return witnessed, true, nil
	}
}

func (s *Service) followingOpening(ctx context.Context, conn *bus.Client, h head, page evidenceOpening) (evidenceOpening, bool, error) {
	_, subject, _ := headSubjects(h.sid, h.cid)
	if h.registered() {
		included := func(pair native.ContextRetirementPair) bool {
			mapped, reached := contextstate.MapPair(page.history, page.selected, pair.Stream, pair.Seq)
			return reached && mapped == pair.Seq
		}
		reg := h.value.Registration
		if reg.Witness != nil && included(reg.Witness.ContextRetirementPair) || reg.ContextRetirementPair != nil && included(*reg.ContextRetirementPair) {
			landed, proof, err := s.headLanded(ctx, conn, h, subject, page.epoch)
			if err != nil {
				return evidenceOpening{}, false, err
			}
			if landed {
				page.landed, page.pageScoped = &proof, true
				return page, true, nil
			}
		}
	}
	var opening evidenceOpening
	opening.read(ctx, conn)
	if opening.failure != nil {
		return evidenceOpening{}, false, opening.failure
	}
	if opening.epochErr != nil {
		return evidenceOpening{}, false, opening.epochErr
	}
	landed, proof, err := s.headLanded(ctx, conn, h, subject, opening.epoch)
	if err != nil {
		return evidenceOpening{}, false, err
	}
	opening.landed = &proof
	return opening, landed, nil
}

func followsPage(requestID string, entries []listenerwire.CatchupDispatchFollower) (*listenerwire.CatchupDispatchFollowsPage, error) {
	size := len(`{"request_id":"","result":{"followers":[]}}`) + len(requestID)
	var scratch []byte
	quoted := func(text string) int {
		scratch = native.AppendJSONString(scratch[:0], text)
		return len(scratch)
	}
	count := 0
	for n, entry := range entries {
		size += len(`{"sid":,"removable":,"topics":[],"more":}`) + quoted(entry.SessionID)
		if entry.Removable {
			size += len("true")
		} else {
			size += len("false")
		}
		for i, topic := range entry.Topics {
			size += quoted(topic)
			if i > 0 {
				size++
			}
		}
		digits := [20]byte{}
		size += len(strconv.AppendUint(digits[:0], entry.More, 10))
		if n > 0 {
			size++
		}
		if size > listenerwire.CatchupDispatchFollowsAnswerMaxBytes {
			break
		}
		withCursor := size
		if n+1 < len(entries) {
			withCursor += len(`,"cursor":`) + quoted(entry.SessionID)
		}
		if withCursor <= listenerwire.CatchupDispatchFollowsAnswerMaxBytes {
			count = n + 1
		}
	}
	if len(entries) != 0 && count == 0 {
		return nil, fmt.Errorf("one follower exceeds the page byte bound")
	}
	page := &listenerwire.CatchupDispatchFollowsPage{Followers: entries[:count]}
	if count < len(entries) {
		page.Cursor = entries[count-1].SessionID
	}
	return page, nil
}
