package answer

import (
	"strings"

	"github.com/sjawhar/legion/daemon/internal/omprpc"
)

// earlier is what the session holds of an answer's question from the runs before this one (the
// restart read, Request.Again): whether it holds the question's prompt at all, and the first reply
// in form those runs' model made, nil where it made none. What those runs' tool calls did is the
// daemon's records of them (Request.Earlier), which the next prompt gives whole
// (recordedCallsText): the read pairs no call the session shows with a record.
type earlier struct {
	asked bool
	reply *form
}

// earlierReader reads the session's messages, in order (omprpc.Client.EachMessage), for what the
// earlier runs of req's question left in it.
//
// The question's part of the session opens at the first user message whose text opens with the
// question's mark (questionMark), the first run's prompt, and runs to the first later user message
// opening with another question's mark, another question's prompt, or to the session's end; a
// later run's prompt (continuationText, or promptText where the session did not show the question)
// carries the same mark, and any other user message (Oh My Pi's own reminder to go on, the agent's
// own work) leaves it open. Within it the reader takes the first reply in form, which ends it: the
// reply the engine took, left pending and then withdrawn (run.reply), or one the model made as the
// daemon stopped.
type earlierReader struct {
	req  Request
	mark string
	// over is set once the question's part of the session has ended.
	over  bool
	found earlier
}

func newEarlierReader(req Request) *earlierReader {
	return &earlierReader{req: req, mark: questionMark(req.Question.ID)}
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
			if block.Type != omprpc.BlockToolCall || block.Name != replyTool {
				continue
			}
			if f, err := parseReply(block.Arguments, er.req.MayAskNothing); err == nil {
				er.found.reply, er.over = &f, true
				return nil
			}
		}
	}
	return nil
}

// result is what the reader found once every message is read.
func (er *earlierReader) result() earlier { return er.found }
