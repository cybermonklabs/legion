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

// errFoundOtherChange is a context that holds the change id derived for Dispatch's removal under a
// change that is not that removal: the whole request is refused bad_request.
var errFoundOtherChange = errors.New("a context holds the derived change id under another change")

// dispatchContext is one context of the session whose follow Dispatch removes: its head as the
// enumeration read it, the change id derived for it, and whether it already holds that change.
type dispatchContext struct {
	h       head
	derived string
	found   bool
}

// serveDispatchUnfollow is Dispatch's removal of a session's follow,
// envoy.catchup.v1.unfollow.dispatch.<identity>, whose reply the endpoint check holds to Dispatch's
// reply family of that identity, and whose body the codec has already decoded whole: a sid within
// listenerwire.ValidCatchupDispatchSessionID's bounds, one to 16 topics, a session asker that is the
// sid. A sid that fails the native session-id rule is refused not_native before any read: a '*' or
// '>' in it would widen the read of its heads to other sessions' heads. It enumerates the session's
// contexts at the bucket's stream leader (sessionContexts, at anchor 0) and, for each context, looks
// for the change id derived from Dispatch's change and the context
// (listenerwire.CatchupDispatchUnfollowChangeID) in the head's newest change and among the head
// subject's records, before any commit: a found change that is not an unfollow of named forms only,
// each left unfollowed, refuses the request bad_request. Each context that holds its derived change
// counts once that change has landed; each other context whose head follows a form of a named topic
// (contracts.TopicForms) commits the unfollow of the forms it follows under its derived id through
// the session's own unfollow (changeTopics), whose retired and unknown mean the context has no
// follow in force. The answer counts the contexts that hold their derived change, with the highest
// sequence of their records the stream still holds; a read that fails, and any context that answers
// unavailable, answers unavailable with its retry.
func (s *Service) serveDispatchUnfollow(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupDispatchUnfollowRequest) (listenerwire.CatchupDispatchUnfollowAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupDispatchUnfollowAnswer, bool) {
		return listenerwire.CatchupDispatchUnfollowAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	identity := strings.TrimPrefix(req.Subject(), strings.TrimSuffix(listenerwire.CatchupDispatchUnfollowPattern, "*"))
	unavailable := func(cause string, err error) (listenerwire.CatchupDispatchUnfollowAnswer, bool) {
		s.logger.Warn("catch-up answers Dispatch's removal unavailable: "+cause, "identity", identity, "session", request.SessionID, "change", request.Change, "error", err)
		return refuse(unavailableRefusal())
	}
	if !native.ValidNativeSessionID(request.SessionID) {
		s.logger.Warn("catch-up refuses Dispatch's removal of a session that is not native", "identity", identity, "session", request.SessionID, "change", request.Change)
		return refuse(&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalNotNative})
	}
	named, err := namedForms(request.Topics)
	if err != nil {
		return unavailable("it could not take the digests of the named topics", err)
	}
	contexts, err := s.dispatchContexts(ctx, request, named)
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
		var committed uint64
		var counted bool
		if c.found {
			committed, counted, err = s.foundUnfollow(ctx, c)
		} else {
			committed, counted, err = s.dispatchCommit(ctx, c, named)
			if err == nil && counted {
				s.logger.Info("catch-up committed Dispatch's removal of a session's follow", "identity", identity, "asker_kind", request.Asker.Kind, "asker", request.Asker.ID,
					"session", request.SessionID, "context", c.h.cid, "change", request.Change, "derived_change", c.derived, "topics", followedForms(c.h, named), "seq", committed)
			}
		}
		if err != nil {
			return unavailable("a context's unfollow did not end", err)
		}
		if counted {
			result.Contexts++
			seq = max(seq, committed)
		}
	}
	if seq != 0 {
		result.Seq = &seq
	}
	return listenerwire.CatchupDispatchUnfollowAnswer{RequestID: request.RequestID, Result: &result}, true
}

// namedForms is each form of each of topics (contracts.TopicForms) by its digest.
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

// followedForms is the digest of each named form that h follows, in the head's order.
func followedForms(h head, named map[string]string) []string {
	if h.value == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(h.value.Follows), func(digest string) bool { _, ok := named[digest]; return !ok })
}

