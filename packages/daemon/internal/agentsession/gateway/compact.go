package gateway

import (
	"context"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func (c *conn) compact(ctx context.Context, actor event.Actor, p legionacp.CompactParams) (any, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return nil, err
	}
	method := event.Method(p.Method)
	if method != "" && !agentdef.ValidCompactionMethod(method) {
		return nil, invalidParams("unknown compaction method %q", method)
	}
	kick, stop := c.g.watchCompaction(sid)
	defer stop()
	committed, err := c.appendCommitted(ctx, sid, actor, event.KindCompactRequested,
		event.CompactRequested{DeliveryID: p.DeliveryID, Method: method})
	if err != nil {
		return nil, err
	}
	// A set-aside session queues new requests. A retry can already have a committed result.
	if committed.QuarantineReason != "" && !committed.Dup {
		return committed, nil
	}
	return c.waitCompaction(ctx, sid, committed, kick)
}

func (c *conn) waitCompaction(ctx context.Context, sid uuid.UUID, committed legionacp.Committed, kick <-chan struct{}) (any, error) {
	requested := committed.Seq
	next := requested + 1
	for {
		// Read the state first so a committed outcome can win over a later quarantine.
		head, err := c.g.log.Head(ctx, sid)
		if err != nil && head.QuarantineReason == "" {
			return nil, logError(sid, err)
		}
		evs, err := c.g.log.Range(ctx, sid, next, next+pageSize-1)
		if err != nil {
			return nil, logError(sid, err)
		}
		for _, ev := range evs {
			next = ev.Seq + 1
			switch ev.Kind {
			case event.KindCheckpoint:
				cp, err := event.Decode[event.Checkpoint](ev.Body)
				if err != nil {
					return nil, fmt.Errorf("decode checkpoint at seq %d: %w", ev.Seq, err)
				}
				if cp.RequestSeq != requested {
					continue
				}
				return legionacp.CompactResult{Seq: ev.Seq, Kind: string(ev.Kind)}, nil
			case event.KindCompactionFailed:
				failed, err := event.Decode[event.CompactionFailed](ev.Body)
				if err != nil {
					return nil, fmt.Errorf("decode compaction failure at seq %d: %w", ev.Seq, err)
				}
				if failed.RequestSeq != requested {
					continue
				}
				return legionacp.CompactResult{Seq: ev.Seq, Kind: string(ev.Kind)}, nil
			case event.KindSessionEnded:
				return nil, endedError(sid, fmt.Sprintf("the session ended at seq %d before compaction request %d finished", ev.Seq, requested))
			}
		}
		if len(evs) == pageSize {
			continue
		}
		if committed.QuarantineReason != "" {
			return committed, nil
		}
		if head.QuarantineReason != "" {
			return nil, quarantinedError(sid, head.QuarantineReason)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.ctx.Done():
			return nil, c.ctx.Err()
		case <-kick:
		}
	}
}

// Register before appending so a driver that finishes before the first range read cannot lose a wake.
func (g *Gateway) watchCompaction(sid uuid.UUID) (<-chan struct{}, func()) {
	kick := make(chan struct{}, 1)
	g.mu.Lock()
	if g.compactionWaiters[sid] == nil {
		g.compactionWaiters[sid] = make(map[chan struct{}]struct{})
	}
	g.compactionWaiters[sid][kick] = struct{}{}
	g.mu.Unlock()
	return kick, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		delete(g.compactionWaiters[sid], kick)
		if len(g.compactionWaiters[sid]) == 0 {
			delete(g.compactionWaiters, sid)
		}
	}
}

func kickCompactionWaiters(waiters map[chan struct{}]struct{}) {
	for kick := range waiters {
		select {
		case kick <- struct{}{}:
		default:
		}
	}
}
