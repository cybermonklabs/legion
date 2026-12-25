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

var (
	errNoHoldRow  = errors.New("natscallout: the writer hold has no row")
	errHoldUnread = errors.New("natscallout: the read of the writer hold's row failed")
)

func (v *HoldView) State(ctx context.Context) (natsgrant.OperatorPhase, bool) {
	phase, _, err := v.phase(ctx)
	return phase, err == nil
}

func (v *HoldView) phase(ctx context.Context) (natsgrant.OperatorPhase, []signedrecord.PausedConsumer, error) {
	if v == nil {
		return natsgrant.OperatorPhaseReleased, nil, nil
	}
	phase, paused, err := v.verified(ctx)
	v.metrics.holdReading(err != nil)
	if err != nil {
		return "", nil, err
	}
	return phase, paused, nil
}

func (v *HoldView) verified(ctx context.Context) (natsgrant.OperatorPhase, []signedrecord.PausedConsumer, error) {
	row, found, err := v.read(ctx)
	switch {
	case err != nil:
		return "", nil, fmt.Errorf("%w: %w", errHoldUnread, err)
	case !found:
		return "", nil, errNoHoldRow
	}
	phase := natsgrant.OperatorPhase(row.Phase)
	switch phase {
	case natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld:
	default:
		return "", nil, errors.New("natscallout: the writer hold's row holds a phase none of the three")
	}
	lines := signedrecord.HoldRow(row.Gen, row.Phase, row.HoldID, row.SignedAt, row.PausedConsumers...)
	if err := signedrecord.Verify(v.keys, row.Sig, lines); err != nil {
		return "", nil, fmt.Errorf("natscallout: the writer hold's row at gen %d: %w", row.Gen, err)
	}
	if err := v.floor.Accept(row.Gen, row.SignedAt, lines); err != nil {
		return "", nil, fmt.Errorf("natscallout: the writer hold's row: %w", err)
	}
	return phase, row.PausedConsumers, nil
}
