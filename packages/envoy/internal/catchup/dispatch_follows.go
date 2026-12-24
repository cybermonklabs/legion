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

// followsAdmission is what admits a followers read's page requests on a replica (admitFollows):
// the topics with a read in flight, keyed by each topic's new form, and the token bucket of
// ENVOY_CATCHUP_FOLLOWS_RATE, whose takes now stamps; now is time.Now but in a test that holds it.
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

// admitFollows decides, before any read, whether the replica serves request, a followers read's
// page request. A request whose forms are not the forms of one topic (contracts.TopicOfForms) is
// refused bad_request; one of a topic whose read is in flight on this replica, which its old and
// new forms share, or past the token bucket's rate is refused unavailable and counted under
// in_flight or rate. An admitted request holds its topic until release, which its handler calls
// once the request's answer is published or its publish has failed.
func (s *Service) admitFollows(request listenerwire.CatchupDispatchFollowsRequest) (release func(), refusal *listenerwire.CatchupRefusal) {
	topic, ok := contracts.TopicOfForms(request.Forms)
	if !ok {
		s.logger.Warn("catch-up refuses Dispatch's followers read of forms of more than one topic", "request_id", request.RequestID, "forms", request.Forms)
		return nil, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest}
	}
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

// serveDispatchFollows answers a followers read's page request that admitFollows admitted: one
// page of the topic's followers (dispatchFollowers), or unavailable where a read it needs fails.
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

type followsCandidate struct {
	sid, cid string
	topics   map[string]string
}

func (s *Service) dispatchFollowers(ctx context.Context, conn *bus.Client, request listenerwire.CatchupDispatchFollowsRequest) (*listenerwire.CatchupDispatchFollowsPage, error) {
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
		for subject := range listing.Subjects {
			msg, read, err := s.readKey(ctx, conn, contextRecordsStream, subject, ReadMissEnumeration)
			if err != nil {
				return nil, err
			}
			if read != keyFound {
				continue
			}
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
			ckey, _ := native.ContextCkey(sid, cid)
			candidate := candidates[ckey]
			if candidate == nil {
				candidate = &followsCandidate{sid: sid, cid: cid, topics: map[string]string{}}
				candidates[ckey] = candidate
			}
			digest, _ := native.TopicDigest(matched)
			candidate.topics[digest] = matched
		}
	}
	sessions := map[string]map[string]bool{}
	for _, candidate := range candidates {
		h, follows, err := s.followingHead(ctx, conn, candidate.sid, candidate.cid)
		if err != nil {
			return nil, err
		}
		if !follows {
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
		if sid <= request.Cursor {
			continue
		}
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

// followingHead is the newest head of context cid of session sid, read at the leader, and whether
// its registration counts: a head that no landing proof covers counts while a current-epoch record
// proves it in flight, and else the read answers unavailable once its tail-check sync is sent; a
// landed head counts when R7's rows classify it registered, after the witness or confirmation its
// class asks lands (settleHead), and a head moved under that write is read and classified again.
func (s *Service) followingHead(ctx context.Context, conn *bus.Client, sid, cid string) (head, bool, error) {
	for {
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			return head{}, false, err
		}
		if h.value == nil {
			return h, false, nil
		}
		epoch, err := s.currentHeadEpoch(ctx, conn)
		if err != nil {
			return head{}, false, err
		}
		_, subject, _ := headSubjects(sid, cid)
		landed, _, err := s.headLanded(ctx, conn, h, subject, epoch)
		if err != nil {
			return head{}, false, err
		}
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
		c, stale, err := s.classifyHead(ctx, conn, h, s.now(), "")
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
		witnessed, err := s.settleHead(ctx, conn, c)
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