// dispatchContexts reads every head key of request's session on the replica's pinned connection and
// looks in each, with no write, for its derived change id: the head's newest change, then the head
// subject's records. A registered head whose newest change is another, the one kind a removal
// commits on, is first placed by reads (placedHead), so a scan of its subject that finds no record
// of the id proves it is nowhere; a head in a recovery state commits nothing here. It answers the
// contexts that hold their derived change and those whose head follows a named form;
// errFoundOtherChange where a found change is not an unfollow whose every touched topic is a named
// form left unfollowed.
func (s *Service) dispatchContexts(ctx context.Context, request listenerwire.CatchupDispatchUnfollowRequest, named map[string]string) ([]dispatchContext, error) {
	ctx, cancel := context.WithTimeout(ctx, s.operationWait())
	defer cancel()
	conn, err := s.pinned()
	if err != nil {
		return nil, err
	}
	heads, err := s.sessionContexts(ctx, conn, request.SessionID, 0)
	if err != nil {
		return nil, err
	}
	var contexts []dispatchContext
	for _, h := range heads {
		derived, err := listenerwire.CatchupDispatchUnfollowChangeID(request.Change, h.cid)
		if err != nil {
			return nil, err
		}
		if h.registered() && h.change() != derived {
			if h.anchor, err = s.placedHead(ctx, conn, h); err != nil {
				return nil, err
			}
		}
		change, found, err := s.heldChange(ctx, conn, h, derived)
		if err != nil {
			return nil, err
		}
		switch {
		case found && !removalOf(change, named):
			return nil, errFoundOtherChange
		case found || len(followedForms(h, named)) != 0:
			contexts = append(contexts, dispatchContext{h: h, derived: derived, found: found})
		}
	}
	return contexts, nil
}

// placedHead is the anchor at which a lookup of a change id on h's subject may end with no record
// found. It is the newest record that the bucket's current source epoch stored
// (headEpoch.lastSourced), once the revision it names is at or above h's, so every record of h's
// subject through h's own revision is already in the stream; or, for a head the bucket's restore
// holds (at or below restored_through), whose records were all stored before the restore, the
// stream's last sequence under the identity the epoch read. The lookup writes nothing, not even a
// sync, so it waits for the source by reads alone, at most landing_wait, and ends unavailable when
// no read has placed h by then.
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

// heldChange is the change derived names in h's context, read as step 2 reads a change id: h's
// newest change, else the first record of derived on the head subject.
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

// removalOf reports whether change is a Dispatch removal of the named forms: an unfollow whose every
// touched topic is a named form that the context follows no more. It need not touch every form,
// since a commit unfollows only the forms its head followed.
func removalOf(change listenerwire.CatchupHeadChange, named map[string]string) bool {
	return change.Kind == listenerwire.CatchupChangeUnfollow && !slices.ContainsFunc(change.Topics, func(touch listenerwire.CatchupHeadTouch) bool {
		_, ok := named[touch.Digest]
		return !ok || touch.Follows
	})
}

// foundUnfollow is the sequence of c's derived change, which its context holds, once it has landed:
// committedChange's answer, under the head as the enumeration read it. A change held only in the
// head whose record the stream no longer holds counts with no sequence. A context whose registration
// does not resolve, retired or unknown, has no follow in force and does not count.
func (s *Service) foundUnfollow(ctx context.Context, c dispatchContext) (uint64, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, s.operationWait())
	defer cancel()
	conn, err := s.pinned()
	if err != nil {
		return 0, false, err
	}
	if c.h.change() == c.derived {
		landed, err := s.awaitLanding(ctx, conn, c.h, landingStep2)
		if err != nil {
			return 0, false, err
		}
		if landed.stale {
			return 0, false, refusedWith(listenerwire.CatchupRefusalUnavailable)
		}
	}
	commit, found, err := s.committedChange(ctx, conn, c.h, c.derived, nil)
	if err != nil {
		return 0, false, noFollowInForce(err)
	}
	if !found {
		return 0, true, nil
	}
	return commit.Seq, true, nil
}

// dispatchCommit commits the unfollow of each named form that c's head follows under c's derived
// change id, through the session's own unfollow (changeTopics), and answers its record's sequence.
// A context that answers retired or unknown has no follow in force and does not count; each read
// fence an unknown answer of that unfollow waits for counts under readFenceDispatchRemoval.
func (s *Service) dispatchCommit(ctx context.Context, c dispatchContext, named map[string]string) (uint64, bool, error) {
	ctx, cancel := context.WithTimeout(withUnknownCause(ctx, readFenceDispatchRemoval), s.operationWait())
	defer cancel()
	var texts []string
	for _, digest := range followedForms(c.h, named) {
		texts = append(texts, named[digest])
	}
	commit, err := s.changeTopics(ctx, c.h.sid, c.h.cid, listenerwire.CatchupChangeUnfollow, c.derived, texts)
	if err != nil {
		return 0, false, noFollowInForce(err)
	}
	return commit.Seq, true, nil
}

// noFollowInForce is nil for err, a context's refusal retired or unknown, under which the context
// has no follow in force; any other err as it is.
func noFollowInForce(err error) error {
	var refused *refusedError
	if errors.As(err, &refused) && (refused.refusal.Code == listenerwire.CatchupRefusalRetired || refused.refusal.Code == listenerwire.CatchupRefusalUnknown) {
		return nil
	}
	return err
}
