package natscallout

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/natsgrant"
)

type HoldView struct {
	set     signedrecord.Set
	read    func(ctx context.Context) (natshold.Reading, bool, error)
	keys    []ed25519.PublicKey
	floor   *signedrecord.Floor
	metrics *Metrics
}

func NewHoldView(read func(ctx context.Context) (natshold.Reading, bool, error), keys []ed25519.PublicKey, floor *signedrecord.Floor, metrics *Metrics) *HoldView {
	if read == nil {
		return nil
	}
	if floor == nil {
		floor = &signedrecord.Floor{}
	}
	return &HoldView{read: read, keys: keys, floor: floor, metrics: metrics}
}

// On is v for the stop of set's servers. A view takes only what is signed for its own set, and one without a
// call of On is today's.
func (v *HoldView) On(set signedrecord.Set) *HoldView {
	if v == nil {
		return nil
	}
	on := *v
	on.set = set
	return &on
}

var errNoHoldRow = errors.New("natscallout: the writer hold has no row")

func (v *HoldView) State(ctx context.Context) (natsgrant.OperatorPhase, bool) {
	phase, err := v.phase(ctx)
	return phase, err == nil
}

func (v *HoldView) phase(ctx context.Context) (natsgrant.OperatorPhase, error) {
	if v == nil {
		return natsgrant.OperatorPhaseReleased, nil
	}
	reading := v.metrics.Reading(ctx, ReadStopRecord)
	row, found, err := v.read(ctx)
	if err != nil {
		reading("", err)
		v.metrics.holdReading(true)
		return "", err
	}
	phase, result, err := v.verified(row, found)
	reading(result, nil)
	v.metrics.holdReading(err != nil)
	if err != nil {
		return "", err
	}
	return phase, nil
}

func (v *HoldView) verified(row natshold.Reading, found bool) (natsgrant.OperatorPhase, ReadResult, error) {
	if !found {
		return "", NoRow, errNoHoldRow
	}
	phase := natsgrant.OperatorPhase(row.Phase)
	switch phase {
	case natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld:
	default:
		return "", BadRow, errors.New("natscallout: the writer hold's row holds a phase none of the three")
	}
	lines := v.set.HoldRow(row.Gen, row.Phase, row.HoldID, row.SignedAt)
	if err := signedrecord.Verify(v.keys, row.Sig, lines); err != nil {
		return "", BadRow, fmt.Errorf("natscallout: the writer hold's row at gen %d: %w", row.Gen, err)
	}
	if err := v.floor.Accept(row.Gen, row.SignedAt, lines); err != nil {
		return "", BadRow, fmt.Errorf("natscallout: the writer hold's row: %w", err)
	}
	return phase, ReadOK, nil
}
