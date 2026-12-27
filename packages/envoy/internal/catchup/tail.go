package catchup

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// serveTail answers context cid's tail check, every call on the storage streams on the replica's
// pinned connection that stands at its start, unavailable with the one-second retry while none
// stands. It classifies the context (classify) and answers by class: registered with the result
// and its registration, the registration in force's change id, its resolved pair, its captured
// triple and the first watermark (firstWatermark), once the confirmation or witness record the class
// asks has been written; retired or unknown with the challenge answer of the head it read, naming the
// request id as its change; unavailable with its retry. It collects no retirement. A registered
// answer hands the oldest-owed gauge's reads to observeOwedAfter, which the answer does not wait
// for.
func (s *Service) serveTail(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupTailRequest) (listenerwire.CatchupTailAnswer, bool) {
	ctx = s.headWriteBound(ctx)
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupTailAnswer, bool) {
		return listenerwire.CatchupTailAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	sid, cid, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbTail)
	if !ok {
		return refuse(badRequest())
	}
	ctx, cancel := context.WithTimeout(ctx, s.settings.RequestTime)
	defer cancel()
	conn, err := s.pinned()
	if err != nil {
		return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
	}
	if err := s.refuseContextHold(ctx, conn, sid, cid); err != nil {
		return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
	}
	for {
		chain, err := s.readChain(ctx, sid)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		if request.Progress != nil && len(*request.Progress) > 0 {
			taken, err := s.captureTail(ctx, conn)
			if err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
			if err := s.storeProgress(ctx, conn, sid, cid, taken.identity, chain, native.ProgressReport(*request.Progress)); err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
		}
		c, err := s.tailClass(ctx, conn, sid, cid)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		switch c.class.Kind {
		case ClassUnavailable:
			s.logger.Warn("catch-up answers a tail check unavailable: it could not classify the context",
				"session", sid, "context", cid, "request_id", request.RequestID, "cause", c.class.Resolution.Cause, "error", c.failure)
			return refuse(unavailableRefusal())
		case ClassUnknown, ClassRetired:
			challenge, err := c.challenge(request.RequestID)
			if err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
			answer := listenerwire.CatchupTailChallenge{ContextChallenge: challenge}
			if request.RegistrationSet != nil && *request.RegistrationSet {
				if err := s.tailChallengeSet(ctx, conn, c, &answer); err != nil {
					return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
				}
			}
			return listenerwire.CatchupTailAnswer{RequestID: request.RequestID, Challenge: &answer}, true
		}
		accountedSeq, accountedAt, err := s.firstWatermark(ctx, conn, sid, cid, c.head.revision, c.class.Pair.Seq, c.head.value.Registration)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		taken, err := s.captureTail(ctx, conn)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		tail, err := s.tailSequence(ctx, conn, c, taken)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		var scope contextScope
		if slices.ContainsFunc(chain, func(row ChainRow) bool { return row.State != PredecessorLive }) {
			if scope, err = s.authorityScope(ctx, conn, c.head); err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
		}
		in := &inheritance{sid: sid, cid: cid, identity: taken.identity, tail: taken.tail, requestID: request.RequestID, scope: scope, conn: conn}
		held, err := s.predecessorMail(ctx, in, chain)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		recoveries, err := listenerwire.DecodeRecoveryChain(native.MailboxStream, taken.identity, taken.metadata)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		result := &listenerwire.CatchupTailResult{
			MailboxStreamID: taken.identity, TailSeq: tail, TailAt: taken.at, PredecessorMail: listenerwire.CatchupPredecessorMail(held),
			Registration: listenerwire.CatchupTailRegistration{
				Change: c.class.Change, ContextRetirementPair: c.class.Pair, Watermark: c.class.Watermark,
				AccountedSeq: accountedSeq, AccountedAt: accountedAt,
			},
		}
		if request.RegistrationSet != nil && *request.RegistrationSet {
			result.Registration.RegistrationSet = new(true)
			result.Registration.NewestChange = c.head.change()
			reg := c.head.value.Registration
			if reg.Transfer != nil {
				result.Registration.Transfer, result.Registration.Place = reg.Transfer, reg.Place
				result.Registration.Accepted = sortedDigests(reg.Accepted)
			}
			slots, _, err := s.readSlots(ctx, conn, sid)
			if err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
			if slots.Latch != nil {
				result.Registration.SessionTransfer, result.Registration.SessionPlace = slots.Latch.Transfer, &slots.Latch.Place
			}
			if result.Registration.Transfer != nil || result.Registration.SessionTransfer != "" {
				follows := append(make([]string, 0, len(c.head.value.Follows)), c.head.value.Follows...)
				slices.Sort(follows)
				result.Registration.Follows = follows
			}
		}
		if restore, ok := recoveries.Restore(); ok {
			result.RestoredThrough, err = native.DecodeRestoredThrough(taken.identity, taken.tail, strconv.AppendUint(nil, restore.RestoredThrough, 10))
			if err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
		}
		current, err := s.captureTail(ctx, conn)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		if current.identity != taken.identity {
			continue
		}
		s.observeOwedAfter(conn, request.RequestID, c, taken)
		return listenerwire.CatchupTailAnswer{RequestID: request.RequestID, Result: result}, true
	}
}

