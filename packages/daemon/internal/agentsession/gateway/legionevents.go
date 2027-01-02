package gateway

import (
	"context"
	"strconv"
	"strings"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
)

type ClientCaps struct{ Compaction, Notices, Subagents, LegionExt bool }

func capsFrom(req acp.InitializeRequest) ClientCaps {
	cc := req.ClientCapabilities
	_, legion := cc.Meta[legionacp.KeyExtensions]
	caps := ClientCaps{Subagents: cc.Subagents != nil, LegionExt: legion}
	if s := cc.Session; s != nil {
		caps.Compaction, caps.Notices = s.Compaction != nil, s.Notices != nil
	}
	return caps
}

type legionUpdate struct {
	update acp.SessionUpdate
	meta   updateMeta
}

func projectLegion(ev event.Event, caps ClientCaps) ([]legionUpdate, error) {
	switch ev.Kind {
	case event.KindInput:
		in, err := event.Decode[event.Input](ev.Body)
		if err != nil {
			return nil, err
		}
		return inputProjection(ev, in, caps), nil
	case event.KindCheckpoint:
		return compactionEntity(ev, caps)
	case event.KindCompactionFailed:
		return compactionFailure(ev, caps)
	case event.KindTurnEnded:
		return turnNotice(ev, caps)
	}
	return nil, nil
}

func compactionEntity(ev event.Event, caps ClientCaps) ([]legionUpdate, error) {
	if !caps.Compaction {
		return nil, nil
	}
	cp, err := event.Decode[event.Checkpoint](ev.Body)
	if err != nil || cp.Method == event.MethodOpen {
		return nil, err
	}
	u := &acp.SessionCompactionUpdate{CompactionId: acp.CompactionId("ckpt-" + strconv.FormatInt(ev.Seq, 10)), Status: acp.CompactionStatusCompleted}
	if summary, ok := checkpointSummary(cp.WindowItems); ok {
		u.Summary = acp.PatchSet([]acp.ContentBlock{acp.TextBlock(summary)})
	}
	return []legionUpdate{{update: acp.SessionUpdate{CompactionUpdate: u}, meta: updateMeta{seq: ev.Seq}}}, nil
}

func checkpointSummary(items []event.Item) (string, bool) {
	mark := reqctx.SummaryItem("")
	for _, item := range items {
		if item.ID != mark.ID {
			continue
		}
		var text strings.Builder
		for _, part := range item.Content {
			text.WriteString(part.Text)
		}
		return strings.TrimPrefix(text.String(), mark.Content[0].Text), true
	}
	return "", false
}

func compactionFailure(ev event.Event, caps ClientCaps) ([]legionUpdate, error) {
	failed, err := event.Decode[event.CompactionFailed](ev.Body)
	if err != nil {
		return nil, err
	}
	meta := updateMeta{seq: ev.Seq}
	var out []legionUpdate
	switch msg := compactionFailureText(failed); {
	case caps.Compaction:
		out = append(out, legionUpdate{update: acp.SessionUpdate{CompactionUpdate: &acp.SessionCompactionUpdate{
			CompactionId: acp.CompactionId("cfail-" + strconv.FormatInt(ev.Seq, 10)), Status: acp.CompactionStatusFailed, Error: acp.PatchSet(msg),
		}}, meta: meta})
	case !caps.LegionExt && failed.HistoryRefusalSeq == 0:
		out = append(out, legionUpdate{update: acp.UpdateAgentMessageText("\n[Compaction failed: " + msg + "]\n"), meta: meta})
	}
	if u, ok := historyRepairFailureUpdate(ev); ok {
		out = append(out, legionUpdate{update: u, meta: meta})
	}
	return out, nil
}

func compactionFailureText(f event.CompactionFailed) string {
	if len(f.Attempts) == 0 {
		return f.Reason
	}
	parts := make([]string, 0, len(f.Attempts))
	for _, a := range f.Attempts {
		parts = append(parts, string(a.Method)+": "+a.Reason)
	}
	return strings.Join(parts, "; ")
}

func turnNotice(ev event.Event, caps ClientCaps) ([]legionUpdate, error) {
	if caps.LegionExt {
		return nil, nil
	}
	end, err := event.Decode[event.TurnEnded](ev.Body)
	if err != nil {
		return nil, err
	}
	switch end.Code {
	case event.CodeCostLimit, event.CodeProviderError, event.CodeRefusedLoop, event.CodeContextOverflow:
	default:
		return nil, nil
	}
	title := "Turn ended: " + string(end.Code)
	u := acp.UpdateAgentMessageText("\n[" + title + "]\n")
	if caps.Notices {
		u = acp.SessionUpdate{Notice: &acp.SessionUpdateNotice{Title: title, Severity: acp.NoticeSeverityWarning}}
	}
	return []legionUpdate{{update: u, meta: updateMeta{seq: ev.Seq}}}, nil
}

const mayHaveRunText = "This call may have run; its outcome is unknown."

func mayHaveRunNote(ev event.Event, u acp.SessionUpdate, caps ClientCaps) acp.SessionUpdate {
	if caps.LegionExt || ev.Kind != event.KindToolResult || u.ToolCallUpdate == nil {
		return u
	}
	r, err := event.Decode[event.ToolResult](ev.Body)
	if err != nil || r.Status != event.StatusMayHaveRun {
		return u
	}
	t := *u.ToolCallUpdate
	content, _ := t.Content.Value()
	t.Content = acp.PatchSet(append([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(mayHaveRunText))}, content...))
	return acp.SessionUpdate{ToolCallUpdate: &t}
}

func (s *stream) notifyLegion(ctx context.Context, ev event.Event) {
	updates, err := projectLegion(ev, s.c.clientCaps())
	if err != nil {
		s.c.g.opts.Logger.Warn("gateway: project a Legion event", "session", s.sid, "seq", ev.Seq, "error", err)
		return
	}
	for _, u := range updates {
		s.notify(ctx, u.update, u.meta)
	}
}
