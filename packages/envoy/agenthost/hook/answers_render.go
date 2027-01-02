package hook

import (
	"math"
	"strings"
	"unicode/utf16"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	sessionAnswersMarker  = "[Dispatch: what people wrote to this session in the last 72 hours, newest first, word for word. Reference, not a new request.]"
	answersFailureMarker  = "[Dispatch: people's answers from the last 72 hours could not be read ("
	noAnswersRouteReason  = "this Dispatch build has no answers route"
	answersReadLinePrefix = "As read at "
	answersReadLineFailed = "; this read failed: "
	answersWindowMs       = 72 * 3_600_000
	answersMaxChars       = 8_000
	questionHead          = 200
)

var answersRelationPhrases = map[string]string{
	"answered_your_ask":           "answered your ask",
	"answered_an_ask":             "answered an ask",
	"declined_your_ask":           "declined to answer your ask",
	"declined_an_ask":             "declined to answer an ask",
	"replied_on_your_ask":         "replied on your ask",
	"replied_in_a_comment_thread": "replied in a comment thread",
	"commented_on_a_document":     "commented on a document",
	"commented_on_an_issue":       "commented on an issue",
	"mentioned_you":               "mentioned you",
	"sent_you_a_message":          "sent you a message",
	"replied_to_your_message":     "replied to your message",
}

func answerField(value any, key string) any {
	object, ok := value.(hookkit.Object)
	if !ok {
		return hookkit.Undefined
	}
	got, present := object.Get(key)
	if !present {
		return hookkit.Undefined
	}
	return got
}

func answersText(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case string:
		return v
	case float64:
		return hookkit.FormatJSNumber(v)
	case bool:
		if v {
			return "true"
		}
		return "false"
	case []any:
		parts := make([]string, len(v))
		for i, element := range v {
			parts[i] = answersJoinText(element)
		}
		return strings.Join(parts, ",")
	case hookkit.Object:
		return "[object Object]"
	}
	if value == hookkit.Undefined {
		return "undefined"
	}
	return ""
}

func answersJoinText(value any) string {
	if value == nil || value == hookkit.Undefined {
		return ""
	}
	return answersText(value)
}

func answersSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func answersCollapseSpace(text string) string {
	var out strings.Builder
	inRun := false
	for _, r := range text {
		if answersSpace(r) {
			if !inRun {
				out.WriteByte(' ')
			}
			inRun = true
			continue
		}
		inRun = false
		out.WriteRune(r)
	}
	return out.String()
}

func answersTrim(text string) string {
	return strings.TrimFunc(text, answersSpace)
}

