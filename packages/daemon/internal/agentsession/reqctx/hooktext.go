package reqctx

import (
	"fmt"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
)

const hookTextLimit = 10000

func hookItem(seq int64, h event.HookRan) (event.Item, bool) {
	text := h.Context
	if h.Event == string(hooks.Stop) && h.Verdict == hooks.VerdictContinue && h.Reason != "" {
		if text != "" {
			text += "\n"
		}
		text += h.Reason
	}
	if text == "" {
		return event.Item{}, false
	}
	var chars int
	for offset := range text {
		if chars == hookTextLimit {
			text = fmt.Sprintf("%s\n… %d more characters in event %d, readable with the history tool", text[:offset], utf8.RuneCountInString(text[offset:]), seq)
			break
		}
		chars++
	}
	return event.Item{Type: event.ItemMessage, Role: event.RoleUser,
		Content: event.Parts{{Type: "input_text", Text: text}}}, true
}
