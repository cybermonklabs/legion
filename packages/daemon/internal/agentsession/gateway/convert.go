package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// Convert every block before committing so an unsupported attachment cannot enter model history.
func promptInput(blocks []acp.ContentBlock, deliveryID string, wake *bool, source string) (event.Input, error) {
	in := event.Input{DeliveryID: deliveryID, Source: event.SourceACP, Wake: wake == nil || *wake}
	switch event.Source(source) {
	case "", event.SourceACP:
	case event.SourceEnvoy, event.SourceDispatch:
		in.Source = event.Source(source)
	default:
		return event.Input{}, invalidParams("source %q is none of acp, envoy and dispatch", source)
	}
	if len(blocks) == 0 {
		return event.Input{}, invalidParams("the prompt holds no content block")
	}
	parts := make(event.Parts, 0, len(blocks))
	hasContent := false
	for i, b := range blocks {
		part, err := promptPart(b)
		if err != nil {
			return event.Input{}, invalidParams("prompt block %d: %v", i, err)
		}
		parts = append(parts, part)
		hasContent = hasContent || part.Type != "input_text" || strings.TrimSpace(part.Text) != ""
	}
	if !hasContent {
		return event.Input{}, invalidParams("the prompt holds only blank text")
	}
	in.Items = []event.Item{{Type: event.ItemMessage, Role: event.RoleUser, Content: parts}}
	return in, nil
}

func promptPart(b acp.ContentBlock) (event.Part, error) {
	switch {
	case b.Text != nil:
		return event.Part{Type: "input_text", Text: b.Text.Text}, nil
	case b.Image != nil:
		if b.Image.Data == "" {
			return event.Part{}, fmt.Errorf("images must include inline base64 data; a URI alone is not supported")
		}
		if err := checkImage(b.Image.MimeType, b.Image.Data); err != nil {
			return event.Part{}, err
		}
		return event.Part{Type: "input_image", ImageURL: "data:" + b.Image.MimeType + ";base64," + b.Image.Data}, nil
	case b.ResourceLink != nil:
		text := b.ResourceLink.Uri
		if name := b.ResourceLink.Name; name != "" && name != text {
			text = name + ": " + text
		}
		return event.Part{Type: "input_text", Text: text}, nil
	case b.Resource != nil && b.Resource.Resource.TextResourceContents != nil:
		res := b.Resource.Resource.TextResourceContents
		text := res.Text
		if strings.TrimSpace(res.Uri) != "" {
			text = res.Uri + ":\n" + text
		}
		return event.Part{Type: "input_text", Text: text}, nil
	case b.Resource != nil && b.Resource.Resource.BlobResourceContents != nil:
		return event.Part{}, fmt.Errorf("embedded binary resources are not supported")
	case b.Audio != nil:
		return event.Part{}, fmt.Errorf("this agent takes no audio")
	}
	return event.Part{}, fmt.Errorf("unknown content block")
}

// inputUpdates shows an input's items as the user's message.
func inputUpdates(items []event.Item) []acp.SessionUpdate {
	var out []acp.SessionUpdate
	for _, item := range items {
		if item.Type != event.ItemMessage {
			continue
		}
		for _, part := range item.Content {
			if block, ok := partBlock(part); ok {
				out = append(out, acp.UpdateUserMessage(block))
			}
		}
	}
	return out
}

// replyUpdates shows a model reply's message and reasoning. Its function calls show when the
// driver plans them (callUpdate), since a call the reply holds may never be planned. A reply whose
// token deltas the client already showed shows nothing more.
func replyUpdates(items []event.Item, shown bool) []acp.SessionUpdate {
	if shown {
		return nil
	}
	var out []acp.SessionUpdate
	for _, item := range items {
		switch item.Type {
		case event.ItemMessage:
			for _, part := range item.Content {
				if text := partText(part); text != "" {
					out = append(out, acp.UpdateAgentMessageText(text))
				}
			}
		case event.ItemReasoning:
			for _, part := range append(item.Summary, item.Content...) {
				if text := partText(part); text != "" {
					out = append(out, acp.UpdateAgentThoughtText(text))
				}
			}
		}
	}
	return out
}

// windowUpdates shows a checkpoint's window items, which stand for the conversation the
// checkpoint covers.
func windowUpdates(items []event.Item) []acp.SessionUpdate {
	var out []acp.SessionUpdate
	for _, item := range items {
		switch {
		case item.Type == event.ItemMessage && item.Role == event.RoleUser:
			out = append(out, inputUpdates([]event.Item{item})...)
		case item.Type == event.ItemMessage && item.Role == event.RoleAssistant, item.Type == event.ItemReasoning:
			out = append(out, replyUpdates([]event.Item{item}, false)...)
		case item.Type == event.ItemFunctionCall:
			out = append(out, acp.StartToolCall(acp.ToolCallId(item.CallID), item.Name,
				acp.WithStartName(item.Name), acp.WithStartKind(toolKind(item.Name)),
				acp.WithStartStatus(acp.ToolCallStatusPending), acp.WithStartRawInput(rawArgs(item.Arguments))))
		case item.Type == event.ItemFunctionCallOutput:
			var content []acp.ToolCallContent
			for _, part := range item.Output {
				if block, ok := partBlock(part); ok {
					content = append(content, acp.ToolContent(block))
				}
			}
			out = append(out, acp.UpdateToolCall(acp.ToolCallId(item.CallID),
				acp.WithUpdateStatus(acp.ToolCallStatusCompleted), acp.WithUpdateContent(content)))
		}
	}
	return out
}

