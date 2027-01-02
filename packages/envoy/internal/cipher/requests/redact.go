package requests

import (
	"bytes"
	"encoding/json"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/redact/credentials"
)

// minRedactedBytes is the shortest handed-out value, and the shortest string of a stored JSON
// value, that a release redacts wherever it occurs. A shorter one is left as written: marking
// every place a few bytes occur would replace every short common word, a user name or `true`,
// and show the value by where the marks land, and a credential that short is not one.
// The rule at the cut has no minimum: an argument the cut ended loses any end, down to one byte,
// that starts a value of this length or more.
const minRedactedBytes = 8

// loggedCommand is command as a release records it: its first record.MaxCommandArguments
// arguments, each cut by record.ClipArgument, then with every secret redactArgument names
// replaced by credentialform.Mark and a NUL byte by U+FFFD, then cut again, since a marker can be
// longer than what it replaced; an argument a curl reads as a credential is credentialform.Mark
// whole. It cuts first so the redaction reads no more of a session's body than a release records,
// however large the body; the rule at the cut catches a secret the cut ran through. A NUL byte is
// in no argument a process runs with, and the JSON a grant.used row holds refuses one, so a
// session that sends one has it replaced rather than failing its own release over a line of the
// log. It answers an empty vector, never nil, for a session that named no command, as a client
// from before the field does.
func loggedCommand(command, handedOut []string) []string {
	return redactCommand(command, handedOut, redactArgument)
}

// redactCommand is loggedCommand with the redaction of one argument passed in, which is how a
// test counts the bytes the redaction is handed.
func redactCommand(command, handedOut []string, redact func(arg string, values []string) string) []string {
	values := slices.DeleteFunc(slices.Clone(handedOut), func(v string) bool { return len(v) < minRedactedBytes })
	command = command[:min(len(command), record.MaxCommandArguments)]
	hidden := curlCredentialArguments(command)
	logged := make([]string, 0, len(command))
	for i, arg := range command {
		if hidden[i] {
			logged = append(logged, credentialform.Mark)
			continue
		}
		arg = strings.ReplaceAll(redact(record.ClipArgument(arg), values), "\x00", "\uFFFD")
		logged = append(logged, record.ClipArgument(arg))
	}
	return logged
}

// curlCredentialArguments is, for each argument of command, whether a curl the command runs reads
// it as a credential: the argument after a long option credentials.CurlCredentialOption names, or
// after a short option or cluster of them whose last letter is one of
// credentials.CurlCredentialShortOptions (-b, -sb); and an argument that holds such a value itself,
// a long option with = (--user=…) or a cluster with more after that letter (-bsid=…). A curl is an
// argument whose base name is curl, so `sudo /usr/bin/curl` counts, and no argument before it is
// read. A header after -H needs nothing here: the detector's header rules read an Authorization or
// Cookie header in its argument alone. A cluster in which an option that takes a value of its own
// comes before such a letter (-obuild.log) is read as a credential too, which hides more and never
// less. The argument after an option is still read as an option itself, since the letter may not
// be the option curl reads (-oindex -u alice:…, where curl writes to index and -u takes the login).
func curlCredentialArguments(command []string) []bool {
	hidden := make([]bool, len(command))
	curl := false
	for i := 0; i < len(command); i++ {
		arg := command[i]
		if !curl {
			curl = path.Base(arg) == "curl"
			continue
		}
		name, _, attached := strings.Cut(arg, "=")
		next := false
		switch {
		case !attached && credentials.CurlCredentialOption(arg):
			next = true
		case attached && credentials.CurlCredentialOption(name):
			hidden[i] = true
		case len(arg) >= 2 && arg[0] == '-' && arg[1] != '-':
			if at := strings.IndexAny(arg[1:], credentials.CurlCredentialShortOptions); at == len(arg)-2 {
				next = true
			} else if at >= 0 {
				hidden[i] = true
			}
		}
		if next && i+1 < len(command) {
			hidden[i+1] = true
		}
	}
	return hidden
}

