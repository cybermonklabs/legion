package answer

import (
	"strings"

	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// earlier is what the session holds of an answer's question from the runs before this one (the
// restart read, Request.Again): whether it holds the question's prompt at all; the first reply in
// form those runs' model made, nil where it made none; the seq the last of their tool calls took,
// as this run counts them; and the gh and dispatch calls among those whose results the session
// lacks.
type earlier struct {
	asked   bool
	reply   *form
	seq     int
	lacking []lackingCall
}

// lackingCall is a gh or dispatch call of an earlier run: its id in the session, which its result
// names; the seq the run gave it; its tool; its arguments as the model gave them; and, once it is
// known to lack its result in the session, the daemon's record of it (Request.Earlier's under that
// seq and tool), nil where the daemon holds none.
type lackingCall struct {
	id     string
	seq    int
	tool   string
	args   string
	record *store.AnswerToolCall
}

// earlierReader reads the session's messages, in order (omprpc.Client.EachMessage), for what the
// earlier runs of req's question left in it.
//
// The question's part of the session opens at the first user message whose text opens with the
// question's mark (questionMark), the first run's prompt, and runs to the first later user message
// opening with another question's mark, another question's prompt, or to the session's end; a
// later run's prompt (continuationText) carries the same mark, and any other user message (Oh My
// Pi's own reminder to go on, the agent's own work) leaves it open. Within it the reader takes the
// first reply in form, which ends it: the reply the engine took, left pending and then withdrawn
// (run.reply), or one the model made as the daemon stopped. Each other call of a tool the request
// offers takes the next seq, as run.startTool numbered it as Oh My Pi handed the calls over in
// their order, a call of a tool the request does not offer taking none; each run goes on from the
// seq the reader counted before it (run.converse), so every run's calls are counted as their run
// numbered them, but for calls Oh My Pi never handed over, which come only at the end of a run cut
// off and then count with no record. A call lacks its result where the session holds no result
// for it, or only the one Oh My Pi wrote itself when it withdrew the call (omprpc.Message.Withdrawn).
type earlierReader struct {
	req     Request
	mark    string
	offered map[string]bool
	// over is set once the question's part of the session has ended.
	over bool
	// calls are the gh and dispatch calls of the question's part, in order, and answered the call
	// ids it holds a result of.
	calls    []lackingCall
	answered map[string]bool
	found    earlier
}

func newEarlierReader(req Request) *earlierReader {
	offered := map[string]bool{}
	for _, t := range req.offeredTools() {
		offered[t.name] = true
	}
	return &earlierReader{req: req, mark: questionMark(req.Question.ID), offered: offered, answered: map[string]bool{}}
}

// take reads one message of the session.
func (er *earlierReader) take(message omprpc.Message) error {
	if er.over {
		return nil
	}
	switch message.Role {
	case omprpc.RoleUser:
		text := message.Text()
		switch {
		case text == er.mark || strings.HasPrefix(text, er.mark+"\n"):
			er.found.asked = true
		case er.found.asked && strings.HasPrefix(text, markOpening):
			er.over = true
		}
	case omprpc.RoleAssistant:
		if !er.found.asked {
			return nil
		}
		for _, block := range message.Blocks() {
			if block.Type != omprpc.BlockToolCall {
				continue
			}
			switch {
			case block.Name == replyTool:
				if f, err := parseReply(block.Arguments, er.req.MayAskNothing); err == nil {
					er.found.reply, er.over = &f, true
					return nil
				}
			case er.offered[block.Name]:
				er.found.seq++
				if block.Name == store.ToolGH || block.Name == store.ToolDispatch {
					er.calls = append(er.calls, lackingCall{id: block.ID, seq: er.found.seq, tool: block.Name, args: argsOf(block.Arguments)})
				}
			}
		}
	case omprpc.RoleToolResult:
		if er.found.asked && !message.Withdrawn() {
			er.answered[message.ToolCallID] = true
		}
	}
	return nil
}

// result is what the reader found once every message is read: the calls that lack their results,
// each with the daemon's record of it, under its seq and of its tool.
func (er *earlierReader) result() earlier {
	if er.found.reply != nil {
		return er.found
	}
	recorded := map[int]store.AnswerToolCall{}
	for _, call := range er.req.Earlier {
		recorded[call.Seq] = call
	}
	for _, call := range er.calls {
		if er.answered[call.id] {
			continue
		}
		if record, ok := recorded[call.seq]; ok && record.Tool == call.tool {
			call.record = &record
		}
		er.found.lacking = append(er.found.lacking, call)
	}
	return er.found
}
