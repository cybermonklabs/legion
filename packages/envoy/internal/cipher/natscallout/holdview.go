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
	// window reads the retirement window's row, nil for a view that never finds one open.
	window      func(ctx context.Context) (natshold.WindowReading, bool, error)
	windowFloor *signedrecord.Floor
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

// WithWindow has v read the retirement window's row too, for the operator's connection that names
// its gen, through floor, which this process's window routes share; nil gives it one of its own.
func (v *HoldView) WithWindow(read func(ctx context.Context) (natshold.WindowReading, bool, error), floor *signedrecord.Floor) *HoldView {
	if v == nil {
		return nil
	}
	if floor == nil {
		floor = &signedrecord.Floor{}
	}
	v.window, v.windowFloor = read, floor
	return v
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

// openWindow is the retirement window, and whether it is open by the database's clock. An error is
// a row that reads as unknown, which opens nothing.
func (v *HoldView) openWindow(ctx context.Context) (natshold.WindowReading, bool, error) {
	if v == nil || v.window == nil {
		return natshold.WindowReading{}, false, nil
	}
	row, found, err := v.window(ctx)
	switch {
	case err != nil:
		return natshold.WindowReading{}, false, fmt.Errorf("natscallout: the read of the retirement window failed: %w", err)
	case !found:
		return natshold.WindowReading{}, false, nil
	}
	lines := signedrecord.RetirementWindow(row.Gen, row.State, row.SignedAt)
	if err := signedrecord.Verify(v.keys, row.Sig, lines); err != nil {
		return natshold.WindowReading{}, false, fmt.Errorf("natscallout: the retirement window at gen %d: %w", row.Gen, err)
	}
	if err := v.windowFloor.Accept(row.Gen, row.SignedAt, lines); err != nil {
		return natshold.WindowReading{}, false, fmt.Errorf("natscallout: the retirement window: %w", err)
	}
	// No signature covers the lapse. An open is signed within the skew of the clock that sets it, so
	// a later one is a database writer's.
	if latest := row.SignedAt.Add(signedrecord.SignedAtSkew + natshold.WindowLife); row.LapsesAt.After(latest) {
		return natshold.WindowReading{}, false, fmt.Errorf("natscallout: the retirement window at gen %d lapses at %s, past %s, the latest its signing time allows", row.Gen, row.LapsesAt, latest)
	}
	return row, row.Open(), nil
}
