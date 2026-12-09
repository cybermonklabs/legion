package store

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// ReadPublicCursor applies a validated private position to the existing frozen
// public source. Selection, reconstruction and visit's classification/fill all
// share ReadPublicEvents' single operation. The caller still stages all output
// until this function succeeds, including CLOSE and COMMIT.
func ReadPublicCursor(ctx context.Context, st *Store, c audit.PublicCursor, limit int, visit func(*PublicEvent) (bool, error)) (int, error) {
	if err := c.Validate(c.Since, c.Until); err != nil {
		return 0, err
	}
	if visit == nil {
		return 0, audit.ErrPublicCursorInvalid
	}
	q := PublicEventQuery{Since: c.Since, Until: c.Until, Limit: limit, After: c.After}
	if c.Unfinished != nil {
		id := c.Unfinished.Identity
		q.Unfinished = &id
	}
	n, err := ReadPublicEvents(ctx, st, q, func(p *PublicEvent) (bool, error) {
		if c.Unfinished != nil {
			if err := p.Resume(ctx, c.PublicVersion, *c.Unfinished); err != nil {
				return false, err
			}
		}
		return visit(p)
	})
	// Do not replace a joined cancellation or native cleanup failure with invalidity.
	if c.Unfinished != nil && err == ErrAuditProjectionRowMissing {
		return 0, audit.ErrPublicCursorInvalid
	}
	return n, err
}

func (p *PublicEvent) clearPending() {
	p.pending, p.pendingByte, p.pendingDone = false, 0, false
	p.pendingPosition = audit.PublicPosition{}
}

// replayFailure poisons the callback-scoped event even if visit ignores the
// error. A native error takes precedence over position or codec errors.
func (p *PublicEvent) replayFailure(err error) error {
	if p.source.fill != nil && p.source.fill.err != nil {
		err = p.source.fill.err
	} else if p.err != nil {
		err = p.err
	}
	p.err, p.done, p.projection = err, false, nil
	p.clearPending()
	return err
}

// unfinishedPosition derives non-finality by reading, not from a cursor flag or
// Window's possibly exact-boundary done result. The one checked output byte is
// retained privately until Window consumes it. The reported coordinates remain
// those before that byte, independent of the probe's parser work.
func (p *PublicEvent) unfinishedPosition(ctx context.Context) (audit.PublicPosition, error) {
	if p.err != nil {
		return audit.PublicPosition{}, p.err
	}
	if p.source.fill == nil || p.projection == nil || p.done {
		return audit.PublicPosition{}, p.replayFailure(audit.ErrPublicCursorInvalid)
	}
	if p.source.fill.err != nil {
		return audit.PublicPosition{}, p.replayFailure(p.source.fill.err)
	}
	if p.pending {
		return p.pendingPosition, nil
	}
	position, err := p.projection.PublicPosition()
	if err != nil {
		return audit.PublicPosition{}, p.replayFailure(err)
	}
	var probe [1]byte
	defer clear(probe[:])
	n, done, err := p.Window(ctx, probe[:])
	if err != nil {
		return audit.PublicPosition{}, p.replayFailure(err)
	}
	if n != 1 {
		return audit.PublicPosition{}, p.replayFailure(audit.ErrPublicCursorInvalid)
	}
	p.pending, p.pendingByte, p.pendingDone, p.pendingPosition = true, probe[0], done, position
	p.done = false
	return position, nil
}

// Checkpoint records only an actually unfinished output position. nextPart is a
// count of already emitted nonempty parts, not a fixed-size offset quotient or a
// delivery assertion. The client must later enforce its own part continuity.
func (p *PublicEvent) Checkpoint(ctx context.Context, nextPart int64) (audit.PublicResume, error) {
	position, err := p.unfinishedPosition(ctx)
	if err != nil {
		return audit.PublicResume{}, err
	}
	r := audit.PublicResume{Identity: p.Identity(), NextPart: nextPart, ByteOffset: position.OutputOffset, Position: position}
	if err := r.Validate(); err != nil {
		return audit.PublicResume{}, p.replayFailure(err)
	}
	return r, nil
}

// Resume always restarts the actual public recipe at byte zero on this exact
// immutable row. Every claimed coordinate is compared after bounded replay;
// none is installed into the parser, redactor or continuation. A failed replay
// poisons the operation and returns no output or checkpoint, even if swallowed.
func (p *PublicEvent) Resume(ctx context.Context, version uint32, r audit.PublicResume) error {
	if p.err != nil {
		return p.err
	}
	if version != audit.PublicEventVersion1 {
		return p.replayFailure(&audit.PublicVersionError{Version: version})
	}
	if r.Validate() != nil || !sameIdentity(p.Identity(), r.Identity) {
		return p.replayFailure(audit.ErrPublicCursorInvalid)
	}
	if err := p.Rewind(); err != nil {
		return p.replayFailure(err)
	}
	var scratch [32 << 10]byte
	defer clear(scratch[:])
	remaining := r.ByteOffset
	for remaining > 0 {
		n, done, err := p.Window(ctx, scratch[:min(remaining, int64(len(scratch)))])
		if err != nil {
			return p.replayFailure(err)
		}
		remaining -= int64(n)
		if done || n == 0 {
			return p.replayFailure(audit.ErrPublicCursorInvalid)
		}
	}
	actual, err := p.unfinishedPosition(ctx)
	if err != nil {
		return err
	}
	if actual != r.Position {
		return p.replayFailure(audit.ErrPublicCursorInvalid)
	}
	return nil
}
