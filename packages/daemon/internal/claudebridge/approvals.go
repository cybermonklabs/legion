package claudebridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const inboxApprovalVariable = "LEGION_CLAUDE_INBOX_APPROVALS"

type approvalActor struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

type toolApproval struct {
	ID            string          `json:"id"`
	TurnID        string          `json:"turnId"`
	ToolCallID    string          `json:"toolCallId"`
	ToolName      string          `json:"toolName"`
	Input         json.RawMessage `json:"input"`
	AcceptsReason bool            `json:"acceptsReason"`
	State         string          `json:"state"`
	Decider       *approvalActor  `json:"decider,omitempty"`
	Reason        string          `json:"reason,omitempty"`
}

type approvalReport struct {
	ID       string       `json:"id"`
	Approval toolApproval `json:"approval"`
}

type approvalCommand struct {
	Kind      string        `json:"kind"`
	ID        string        `json:"id"`
	Until     int64         `json:"until"`
	TurnID    string        `json:"turnId"`
	RequestID string        `json:"requestId"`
	Decision  string        `json:"decision"`
	Reason    string        `json:"reason"`
	Actor     approvalActor `json:"actor"`
}

type approvalEvent struct {
	watch   *inboxWatch
	command approvalCommand
}

type approvalPeer struct {
	parent int
	entry  string
}

// Only the Envoy MCP child of this Claude process may hold the duplex watch.
// Knowing the inbox path (also inherited by tools) is not authorization.
func identifyApprovalPeer(conn net.Conn) (peer approvalPeer) {
	socket, ok := conn.(*net.UnixConn)
	if !ok {
		return peer
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return peer
	}
	var pid int
	if err := raw.Control(func(fd uintptr) { pid = approvalPeerPID(int(fd)) }); err != nil || pid <= 0 {
		return peer
	}
	return approvalProcess(pid)
}

func approvalEntry(args []string) string {
	var stdio bool
	var entry string
	for i, arg := range args {
		if arg == "--permission-prompt-tool=stdio" || arg == "--permission-prompt-tool" && i+1 < len(args) && args[i+1] == "stdio" {
			stdio = true
		}
		if arg == "--plugin-dir" && i+1 < len(args) && entry == "" {
			entry = filepath.Join(args[i+1], "dist", "envoy-channel.js")
		}
	}
	if !stdio {
		return ""
	}
	return entry
}

type nativeApproval struct {
	request    toolApproval
	response   string
	actor      approvalActor
	reason     string
	reasonSeen bool
}

type approvalSession struct {
	peer    approvalPeer
	watch   *inboxWatch
	until   time.Time
	expires <-chan time.Time
	pending map[string]*nativeApproval
	seen    map[string]bool
}

func (b *bridge) openApprovalWatch(w *inboxWatch) {
	a := &b.approvals
	if a.watch != nil || a.peer.entry == "" || a.peer != w.peer || b.cfg.SessionID != w.session || b.claudeExited {
		close(w.dropped)
		return
	}
	a.watch = w
	w.updates <- InboxAnswer{ID: w.id, OK: true}
}

func (b *bridge) approvalReady() bool {
	a := &b.approvals
	if a.watch == nil || !time.Now().Before(a.until) || b.claudeExited || b.toClaude.closed || b.toClaude.stalled {
		return false
	}
	select {
	case <-a.watch.peerGone:
		return false
	default:
		return true
	}
}

func (b *bridge) revokeSurface() {
	a := &b.approvals
	a.expires, a.until = nil, time.Time{}
	for id, pending := range a.pending {
		if pending.response == "" {
			pending.response = "cancel"
			b.refuseControl(id)
		}
	}
}

func (b *bridge) sendApprovalUpdate(line any) {
	w := b.approvals.watch
	if w == nil {
		return
	}
	select {
	case w.updates <- line:
	default:
		close(w.dropped)
		b.closeWatch(w)
		b.log.Print("closing an approval watch that stopped reading")
	}
}