// redactArgument is arg with each run that holds a secret replaced by one credentialform.Mark: every
// place a value of values occurs, a credential of a known form stands (credentialform.Spans) or the
// detector finds a credential (credentials.Spans), overlapping ones included; and, in an argument
// that record.ReachesTheCut, its last word (credentials.CutSpans), where the cut may have run
// through a credential that no rule finds until it is whole, and which holds whatever start of a
// known form the cut left, and an end that is the start of a value, which can hold a blank. It
// finds every such run before it writes anything, so two secrets that overlap are one run with no
// tail of either left over, and a marker the replacement writes is never matched again.
func redactArgument(arg string, values []string) string {
	ends := make([]int, len(arg))
	hide := func(from, to int) { ends[from] = max(ends[from], to) }
	for _, value := range values {
		for at := 0; at < len(arg); {
			found := strings.Index(arg[at:], value)
			if found < 0 {
				break
			}
			hide(at+found, at+found+len(value))
			at += found + 1
		}
	}
	spans := credentials.Spans
	if record.ReachesTheCut(arg) {
		spans = credentials.CutSpans
		for _, value := range values {
			for k := min(len(value)-1, len(arg)); k > 0; k-- {
				if strings.HasSuffix(arg, value[:k]) {
					hide(len(arg)-k, len(arg))
					break
				}
			}
		}
	}
	secrets := detectedSpans(arg, spans)
	for from, to := range ends {
		if to > 0 {
			secrets = append(secrets, credentialform.Span{From: from, To: to})
		}
	}
	return credentialform.Replace(arg, secrets)
}

// detectedSpans is each run of text that holds a credential of a known form (credentialform.Spans)
// or that spans finds: credentials.Spans, or credentials.CutSpans for a text a cut may have ended.
func detectedSpans(text string, spans func(string) [][]int) []credentialform.Span {
	found := credentialform.Spans(text)
	for _, span := range spans(text) {
		found = append(found, credentialform.Span{From: span[0], To: span[1]})
	}
	return found
}

// SanitizeRedacted is text as the broker writes a free text that nothing refused: with each
// credential in it replaced by credentialform.Mark, and then held to a request's own rules and cut
// to limit runes by record.Sanitize. It finds every credential in the text before it replaces any
// (writtenSpans), so a piece of a credential that one read finds, and another read finds whole, is
// one run with no tail left over. Then it reads the cleaned text as the grant log reads a stored
// one (redactedStored), so the row it writes holds nothing that the grant log would hide, and it
// cuts last: a credential that runs over the cut is whole in each read, where the cut would leave
// a piece no rule finds.
func SanitizeRedacted(text string, limit int) string {
	if text == "" {
		return text
	}
	whole := record.Sanitize(credentialform.Replace(text, writtenSpans(text)), math.MaxInt)
	return record.Sanitize(redactedStored(whole, nil), limit)
}

// writtenSpans are the spans of text that hold a credential, read whole before anything cut it
// (wholeSpans): as given; with the runes record.Sanitize deletes gone, since deleting a line break
// or a tab joins a credential to the word before it, and a credential that an invisible rune
// (U+200B) split is whole only then; and with its escapes read (escapedSpans). Each span comes back
// as the bytes of text it was read from.
func writtenSpans(text string) []credentialform.Span {
	given := wholeView(text)
	found := given.spans(wholeSpans)
	if kept := given.withoutRefused(); kept.text != text {
		found = append(found, kept.spans(wholeSpans)...)
	}
	return append(found, escapedSpans(text, wholeSpans)...)
}

// wholeSpans is each run of text that holds a credential of a known form (credentialform.Spans),
// that the detector finds (credentials.Spans), or that it finds where a word runs into it
// (credentials.JoinedSpans), as record.Sanitize leaves a credential whose line break it deleted.
func wholeSpans(text string) []credentialform.Span {
	return detectedSpans(text, joinedToo(credentials.Spans))
}

// joinedToo is spans, and credentials.JoinedSpans beside it.
func joinedToo(spans func(string) [][]int) func(string) [][]int {
	return func(text string) [][]int { return append(spans(text), credentials.JoinedSpans(text)...) }
}

// escapeLevels is how many levels of escapes escapedSpans reads back. An error quotes a text it
// could not parse with strconv.Quote, and a model's answer is JSON, which escapes its own strings,
// so a credential in an answer the judge could not read is escaped twice in the error; the third
// level is for an answer that itself quotes an escaped text. Each level costs two reads of the
// detector, and a text can nest escapes about as deep as it is long, so the levels stop there.
const escapeLevels = 3

