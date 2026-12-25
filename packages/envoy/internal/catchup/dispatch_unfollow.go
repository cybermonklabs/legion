package catchup

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var errFoundOtherChange = errors.New("a context holds the derived change id under another change")
var errNoRemoval = errors.New("the context no longer follows any named topic")
var errMovingBack = errors.New("the session's verified current profile is legacy under its activated transfer key")

type dispatchContext struct {
	h       head
	derived string
	found   bool
	conn    *bus.Client
}

func (s *Service) serveDispatchUnfollow(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupDispatchUnfollowRequest) (listenerwire.CatchupDispatchUnfollowAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupDispatchUnfollowAnswer, bool) {
		return listenerwire.CatchupDispatchUnfollowAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	identity := strings.TrimPrefix(req.Subject(), strings.TrimSuffix(listenerwire.CatchupDispatchUnfollowPattern, "*"))
	unavailable := func(cause string, err error) (listenerwire.CatchupDispatchUnfollowAnswer, bool) {
		s.logger.Warn("catch-up answers Dispatch's removal unavailable: "+cause, "identity", identity, "session", request.SessionID, "change", request.Change, "error", err)
		return refuse(s.unavailableAnswer(err))
	}
	if !native.ValidNativeSessionID(request.SessionID) {
		s.logger.Warn("catch-up refuses Dispatch's removal of a session that is not native", "identity", identity, "session", request.SessionID, "change", request.Change)
		return refuse(&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalNotNative})
	}
	named, err := namedForms(request.Topics)
	if err != nil {
		return unavailable("it could not take the digests of the named topics", err)
	}
	texts := make([]string, 0, len(named))
	for _, text := range named {
		texts = append(texts, text)
	}
	slices.Sort(texts)
	digests := make([]string, 0, len(named))
	for digest := range named {
		digests = append(digests, digest)
	}
	slices.Sort(digests)
	logRemoval := func(c dispatchContext, seq uint64) {
		s.logger.Info("catch-up committed Dispatch's removal of a session's follow", "identity", identity, "asker_kind", request.Asker.Kind, "asker", request.Asker.ID,
			"session", request.SessionID, "context", c.h.cid, "change", request.Change, "derived_change", c.derived, "topic_digests", digests, "seq", seq)
	}
	ctx, cancel := context.WithTimeout(ctx, s.operationWait())
	defer cancel()
	for {
		conn, err := s.pinned()
		if err != nil {
			return unavailable("it could not open the session's context records", err)
		}
		if cause, err := s.dispatchUnfollowFence(ctx, conn, request.SessionID); err != nil {
			return unavailable(cause, err)
		}
		_, revision, body, err := s.readSlotRecord(ctx, conn, request.SessionID)
		if err != nil {
			return unavailable("it could not read the session's slot record", err)
		}
		contexts, err := s.dispatchContexts(ctx, conn, request, named, revision)
		if errors.Is(err, errFoundOtherChange) {
			s.logger.Warn("catch-up refuses Dispatch's removal: a context holds its derived change id under another change", "identity", identity, "session", request.SessionID, "change", request.Change, "error", err)
			return refuse(badRequest())
		}
		if err != nil {
			return unavailable("it could not read the session's contexts", err)
		}
		result := listenerwire.CatchupDispatchUnfollowResult{Change: request.Change}
		var seq uint64
		for _, c := range contexts {
			for {
				var committed uint64
				var counted bool
				switch {
				case c.found:
					committed, counted, err = s.foundUnfollow(ctx, conn, c)
					if err == nil && counted && committed != 0 {
						logRemoval(c, committed)
					}
					if err == nil {
						err = s.readFence(ctx, conn, c.h, readFenceDispatchRemoval)
					}
				case c.h.registered() && followsNamedForm(c.h, named):
					committed, counted, err = s.dispatchCommit(ctx, c, texts)
					if err == nil && counted {
						logRemoval(c, committed)
						err = s.committedRemoval(ctx, conn, c, request.Change, named)
					}
				default:
					err = s.readFence(ctx, conn, c.h, readFenceDispatchRemoval)
				}
				if errors.Is(err, errHeadMoved) {
					h, readErr := s.readHead(ctx, conn, c.h.sid, c.h.cid)
					if readErr == nil {
						c, readErr = s.dispatchContext(ctx, conn, h, request.Change, named)
					}
					if readErr != nil {
						err = readErr
					} else {
						continue
					}
				}
				if errors.Is(err, errFoundOtherChange) {
					s.logger.Warn("catch-up refuses Dispatch's removal: a context holds its derived change id under another change", "identity", identity, "session", request.SessionID, "change", request.Change, "error", err)
					return refuse(badRequest())
				}
				if err != nil {
					return unavailable("a context's unfollow did not end", err)
				}
				if counted {
					result.Contexts++
					seq = max(seq, committed)
				}
				break
			}
		}
		if err := s.validateSlot(ctx, conn, request.SessionID, revision, body); errors.Is(err, errHeadMoved) {
			continue
		} else if err != nil {
			return unavailable("it could not validate the session's slot record", err)
		}
		if seq != 0 {
			result.Seq = &seq
		}
		return listenerwire.CatchupDispatchUnfollowAnswer{RequestID: request.RequestID, Result: &result}, true
	}
}

