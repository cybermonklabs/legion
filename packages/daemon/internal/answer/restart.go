package answer

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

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
// names, empty for a call the session does not show at all; the run that made it, the one the last
// prompt of the question before it names (runOfPrompt); its tool; its arguments as the model gave
// them (argsOf), or, for a call the session does not show, its record's arguments as its tool ran
// them, as their JSON array, the form argsOf gives; and the daemon's record of it
// (Request.Earlier), the record of its tool, id and run, whose seq the restart prompt numbers it
// by, nil for a call the session shows that no record of its run has the id of, which did not run
// (recordedCallsText).
type lackingCall struct {
	id     string
	run    time.Time
	tool   string
	args   string
	record *store.AnswerToolCall
}

// callKey names a call the session shows: the run that made it, by its name's microseconds, and
// its id, which Oh My Pi keeps unique within one run alone.
type callKey struct {
	run int64
	id  string
}

func keyOf(run time.Time, id string) callKey { return callKey{run: run.UnixMicro(), id: id} }

// recordedTool says whether tool is one whose calls the restart prompt gives with their records:
// gh's and dispatch's, which can write.
func recordedTool(tool string) bool {
	return tool == store.ToolGH || tool == store.ToolDispatch
}

// earlierReader reads the session's messages, in order (omprpc.Client.EachMessage), for what the
// earlier runs of req's question left in it.
//
// The question's part of the session opens at the first user message whose text opens with the
// question's mark (questionMark), the first run's prompt, and runs to the first later user message
// opening with another question's mark, another question's prompt, or to the session's end; a
// later run's prompt (continuationText, or promptText where the session did not show the question)
// carries the same mark, and any other user message (Oh My Pi's own reminder to go on, the agent's
// own work) leaves it open. Each prompt of the question names its run (runOfPrompt): the zero time
// for the first run, a later run's start time on its second line. Oh My Pi commits a run's prompt
// before any message of the run (it emits the prompt's message_end before the run's first model
// call, and commits each message_end in that order, #queueMessageEndPersistence in
// agent-session.ts at the pin), so each call the part shows belongs to the run of the last prompt
// before it. Within the part the reader takes the first reply in form, which ends it: the reply
// the engine took, left pending and then withdrawn (run.reply), or one the model made as the
// daemon stopped. It also takes each gh and dispatch call the part shows, with its run, and which
// of them hold a result. The result Oh My Pi wrote when it withdrew a call
// (omprpc.Message.Withdrawn) is no result of the call; any other result is, one Oh My Pi wrote
// itself for a call it never handed over included, such as its refusal of the call's arguments: no
// record has that call's id and run.
//
// The engine numbered the calls Oh My Pi handed over, one seq each, every run from the highest seq
// the daemon had recorded before it (run.answer), and the tools recorded each call under its seq,
// with the id of the tool call its host_tool_call names (store.AnswerToolCall.CallID) and the
// run's name (store.AnswerToolCall.RunStarted), before they ran it. That id is the one the session
// writes for the call, in its tool-call block and in its result, while the session's place of a
// call says nothing of its seq: a run cut after Oh My Pi handed a call over and before its session
// held that call's message leaves a record the session does not show, the next run numbering its
// calls after it, and a call Oh My Pi refused or answered itself took no seq. Nor do a call's
// arguments name its record: the session keeps the arguments the model gave, which Oh My Pi may
// repair before it hands the call over, and the tools add a Legion footer or the answer's mark to
// a body they run. Nor does the id alone: Oh My Pi keeps an id unique within one run, and a
// provider that numbers its calls can give a later run's call an earlier run's id. The reader
// therefore pairs each call the part shows with the record of its tool, its id and its run; a run
// cut before its session held its prompt names no prompt the part shows, so no shown call pairs
// with its records.
type earlierReader struct {
	req  Request
	mark string
	// over is set once the question's part of the session has ended, and run is the run the last
	// prompt of the question named.
	over bool
	run  time.Time
	// calls are the gh and dispatch calls the question's part shows, in order, and answered the
	// calls it holds a result of.
	calls    []lackingCall
	answered map[callKey]bool
	found    earlier
}

func newEarlierReader(req Request) *earlierReader {
	return &earlierReader{req: req, mark: questionMark(req.Question.ID), answered: map[callKey]bool{}}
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
			er.found.asked, er.run = true, runOfPrompt(text)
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
			case recordedTool(block.Name):
				er.calls = append(er.calls, lackingCall{id: block.ID, run: er.run, tool: block.Name, args: argsOf(block.Arguments)})
			}
		}
	case omprpc.RoleToolResult:
		if er.found.asked && !message.Withdrawn() {
			er.answered[keyOf(er.run, message.ToolCallID)] = true
		}
	}
	return nil
}

// result is what the reader found once every message is read: unless the part holds a reply in
// form, which ends the read with that reply and lists nothing, since the run then makes no call
// (run.converse), the gh and dispatch calls that lack their results. Each call the part shows is
// paired with the record of its tool, its id and its run, and with no other, each record with one
// call at most (the store keeps one record of a question, run and id, answer_tool_calls_run_call).
// A call the part shows with no result of its own is listed with the record it paired with, or
// with none; and each gh and dispatch record that no call the part shows paired with is listed
// from its record, with no id and its record's arguments as its tool ran them, as their JSON
// array, with `<`, `>` and `&` as they are, as Oh My Pi writes a call's arguments (argsArray). The
// calls listed with a record come first, in the order of their records' seqs, then those with
// none, in the session's order.
func (er *earlierReader) result() earlier {
	if er.found.reply != nil {
		return er.found
	}
	paired := make([]bool, len(er.req.Earlier))
	var recorded, unrecorded []lackingCall
	for _, call := range er.calls {
		for i, record := range er.req.Earlier {
			if !paired[i] && record.Tool == call.tool && record.CallID == call.id && record.RunStarted.Equal(call.run) {
				paired[i], call.record = true, &er.req.Earlier[i]
				break
			}
		}
		switch {
		case er.answered[keyOf(call.run, call.id)]:
		case call.record != nil:
			recorded = append(recorded, call)
		default:
			unrecorded = append(unrecorded, call)
		}
	}
	for i, record := range er.req.Earlier {
		if paired[i] || !recordedTool(record.Tool) {
			continue
		}
		recorded = append(recorded, lackingCall{tool: record.Tool, args: argsArray(record.Args), record: &er.req.Earlier[i]})
	}
	slices.SortStableFunc(recorded, func(a, b lackingCall) int { return cmp.Compare(a.record.Seq, b.record.Seq) })
	er.found.lacking = append(recorded, unrecorded...)
	return er.found
}

// argsArray is args as a JSON array of strings, with no character escaped for HTML: the `<` of a
// body's Legion footer or mark stays `<`, as the tools wrote it, and is not escaped to `\u003c`.
func argsArray(args []string) string {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(args)
	return strings.TrimSuffix(b.String(), "\n")
}
