package catchup

import (
	"context"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func ConfirmHeadForTest(ctx context.Context, s *Service, sid, cid string) (listenerwire.CatchupContextHead, error) {
	h, err := s.readHead(ctx, s.store, sid, cid)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	landed, err := s.awaitLanding(ctx, s.store, h, landingStep2)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	confirmed, err := s.confirm(ctx, s.store, h, landed)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	return *confirmed.value, nil
}

// WitnessHeadForTest writes pair as the witness of the registration the head of context cid of
// session sid holds, as a reader that resolved it writes its witness record.
func WitnessHeadForTest(ctx context.Context, s *Service, sid, cid string, pair native.ContextRetirementPair) (listenerwire.CatchupContextHead, error) {
	h, err := s.readHead(ctx, s.store, sid, cid)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	witnessed, err := s.writeWitness(ctx, s.store, h, pair)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	return *witnessed.value, nil
}

func SourcedLandingDecisionForTest(ctx context.Context, s *Service, kind string, revision uint64) (uint64, bool, error) {
	switch kind {
	case "collector":
		pass := collectionPass{c: s.collector(), scanConn: s.store}
		got, err := pass.sourcedThrough(ctx, revision)
		return got, got >= revision, err
	case "sync":
		epoch, err := s.currentHeadEpoch(ctx, s.store)
		if err != nil {
			return 0, false, err
		}
		anchor, err := s.syncLanded(ctx, s.store, epoch, revision)
		return revision, anchor.seq != 0, err
	case "tail_check":
		epoch, err := s.currentHeadEpoch(ctx, s.store)
		if err != nil {
			return 0, false, err
		}
		got, anchor, err := s.sourcedRevision(ctx, s.store, epoch)
		return got, anchor.seq != 0 && got >= revision, err
	default:
		panic("unknown landing decision")
	}
}

// TailLandingForTest runs the tail check's landing decision (landedByReads) of the head of context
// cid of session sid on s's pinned connection, and answers the sequence of the head's own record
// where the reads found it.
func TailLandingForTest(ctx context.Context, s *Service, sid, cid string) (uint64, error) {
	conn, err := s.pinned()
	if err != nil {
		return 0, err
	}
	h, err := s.readHead(ctx, conn, sid, cid)
	if err != nil {
		return 0, err
	}
	epoch, err := s.currentHeadEpoch(ctx, conn)
	if err != nil {
		return 0, err
	}
	landed, err := s.landedByReads(ctx, conn, h, epoch, landingTailCheck)
	return landed.seq, err
}