func (s *Service) dispatchUnfollowFence(ctx context.Context, conn *bus.Client, sid string) (string, error) {
	key, held, err := s.transferKey(ctx, conn, sid)
	if err != nil {
		return "it could not read the session's transfer key", err
	}
	if !held || key.State != native.TransferActivated {
		return "", nil
	}
	reading, err := s.verifiedReading(ctx, sid)
	if err != nil {
		return "the session's transfer key is activated and its verified transition history could not be read", err
	}
	if reading.Profile().Name == ProfileLegacy {
		return "the session's transfer key is activated and it is moving back", errMovingBack
	}
	return "", nil
}

func (s *Service) pinnedAs(conn *bus.Client) func() (*bus.Client, error) {
	return func() (*bus.Client, error) {
		standing, err := s.pinned()
		if err != nil {
			return nil, err
		}
		if standing != conn {
			return nil, refusedWith(listenerwire.CatchupRefusalUnavailable)
		}
		return conn, nil
	}
}

func namedForms(topics []string) (map[string]string, error) {
	named := map[string]string{}
	for _, topic := range topics {
		for _, form := range contracts.TopicForms(topic) {
			digest, err := native.TopicDigest(form)
			if err != nil {
				return nil, err
			}
			named[digest] = form
		}
	}
	return named, nil
}

func followsNamedForm(h head, named map[string]string) bool {
	return h.value != nil && slices.ContainsFunc(h.value.Follows, func(digest string) bool {
		_, ok := named[digest]
		return ok
	})
}

func (s *Service) dispatchContexts(ctx context.Context, conn *bus.Client, request listenerwire.CatchupDispatchUnfollowRequest, named map[string]string, anchor uint64) ([]dispatchContext, error) {
	heads, err := s.sessionContexts(ctx, conn, request.SessionID, anchor)
	if err != nil {
		return nil, err
	}
	contexts := make([]dispatchContext, 0, len(heads))
	for _, h := range heads {
		c, err := s.dispatchContext(ctx, conn, h, request.Change, named)
		if err != nil {
			return nil, err
		}
		contexts = append(contexts, c)
	}
	return contexts, nil
}

func (s *Service) dispatchContext(ctx context.Context, conn *bus.Client, h head, changeID string, named map[string]string) (dispatchContext, error) {
	derived, err := listenerwire.CatchupDispatchUnfollowChangeID(changeID, h.cid)
	if err != nil {
		return dispatchContext{}, err
	}
	if h.registered() && h.change() != derived {
		if h.anchor, err = s.placedHead(ctx, conn, h); err != nil {
			return dispatchContext{}, err
		}
	}
	change, found, err := s.heldChange(ctx, conn, h, derived)
	if err != nil {
		return dispatchContext{}, err
	}
	if found && !removalOf(change, named) {
		return dispatchContext{}, errFoundOtherChange
	}
	return dispatchContext{h: h, derived: derived, found: found, conn: conn}, nil
}

func (s *Service) placedHead(ctx context.Context, conn *bus.Client, h head) (landingAnchor, error) {
	subject, err := native.ContextSubject(h.sid, h.cid)
	if err != nil {
		return landingAnchor{}, err
	}
	wait, cancel := context.WithTimeout(ctx, s.settings.LandingWait)
	defer cancel()
	for {
		s.hooks.landingReads(wait, subject, h.revision)
		epoch, err := s.currentHeadEpoch(wait, conn)
		if err != nil {
			return landingAnchor{}, s.landingEnded(ctx, wait, err)
		}
		revision, anchor, err := epoch.lastSourced(wait, conn)
		if err != nil {
			return landingAnchor{}, s.landingEnded(ctx, wait, err)
		}
		if anchor.seq != 0 && revision >= h.revision {
			return anchor, nil
		}
		if epoch.restored && h.revision <= epoch.restoredThrough {
			status, err := conn.StreamStatus(wait, bus.Stream, "")
			if err != nil {
				return landingAnchor{}, s.landingEnded(ctx, wait, err)
			}
			if status.ID == epoch.notifications && status.LastSequence != 0 {
				return landingAnchor{identity: status.ID, seq: status.LastSequence}, nil
			}
		}
		select {
		case <-time.After(landingPoll):
		case <-wait.Done():
			return landingAnchor{}, s.landingEnded(ctx, wait, wait.Err())
		}
	}
}

