package answer

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/omprpc"
)

type earlier struct {
	asked bool
	reply *form
}

type earlierReader struct {
	req   Request
	mark  string
	over  bool
	found earlier
}

func newEarlierReader(req Request) *earlierReader {
	return &earlierReader{req: req, mark: questionMark(req.Question.ID)}
}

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

func (er *earlierReader) result() earlier { return er.found }
