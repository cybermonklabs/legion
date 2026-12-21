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
	case "admission":
		return s.lastSourcedRevision(ctx, s.store)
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
	default:
		panic("unknown landing decision")
	}
}
