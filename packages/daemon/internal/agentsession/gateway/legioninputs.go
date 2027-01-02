package gateway

import (
	"strconv"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func inputProjection(ev event.Event, in event.Input, caps ClientCaps) []legionUpdate {
	meta := updateMeta{seq: ev.Seq, source: string(in.Source), deliveryID: in.DeliveryID}
	label, labelled := inputLabel(ev.Actor, in.Source)
	if labelled && ev.Actor.Kind != "" {
		meta.sender = ev.Actor.String()
	}
	if !labelled || caps.LegionExt {
		return withMeta(inputUpdates(in.Items), meta)
	}
	id := acp.MessageId("input-" + strconv.FormatInt(ev.Seq, 10))
	if caps.Subagents && in.Source != event.SourceDispatch {
		return sessionMessage(id, ev.Actor, in.Items, meta)
	}
	out := []legionUpdate{{update: acp.SessionUpdate{UserMessageChunk: &acp.SessionUpdateUserMessageChunk{
		Content: acp.TextBlock("[" + label + "]\n"), MessageId: &id,
	}}, meta: meta}}
	for _, u := range inputUpdates(in.Items) {
		u.UserMessageChunk.MessageId = &id
		out = append(out, legionUpdate{update: u, meta: meta})
	}
	return out
}

func inputLabel(actor event.Actor, source event.Source) (string, bool) {
	sender := string(source)
	if actor.Kind != "" {
		sender = actor.String()
	}
	switch source {
	case event.SourceEnvoy:
		return "Envoy message from " + sender, true
	case event.SourceDispatch:
		return "Dispatch message from " + sender, true
	case event.SourceChildEnd:
		child := string(source)
		if actor.Kind == event.ActorSession {
			child = actor.ID
		}
		return "Result of subagent " + child, true
	}
	return "", false
}

func sessionMessage(id acp.MessageId, actor event.Actor, items []event.Item, meta updateMeta) []legionUpdate {
	head := &acp.SessionUpdateSessionMessage{MessageId: id}
	if actor.Kind == event.ActorSession {
		head.SenderSessionId = acp.PatchSet(acp.SessionId(actor.ID))
	}
	out := []legionUpdate{{update: acp.SessionUpdate{SessionMessage: head}, meta: meta}}
	for _, u := range inputUpdates(items) {
		out = append(out, legionUpdate{update: acp.SessionUpdate{SessionMessageChunk: &acp.SessionUpdateSessionMessageChunk{
			MessageId: id, Content: u.UserMessageChunk.Content,
		}}, meta: meta})
	}
	return out
}

func withMeta(updates []acp.SessionUpdate, meta updateMeta) []legionUpdate {
	out := make([]legionUpdate, 0, len(updates))
	for _, u := range updates {
		out = append(out, legionUpdate{update: u, meta: meta})
	}
	return out
}
