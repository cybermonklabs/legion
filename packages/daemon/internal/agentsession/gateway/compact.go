package gateway

import (
	"context"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func (c *conn) compact(ctx context.Context, actor event.Actor, p legionacp.CompactParams) (legionacp.CompactResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.CompactResult{}, err
	}
	method := event.Method(p.Method)
	if method != "" && !agentdef.ValidCompactionMethod(method) {
		return legionacp.CompactResult{}, invalidParams("unknown compaction method %q", method)
	}
	kick, stop := c.g.watchCompaction(sid)
	defer stop()
	seq, _, err := c.appendRequest(ctx, sid, actor, event.KindCompactRequested,
		event.CompactRequested{DeliveryID: p.DeliveryID, Method: method}, sessionlog.AppendOpts{})
	if err != nil {
		return legionacp.CompactResult{}, err
	}
	return c.waitCompaction(ctx, sid, seq, kick)
}

func (c *conn) waitCompaction(ctx context.Context, sid uuid.UUID, requested int64, kick <-chan struct{}) (legionacp.CompactResult, error) {
	next := requested + 1
	for {
		evs, err := c.g.log.Range(ctx, sid, next, next+pageSize-1)
		if err != nil {
			return legionacp.CompactResult{}, logError(sid, err)
		}
		for _, ev := range evs {
			next = ev.Seq + 1
			switch ev.Kind {
			case event.KindCheckpoint:
				cp, err := event.Decode[event.Checkpoint](ev.Body)
				if err != nil {
					return legionacp.CompactResult{}, fmt.Errorf("decode checkpoint at seq %d: %w", ev.Seq, err)
				}
				if cp.Method == event.MethodOpen {
					continue
				}
				return legionacp.CompactResult{Seq: ev.Seq, Kind: string(ev.Kind)}, nil
			case event.KindCompactionFailed:
				return legionacp.CompactResult{Seq: ev.Seq, Kind: string(ev.Kind)}, nil
			case event.KindSessionEnded:
				return legionacp.CompactResult{}, endedError(sid, fmt.Sprintf("the session ended at seq %d before compaction request %d finished", ev.Seq, requested))
			}
		}
		if len(evs) == pageSize {
			continue
		}
		select {
		case <-ctx.Done():
			return legionacp.CompactResult{}, ctx.Err()
		case <-c.ctx.Done():
			return legionacp.CompactResult{}, c.ctx.Err()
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
