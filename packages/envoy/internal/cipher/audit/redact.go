// redact.go: the one redactor of the text a session or a model wrote, which every record
// projection applies to a copy of that text before it serializes it: a new audit row's detail
// (Event.Row), a grant-log line and the grant-log route's answer (store.LogGrantEvent,
// store.ReadGrantLog, ProjectDetail) and a release's line (requests.ReleasedMessage). The stored
// request, its reason, its record and the record's hash are never what it reads or writes.
//
// It names two kinds of secret. The first is the values one release handed out (NewRedactor):
// each value of minRedactedBytes or more wherever it occurs. The release collects them (each
// value whole, each string of a stored JSON value, each token of a minted document and each
// airlock placeholder) and hands them here; they are what the redactor looks for and are written
// nowhere. The second is a credential of a well-known shape (credentialTokens and pemPrivateKey),
// whatever its source, which covers a token an earlier release minted and every projection of a
// stored row: no row holds the values a release handed out, so a projection of one names these
// alone. A secret of neither kind is left as written.
//
// Each text field of an Event type, and of the detail types inside it, declares in a source tag
// who wrote its text:
//
//   - session: a session, through what it signed or sent: the reason its request signed, the
//     reason a release call gave, the command a release starts. Every projection redacts it.
//   - model: the model judge's model or that model's provider, which read the session's reason
//     and may quote it: a verdict's reason, an answer that did not parse, a call's error, the
//     judge's refusal. Every projection redacts it.
//   - broker: the broker itself: an id, a kind, a state, a decision, a secret name the policy
//     serves, a service it verified, its own words for why something ended.
//   - operator: an operator, a person, or a launcher an operator's login runs: a login, a host,
//     a launcher's runtime id, slot or claim, a credential's claimed service, the configured
//     model.
//
// TestEveryTextFieldDeclaresItsSource holds every text field to one of the four.
package audit

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// redactedMark is what a projection writes in place of each run of text that holds a secret.
const redactedMark = "[redacted]"

// minRedactedBytes is the shortest handed-out value, and the shortest string of a stored JSON
// value, that a release redacts wherever it occurs. A shorter one is left as written: marking
// every place a few bytes occur would replace every short common word, a user name or `true`,
// and show the value by where the marks land, and a credential that short is not one.
// The rule at the cut has no minimum: an argument the cut ended loses any end, down to one byte,
// that starts a value of this length or more.
const minRedactedBytes = 8

// credentialToken is one token shape the redactor redacts wherever it came from: the prefix that
// names it, the characters of its body, and the fewest of them a whole token holds. Both
// patterns are built from this one table, so a shape added here is matched whole and at the cut
// alike.
type credentialToken struct {
	prefix, body string
	least        int
}

// credentialTokens are the token shapes the common secret scanners name. Each prefix starts with
// a literal of its own (knownCredentialRuns skips to those), so the two AWS prefixes are two rows.
var credentialTokens = []credentialToken{
	{`gh[pousr]_`, `[A-Za-z0-9]`, 36},   // GitHub personal, OAuth, user-to-server, installation and refresh tokens
	{`github_pat_`, `[A-Za-z0-9_]`, 22}, // GitHub fine-grained personal tokens
	{`AKIA`, `[A-Z0-9]`, 16},            // AWS access key ids, long-term
	{`ASIA`, `[A-Z0-9]`, 16},            // AWS access key ids, temporary
	{`ya29\.`, `[A-Za-z0-9_.\-]`, 1},    // Google OAuth access tokens
	{`xoxd-`, `[A-Za-z0-9%/+=-]`, 1},    // Slack d cookies, whose base64 body a -b d=… argument often carries URL-encoded
	{`xox[a-z]-`, `[A-Za-z0-9-]`, 1},    // Slack tokens, every xox prefix: xoxa, xoxb, xoxc, xoxd, xoxe, xoxp, xoxr, xoxs
}

// pemPrivateKey matches a PEM private key block to its END line or, where a cut ended the text
// first, to the text's end, so it needs no form of its own at the cut.
const pemPrivateKey = `-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----(?s:.*?)(?:-----END (?:[A-Z0-9]+ )*PRIVATE KEY-----|\z)`

// knownCredential matches each whole credential of a known shape. knownCredentialAtCut matches
// the start of a token shape running to a text's end, which is what a cut leaves of a token that
// crossed it: too short for the token's own length, and still its first bytes.
var knownCredential, knownCredentialAtCut = credentialPatterns()

func credentialPatterns() (whole, atCut *regexp.Regexp) {
	starts := make([]string, 0, len(credentialTokens))
	for _, token := range credentialTokens {
		starts = append(starts, token.prefix+token.body+"*")
	}
	return regexp.MustCompile(strings.Join(credentialWholes(), "|")), regexp.MustCompile(`(?:` + strings.Join(starts, "|") + `)\z`)
}