func (b *bridge) approvalControl(w *inboxWatch, command approvalCommand) {
	a := &b.approvals
	if a.watch != w || w == nil {
		return
	}
	switch command.Kind {
	case "surface":
		until := time.UnixMilli(command.Until)
		remaining := time.Until(until)
		if remaining <= 0 || remaining > 30*time.Second {
			b.revokeSurface()
			return
		}
		if !a.until.IsZero() && !b.approvalReady() {
			b.revokeSurface()
		}
		a.until, a.expires = until, b.cfg.clock().After(remaining)
	case "decision":
		outcome := "refused"
		if b.submitApproval(command) {
			outcome = "submitted"
		}
		b.sendApprovalUpdate(InboxAnswer{ID: command.ID, OK: true, Outcome: outcome})
	}
}

func (b *bridge) submitApproval(c approvalCommand) bool {
	p := b.approvals.pending[c.RequestID]
	if p == nil || p.response != "" || c.ID == "" || c.TurnID != p.request.TurnID || b.turn != c.TurnID ||
		c.Actor.Kind != "person" || strings.TrimSpace(c.Actor.Name) == "" || !b.approvalReady() || b.pendingStop != nil {
		return false
	}
	result := map[string]any{"toolUseID": p.request.ToolCallID}
	switch c.Decision {
	case "approve":
		if c.Reason != "" {
			return false
		}
		result["behavior"], result["updatedInput"] = "allow", p.request.Input
	case "deny":
		message := c.Reason
		if message == "" {
			message = "The user denied this tool call."
		}
		result["behavior"], result["message"] = "deny", message
	default:
		return false
	}
	// This loop also consumes Stop, control_cancel_request and native tool results.
	// Reserve the request here, but do not settle it on a successful write.
	p.response, p.actor, p.reason = c.Decision, c.Actor, c.Reason
	b.writeClaude(map[string]any{"type": "control_response", "response": map[string]any{
		"subtype": "success", "request_id": c.RequestID, "response": result}})
	return !b.toClaude.stalled
}

func (b *bridge) refuseControl(id string) {
	b.log.Printf("refusing Claude Code's control request %s", id)
	b.writeClaude(map[string]any{"type": "control_response", "response": map[string]string{
		"subtype": "error", "request_id": id, "error": "the Legion Claude Code bridge serves no control request"}})
}

func (b *bridge) requestApproval(id string, raw json.RawMessage) bool {
	a := &b.approvals
	if a.seen[id] {
		return true
	}
	if !b.approvalReady() {
		return false
	}
	var r struct {
		Subtype   string          `json:"subtype"`
		Name      string          `json:"tool_name"`
		ToolUseID string          `json:"tool_use_id"`
		Input     json.RawMessage `json:"input"`
	}
	if id == "" || b.turn == "" || b.pendingStop != nil || json.Unmarshal(raw, &r) != nil || r.Subtype != "can_use_tool" ||
		r.ToolUseID == "" || len(r.Input) == 0 || r.Input[0] != '{' {
		return false
	}
	if !slices.Contains([]string{"Bash", "Write", "Edit", "MultiEdit", "NotebookEdit"}, r.Name) && !strings.HasPrefix(r.Name, "mcp__") {
		return false
	}
	if a.seen == nil {
		a.seen = make(map[string]bool)
		a.pending = make(map[string]*nativeApproval)
	}
	a.seen[id] = true
	req := toolApproval{ID: id, TurnID: b.turn, ToolCallID: r.ToolUseID, ToolName: r.Name, Input: r.Input, AcceptsReason: true, State: "pending"}
	if !b.saveApproval(req) {
		return false
	}
	a.pending[id] = &nativeApproval{request: req}
	b.sendApprovalUpdate(approvalReport{ID: a.watch.id, Approval: req})
	return true
}

func (b *bridge) saveApproval(approval toolApproval) bool {
	if err := b.appendApproval(approval); err != nil {
		b.log.Printf("could not record Claude Code's tool request %s: %v", approval.ID, err)
		return false
	}
	return true
}

