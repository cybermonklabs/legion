package hook

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	staleAskHoursVariable   = "ENVOY_STALE_ASK_HOURS"
	staleAskDefaultSeconds  = 86400
	staleAskPromptAskLimit  = 20
	staleAskPromptCharLimit = 8000
	staleAskOwnerChars      = 80
	staleAskQuestionChars   = 120
	staleAskLedgerFile      = "stale-asks.json"
)

var staleAskCaseOrder = []string{"REPLY", "MOVED", "QUESTION", "APPROVAL"}

var staleAskCaseInstructions = map[string]string{
	"REPLY": "[REPLY] The person replied in the ask's thread, so the ask waits on you. Answer that reply in " +
		"the same thread first: `dispatch comment --issue <KEY> --reply-to-ask <id> --body '<your " +
		"answer>'`, or, for an ask on a project document, `dispatch comment --project <PROJECT> " +
		"--artifact <document> --reply-to-ask <id> --body '<your answer>'` (`dispatch comment --help` " +
		"says more). Then handle the ask as its other tag says.",
	"MOVED": "[MOVED] An approval request that waits on you with no reply from the person: a document it " +
		"names moved past the version the person was asked to approve. A reply in its thread does not " +
		"hand it back to the person; `dispatch request-approval` for the same document set does, once " +
		"the person has agreed to every point, as [APPROVAL] says. If it is no longer needed, close it " +
		"with `dispatch resolve-ask` instead.",
	"QUESTION": "[QUESTION] A question: check whether the facts it rests on still hold. If they changed, " +
		"rewrite it in place with `dispatch edit-ask --ask <id>` and at least one changed field: " +
		"`--question '<text>'`, `--option '<label>: <description>'` (once per option) or " +
		"`--options-json '<json>'`, or `--urgency low|med|high|blocking`. If it is no longer needed, " +
		"close it with `dispatch resolve-ask --ask <id> --kind resolved|retracted --reason '<why>'`: " +
		"resolved where you found the answer, retracted where it is moot. If its facts still hold, " +
		"leave it open.",
	"APPROVAL": "[APPROVAL] An approval request: Dispatch refuses any rewording of one, so leave its text as " +
		"it is. Check the version of each document it names against the version the person was asked " +
		"to approve, and change a document only where it needs it, with `dispatch doc-edit`; a change " +
		"moves the request to you. A request that waits on you goes back to the person only through " +
		"`dispatch request-approval --summary '<what changed>'` for the same document set, once the " +
		"person has agreed to every point: `--issue <KEY>` for an issue's spec, with " +
		"`--include-verification` where the request carried the Verification document; `--issue <KEY> " +
		"--artifact <document>` for another document of the issue; `--project <PROJECT> --artifact " +
		"<document>` for a project document. If it is no longer needed, close it with `dispatch " +
		"resolve-ask --ask <id> --kind resolved|retracted --reason '<why>'`. If it still holds as " +
		"asked, leave it open.",
}

const staleAskCodexNote = "This Codex session runs Dispatch through the `dispatch` tool of the `envoy` MCP server, not a " +
	"shell command. Wherever this text shows `dispatch <command> <flags>`, call the `dispatch` tool " +
	"with `args` set to the words after `dispatch`, as a list: `dispatch resolve-ask --ask <id> " +
	`--kind retracted --reason '<why>'` + "` is `args: [\"resolve-ask\", \"--ask\", \"<id>\", \"--kind\", " +
	`"retracted", "--reason", "<why>"]` + "`."

type staleAskOptions struct {
	thresholdSeconds float64
	linkBase         string
	nowMs            float64
	host             Host
}

type staleAskFrame struct {
	header   string
	hostNote string
	closing  string
}

func (r *Run) staleAskThresholdSeconds() float64 {
	raw, ok := r.Lookup(staleAskHoursVariable)
	if !ok {
		return staleAskDefaultSeconds
	}
	value := hookkit.TrimJS(raw)
	if value == "" {
		return staleAskDefaultSeconds
	}
	hours := hookkit.StringToNumber(value)
	if hours == 0 {
		return 0
	}
	seconds := math.Floor(hours * 3600)
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || hours < 0 {
		return staleAskDefaultSeconds
	}
	return math.Max(1, seconds)
}