func (s *Service) heldChange(ctx context.Context, conn *bus.Client, h head, derived string) (listenerwire.CatchupHeadChange, bool, error) {
	if h.change() == derived {
		return h.value.Change, true, nil
	}
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return listenerwire.CatchupHeadChange{}, false, err
	}
	record, found, err := s.firstRecordOf(ctx, conn, h, subject, derived, 1)
	if err != nil || !found {
		return listenerwire.CatchupHeadChange{}, false, err
	}
	return record.value.Change, true, nil
}

func removalOf(change listenerwire.CatchupHeadChange, named map[string]string) bool {
	return change.Kind == listenerwire.CatchupChangeUnfollow && !slices.ContainsFunc(change.Topics, func(touch listenerwire.CatchupHeadTouch) bool {
		_, ok := named[touch.Digest]
		return !ok || touch.Follows
	})
}

func (s *Service) foundUnfollow(ctx context.Context, conn *bus.Client, c dispatchContext) (uint64, bool, error) {
	if c.h.registered() {
		classified, stale, err := s.classifyHead(ctx, conn, c.h, s.now(), landingStep2)
		if err != nil {
			return 0, false, err
		}
		if stale {
			return 0, false, errHeadMoved
		}
		c.h = classified.head
		if classified.class.Kind == ClassUnavailable {
			return 0, false, refusedWith(listenerwire.CatchupRefusalUnavailable)
		}
		if classified.class.Confirms() {
			if err := s.settle(ctx, conn, classified); err != nil && !errors.Is(err, errHeadMoved) {
				return 0, false, err
			}
			return 0, false, errHeadMoved
		}
	}
	if !c.h.registered() && c.h.change() == c.derived {
		landed, err := s.awaitLanding(ctx, conn, c.h, landingStep2)
		if err != nil {
			return 0, false, err
		}
		if landed.stale {
			return 0, false, errHeadMoved
		}
		c.h.anchor = landed.anchor
		c.h.minNotificationSeq = max(c.h.minNotificationSeq, landed.last)
	}
	_, subject, err := headSubjects(c.h.sid, c.h.cid)
	if err != nil {
		return 0, false, err
	}
	record, found, err := s.ownRecordOf(ctx, conn, c.h, subject, c.derived, 1)
	if err != nil {
		return 0, false, err
	}
	if !found {
		return 0, true, nil
	}
	return record.seq, true, nil
}

func (s *Service) dispatchCommit(ctx context.Context, c dispatchContext, texts []string) (uint64, bool, error) {
	ctx, cancel := context.WithTimeout(withUnknownCause(ctx, readFenceDispatchRemoval), s.operationWait())
	defer cancel()
	commit, err := s.changeTopicsOn(ctx, s.pinnedAs(c.conn), c.h.sid, c.h.cid, listenerwire.CatchupChangeUnfollow, c.derived, texts, true)
	if errors.Is(err, errNoRemoval) {
		return 0, false, nil
	}
	if err != nil {
		var refused *refusedError
		if errors.As(err, &refused) && refused.refusal.Code == listenerwire.CatchupRefusalRetired {
			return 0, false, errHeadMoved
		}
		if errors.As(err, &refused) && refused.refusal.Code == listenerwire.CatchupRefusalUnknown {
			h, readErr := s.readHead(ctx, c.conn, c.h.sid, c.h.cid)
			if readErr != nil {
				return 0, false, readErr
			}
			_, subject, readErr := headSubjects(h.sid, h.cid)
			if readErr != nil {
				return 0, false, readErr
			}
			_, found, readErr := s.ownRecordOf(ctx, c.conn, h, subject, c.derived, 1)
			if readErr != nil {
				return 0, false, readErr
			}
			if found {
				return 0, false, errHeadMoved
			}
		}
		return 0, false, noFollowInForce(err)
	}
	return commit.Seq, true, nil
}

func (s *Service) committedRemoval(ctx context.Context, conn *bus.Client, c dispatchContext, changeID string, named map[string]string) error {
	h, err := s.readHead(ctx, conn, c.h.sid, c.h.cid)
	if err != nil {
		return err
	}
	_, err = s.dispatchContext(ctx, conn, h, changeID, named)
	return err
}

func noFollowInForce(err error) error {
	var refused *refusedError
	if errors.As(err, &refused) && (refused.refusal.Code == listenerwire.CatchupRefusalRetired || refused.refusal.Code == listenerwire.CatchupRefusalUnknown) {
		return nil
	}
	return err
}