// callUpdate shows a tool call's planning, start and result.
func callUpdate(ev event.Event) (acp.SessionUpdate, bool) {
	switch ev.Kind {
	case event.KindToolPlanned:
		p, err := event.Decode[event.ToolPlanned](ev.Body)
		if err != nil {
			return acp.SessionUpdate{}, false
		}
		opts := []acp.ToolCallStartOpt{acp.WithStartName(p.Name), acp.WithStartKind(toolKind(p.Name)), acp.WithStartStatus(acp.ToolCallStatusPending)}
		if json.Valid(p.Args) {
			opts = append(opts, acp.WithStartRawInput(p.Args))
		}
		return acp.StartToolCall(acp.ToolCallId(p.CallID), p.Name, opts...), true
	case event.KindToolStarted:
		st, err := event.Decode[event.ToolStarted](ev.Body)
		if err != nil {
			return acp.SessionUpdate{}, false
		}
		return acp.UpdateToolCall(acp.ToolCallId(st.CallID), acp.WithUpdateStatus(acp.ToolCallStatusInProgress)), true
	case event.KindToolResult:
		r, err := event.Decode[event.ToolResult](ev.Body)
		if err != nil {
			return acp.SessionUpdate{}, false
		}
		status := acp.ToolCallStatusCompleted
		if r.Status != event.StatusOK || r.Result.IsError {
			status = acp.ToolCallStatusFailed
		}
		content := make([]acp.ToolCallContent, 0, len(r.Result.Content))
		for _, c := range r.Result.Content {
			if block, ok := resultBlock(c); ok {
				content = append(content, acp.ToolContent(block))
			}
		}
		raw := resultOutput{Status: string(r.Status), ExitCode: r.ExitCode, StructuredContent: r.Result.StructuredContent}
		if r.OutputRef != nil {
			raw.OmittedBytes = r.OutputRef.Omitted
		}
		return acp.UpdateToolCall(acp.ToolCallId(r.CallID), acp.WithUpdateStatus(status), acp.WithUpdateContent(content), acp.WithUpdateRawOutput(raw)), true
	}
	return acp.SessionUpdate{}, false
}

