package contracts

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

func ContainsMention(body, trigger string) bool {
	body = strings.ToLower(body)
	trigger = strings.ToLower(strings.TrimSpace(trigger))
	if body == "" || trigger == "" {
		return false
	}
	idx := strings.Index(body, trigger)
	for idx >= 0 {
		if mentionEdge(body, idx, idx+len(trigger)) {
			return true
		}
		next := idx + len(trigger)
		if next >= len(body) {
			return false
		}
		more := strings.Index(body[next:], trigger)
		if more < 0 {
			return false
		}
		idx = next + more
	}
	return false
}
func mentionEdge(body string, start, end int) bool {
	return mentionLeft(body, start) && mentionRight(body, end)
}
func mentionLeft(body string, idx int) bool { return idx == 0 || !mentionWord(rune(body[idx-1])) }
func mentionRight(body string, idx int) bool {
	return idx >= len(body) || !mentionWord(rune(body[idx]))
}
func mentionWord(ch rune) bool {
	return ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '@' || ch == '.'
}
func addCappedBody(data map[string]string, body string) {
	capped, truncated := capBody(body)
	data["body"] = capped
	if truncated {
		data["body_truncated"] = "true"
	}
}

// markLegionFooter reads the uncapped body: the body cap can cut off its trailing footer.
func markLegionFooter(data map[string]string, body string) {
	if strings.Contains(body, "<!-- legion:") {
		data["legion_footer"] = "true"
	}
}

// payloadJSON omits empty members and caps every copied string, even fields GitHub normally bounds.
func payloadJSON(data map[string]string) string {
	for key, value := range data {
		if value == "" {
			delete(data, key)
		} else {
			data[key] = truncateWithEllipsis(value, maxEnvelopeTextRunes)
		}
	}
	out, _ := json.Marshal(data)
	return string(out)
}
func first(s string, maxRunes int) string {
	return truncateWithEllipsis(FirstNonEmptyLine(s), maxRunes)
}

// FirstNonEmptyLine is the first line holding a word, without leading space, tab or carriage return.
func FirstNonEmptyLine(s string) string {
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimLeft(line, " \t\r")
		if strings.TrimSpace(line) != "" {
			return line
		}
	}
	return ""
}

// OneLineSummary caps the first non-empty line at 160 runes, including its ellipsis.
func OneLineSummary(s string) string {
	line := FirstNonEmptyLine(s)
	runes := []rune(line)
	if len(runes) <= 160 {
		return line
	}
	return string(runes[:159]) + "…"
}
func truncateWithEllipsis(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	if maxRunes <= 0 {
		return "…"
	}
	return string([]rune(s)[:maxRunes]) + "…"
}

// maxEnvelopeTextRunes bounds every copied webhook field so the envelope fits NATS' payload cap.
// Bodies are cut without ellipsis and carry body_truncated; other strings use an ellipsis.
const maxEnvelopeTextRunes = 2048

func capBody(s string) (string, bool) {
	runes := []rune(s)
	if len(runes) <= maxEnvelopeTextRunes {
		return s, false
	}
	return string(runes[:maxEnvelopeTextRunes]), true
}
func shortSHA(sha string) string {
	runes := []rune(sha)
	if len(runes) <= 7 {
		return sha
	}
	return string(runes[:7])
}

type slackTextWalk struct {
	text     string
	runes    int
	ownWords map[string]struct{}
	own      string
}

func (w *slackTextWalk) full() bool { return w.runes > maxEnvelopeTextRunes }
func (w *slackTextWalk) take(piece string) {
	if w.full() || strings.TrimSpace(piece) == "" {
		return
	}
	if _, own := w.ownWords[piece]; own {
		return
	}
	if w.text == "" {
		w.text = piece
		w.runes = utf8.RuneCountInString(piece)
	} else {
		w.text += "\n" + piece
		w.runes += 1 + utf8.RuneCountInString(piece)
	}
}
func (w *slackTextWalk) takeOwn(own string) {
	w.take(own)
	if strings.TrimSpace(own) == "" {
		return
	}
	w.ownWords = map[string]struct{}{own: {}}
	for _, line := range strings.Split(own, "\n") {
		if strings.TrimSpace(line) != "" {
			w.ownWords[line] = struct{}{}
		}
	}
}
func (w *slackTextWalk) walk(node *slackNode) {
	if w.full() {
		return
	}
	slackWalkPieces(node, w.own, func(piece string) bool { w.take(piece); return !w.full() })
}