func (b *bridge) appendApproval(approval toolApproval) error {
	session := b.cfg.SessionID
	if session == "" || filepath.Base(session) != session {
		return errors.New("invalid Claude session id")
	}
	config := envValue(b.cfg.Env, "CLAUDE_CONFIG_DIR")
	if config == "" {
		home := envValue(b.cfg.Env, "HOME")
		if home == "" {
			return errors.New("missing Claude configuration directory")
		}
		config = filepath.Join(home, ".claude")
	}
	dir := filepath.Join(config, "projects")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, "."+session+".envoy-approvals.jsonl"),
		os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(file).Encode(approval)
	return errors.Join(err, file.Close())
}

func (b *bridge) settleApproval(id, state, source string) {
	p := b.approvals.pending[id]
	if p == nil {
		return
	}
	delete(b.approvals.pending, id)
	result := p.request
	result.State = state
	switch {
	case state == "cancelled" || state == "unknown":
	case source == "terminal":
		result.Decider = &approvalActor{Kind: "terminal"}
	case source == "config" || source == "hook":
	case state == "approved" && p.response == "approve" || state == "denied" && p.response == "deny":
		result.Decider = &p.actor
		if state == "denied" && p.reasonSeen {
			result.Reason = p.reason
		}
	}
	b.saveApproval(result)
	if w := b.approvals.watch; w != nil {
		b.sendApprovalUpdate(approvalReport{ID: w.id, Approval: result})
	}
}

type toolResultMeta struct {
	ID         string `json:"id"`
	Permission struct {
		Decision string `json:"decision"`
		Source   string `json:"source"`
	} `json:"permission_decision"`
}

func (b *bridge) approvalResults(message, metadata json.RawMessage) {
	if len(b.approvals.pending) == 0 {
		return
	}
	var m struct {
		Content []struct {
			Type      string          `json:"type"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
		} `json:"content"`
	}
	if json.Unmarshal(message, &m) != nil {
		return
	}
	meta := decoded[[]toolResultMeta](metadata)
	for _, block := range m.Content {
		if block.Type != "tool_result" {
			continue
		}
		var decision, source string
		for _, item := range meta {
			if item.ID == block.ToolUseID {
				decision, source = item.Permission.Decision, item.Permission.Source
				break
			}
		}
		for id, p := range b.approvals.pending {
			if p.request.ToolCallID != block.ToolUseID {
				continue
			}
			if p.response == "deny" && p.reason != "" && block.IsError {
				p.reasonSeen = denialIncludes(block.Content, p.reason)
			}
			switch {
			case decision == "cancel" || decision == "cancelled" || source == "timeout":
				b.settleApproval(id, "cancelled", "")
			case decision == "accept" || decision == "allow":
				b.settleApproval(id, "approved", source)
			case p.response == "cancel" && (decision == "reject" || decision == "deny"):
				b.settleApproval(id, "cancelled", "")
			case decision == "reject" || decision == "deny":
				b.settleApproval(id, "denied", source)
			case decision == "" && !block.IsError && len(block.Content) > 0 && p.response == "approve":
				b.settleApproval(id, "approved", source)
			case p.response == "":
				// No longer waiting, even if permission_denials arrives only at turn end.
				p.response = "ended"
			}
		}
	}
}

func denialIncludes(content json.RawMessage, reason string) bool {
	if bytes.HasPrefix(content, []byte(`"`)) {
		return strings.Contains(decoded[string](content), reason)
	}
	for _, block := range decoded[[]contentBlock](content) {
		if block.Type == "text" && strings.Contains(block.Text, reason) {
			return true
		}
	}
	return false
}

func (b *bridge) finishApprovals(res resultLine) {
	if len(b.approvals.pending) > 0 {
		var denials []struct {
			ToolUseID string `json:"tool_use_id"`
		}
		_ = json.Unmarshal(res.denials, &denials)
		for id, p := range b.approvals.pending {
			state := "unknown"
			if res.interrupted() {
				state = "cancelled"
			} else {
				for _, denial := range denials {
					if denial.ToolUseID == p.request.ToolCallID {
						state = "denied"
						if p.response == "cancel" {
							state = "cancelled"
						}
						break
					}
				}
			}
			b.settleApproval(id, state, "")
		}
	}
}