// credentialWholes is each alternative of knownCredential, in its order.
func credentialWholes() []string {
	wholes := []string{pemPrivateKey}
	for _, token := range credentialTokens {
		wholes = append(wholes, token.prefix+token.body+"{"+strconv.Itoa(token.least)+",}")
	}
	return wholes
}

// knownCredentialAnchored is knownCredential held to the start of the text it reads, and
// credentialAnchors the literal each of its alternatives starts with, less any that starts with
// another: every match of knownCredential starts where one of them occurs, which is where
// knownCredentialRuns tries it.
var knownCredentialAnchored, credentialAnchors = credentialAnchoring()

func credentialAnchoring() (*regexp.Regexp, []string) {
	var anchors []string
	for _, alternative := range credentialWholes() {
		literal, _ := regexp.MustCompile(alternative).LiteralPrefix()
		if literal == "" {
			// An alternative with no literal start leaves no place to skip to.
			return nil, nil
		}
		anchors = append(anchors, literal)
	}
	slices.Sort(anchors)
	kept := anchors[:0]
	for _, anchor := range anchors {
		if len(kept) == 0 || !strings.HasPrefix(anchor, kept[len(kept)-1]) {
			kept = append(kept, anchor)
		}
	}
	return regexp.MustCompile(`\A(?:` + strings.Join(credentialWholes(), "|") + `)`), kept
}

// knownCredentialRuns is knownCredential.FindAllStringIndex(text, -1): every match, leftmost
// first and none overlapping. It tries the pattern, held to its start, only where an anchor
// occurs, in order, and goes on after each match, as FindAll does: the leftmost place a match can
// start is the leftmost anchor that one starts at, and there the held pattern chooses as the
// whole does. A text with no anchor costs one search for each anchor and no regular expression.
// Where anchors stand closer than one in denseAnchorBytes, trying each costs more than the whole
// pattern's one pass, so the rest of the text goes to FindAll, which from a place no match spans
// answers what the whole text's FindAll answers after it: the pattern reads nothing before its
// start and only \z after it.
func knownCredentialRuns(text string) [][]int {
	if knownCredentialAnchored == nil {
		return knownCredential.FindAllStringIndex(text, -1)
	}
	next := make([]int, len(credentialAnchors))
	for i := range next {
		next[i] = -2
	}
	var runs [][]int
	tries := 0
	for at := 0; at < len(text); {
		if tries > denseAnchorTries && tries*denseAnchorBytes > at {
			for _, match := range knownCredential.FindAllStringIndex(text[at:], -1) {
				runs = append(runs, []int{at + match[0], at + match[1]})
			}
			return runs
		}
		start := -1
		for i, anchor := range credentialAnchors {
			if next[i] == -1 {
				continue
			}
			if next[i] < at {
				found := strings.Index(text[at:], anchor)
				if found < 0 {
					next[i] = -1
					continue
				}
				next[i] = at + found
			}
			if start < 0 || next[i] < start {
				start = next[i]
			}
		}
		if start < 0 {
			break
		}
		tries++
		if match := knownCredentialAnchored.FindStringIndex(text[start:]); match != nil {
			runs = append(runs, []int{start, start + match[1]})
			at = start + match[1]
			continue
		}
		at = start + 1
	}
	return runs
}

// denseAnchorTries anchored tries pass before knownCredentialRuns judges how close its anchors
// stand, and denseAnchorBytes is the fewest bytes a try must cover on average to go on trying.
const (
	denseAnchorTries = 1024
	denseAnchorBytes = 16
)

// Redactor redacts the text a session wrote. The zero Redactor names credentials of a known shape
// alone, which is all a projection of a stored row can name.
type Redactor struct {
	// values are the values a release handed out, each of minRedactedBytes or more.
	values []string
}

// NewRedactor is the Redactor of one release, which names, beside the credentials of a known
// shape, each value of handedOut of minRedactedBytes or more. handedOut is read here alone: no
// record and no line holds it.
func NewRedactor(handedOut []string) Redactor {
	return Redactor{values: slices.DeleteFunc(slices.Clone(handedOut), func(v string) bool { return len(v) < minRedactedBytes })}
}

// CallerText is text a session wrote, as a record holds it. A Redactor is its only maker, so a
// field of this type holds no text a Redactor did not read first.
type CallerText struct{ text string }

// String is the redacted text.
func (t CallerText) String() string { return t.text }

// Text is text with each run that holds a secret replaced by one marker: every place a value of r
// occurs, overlapping ones included, and every credential of a known shape.
func (r Redactor) Text(text string) CallerText {
	return CallerText{redactRuns(text, r.values, false)}
}