// resultOutput is a tool_call_update's rawOutput: how the call ended, beside its content, and how
// many bytes of its output the log does not keep (the content's text says where they were).
type resultOutput struct {
	Status            string          `json:"status"`
	ExitCode          *int            `json:"exitCode,omitempty"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	OmittedBytes      int64           `json:"omittedBytes,omitempty"`
}

func partText(p event.Part) string {
	if p.Refusal != "" {
		return p.Refusal
	}
	return p.Text
}

func partBlock(p event.Part) (acp.ContentBlock, bool) {
	switch {
	case p.Type == "input_image" && p.ImageURL != "":
		if mime, data, ok := dataURL(p.ImageURL); ok {
			return acp.ImageBlock(data, mime), true
		}
		return acp.ResourceLinkBlock("image", p.ImageURL), true
	case partText(p) != "":
		return acp.TextBlock(partText(p)), true
	}
	return acp.ContentBlock{}, false
}

func resultBlock(c event.Content) (acp.ContentBlock, bool) {
	switch c.Type {
	case "text":
		return acp.TextBlock(c.Text), true
	case "image":
		return acp.ImageBlock(c.Data, c.MimeType), true
	case "audio":
		return acp.AudioBlock(c.Data, c.MimeType), true
	case "resource_link":
		return acp.ResourceLinkBlock(c.Name, c.URI), true
	}
	return acp.ContentBlock{}, false
}

// dataURL splits a base64 data URL into its media type and data.
func dataURL(url string) (mime, data string, ok bool) {
	rest, found := strings.CutPrefix(url, "data:")
	if !found {
		return "", "", false
	}
	mime, data, found = strings.Cut(rest, ";base64,")
	return mime, data, found
}

func rawArgs(arguments string) json.RawMessage {
	if json.Valid([]byte(arguments)) {
		return json.RawMessage(arguments)
	}
	return nil
}

// toolKind is the ACP kind a client draws a built-in tool's call as.
func toolKind(name string) acp.ToolKind {
	switch name {
	case "bash":
		return acp.ToolKindExecute
	case "read", "history":
		return acp.ToolKindRead
	case "write", "edit", "apply_patch":
		return acp.ToolKindEdit
	}
	return acp.ToolKindOther
}

// usage is a turn's usage as ACP reads it, nil for a turn that called no model.
func usage(u event.Usage) *acp.Usage {
	if u == (event.Usage{}) {
		return nil
	}
	out := &acp.Usage{
		InputTokens:  int64(u.Input),
		OutputTokens: int64(u.Output),
		TotalTokens:  int64(u.Input + u.Output + u.CacheRead + u.CacheWrite),
	}
	if u.CacheRead > 0 {
		out.CachedReadTokens = acp.Ptr(int64(u.CacheRead))
	}
	if u.CacheWrite > 0 {
		out.CachedWriteTokens = acp.Ptr(int64(u.CacheWrite))
	}
	if u.Reasoning > 0 {
		out.ThoughtTokens = acp.Ptr(int64(u.Reasoning))
	}
	return out
}

// updateMeta is the Legion _meta of a session/update: the committed event it shows, or, for a
// token delta, where the delta falls.
type updateMeta struct {
	seq        int64
	delta      *legionacp.Delta
	turn, step int
	source     string
	deliveryID string
	checkpoint bool
}

func (m updateMeta) meta() (acp.Meta, error) {
	var meta acp.Meta
	values := map[string]any{}
	if m.delta != nil {
		values[legionacp.KeyDelta] = m.delta
	} else {
		values[legionacp.KeySeq] = m.seq
	}
	if m.turn != 0 {
		values[legionacp.KeyTurn], values[legionacp.KeyStep] = m.turn, m.step
	}
	if m.source != "" {
		values[legionacp.KeySource] = m.source
	}
	if m.deliveryID != "" {
		values[legionacp.KeyDeliveryID] = m.deliveryID
	}
	if m.checkpoint {
		values[legionacp.KeyCheckpoint] = true
	}
	for key, v := range values {
		if err := meta.Set(key, v); err != nil {
			return nil, err
		}
	}
	return meta, nil
}

// sendUpdate sends the client update about sid with m as its Legion _meta.
func (c *conn) sendUpdate(ctx context.Context, sid uuid.UUID, update acp.SessionUpdate, m updateMeta) error {
	meta, err := m.meta()
	if err != nil {
		return err
	}
	return c.client().SessionUpdate(ctx, acp.SessionNotification{Meta: meta, SessionId: acp.SessionId(sid.String()), Update: update})
}

// replayer sends a session/load's replay: what the log holds, with no turn's end notified again
// and every input shown, the client's own included.
type replayer struct {
	c   *conn
	sid uuid.UUID
}

func (c *conn) newReplay(sid uuid.UUID) replayer { return replayer{c: c, sid: sid} }

func (r replayer) checkpoint(ctx context.Context, ev event.Event) error {
	cp, err := event.Decode[event.Checkpoint](ev.Body)
	if err != nil {
		return err
	}
	for _, u := range windowUpdates(cp.WindowItems) {
		if err := r.c.sendUpdate(ctx, r.sid, u, updateMeta{seq: ev.Seq, checkpoint: true}); err != nil {
			return err
		}
	}
	return nil
}

func (r replayer) event(ctx context.Context, ev event.Event) error {
	if err := ev.CheckLayout(); err != nil {
		return err
	}
	var updates []acp.SessionUpdate
	meta := updateMeta{seq: ev.Seq}
	switch ev.Kind {
	case event.KindInput:
		in, err := event.Decode[event.Input](ev.Body)
		if err != nil {
			return err
		}
		meta.source, meta.deliveryID = string(in.Source), in.DeliveryID
		updates = inputUpdates(in.Items)
	case event.KindModelReply:
		reply, err := event.Decode[event.ModelReply](ev.Body)
		if err != nil {
			return err
		}
		meta.turn, meta.step = reply.Turn, reply.Step
		updates = replyUpdates(reply.Items, false)
		if u, ok := historyFailureUpdate(reply); ok {
			updates = append(updates, u)
		}
	case event.KindCompactionFailed:
		if u, ok := historyRepairFailureUpdate(ev); ok {
			updates = append(updates, u)
		}
	default:
		if u, ok := callUpdate(ev); ok {
			updates = []acp.SessionUpdate{u}
		}
	}
	for _, u := range updates {
		if err := r.c.sendUpdate(ctx, r.sid, u, meta); err != nil {
			return err
		}
	}
	return nil
}

func historyFailureUpdate(reply event.ModelReply) (acp.SessionUpdate, bool) {
	if reply.Fault == nil || reply.Fault.HistoryRefusal != event.HistoryRefusedPlain {
		return acp.SessionUpdate{}, false
	}
	return acp.UpdateAgentMessageText("\n[The provider refused this context window. This turn stopped; the harness will try compaction when the next input arrives.]\n"), true
}

func historyRepairFailureUpdate(ev event.Event) (acp.SessionUpdate, bool) {
	failed, err := event.Decode[event.CompactionFailed](ev.Body)
	if err != nil || failed.HistoryRefusalSeq == 0 {
		return acp.SessionUpdate{}, false
	}
	return acp.UpdateAgentMessageText("\n[The configured compaction methods could not repair the refused context. The harness did not resend it.]\n"), true
}