func (s *Service) tailSequence(ctx context.Context, conn *bus.Client, c classification, taken capture) (uint64, error) {
	if taken.tail == 0 {
		return 0, nil
	}
	position, held, err := s.position(ctx, conn, c.head.sid, c.head.cid)
	if err != nil {
		return 0, err
	}
	filter := native.SessionMailboxPrefix + c.head.sid + ".*"
	if held && position.MailboxStreamID == taken.identity && position.RegistrationSeq == c.class.Pair.Seq &&
		position.RegistrationStream == c.class.Pair.Stream && position.Activated {
		filter, err = native.SessionMailboxSubject(c.head.sid, c.head.cid)
		if err != nil {
			return 0, err
		}
	}
	return s.mailboxEnd(ctx, conn, taken.identity, filter, taken.tail)
}

// tailClass classifies context cid of session sid for the tail check on conn, its landing wait
// counted under the tail check's path. A registered class that asks a confirmation or a witness
// record (Class.Confirms) writes it first, and the context is classified again, so the class the
// check answers asks no write; a write another came before is found by that classification. An
// unknown class is answered only after the read fence over the head it classified, and a fence a
// newer head refused classifies again.
func (s *Service) tailClass(ctx context.Context, conn *bus.Client, sid, cid string) (classification, error) {
	for {
		c, err := s.classify(ctx, conn, sid, cid, landingTailCheck)
		if err != nil {
			return c, err
		}
		if c.class.Kind == ClassUnknown {
			if err := s.readFence(ctx, conn, c.head, readFenceUnknown); errors.Is(err, errHeadMoved) {
				continue
			} else if err != nil {
				return classification{}, err
			}
			return c, nil
		}
		if c.class.Kind != ClassRegistered || !c.class.Confirms() {
			return c, nil
		}
		if err := s.settle(ctx, conn, c); err != nil && !errors.Is(err, errHeadMoved) {
			return classification{}, err
		}
	}
}

func (s *Service) tailChallengeSet(ctx context.Context, conn *bus.Client, c classification, answer *listenerwire.CatchupTailChallenge) error {
	answer.RegistrationSet = new(true)
	key, held, err := s.transferKey(ctx, conn, c.head.sid)
	if err != nil {
		return err
	}
	slots, _, err := s.readSlots(ctx, conn, c.head.sid)
	if err != nil {
		return err
	}
	held = held && key.SessionID == c.head.sid
	if slots.Latch != nil {
		answer.SessionTransfer, answer.SessionPlace = slots.Latch.Transfer, &slots.Latch.Place
	}
	if held && restoresLatch(key, slots.Latch) {
		answer.SessionTransfer, answer.SessionPlace, answer.Restored = key.TransferID, &key.Commit.Transition.Place, new(true)
	}
	if c.head.value != nil && servesTexts(c) && c.head.value.Registration.Transfer != nil {
		reg := c.head.value.Registration
		answer.Transfer, answer.Place, answer.Accepted = reg.Transfer, reg.Place, sortedDigests(reg.Accepted)
	}
	if answer.SessionTransfer == "" || answer.Transfer != nil {
		return nil
	}
	if held && key.TransferID == answer.SessionTransfer && key.Commit != nil &&
		(key.State == native.TransferCommitted || key.State == native.TransferOpen || key.State == native.TransferActivated) {
		answer.TransferTopics = slices.Clone(key.Commit.Topics)
		slices.Sort(answer.TransferTopics)
	}
	return nil
}

func restoresLatch(key native.Transfer, latch *listenerwire.CatchupSlotLatch) bool {
	if key.State != native.TransferActivated || key.Commit == nil {
		return false
	}
	return latch == nil || latch.Transfer != key.TransferID && latch.Place < key.Commit.Transition.Place
}
