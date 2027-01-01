package calls

import (
	"context"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (m *mailCall) readMoves(ctx context.Context, boxes []*mailbox) {
	unjudged := slices.DeleteFunc(boxes, func(box *mailbox) bool { return box.numbers.MoveLost == 0 })
	moves, _ := gather(ctx, unjudged, func(ctx context.Context, box *mailbox) (moveRecord, error) {
		return readMove(ctx, m.store, box.at.Session), nil
	})
	for i, box := range unjudged {
		box.move = moves[i]
	}
}

func (b *mailbox) judgesMove(v copies.Viewer, now int64) {
	switch {
	case b.numbers.MoveLost == 0:
		return
	case b.move.state == moveMissing:
		since, open := mailrules.LostGapStart(now, nil)
		b.loses(mailrules.Gap{Since: since, OpenStart: open}, nil)
		b.moveJudged = true
		return
	}
	var known []native.TransferLoss
	known, b.moveJudged = b.move.lossesKnownTo(v, b.numbers.MoveLost)
	for _, loss := range known {
		b.loses(mailrules.Gap{Since: max(loss.Since.UnixMilli(), 1), OpenStart: loss.OpenStart}, nil)
	}
}

func (r moveRecord) lossesKnownTo(v copies.Viewer, move uint64) (known []native.TransferLoss, judged bool) {
	switch {
	case r.state != moveClosed:
		return nil, false
	case r.change != move:
		return nil, true
	}
	for _, loss := range r.lost {
		answer := visible.Whole
		if loss.AccessFacts != nil {
			facts, err := session.ReadRecordedFacts(loss.AccessFacts)
			if err != nil {
				return nil, false
			}
			answer, _ = visible.JudgeRecorded(v.Reader, v.Private, facts)
		}
		switch answer {
		case visible.NotNow:
			return nil, false
		case visible.Whole, visible.Cut:
			known = append(known, loss)
		}
	}
	return known, true
}
