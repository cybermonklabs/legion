package answer

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// earlier is what the session holds of an answer's question from the runs before this one (the
// restart read, Request.Again): whether it holds the question's prompt at all; the first reply in
// form those runs' model made, nil where it made none; and the gh and dispatch calls of those runs
// whose results the session lacks, each one the daemon recorded and the session does not show
// among them.
type earlier struct {
	asked   bool
	reply   *form
	lacking []lackingCall
}

// lackingCall is a gh or dispatch call of an earlier run: its id in the session, which its result
// names, empty for a call the session does not show at all; the seq the engine gave it, which its
// record holds, 0 for a call the session shows that no record pairs with; its tool; its arguments
// as the model gave them (argsOf), or, for a call the session does not show, its record's
// arguments without the tool's own additions (asGiven) as their JSON array, the form argsOf gives;
// and the daemon's record of it (Request.Earlier), nil where no record pairs with it.
type lackingCall struct {
	id     string
	seq    int
	tool   string
	args   string
	record *store.AnswerToolCall
}

// recordedTool says whether tool is one whose calls the restart prompt gives with their records:
// gh's and dispatch's, which can write, and whose tools record each call before they run it
// (ghtool's and dispatchtool's StartAnswerToolCall).
func recordedTool(tool string) bool {
	return tool == store.ToolGH || tool == store.ToolDispatch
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
// (run.reply), or one the model made as the daemon stopped. It also takes each gh and dispatch call
// the part shows, and which of them hold a result: Oh My Pi's own result for a call it never handed
// over (omprpc.Message.NotHandedOver) marks that call as one no record is of, and the result Oh My
// Pi wrote when it withdrew a call (omprpc.Message.Withdrawn) is no result of the call.
//
// The engine numbered the calls Oh My Pi handed over, one seq each, every run from the highest seq
// the daemon had recorded before it (run.answer), and the tools recorded each call under its seq
// before they ran it. So the session's place of a call says nothing of its seq: a run cut after Oh
// My Pi handed a call over and before its session held that call's message (Oh My Pi commits each
// message_end on a queue its loop does not wait for, #queueMessageEndPersistence in
// agent-session.ts at the pin) leaves a record the session does not show, the next run numbering
// its calls after it, and a call Oh My Pi refused or answered itself, whose result the session
// does not hold, took no seq. The reader therefore pairs each call the part shows with the daemon's
// record of it (pairs), not with a seq it counts (result).
type earlierReader struct {
	req     Request
	mark    string
	offered map[string]bool
	// over is set once the question's part of the session has ended.
	over bool
	// calls are the gh and dispatch calls the question's part shows, in order; answered the call
	// ids it holds a result of, and notHanded the ids of the calls Oh My Pi never handed over.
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
			case er.offered[block.Name] && recordedTool(block.Name):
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

// result is what the reader found once every message is read: unless the part holds a reply in
// form, which ends the read with that reply and lists nothing, since the run then makes no call
// (run.converse), the gh and dispatch calls that lack their results, in seq order. Each call the
// part shows Oh My Pi handing over is paired with the first record not yet paired, in seq order, of
// its tool and of its arguments as the tool ran them (pairs); one the part shows with no result of
// its own is listed with the record it paired with, or with none and seq 0, after the recorded
// ones; and each gh and dispatch record that no call the part shows paired with is listed from its
// record, with no id and its record's arguments as the model gave them (asGiven), as their JSON
// array.
func (er *earlierReader) result() earlier {
	paired := make([]bool, len(er.req.Earlier))
	var lacking []lackingCall
	for _, call := range er.calls {
		if er.notHanded[call.id] {
			continue
		}
		for i, record := range er.req.Earlier {
			if !paired[i] && record.Tool == call.tool && pairs(call.args, record.Args) {
				paired[i] = true
				call.seq, call.record = record.Seq, &er.req.Earlier[i]
				break
			}
		}
		if !er.answered[call.id] {
			lacking = append(lacking, call)
		}
	}
	if er.found.reply != nil {
		return er.found
	}
	for i, record := range er.req.Earlier {
		if paired[i] || !recordedTool(record.Tool) {
			continue
		}
		args, _ := json.Marshal(asGiven(record.Args))
		lacking = append(lacking, lackingCall{seq: record.Seq, tool: record.Tool, args: string(args), record: &er.req.Earlier[i]})
	}
	slices.SortStableFunc(lacking, func(a, b lackingCall) int {
		if (a.seq == 0) != (b.seq == 0) {
			return cmp.Compare(b.seq, a.seq)
		}
		return cmp.Compare(a.seq, b.seq)
	})
	er.found.lacking = lacking
	return er.found
}

// pairs says whether args, a call's arguments as the model gave them (argsOf), are ran, a record's
// arguments, as its tool ran them: equal once the tool's own additions are taken out of ran
// (asGiven).
func pairs(args string, ran []string) bool {
	var given []string
	if json.Unmarshal([]byte(args), &given) != nil {
		return false
	}
	return slices.Equal(given, asGiven(ran))
}

// asGiven is a record's arguments without what the tools add to a write: a Legion footer gh's tool
// appends to a body after a blank line, or puts in a body of its own (`--body <footer>`, or `-f
// body=<footer>` for gh api, ghtool's withFooter), and the answer's mark dispatch's tool appends to
// a body after a blank line (dispatchtool's withMark). Every other argument is as the model gave it.
func asGiven(ran []string) []string {
	given := make([]string, 0, len(ran))
	for _, arg := range ran {
		if strings.HasPrefix(arg, ghtool.FooterMarker) || strings.HasPrefix(arg, "body="+ghtool.FooterMarker) {
			if n := len(given); n > 0 && (given[n-1] == "--body" || given[n-1] == "-f" || given[n-1] == "--field") {
				given = given[:n-1]
			}
			continue
		}
		for _, marker := range []string{"\n\n" + ghtool.FooterMarker, "\n\n" + intake.AnswerMarker} {
			if at := strings.Index(arg, marker); at >= 0 {
				arg = arg[:at]
			}
		}
		given = append(given, arg)
	}
	return given
}