// escapedSpans are the spans of text that find reads as a credential once the escapes in it are
// read as the runes they stand for (Go's and JSON's \n, \t, \", \\, \u200b, \x41 and the like,
// strconv.UnquoteChar), one level after another up to escapeLevels: an error quotes a text it
// could not parse with strconv.Quote, so a line break before a credential is written \n, whose n
// joins the credential to a word, and an invisible rune inside one \u200b, which record.Sanitize
// does not delete. At each level find reads the text with its escapes read, and again with the
// runes Sanitize deletes gone from that, and each span it finds comes back as the bytes of text
// it was read from, escapes and all. A text with no backslash has no span.
func escapedSpans(text string, find func(string) []credentialform.Span) []credentialform.Span {
	if !strings.Contains(text, `\`) {
		return nil
	}
	var found []credentialform.Span
	v := wholeView(text)
	for range escapeLevels {
		next := v.unescaped()
		if next.text == v.text {
			break
		}
		found = append(found, next.spans(find)...)
		if kept := next.withoutRefused(); kept.text != next.text {
			found = append(found, kept.spans(find)...)
		}
		if !strings.Contains(next.text, `\`) {
			break
		}
		v = next
	}
	return found
}

// view is a text read another way, and where each of its bytes comes from: at[i] is the byte of
// the text read that byte i starts at or was read from, and at[len(text)] is that text's length.
type view struct {
	text string
	at   []int
}

// wholeView is text as given, each byte read from itself.
func wholeView(text string) view {
	at := make([]int, len(text)+1)
	for i := range at {
		at[i] = i
	}
	return view{text, at}
}

// spans are the spans find finds in the view, each as the bytes of the text read that it was read
// from.
func (v view) spans(find func(string) []credentialform.Span) []credentialform.Span {
	found := find(v.text)
	out := make([]credentialform.Span, 0, len(found))
	for _, span := range found {
		out = append(out, credentialform.Span{From: v.at[span.From], To: v.at[span.To]})
	}
	return out
}

// unescaped is the view with each escape strconv.UnquoteChar reads replaced by the rune or byte it
// stands for. A backslash that starts no escape stays.
func (v view) unescaped() view {
	var out []byte
	at := make([]int, 0, len(v.text)+1)
	for i := 0; i < len(v.text); {
		if v.text[i] == '\\' {
			if r, multibyte, tail, err := strconv.UnquoteChar(v.text[i:], '"'); err == nil {
				before := len(out)
				if multibyte {
					out = utf8.AppendRune(out, r)
				} else {
					out = append(out, byte(r))
				}
				for range len(out) - before {
					at = append(at, v.at[i])
				}
				i = len(v.text) - len(tail)
				continue
			}
		}
		out = append(out, v.text[i])
		at = append(at, v.at[i])
		i++
	}
	return view{string(out), append(at, v.at[len(v.text)])}
}

// withoutRefused is the view with each rune record.ReasonRefuses gone, which record.Sanitize
// deletes.
func (v view) withoutRefused() view {
	var kept []byte
	at := make([]int, 0, len(v.at))
	for i := 0; i < len(v.text); {
		r, size := utf8.DecodeRuneInString(v.text[i:])
		if !record.ReasonRefuses(r) {
			kept = append(kept, v.text[i:i+size]...)
			at = append(at, v.at[i:i+size]...)
		}
		i += size
	}
	return view{string(kept), append(at, v.at[len(v.text)])}
}

// The model judge's texts as the broker writes them (package judge): it cuts a model's answer and
// an error it met to JudgeAnswerRunes and a model's reason to record.MaxReasonRunes, and it writes
// its refusal of a request as JudgeRefusalLead, the reason cut to JudgeRefusalReasonRunes, and
// JudgeRefusalEnd, each through SanitizeRedacted. They are here rather than in judge so that the
// grant log reads those texts back (redactedFreeText) by the numbers the judge writes them with.
const (
	JudgeAnswerRunes        = 2000
	JudgeRefusalLead        = "the model judge refused this request: "
	JudgeRefusalEnd         = ". This request will not be granted. Tell whoever gave you this work."
	JudgeRefusalReasonRunes = JudgeAnswerRunes - len(JudgeRefusalEnd) - 40
)

// storedCuts are the lengths, in runes, that the broker cuts a free text to before it writes it
// (record.Sanitize): record.MaxReasonRunes for a call's reason, the model judge's reasons and
// applied_unknown, and JudgeAnswerRunes for the judge model's answers, the errors the judge met
// and not_applied. refusalCuts are the lengths the reason inside the judge's refusal may have been
// cut to: the model's reason's, and the refusal's own.
var (
	storedCuts  = []int{record.MaxReasonRunes, JudgeAnswerRunes}
	refusalCuts = []int{record.MaxReasonRunes, JudgeRefusalReasonRunes}
)

// redactedStored is a stored free text with each credential in it replaced by
// credentialform.Mark, read by credentials.Spans and credentials.JoinedSpans, since the broker's
// writer deleted its line breaks and may have joined a credential to the word before it, and read
// so again with its escapes read (escapedSpans), since an error the writer stored may quote a text
// with a credential in it escaped; and, where the text is exactly as long as one of cuts, its last
// word too (credentials.CutSpans): a cut may have run through a credential there that no rule
// finds until it is whole, as a GitHub token cut to 35 characters after its prefix is no longer a
// form credentialform names. A text of that length that no cut ended loses its last word as well,
// which hides more and never less.
func redactedStored(text string, cuts []int) string {
	if text == "" {
		return text
	}
	spans := credentials.Spans
	if slices.Contains(cuts, utf8.RuneCountInString(text)) {
		spans = credentials.CutSpans
	}
	read := func(text string) []credentialform.Span { return detectedSpans(text, joinedToo(spans)) }
	return credentialform.Replace(text, append(read(text), escapedSpans(text, read)...))
}

// redactedFreeText is a free text as the grant log answers it: read by the lengths the broker cuts
// one to (storedCuts), and the judge's refusal by the lengths its reason is cut to (refusalCuts,
// judgeRefusalReason).
func redactedFreeText(text string) string {
	if reason, ok := judgeRefusalReason(text); ok {
		return JudgeRefusalLead + redactedStored(reason, refusalCuts) + JudgeRefusalEnd
	}
	return redactedStored(text, storedCuts)
}

// judgeRefusalReason is the reason inside the model judge's refusal of a request,
// JudgeRefusalLead, the reason, JudgeRefusalEnd: a cut there runs through the middle of the text,
// where the last word of the whole is not the one it ended. ok is false for any other text.
func judgeRefusalReason(text string) (string, bool) {
	rest, lead := strings.CutPrefix(text, JudgeRefusalLead)
	reason, end := strings.CutSuffix(rest, JudgeRefusalEnd)
	return reason, lead && end
}

// grantLogFreeTextKeys are the keys of an audit row's detail object (store.GrantLogEvent.Raw)
// whose values are free text: a session, a person, a model or an error the broker met wrote them,
// so they can quote a credential. RedactedGrantLogEvent reads each string under such a key, at any
// depth, with redactedFreeText, and under detail with redactedDetail. Every other key the broker
// writes holds a name, an id, a login, a count, a time, a decision or a policy tag, and is left as
// stored.
var grantLogFreeTextKeys = []string{
	// The reason a session signed into its request (grant.used), the reason a request was
	// cancelled or a grant or an enrollment revoked or expired (request.cancelled, grant.revoked,
	// enrollment.revoked, enrollment.expired, enrollment.carry_expired), and the judge's reason
	// for its verdict and for each call (request.judged).
	"reason",
	// The reason one call of a session gave where it differs from its grant's (grant.used).
	"call_reason",
	// The judge model's answer as it wrote it, for the verdict and for each call
	// (request.judged).
	"raw_answer",
	// An error the judge met, which can quote what it read (request.judged).
	"error",
	// The decision's own detail on a decided request's row (request.denied, request.granted): a
	// person's refusal, the judge's refusal, which quotes the model's reason (JudgeRefusalLead),
	// or the policy's denial; and the detail of each check the judge ran (checks, in
	// request.judged), which can hold an error's text and the names a reason gave.
	"detail",
	// Why the judge wrote no decision (request.judged): the request's state or scope could not be
	// read, with the error's text (not_pending); the decision was refused, with the error's text
	// (not_applied); or whether it applied could not be read, with the error's text
	// (applied_unknown).
	"not_pending",
	"not_applied",
	"applied_unknown",
	// The command a release ran with, as the release recorded it (grant.used). A list of strings
	// under it is read as a release reads a command (redactCommand).
	"command",
}

// RedactedGrantLogEvent is event as the grant-log route answers it: each credential in its free
// text replaced by credentialform.Mark, and Redacted true where this read replaced anything. The
// free text is Reason, Detail, and each string under a key of grantLogFreeTextKeys at any depth of
// Raw. Raw comes back byte for byte where nothing in it changed, and is encoded again otherwise,
// with the keys of each object in sorted order. The audit rows stay as written: reading through
// the detector covers every row, those written before a rule the detector has now among them. A
// text the write already redacted (call_reason) reads as it was stored, so Redacted can be false
// for an event that holds a mark.
func RedactedGrantLogEvent(event store.GrantLogEvent) store.GrantLogEvent {
	deniedByPolicy := event.State == "denied" && (event.DecidedBy == "" || event.DecidedBy == PolicyDeniedActor)
	reason, detail := redactedFreeText(event.Reason), redactedDetail(event.Detail, deniedByPolicy)
	raw, rawChanged := redactedRaw(event.Raw, event.Actor == PolicyDeniedActor)
	event.Redacted = reason != event.Reason || detail != event.Detail || rawChanged
	event.Reason, event.Detail, event.Raw = reason, detail, raw
	return event
}

// deniedName is a part of a denial's decision detail as the policy writes it, "<NAME>: <reason>"
// (newRequest.decisionDetail, policyDenial), with the secret's name in the first group and the
// reason in the second.
var deniedName = regexp.MustCompile(`^([A-Z][A-Z0-9_]*): (.*)$`)

// redactedDetail is a decision's detail with each credential in it replaced by
// credentialform.Mark. The policy writes its denial's detail as "<NAME>: <reason>" parts joined by
// "; " (byPolicy: a request denied at its creation, whose row records no decider, or under an
// approval, PolicyDeniedActor), and a secret's name such as LISTED_KEY before a colon reads to the
// detector as a key that a credential is assigned to. So there, where every part has that shape
// (or is the fixed text of a deny the policy cannot name), each reason is read without its name.
// Any other detail is read whole (redactedFreeText): a person's refusal, so a person who wrote
// "PASSWORD: <value>" has the value hidden, and the judge's, and one whose parts run a credential
// over a "; ".
func redactedDetail(detail string, byPolicy bool) string {
	parts := strings.Split(detail, "; ")
	for _, part := range parts {
		if !byPolicy || !deniedName.MatchString(part) && part != unexplainedDenial {
			return redactedFreeText(detail)
		}
	}
	for i, part := range parts {
		if named := deniedName.FindStringSubmatch(part); named != nil {
			parts[i] = named[1] + ": " + redactedFreeText(named[2])
		}
	}
	return strings.Join(parts, "; ")
}

// redactedRaw is raw with each string under a key of grantLogFreeTextKeys redacted, and whether
// anything changed; byPolicy is whether the row's actor is the policy (PolicyDeniedActor), whose
// detail redactedDetail reads part by part. A raw that is not JSON, or in which nothing changed,
// comes back as it was. Numbers keep their digits (json.Decoder.UseNumber).
func redactedRaw(raw json.RawMessage, byPolicy bool) (json.RawMessage, bool) {
	if len(raw) == 0 {
		return raw, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var doc any
	if decoder.Decode(&doc) != nil {
		return raw, false
	}
	doc, changed := redactedNode(doc, nil, byPolicy)
	if !changed {
		return raw, false
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		// A decoded document always encodes again. Should it not, the route leaves Raw out
		// rather than answer it with a credential in it.
		return nil, true
	}
	return encoded, true
}

// redactedNode is node with each string under a key of grantLogFreeTextKeys redacted, and whether
// anything changed: read is how the key nearest above node reads a string (redactedDetail under
// detail, redactedFreeText under any other key of the list), nil where no key above it names free
// text. A list of strings under command is read as a command (redactCommand, with no value handed
// out).
func redactedNode(node any, read func(string) string, byPolicy bool) (any, bool) {
	switch node := node.(type) {
	case string:
		if read == nil {
			return node, false
		}
		redacted := read(node)
		return redacted, redacted != node
	case []any:
		changed := false
		for i, item := range node {
			var itemChanged bool
			node[i], itemChanged = redactedNode(item, read, byPolicy)
			changed = changed || itemChanged
		}
		return node, changed
	case map[string]any:
		changed := false
		for key, value := range node {
			var valueChanged bool
			if args, ok := commandArguments(key, value); ok {
				value, valueChanged = redactedCommand(args)
			} else {
				value, valueChanged = redactedNode(value, readerOf(key, read, byPolicy), byPolicy)
			}
			node[key] = value
			changed = changed || valueChanged
		}
		return node, changed
	}
	return node, false
}

// readerOf is how a string under key is read, given read, the reader of the key above it.
func readerOf(key string, read func(string) string, byPolicy bool) func(string) string {
	switch {
	case key == "detail":
		return func(detail string) string { return redactedDetail(detail, byPolicy) }
	case slices.Contains(grantLogFreeTextKeys, key):
		return redactedFreeText
	}
	return read
}

// commandArguments is the arguments of value where key is command and value is a list of strings.
func commandArguments(key string, value any) ([]string, bool) {
	items, ok := value.([]any)
	if key != "command" || !ok {
		return nil, false
	}
	args := make([]string, 0, len(items))
	for _, item := range items {
		arg, ok := item.(string)
		if !ok {
			return nil, false
		}
		args = append(args, arg)
	}
	return args, true
}

// redactedCommand is args as a release records a command (redactCommand, with no value handed
// out), as a JSON list, and whether that differs from args.
func redactedCommand(args []string) (any, bool) {
	redacted := redactCommand(args, nil, redactArgument)
	list := make([]any, len(redacted))
	for i, arg := range redacted {
		list[i] = arg
	}
	return list, !slices.Equal(redacted, args)
}

// handedOut is every value a session's release handed out or read, for loggedCommand to redact:
// each released name's secret parts (secretParts), and, for the names the airlock holds back,
// what the session holds in their place — each name's filled value and each slot's placeholder,
// the proxy password among them — since a placeholder is what opens the proxy.
func handedOut(read []releasedName, held *AirlockRelease) []string {
	var values []string
	for _, released := range read {
		values = append(values, released.secretParts()...)
	}
	if held != nil {
		for _, name := range held.Names {
			values = append(values, name.Value)
			for _, placeholder := range name.Slots {
				values = append(values, placeholder)
			}
		}
	}
	return values
}

// secretParts are the strings of this name's value that a command holding any of them holds a
// secret by: the whole value; what each slot of it holds as the airlock takes the value apart
// (airlockSplitOf), which for a minted document is each token inside it rather than the fields
// around it; and, for a stored value, every string inside it when it is a JSON document
// (jsonStrings), since a command takes a stored login or key pair apart and holds its fields. A
// name the airlock holds back has its split already; any other is taken apart as its type says.
// A value its type cannot take apart is its whole self and its JSON strings alone.
func (r releasedName) secretParts() []string {
	parts := []string{r.value}
	split := r.split
	if !r.behindAirlock() {
		split, _ = airlockSplitOf("", r.secretType, r.gitHubValue, r.value)
	}
	for _, value := range split.values {
		parts = append(parts, value)
	}
	if r.secretType == "" {
		parts = append(parts, jsonStrings(r.value)...)
	}
	return parts
}

// jsonStrings is every string at any depth of value read as JSON, keys left out: nil for a value
// that is not JSON.
func jsonStrings(value string) []string {
	var doc any
	if json.Unmarshal([]byte(value), &doc) != nil {
		return nil
	}
	var strs []string
	var walk func(any)
	walk = func(node any) {
		switch node := node.(type) {
		case string:
			strs = append(strs, node)
		case []any:
			for _, item := range node {
				walk(item)
			}
		case map[string]any:
			for _, item := range node {
				walk(item)
			}
		}
	}
	walk(doc)
	return strs
}