func sanitizeAskQuestionHead(question string, maxChars int) string {
	units := utf16.Encode([]rune(question))
	for i, unit := range units {
		if unit == '\r' || unit == '\n' || unit == 0x85 || unit == 0x2028 || unit == 0x2029 {
			units = units[:i]
			break
		}
	}
	for i, unit := range units {
		if unit <= 0x1f || (unit >= 0x7f && unit <= 0x9f) {
			units[i] = ' '
		}
	}
	head := hookkit.TrimJS(string(utf16.Decode(units)))
	headUnits := utf16.Encode([]rune(head))
	if len(headUnits) <= maxChars {
		return head
	}
	kept := maxChars - 1
	cut := kept
	if last := headUnits[kept-1]; last >= 0xd800 && last <= 0xdbff {
		cut = kept - 1
	}
	return string(utf16.Decode(headUnits[:cut])) + "…"
}

func readStaleAskLedger(dir string) hookkit.Object {
	raw, err := os.ReadFile(filepath.Join(dir, staleAskLedgerFile))
	if err != nil {
		return hookkit.Object{}
	}
	value, err := hookkit.DecodeJS(raw)
	if err != nil {
		return hookkit.Object{}
	}
	object, ok := value.(hookkit.Object)
	if !ok {
		return hookkit.Object{}
	}
	prompted, ok := object.Get("prompted")
	promptedObject, isObject := prompted.(hookkit.Object)
	if !ok || !isObject {
		return hookkit.Object{}
	}
	out := hookkit.Object{}
	for _, field := range promptedObject {
		if _, isString := field.Value.(string); isString {
			out = append(out, field)
		}
	}
	return out
}

func writeStaleAskLedger(dir string, prompted hookkit.Object) error {
	if err := hookkit.MkdirAllMode(dir, 0o700); err != nil {
		return err
	}
	return writeAtomically(filepath.Join(dir, staleAskLedgerFile), []byte(hookkit.StringifyValue(hookkit.Object{{Key: "prompted", Value: prompted}})))
}

func sameStaleAskLedger(a, b hookkit.Object) bool {
	if len(a) != len(b) {
		return false
	}
	for _, field := range a {
		other, ok := b.Get(field.Key)
		if !ok || !jsStrictEqual(field.Value, other) {
			return false
		}
	}
	return true
}

func staleAskList(snapshot any) ([]any, error) {
	if snapshot == nil {
		return nil, &JSError{Class: "TypeError", Message: "null is not an object (evaluating 'snapshot.asks')"}
	}
	asks := jsGet(snapshot, "asks")
	if jsNullish(asks) {
		return []any{}, nil
	}
	list, ok := asks.([]any)
	if !ok {
		return nil, &JSError{Class: "TypeError", Message: "asks.map is not a function. (In 'asks.map((ask) => ask.id)', 'asks.map' is undefined)"}
	}
	for _, ask := range list {
		if ask == nil {
			return nil, &JSError{Class: "TypeError", Message: "null is not an object (evaluating 'ask.id')"}
		}
	}
	return list, nil
}

func staleAskIsDue(ask any, prompted hookkit.Object, asOfMs, thresholdSeconds float64) bool {
	if thresholdSeconds <= 0 || !(jsNumber(jsGet(ask, "age_seconds")) >= thresholdSeconds) {
		return false
	}
	recorded, ok := prompted.Get(jsString(jsGet(ask, "id")))
	if !ok {
		return true
	}
	stamped := jsDateParse(recorded)
	return math.IsNaN(stamped) || math.IsInf(stamped, 0) || asOfMs-stamped >= thresholdSeconds*1000
}

func staleAskOldestFirst(left, right any) float64 {
	leftAge, rightAge := jsGet(left, "age_seconds"), jsGet(right, "age_seconds")
	if !jsStrictEqual(leftAge, rightAge) {
		difference := jsNumber(rightAge) - jsNumber(leftAge)
		if math.IsNaN(difference) {
			return 0
		}
		return difference
	}
	leftID, rightID := jsGet(left, "id"), jsGet(right, "id")
	switch {
	case jsLess(leftID, rightID):
		return -1
	case jsLess(rightID, leftID):
		return 1
	}
	return 0
}

func sortOldestFirst(asks []any, indexes []int) {
	sort.SliceStable(indexes, func(i, j int) bool { return staleAskOldestFirst(asks[indexes[i]], asks[indexes[j]]) < 0 })
}