func answersUTF16Len(text string) int {
	n := 0
	for _, r := range text {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func answersCut(text string, max int) string {
	if max <= 0 {
		return ""
	}
	units := utf16.Encode([]rune(text))
	end := len(units)
	if max < end {
		end = max
	}
	for ; end > 0; end-- {
		last := units[end-1]
		high := last >= 0xd800 && last <= 0xdbff
		low := last >= 0xdc00 && last <= 0xdfff
		unmatched := high || (low && !(end >= 2 && units[end-2] >= 0xd800 && units[end-2] <= 0xdbff))
		if !unmatched {
			break
		}
	}
	if end == len(units) {
		return text
	}
	return string(utf16.Decode(units[:end]))
}

func answersTextHead(text string, length int) string {
	flat := answersTrim(answersCollapseSpace(text))
	if answersUTF16Len(flat) <= length {
		return flat
	}
	return answersCut(flat, length) + "…"
}

func answersLeftOutWords(asOf *string) string {
	if asOf == nil {
		return "left out by Dispatch"
	}
	return "left out at " + *asOf
}

func answersIndent(text string) string {
	var out strings.Builder
	out.WriteString("    ")
	for _, r := range text {
		out.WriteRune(r)
		switch r {
		case '\n', '\r', 0x2028, 0x2029:
			out.WriteString("    ")
		}
	}
	return out.String()
}

func answersListedCount(items, inWindow []any, total any) float64 {
	unsent := 0.0
	if len(inWindow) == len(items) {
		counted := float64(len(items))
		if number, ok := total.(float64); ok {
			counted = number
		}
		unsent = math.Max(0, counted-float64(len(items)))
	}
	return float64(len(inWindow)) + unsent
}

func answersLeftOutLine(count float64, namesCommand bool) string {
	noun := "items"
	if count == 1 {
		noun = "item"
	}
	counted := hookkit.FormatJSNumber(count) + " older " + noun + " left out to stay under 8,000 characters"
	if namesCommand {
		return counted + ": run `dispatch answers` to read every one in full."
	}
	return counted + "."
}

func answersFailureSentence(reason string) string {
	text := answersTrim(answersCollapseSpace(reason))
	if strings.HasSuffix(text, ".") || strings.HasSuffix(text, "?") || strings.HasSuffix(text, "!") {
		return text
	}
	return text + "."
}

func answersFailureLine(reason string) string {
	return answersFailureMarker + answersTrim(answersCollapseSpace(reason)) + "); run `dispatch answers`.]"
}

func answersTextOrFailure(text *string, reason *string, options answersOptions) *string {
	if text != nil {
		return text
	}
	if reason == nil || options.withoutCommand() {
		return nil
	}
	line := answersFailureLine(*reason)
	return &line
}

func answersReadLineFailure(text string) *string {
	lines := strings.Split(text, "\n")
	if len(lines) < 2 || !strings.HasPrefix(lines[1], answersReadLinePrefix) {
		return nil
	}
	at := strings.Index(lines[1], answersReadLineFailed)
	if at < 0 {
		return nil
	}
	rest := lines[1][at+len(answersReadLineFailed):]
	return &rest
}

type answersOptions struct {
	object hookkit.Object
}

func (o answersOptions) get(key string) any {
	got, present := o.object.Get(key)
	if !present {
		return hookkit.Undefined
	}
	return got
}

func (o answersOptions) now() float64 {
	number, _ := o.get("now").(float64)
	return number
}

func (o answersOptions) total() any { return o.get("total") }

func (o answersOptions) withoutCommand() bool { return o.get("withoutCommand") == true }

func (o answersOptions) asOf() *string {
	if text, ok := o.get("asOf").(string); ok {
		return &text
	}
	return nil
}

func (o answersOptions) header() string {
	cached := o.get("cached")
	if cached == hookkit.Undefined {
		return sessionAnswersMarker
	}
	return sessionAnswersMarker + "\n" + answersReadLinePrefix + answersText(answerField(cached, "readAt")) + answersReadLineFailed + answersFailureSentence(answersText(answerField(cached, "reason")))
}

func answersListText(header string, blocks []string, leftOut float64, namesCommand bool) string {
	parts := append([]string{header}, blocks...)
	if leftOut != 0 {
		parts = append(parts, answersLeftOutLine(leftOut, namesCommand))
	}
	return strings.Join(parts, "\n\n")
}

func answerIdentity(item any) hookkit.Object {
	return hookkit.Object{{Key: "kind", Value: answerField(item, "kind")}, {Key: "id", Value: answerField(item, "id")}}
}

func answerIdentityKey(value any) (string, error) {
	if jsNullish(value) {
		return "", &JSError{Class: "TypeError", Message: "Cannot destructure property 'kind' from null or undefined value"}
	}
	return hookkit.StringifyValue([]any{answerField(value, "kind"), answerField(value, "id")}), nil
}

func answersRender(items []any, options answersOptions) (*string, []any, error) {
	shown := []any{}
	inWindow, err := answersInWindow(items, options.now())
	if err != nil {
		return nil, shown, err
	}
	count := answersListedCount(items, inWindow, options.total())
	if count == 0 {
		return nil, shown, nil
	}
	header := options.header()
	namesCommand := !options.withoutCommand()
	var blocks []string
	length := answersUTF16Len(header)
	for _, item := range inWindow {
		block, err := answersRenderItem(item, options.asOf())
		if err != nil {
			return nil, shown, err
		}
		after := count - float64(len(blocks)) - 1
		needed := length + 2 + answersUTF16Len(block)
		if after != 0 {
			needed += 2 + answersUTF16Len(answersLeftOutLine(after, namesCommand))
		}
		if needed >= answersMaxChars {
			break
		}
		blocks = append(blocks, block)
		shown = append(shown, answerIdentity(item))
		length += 2 + answersUTF16Len(block)
	}
	text := answersListText(header, blocks, count-float64(len(blocks)), namesCommand)
	return &text, shown, nil
}

type answersSnapshot struct {
	items   []any
	options answersOptions
	shown   []any
}

func (s *answersSnapshot) value() hookkit.Object {
	return hookkit.Object{
		{Key: "items", Value: s.items},
		{Key: "options", Value: s.options.object},
		{Key: "shown", Value: s.shown},
	}
}

func answersSnapshotOf(value any) (*answersSnapshot, bool) {
	object, ok := value.(hookkit.Object)
	if !ok {
		return nil, false
	}
	items, ok := answerField(object, "items").([]any)
	if !ok {
		return nil, false
	}
	shown, ok := answerField(object, "shown").([]any)
	if !ok {
		return nil, false
	}
	options, ok := answerField(object, "options").(hookkit.Object)
	if !ok {
		return nil, false
	}
	if _, ok := answerField(options, "now").(float64); !ok {
		return nil, false
	}
	return &answersSnapshot{items: items, options: answersOptions{object: options}, shown: shown}, true
}

var answersFinalOutcomes = map[string]bool{"ran": true, "refused": true, "not_sent": true}

func answerHasFinalOutcome(item any) (bool, error) {
	outcome := answerField(item, "command_outcome")
	if outcome == hookkit.Undefined {
		return false, nil
	}
	key, err := summaryText(outcome)
	if err != nil {
		return false, err
	}
	return answersFinalOutcomes[key], nil
}

func answersKeys(values []any) (map[string]bool, error) {
	keys := map[string]bool{}
	for _, value := range values {
		key, err := answerIdentityKey(value)
		if err != nil {
			return nil, err
		}
		keys[key] = true
	}
	return keys, nil
}

func answersPrintedTargeted(snapshot *answersSnapshot) ([]any, error) {
	printed, err := answersKeys(snapshot.shown)
	if err != nil {
		return nil, err
	}
	var out []any
	for _, item := range snapshot.items {
		key, err := answerIdentityKey(item)
		if err != nil {
			return nil, err
		}
		if printed[key] && answerField(item, "targeted") == true {
			out = append(out, item)
		}
	}
	return out, nil
}

func answersTakesFilter(read answersRead, taken func(position int, item any) bool) (answersRead, error) {
	snapshot := read.snapshot
	if snapshot == nil {
		return read, nil
	}
	printed, err := answersPrintedTargeted(snapshot)
	if err != nil {
		return read, err
	}
	held := map[string]bool{}
	for position, item := range printed {
		if taken(position, item) {
			continue
		}
		final, err := answerHasFinalOutcome(item)
		if err != nil {
			return read, err
		}
		if !final {
			key, _ := answerIdentityKey(item)
			held[key] = true
		}
	}
	if len(held) == 0 {
		return read, nil
	}
	isHeld := func(value any) bool {
		key, _ := answerIdentityKey(value)
		return held[key]
	}
	options := snapshot.options
	inWindow, err := answersInWindow(snapshot.items, options.now())
	if err != nil {
		return read, err
	}
	leftOut := answersListedCount(snapshot.items, inWindow, options.total()) - float64(len(snapshot.shown))
	shownKeys, err := answersKeys(snapshot.shown)
	if err != nil {
		return read, err
	}
	var blocks []string
	for _, item := range inWindow {
		key, _ := answerIdentityKey(item)
		if !shownKeys[key] || held[key] {
			continue
		}
		block, err := answersRenderItem(item, options.asOf())
		if err != nil {
			return read, err
		}
		blocks = append(blocks, block)
	}
	items := []any{}
	for _, item := range snapshot.items {
		if !isHeld(item) {
			items = append(items, item)
		}
	}
	kept := hookkit.Object{}
	for _, f := range options.object {
		if f.Key == "total" && f.Value != hookkit.Undefined {
			total, err := summaryNumber(f.Value)
			if err != nil {
				return read, err
			}
			f.Value = math.Max(0, total-float64(len(held)))
		}
		kept = append(kept, f)
	}
	var text *string
	if len(blocks) > 0 || leftOut != 0 {
		rendered := answersListText(options.header(), blocks, leftOut, !options.withoutCommand())
		text = &rendered
	}
	if err := answersWordsCheck(items, options.now()); err != nil {
		return read, err
	}
	shown := []any{}
	for _, s := range snapshot.shown {
		if !isHeld(s) {
			shown = append(shown, s)
		}
	}
	read.text = answersTextOrFailure(text, read.reason, options)
	read.snapshot = &answersSnapshot{items: items, options: answersOptions{object: kept}, shown: shown}
	return read, nil
}
