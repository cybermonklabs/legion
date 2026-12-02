package answer

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// earlier is what the session holds of an answer's question from the runs before this one (the
// restart read, Request.Again): whether it holds the question's prompt at all; the first reply in
// form those runs' model made, nil where it made none; the seq the last of the calls it shows Oh
// My Pi handing over took, as the engine numbered them; and the gh and dispatch calls of those runs
// whose results the session lacks, each one the daemon recorded and the session does not show
// among them.
type earlier struct {
	asked   bool
	reply   *form
	seq     int
	lacking []lackingCall
}

// lackingCall is a gh or dispatch call of an earlier run: its id in the session, which its result
// names, empty for a call the session does not show at all; the seq the run gave it; its tool; its
// arguments as the model gave them (argsOf), or, for a call the session does not show, its
// record's arguments as their JSON array, the form argsOf gives; and the daemon's record of it
// (Request.Earlier's under that seq and of that tool), nil where the daemon holds none.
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
// (run.reply), or one the model made as the daemon stopped. The other calls of the tools the request
// offers are numbered as run.startTool numbered them: each call Oh My Pi handed over takes the next
// seq, in their order, one the engine then refused itself (the last allowed model call's, a write
// while paused) among them, and a call Oh My Pi never handed over takes none: one whose arguments
// it refused itself, one it answered itself as not run for a model call that failed and that it
// tried again, and one an abort reached before it started (omprpc.Message.NotHandedOver). A call of
// a tool the request does not offer takes none either. Each run goes on from the seq the reader
// counted before it (run.converse), so the calls of every run are counted as their run numbered
// them. A gh or dispatch call lacks its result where the session holds no result for it, or only
// the one Oh My Pi wrote itself when it withdrew the call (omprpc.Message.Withdrawn), and it is
// given with the daemon's record of its own seq and tool (Request.Earlier), which its tool wrote
// before it ran the call (ghtool's and dispatchtool's StartAnswerToolCall). Every gh and dispatch
// call the daemon recorded that the session does not show under its seq, Oh My Pi having been
// ended before its session held the call (it commits each message_end on a queue its loop does not
// wait for, #queueMessageEndPersistence in agent-session.ts at the pin), lacks its result too: the
// record is all that shows the call was made, so the reader lists the call from it (result) and the
// model is told of it rather than making it again.
type earlierReader struct {
	req     Request
	mark    string
	offered map[string]bool
	// over is set once the question's part of the session has ended.
	over bool
	// calls are the calls of the offered tools the question's part shows, in order; answered the
	// call ids it holds a result of, and notHanded the ids of the calls Oh My Pi never handed over.
	calls     []lackingCall
	answered  map[string]bool
	notHanded map[string]bool
	found     earlier
}

func newEarlierReader(req Request) *earlierReader {
	offered := map[string]bool{}
	for _, t := range req.offeredTools() {
		offered[t.name] = true
	}
	return &earlierReader{req: req, mark: questionMark(req.Question.ID), offered: offered, answered: map[string]bool{}, notHanded: map[string]bool{}}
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
				er.calls = append(er.calls, lackingCall{id: block.ID, tool: block.Name, args: argsOf(block.Arguments)})
			}
		}
	case omprpc.RoleToolResult:
		switch {
		case !er.found.asked:
		case message.NotHandedOver():
			er.notHanded[message.ToolCallID] = true
		case !message.Withdrawn():
			er.answered[message.ToolCallID] = true
		}
	}
	return nil
}

// result is what the reader found once every message is read: the seq of the last call the
// question's part shows Oh My Pi handing over, each call numbered as take's doc says; and, unless
// the part holds a reply in form, which ends the read with that reply and lists nothing, since the
// run then makes no call (run.converse), the gh and dispatch calls that lack their results, in seq
// order: each the part shows with no result of its own, given with the daemon's record of its seq
// where that record is of its tool, and each gh and dispatch call the daemon recorded
// (Request.Earlier) that no call the part shows matches by seq and tool, listed from its record,
// with no id and its record's arguments as their JSON array. A call the part shows whose seq the
// daemon recorded for another tool is given with no record, and that record is listed of its own.
func (er *earlierReader) result() earlier {
	recorded := map[int]store.AnswerToolCall{}
	for _, call := range er.req.Earlier {
		recorded[call.Seq] = call
	}
	shown := map[int]bool{}
	var lacking []lackingCall
	seq := 0
	for _, call := range er.calls {
		if er.notHanded[call.id] {
			continue
		}
		seq++
		call.seq = seq
		if record, ok := recorded[seq]; ok && record.Tool == call.tool {
			shown[seq] = true
			call.record = &record
		}
		if (call.tool == store.ToolGH || call.tool == store.ToolDispatch) && !er.answered[call.id] {
			lacking = append(lacking, call)
		}
	}
	er.found.seq = seq
	if er.found.reply != nil {
		return er.found
	}
	for _, record := range er.req.Earlier {
		if shown[record.Seq] || (record.Tool != store.ToolGH && record.Tool != store.ToolDispatch) {
			continue
		}
		args, _ := json.Marshal(record.Args)
		lacking = append(lacking, lackingCall{seq: record.Seq, tool: record.Tool, args: string(args), record: &record})
	}
	slices.SortStableFunc(lacking, func(a, b lackingCall) int { return cmp.Compare(a.seq, b.seq) })
	er.found.lacking = lacking
	return er.found
}