func staleAskCases(ask any) ([]string, error) {
	approval := jsStrictEqual(jsGet(ask, "kind"), "approval")
	waitsOnAgent := jsStrictEqual(jsGet(ask, "waiting_on"), "agent")
	personReplied := false
	if waitsOnAgent && jsTruthy(jsGet(ask, "human_replied")) {
		reply := jsGet(ask, "last_reply")
		if !jsNullish(reply) {
			author := jsGet(reply, "author")
			if jsNullish(author) {
				return nil, &JSError{Class: "TypeError", Message: "undefined is not an object (evaluating 'ask.last_reply?.author.kind')"}
			}
			personReplied = jsStrictEqual(jsGet(author, "kind"), "user")
		}
	}
	var cases []string
	if personReplied {
		cases = append(cases, "REPLY")
	}
	if approval && waitsOnAgent && !personReplied {
		cases = append(cases, "MOVED")
	}
	if approval {
		cases = append(cases, "APPROVAL")
	} else {
		cases = append(cases, "QUESTION")
	}
	return cases, nil
}

func staleAskLine(ask any, cases []string, linkBase string) (string, error) {
	ownerText, err := OwnerTitle(jsGet(ask, "owner"))
	if err != nil {
		return "", err
	}
	owner := sanitizeAskQuestionHead(ownerText, staleAskOwnerChars)
	question, ok := jsGet(ask, "question").(string)
	if !ok {
		if jsNullish(jsGet(ask, "question")) {
			return "", &JSError{Class: "TypeError", Message: jsString(jsGet(ask, "question")) + " is not an object (evaluating 'question.search')"}
		}
		return "", &JSError{Class: "TypeError", Message: "question.search is not a function. (In 'question.search(LINE_SEPARATOR)', 'question.search' is undefined)"}
	}
	kind := "question"
	if jsStrictEqual(jsGet(ask, "kind"), "approval") {
		kind = "approval"
	}
	waiting := "waiting on human"
	if jsStrictEqual(jsGet(ask, "waiting_on"), "agent") {
		waiting = "waiting on agent"
	}
	fields := []string{OpenAskAge(jsGet(ask, "age_seconds")), kind, waiting}
	if owner != "" {
		fields = append(fields, owner)
	}
	fields = append(fields,
		`"`+sanitizeAskQuestionHead(question, staleAskQuestionChars)+`"`,
		"ask "+jsString(jsGet(ask, "id")),
		LinkFor(jsGet(ask, "ref"), linkBase),
	)
	tag := ""
	if cases != nil {
		tag = "[" + strings.Join(cases, ", ") + "] "
	}
	return "- " + tag + strings.Join(fields, " · "), nil
}

func staleAskHeader(dueCount, askCount int, thresholdSeconds float64) string {
	verb := "are"
	if dueCount == 1 {
		verb = "is"
	}
	noun := "asks"
	if askCount == 1 {
		noun = "ask"
	}
	return "Before you end this turn, check the old asks you have open in Dispatch. " +
		"Of the " + itoaJS(askCount) + " open " + noun + " this session authored, " +
		itoaJS(dueCount) + " " + verb + " at least " + OpenAskAge(thresholdSeconds) + " old and due for a check: for " +
		"each, decide whether to rewrite it, hand it back, close it or leave it open, following the " +
		"cases its tag names below."
}

func staleAskClosing(thresholdSeconds float64) string {
	return "An ask you leave open because its facts still hold is named here again only after another " +
		OpenAskAge(thresholdSeconds) + ". This list holds only the asks this session authored."
}

func staleAskOverflow(count, dueCount int) string {
	noun := "asks"
	if count == 1 {
		noun = "ask"
	}
	due := ""
	if dueCount != 0 {
		due = " (" + itoaJS(dueCount) + " of them due for a check)"
	}
	return "+" + itoaJS(count) + " more open " + noun + " not listed here" + due + ": run `dispatch open-asks` " +
		"to list every one."
}

func itoaJS(n int) string { return hookkit.FormatJSNumber(float64(n)) }

func staleAskPrompt(frame staleAskFrame, dueLines, otherLines []string, overflow *string, cases map[string]bool) string {
	var list []string
	if len(dueLines) > 0 {
		list = append(list, "Due for a check, each tagged with the cases below that apply to it:")
		list = append(list, dueLines...)
	}
	if len(otherLines) > 0 {
		list = append(list, "Your other open asks, not due now:")
		list = append(list, otherLines...)
	}
	if overflow != nil {
		list = append(list, *overflow)
	}
	parts := []string{frame.header}
	if frame.hostNote != "" {
		parts = append(parts, frame.hostNote)
	}
	if len(list) > 0 {
		parts = append(parts, strings.Join(list, "\n"))
	}
	for _, each := range staleAskCaseOrder {
		if cases[each] {
			parts = append(parts, staleAskCaseInstructions[each])
		}
	}
	parts = append(parts, frame.closing)
	return strings.Join(parts, "\n\n")
}

