package hook

import (
	"math"
	"strings"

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
	for i := 0; i < len(text); {
		r, size := hookkit.DecodeWTF8(text[i:])
		if answersSpace(r) {
			if !inRun {
				out.WriteByte(' ')
			}
			inRun = true
		} else {
			inRun = false
			out.WriteString(text[i : i+size])
		}
		i += size
	}
	return out.String()
}

func answersTrim(text string) string {
	return strings.TrimFunc(text, answersSpace)
}

func answersUTF16Len(text string) int {
	return hookkit.UTF16Len(text)
}

func answersCut(text string, max int) string {
	if max <= 0 {
		return ""
	}
	units := hookkit.UTF16(text)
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
	return hookkit.FromUTF16(units[:end])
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

func answersActorAct(person string, act any) string {
	if act == hookkit.Undefined || act == nil {
		return person
	}
	tokenName := answerField(act, "token_name")
	hasToken := tokenName != hookkit.Undefined && tokenName != ""
	if answerField(act, "agent") == "command-bar" {
		if hasToken {
			return person + ", through the command bar with token " + answersText(tokenName)
		}
		return person + ", through the command bar"
	}
	if session := answerField(act, "session"); session != hookkit.Undefined && session != "" {
		return person + ", acting through session " + answersText(session)
	}
	if hasToken {
		return person + ", acting through token " + answersText(tokenName)
	}
	return person
}

func answersServiceLabel(subject string) string {
	parts := strings.Split(subject, ":")
	if len(parts) == 4 && parts[0] == "system" && parts[1] == "serviceaccount" && parts[2] != "" && parts[3] != "" {
		return parts[2] + "/" + parts[3]
	}
	return subject
}

func answersActor(actor any) string {
	kind := answerField(actor, "kind")
	id := answerField(actor, "id")
	if kind == "user" {
		return answersActorAct("user "+answersText(id), answerField(actor, "act"))
	}
	service := any(hookkit.Undefined)
	if kind == "session" {
		service = answerField(actor, "service")
	}
	if service == hookkit.Undefined {
		return answersText(kind) + " " + answersText(id)
	}
	return answersText(kind) + " " + answersText(id) + " (as " + answersServiceLabel(answersText(service)) + ")"
}

func answersOwnerTitle(owner any) string {
	if issue := answerField(owner, "issue"); issue != hookkit.Undefined {
		return answersText(answerField(issue, "key")) + ": " + answersText(answerField(issue, "title"))
	}
	if document := answerField(owner, "document"); document != hookkit.Undefined {
		return answersText(answerField(document, "project")) + " / " + answersText(answerField(document, "name"))
	}
	return ""
}

func answersRelation(relation any) string {
	if text, ok := relation.(string); ok {
		if phrase, known := answersRelationPhrases[text]; known {
			return phrase
		}
	}
	return answersText(relation)
}

func answersIndent(text string) string {
	var out strings.Builder
	out.WriteString("    ")
	for i := 0; i < len(text); {
		r, size := hookkit.DecodeWTF8(text[i:])
		out.WriteString(text[i : i+size])
		switch r {
		case '\n', '\r', 0x2028, 0x2029:
			out.WriteString("    ")
		}
		i += size
	}
	return out.String()
}

func answersRenderItem(item any, asOf *string) string {
	author := answerField(item, "author")
	person := answersActorAct("user "+answersText(answerField(author, "id")), answerField(author, "act"))
	if outcome := answerField(item, "command_outcome"); outcome != hookkit.Undefined {
		outcomeText := strings.ReplaceAll(answersText(outcome), "_", " ")
		if outcome == "not_known" {
			outcomeText = "not known (the session recorded no outcome)"
		}
		return strings.Join([]string{
			answersText(answerField(item, "at")) + " · " + person + " · sent a command",
			"Command history " + answersText(answerField(item, "id")) + ", on no issue · outcome: " + outcomeText,
			"Command line:",
			answersIndent(answersText(answerField(item, "text"))),
		}, "\n")
	}
	relation := answersRelation(answerField(item, "relation"))
	if answerField(item, "replaced") == true {
		relation += " (replaces an earlier answer)"
	}
	head := []string{answersJoinText(answerField(item, "at")), person, relation}
	if edited := answerField(item, "edited_at"); edited != hookkit.Undefined {
		head = append(head, "edited "+answersText(edited))
	}
	if deleted := answerField(item, "deleted_at"); deleted != hookkit.Undefined {
		by := answerField(item, "deleted_by")
		who := "its author"
		if by != nil && by != hookkit.Undefined {
			who = answersActor(by)
		}
		head = append(head, "Deleted by "+who+" at "+answersText(deleted))
	}
	ref := answerField(item, "ref")
	owner := answerField(item, "owner")
	var where string
	switch {
	case ref == nil:
		where = "Direct message " + answersText(answerField(item, "id")) + ", on no issue"
	case owner == nil:
		where = answersText(ref)
	default:
		where = answersText(ref) + " · " + answersOwnerTitle(owner)
	}
	lines := []string{strings.Join(head, " · "), where}
	if ask := answerField(item, "ask"); ask != hookkit.Undefined {
		question := answerField(ask, "question")
		text := answersLeftOutWords(asOf)
		if question != hookkit.Undefined {
			text = answersTextHead(answersText(question), questionHead)
		}
		lines = append(lines, "Question: "+text)
	}
	if answerField(item, "kind") == "answer" {
		selected := answerField(item, "selected")
		chosen := "none"
		if list, ok := selected.([]any); ok && len(list) > 0 {
			chosen = answersJoin(list, ", ")
		}
		lines = append(lines, "Selected: "+chosen)
	}
	if words := answerField(item, "dispatch_words"); words != nil && words != hookkit.Undefined && words != "" {
		lines = append(lines, "Dispatch's words: "+answersText(words))
	}
	if text := answerField(item, "text"); text != "" {
		lines = append(lines, answersJoinText(text))
	}
	return strings.Join(lines, "\n")
}

func answersJoin(values []any, separator string) string {
	parts := make([]string, len(values))
	for i, value := range values {
		parts[i] = answersJoinText(value)
	}
	return strings.Join(parts, separator)
}

func answersInWindow(items []any, now float64) []any {
	start := now - answersWindowMs
	var kept []any
	for _, item := range items {
		at, ok := item.(hookkit.Object)
		if !ok {
			continue
		}
		raw, _ := at.Get("at")
		text, isString := raw.(string)
		if !isString {
			continue
		}
		if ms, parsed := answersDateParse(text); parsed && ms >= start {
			kept = append(kept, item)
		}
	}
	return kept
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

func answerIdentityKey(value any) string {
	return hookkit.StringifyValue([]any{answerField(value, "kind"), answerField(value, "id")})
}

func answersRender(items []any, options answersOptions) (*string, []any) {
	shown := []any{}
	inWindow := answersInWindow(items, options.now())
	count := answersListedCount(items, inWindow, options.total())
	if count == 0 {
		return nil, shown
	}
	header := options.header()
	namesCommand := !options.withoutCommand()
	var blocks []string
	length := answersUTF16Len(header)
	for _, item := range inWindow {
		block := answersRenderItem(item, options.asOf())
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
	return &text, shown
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

func answerHasFinalOutcome(item any) bool {
	outcome, ok := answerField(item, "command_outcome").(string)
	return ok && answersFinalOutcomes[outcome]
}

func answersPrintedTargeted(snapshot *answersSnapshot) []any {
	printed := map[string]bool{}
	for _, shown := range snapshot.shown {
		printed[answerIdentityKey(shown)] = true
	}
	var out []any
	for _, item := range snapshot.items {
		if printed[answerIdentityKey(item)] && answerField(item, "targeted") == true {
			out = append(out, item)
		}
	}
	return out
}

func answersTakesFilter(read answersRead, taken map[string]bool) answersRead {
	snapshot := read.snapshot
	if snapshot == nil {
		return read
	}
	held := map[string]bool{}
	for _, item := range answersPrintedTargeted(snapshot) {
		id, isString := answerField(item, "id").(string)
		if (isString && taken[id]) || answerHasFinalOutcome(item) {
			continue
		}
		held[answerIdentityKey(item)] = true
	}
	if len(held) == 0 {
		return read
	}
	options := snapshot.options
	inWindow := answersInWindow(snapshot.items, options.now())
	leftOut := answersListedCount(snapshot.items, inWindow, options.total()) - float64(len(snapshot.shown))
	shownKeys := map[string]bool{}
	for _, shown := range snapshot.shown {
		shownKeys[answerIdentityKey(shown)] = true
	}
	var blocks []string
	for _, item := range inWindow {
		if shownKeys[answerIdentityKey(item)] && !held[answerIdentityKey(item)] {
			blocks = append(blocks, answersRenderItem(item, options.asOf()))
		}
	}
	var text *string
	if len(blocks) > 0 || leftOut != 0 {
		rendered := answersListText(options.header(), blocks, leftOut, !options.withoutCommand())
		text = &rendered
	}
	var items []any
	for _, item := range snapshot.items {
		if !held[answerIdentityKey(item)] {
			items = append(items, item)
		}
	}
	kept := hookkit.Object{}
	for _, f := range options.object {
		if f.Key == "total" {
			if total, ok := f.Value.(float64); ok {
				f.Value = math.Max(0, total-float64(len(held)))
			}
		}
		kept = append(kept, f)
	}
	var shown []any
	for _, s := range snapshot.shown {
		if !held[answerIdentityKey(s)] {
			shown = append(shown, s)
		}
	}
	read.text = answersTextOrFailure(text, read.reason, options)
	read.snapshot = &answersSnapshot{items: items, options: answersOptions{object: kept}, shown: shown}
	return read
}
