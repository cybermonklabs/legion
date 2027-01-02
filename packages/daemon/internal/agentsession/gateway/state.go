package gateway

import (
	"context"
	"errors"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func (c *conn) state(ctx context.Context, actor event.Actor, p legionacp.SessionParams) (legionacp.StateResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.StateResult{}, err
	}
	if err := c.g.log.Permit(ctx, sid, actor, access.Read); err != nil {
		return legionacp.StateResult{}, logError(sid, err)
	}
	h, err := c.g.log.Head(ctx, sid)
	if err != nil && h.QuarantineReason == "" {
		return legionacp.StateResult{}, logError(sid, err)
	}
	status, err := c.g.log.StopStatus(ctx, sid)
	if err != nil {
		return legionacp.StateResult{}, logError(sid, err)
	}
	activities, err := c.g.log.Activities(ctx, []uuid.UUID{sid})
	if err != nil {
		return legionacp.StateResult{}, logError(sid, err)
	}
	activity, ok := activities[sid]
	if !ok {
		return legionacp.StateResult{}, internal(errors.New("session activity was not returned"))
	}
	r := stopStatusWire(status, time.Now())
	r.SessionID = sid.String()
	r.Owner = h.Owner.String()
	r.Activity = activity.Activity
	r.Waiting = activity.Waiting
	r.Agent = h.Spec.Agent
	r.AgentDigest = h.Spec.AgentDigest
	r.Key = h.Spec.Key
	r.Root = h.Spec.Root.String()
	r.Depth = h.Spec.Depth
	r.HeadSeq = h.HeadSeq
	r.CheckpointSeq = h.CheckpointSeq
	r.PendingInputs = h.PendingInputs
	r.OpenCalls = h.OpenCalls
	r.LeaseOwner = h.LeaseOwner
	r.LeaseEpoch = h.Epoch
	r.CreatedAt = h.CreatedAt
	r.QuarantineReason = h.QuarantineReason
	if h.DefinitionOrigin != "" {
		r.AgentDefinition = &legionacp.DefinitionSource{Origin: h.DefinitionOrigin, Digest: h.DefinitionDigest}
	}
	if h.Spec.Parent != nil {
		r.Parent = h.Spec.Parent.String()
	}
	if !h.ExpiresAt.IsZero() {
		r.LeaseExpires = &h.ExpiresAt
	}
	if w := h.Spec.Workspace; w != nil {
		r.Workspace = &legionacp.WorkspaceRef{ExecutorID: w.ExecutorID, Dir: w.Dir}
	}
	return r, nil
}
func stopStatusWire(status sessionlog.StopStatus, now time.Time) legionacp.StateResult {
	r := legionacp.StateResult{OpenTurn: status.OpenTurn}
	for _, pending := range status.Pending {
		age := int64(now.Sub(pending.Since) / time.Second)
		if age < 0 {
			age = 0
		}
		r.Stopping = append(r.Stopping, legionacp.PendingStop{RequestSeq: pending.Seq, DeliveryID: pending.DeliveryID, PendingSeconds: age})
	}
	for _, origin := range status.HeldBy {
		r.HeldBy = append(r.HeldBy, origin.String())
	}
	for _, call := range status.OpenCalls {
		r.WaitingFor.OpenCalls = append(r.WaitingFor.OpenCalls, legionacp.OpenCall{CallID: call.CallID, ExecutorID: call.ExecutorID})
	}
	for _, evidence := range status.AwaitingEvidence {
		r.WaitingFor.AwaitingEvidence = append(r.WaitingFor.AwaitingEvidence, legionacp.EvidenceWait{
			ExecutorID: evidence.ExecutorID, Incarnation: evidence.Incarnation.Incarnation.String(),
			HostRef: evidence.HostRef, Generation: evidence.Generation, Lost: evidence.Lost, Evidence: evidence.Evidence,
		})
	}
	for _, child := range status.Awaiting {
		r.WaitingFor.Children = append(r.WaitingFor.Children, child.String())
	}
	for _, child := range status.Quarantined {
		r.WaitingFor.Quarantined = append(r.WaitingFor.Quarantined, child.String())
	}
	r.WaitingFor.LegacyNamespaces = append(r.WaitingFor.LegacyNamespaces, status.LegacyNamespaces...)
	return r
}