type staleAskResult struct {
	prompt       *string
	nextLedger   hookkit.Object
	displayedDue []string
}

func evaluateStaleAsks(snapshot any, prompted hookkit.Object, options staleAskOptions) (staleAskResult, error) {
	asks, err := staleAskList(snapshot)
	if err != nil {
		return staleAskResult{}, err
	}
	asOfMs := jsDateParse(jsGet(snapshot, "as_of"))
	if math.IsNaN(asOfMs) || math.IsInf(asOfMs, 0) {
		asOfMs = options.nowMs
	}
	var kept []hookkit.Field
	for _, field := range prompted {
		for _, ask := range asks {
			if jsStrictEqual(jsGet(ask, "id"), field.Key) {
				kept = append(kept, field)
				break
			}
		}
	}
	var due []int
	for i, ask := range asks {
		if staleAskIsDue(ask, prompted, asOfMs, options.thresholdSeconds) {
			due = append(due, i)
		}
	}
	sortOldestFirst(asks, due)
	if len(due) == 0 {
		return staleAskResult{nextLedger: hookkit.ObjectOf(kept...)}, nil
	}
	dueSet := map[int]bool{}
	for _, i := range due {
		dueSet[i] = true
	}
	var others []int
	for i := range asks {
		if !dueSet[i] {
			others = append(others, i)
		}
	}
	sortOldestFirst(asks, others)
	frame := staleAskFrame{
		header:  staleAskHeader(len(due), len(asks), options.thresholdSeconds),
		closing: staleAskClosing(options.thresholdSeconds),
	}
	if options.host == Codex {
		frame.hostNote = staleAskCodexNote
	}
	reservedOverflow := staleAskOverflow(len(asks), len(due))
	reservedCases := map[string]bool{}
	for _, i := range due {
		cases, err := staleAskCases(asks[i])
		if err != nil {
			return staleAskResult{}, err
		}
		for _, each := range cases {
			reservedCases[each] = true
		}
	}
	var dueLines, otherLines []string
	var displayedDue []string
	listedCases := map[string]bool{}
	for _, i := range append(append([]int(nil), due...), others...) {
		ask := asks[i]
		if len(dueLines)+len(otherLines) == staleAskPromptAskLimit {
			break
		}
		var cases []string
		if dueSet[i] {
			cases, err = staleAskCases(ask)
			if err != nil {
				return staleAskResult{}, err
			}
		}
		line, err := staleAskLine(ask, cases, options.linkBase)
		if err != nil {
			return staleAskResult{}, err
		}
		if cases == nil {
			otherLines = append(otherLines, line)
		} else {
			dueLines = append(dueLines, line)
		}
		if hookkit.UTF16Len(staleAskPrompt(frame, dueLines, otherLines, &reservedOverflow, reservedCases)) > staleAskPromptCharLimit {
			if cases == nil {
				otherLines = otherLines[:len(otherLines)-1]
			} else {
				dueLines = dueLines[:len(dueLines)-1]
			}
			break
		}
		if cases != nil {
			displayedDue = append(displayedDue, jsString(jsGet(ask, "id")))
			for _, each := range cases {
				listedCases[each] = true
			}
		}
	}
	if len(displayedDue) == 0 {
		return staleAskResult{nextLedger: hookkit.ObjectOf(kept...)}, nil
	}
	var overflow *string
	if leftOut := len(asks) - len(dueLines) - len(otherLines); leftOut != 0 {
		text := staleAskOverflow(leftOut, len(due)-len(displayedDue))
		overflow = &text
	}
	prompt := staleAskPrompt(frame, dueLines, otherLines, overflow, listedCases)
	stamp := jsISOString(asOfMs)
	fields := append([]hookkit.Field(nil), kept...)
	for _, id := range displayedDue {
		fields = append(fields, hookkit.Field{Key: id, Value: stamp})
	}
	return staleAskResult{prompt: &prompt, nextLedger: hookkit.ObjectOf(fields...), displayedDue: displayedDue}, nil
}