// CutText is Text for text a cut may have ended, such as a call's reason record.Sanitize held to
// record.MaxReasonRunes: it also loses an end that is the start of a value or of a token shape,
// as an argument a cut ended does (Command), since that end is what a cut leaves of a secret it
// ran through.
func (r Redactor) CutText(text string) CallerText {
	return CallerText{redactRuns(text, r.values, true)}
}

// Command is a command a release starts, as its record holds it (Redactor.Command).
type Command struct{ args []string }

// Args is the command's arguments: an empty list for a release that named none, never nil. The
// list is the record's own; a caller reads it and changes nothing in it.
func (c Command) Args() []string {
	if c.args == nil {
		return []string{}
	}
	return c.args
}

// Command is command as a release records it: its first record.MaxCommandArguments arguments,
// each cut by record.ClipArgument, then with every secret redactArgument names replaced by one
// marker and a NUL byte by U+FFFD, then cut again, since a marker can be longer than what it
// replaced. It cuts first so the redaction reads no more of a session's body than a release
// records, however large the body; the rule at the cut catches a secret the cut ran through. A
// NUL byte is in no argument a process runs with, and the JSON a grant.used row holds refuses
// one, so a session that sends one has it replaced rather than failing its own release over a
// line of the log. A session that named no command has an empty one, as a client from before the
// field does.
func (r Redactor) Command(command []string) Command {
	return Command{redactCommand(command, r.values, redactArgument)}
}

// redactCommand is Command with the redaction of one argument passed in, which is how a test
// counts the bytes the redaction is handed. values are a Redactor's, each of minRedactedBytes or
// more.
func redactCommand(command, values []string, redact func(arg string, values []string) string) []string {
	logged := make([]string, 0, min(len(command), record.MaxCommandArguments))
	for _, arg := range command[:min(len(command), record.MaxCommandArguments)] {
		logged = append(logged, redactCommandArgument(arg, values, redact))
	}
	return logged
}

// redactCommandArgument applies the command's clip/redact/NUL/clip rule to one
// argument, also used by the bounded public command writer.
func redactCommandArgument(arg string, values []string, redact func(string, []string) string) string {
	arg = strings.ReplaceAll(redact(record.ClipArgument(arg), values), "\x00", "\uFFFD")
	return record.ClipArgument(arg)
}

// redactArgument is arg with each run that holds a secret replaced by one marker (redactRuns), the
// rule at the cut applied to an argument that record.ReachesTheCut.
func redactArgument(arg string, values []string) string {
	return redactRuns(arg, values, record.ReachesTheCut(arg))
}

// knownShapes is text with each credential of a known shape replaced by one marker: what a
// projection names in text no release's values reach, a model's among it.
func knownShapes(text string) string {
	return redactRuns(text, nil, false)
}

// knownShapesOf is knownShapes of *text, nil for nil, so a key written exactly when it is set
// stays written exactly then.
func knownShapesOf(text *string) *string {
	if text == nil {
		return nil
	}
	return new(knownShapes(*text))
}

// redactRuns is text with each run that holds a secret replaced by one marker: every place a
// value of values occurs, overlapping ones included; every knownCredential match; and, where
// atCut says a cut may have ended text, an end that is the start of a value or of a token shape,
// which is what a cut leaves of a secret it ran through. It marks every such byte before it
// writes anything, so two secrets that overlap are one run with no tail of either left over, and
// a marker the replacement writes is never matched again.
func redactRuns(text string, values []string, atCut bool) string {
	var covered []bool
	mark := func(from, to int) {
		if covered == nil {
			covered = make([]bool, len(text))
		}
		for i := from; i < to; i++ {
			covered[i] = true
		}
	}
	for _, value := range values {
		for at := 0; at < len(text); {
			found := strings.Index(text[at:], value)
			if found < 0 {
				break
			}
			mark(at+found, at+found+len(value))
			at += found + 1
		}
	}
	for _, match := range knownCredentialRuns(text) {
		mark(match[0], match[1])
	}
	if atCut {
		for _, value := range values {
			for k := min(len(value)-1, len(text)); k > 0; k-- {
				if strings.HasSuffix(text, value[:k]) {
					mark(len(text)-k, len(text))
					break
				}
			}
		}
		if match := knownCredentialAtCut.FindStringIndex(text); match != nil {
			mark(match[0], match[1])
		}
	}
	if covered == nil {
		return text
	}
	var out strings.Builder
	for i := 0; i < len(text); {
		if !covered[i] {
			out.WriteByte(text[i])
			i++
			continue
		}
		out.WriteString(redactedMark)
		for i < len(text) && covered[i] {
			i++
		}
	}
	return out.String()
}

// JSONStrings is every string at any depth of value read as JSON, keys left out: nil for a value
// that is not JSON. A release redacts each such string of a stored value, since a command takes a
// stored login or key pair apart and holds its fields.
func JSONStrings(value string) []string {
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
