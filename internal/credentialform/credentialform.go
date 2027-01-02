// Package credentialform holds the forms by which a credential shows in a text whatever its source,
// and masks each credential of one of them.
package credentialform

import (
	"cmp"
	"encoding/base64"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Mark stands in the place of each masked credential.
const Mark = "[redacted]"

// Token is one token form: the prefix that names it, the characters of its body, and the fewest of
// them a whole token holds. Prefix and Body are regular expressions.
type Token struct {
	Prefix, Body string
	Least        int
}

// Tokens are the token forms the common secret scanners name, and Dispatch's own agent token. A
// prefix without a choice in it is found soonest (MayHold): the names of the log's own fields hold
// gh, so one form for every ghp_, gho_, ghu_, ghs_ and ghr_ would have each such line searched.
var Tokens = []Token{
	{`ghp_`, `[A-Za-z0-9]`, 36},
	{`gho_`, `[A-Za-z0-9]`, 36},
	{`ghu_`, `[A-Za-z0-9]`, 36},
	{`ghs_`, `[A-Za-z0-9]`, 36},
	{`ghr_`, `[A-Za-z0-9]`, 36},
	{`github_pat_`, `[A-Za-z0-9_]`, 22},
	{`AKIA`, `[A-Z0-9]`, 16},
	{`ASIA`, `[A-Z0-9]`, 16},
	{`ya29\.`, `[A-Za-z0-9_.\-]`, 1},
	{`xoxd-`, `[A-Za-z0-9%/+=-]`, 1},
	{`xox[a-z]-`, `[A-Za-z0-9-]`, 1},
	{`tskey-`, `[A-Za-z0-9_-]`, 1},
	{`sk-ant-`, `[A-Za-z0-9_-]`, 1},
	{`dsp_`, `[A-Za-z0-9_-]`, 43},
}

const (
	pemPrivateKey = `-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----(?s:.*?)(?:-----END (?:[A-Z0-9]+ )*PRIVATE KEY-----|\z)`
	signedToken   = `eyJ[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]{43,}`
)

// Form is one form of credential. Whole matches a whole credential of it.
type Form struct {
	Whole *regexp.Regexp
	opens string
	next  func(credential string) int
}

// Forms is each of Tokens, a PEM private key block and a signed JWT. The block runs to its END line
// or, where a cut ended the text first, to the text's end, so it needs no form of its own at the cut.
// The JWT's header opens with {" and a letter, which base64url writes as eyJ, and its signature is of
// 32 bytes or more. The two least lengths leave a dotted name that only holds those three letters as
// written.
var Forms = allForms()

var privateKey = newForm(pemPrivateKey, func(block string) int {
	if last := strings.LastIndex(block, "-----BEGIN "); last > 0 {
		return last
	}
	return len(block) - len("-----")
})

func allForms() []Form {
	forms := []Form{
		privateKey,
		newForm(signedToken, func(token string) int { return strings.IndexByte(token, '.') }),
	}
	for _, token := range Tokens {
		whole := token.Prefix + token.Body + "{" + strconv.Itoa(token.Least) + ",}"
		forms = append(forms, newForm(whole, func(credential string) int { return len(credential) - len(token.Prefix) }))
	}
	return forms
}

func newForm(whole string, next func(credential string) int) Form {
	pattern := regexp.MustCompile(whole)
	opens, _ := pattern.LiteralPrefix()
	return Form{Whole: pattern, opens: opens, next: next}
}

var openingPairs = func() (pairs [256][256]bool) {
	for _, form := range Forms {
		pairs[form.opens[0]][form.opens[1]] = true
	}
	return pairs
}()

// MayHold is false for a text that no form's opening is in, which therefore holds no credential. The
// log asks it of every line, so it reads the text once for all forms together.
func MayHold(text string) bool {
	for i := 1; i < len(text); i++ {
		if openingPairs[text[i-1]][text[i]] && opensAForm(text[i-1:]) {
			return true
		}
	}
	return false
}

func opensAForm(text string) bool {
	return slices.ContainsFunc(Forms, func(form Form) bool { return strings.HasPrefix(text, form.opens) })
}

// Span is a run of a text's bytes: From is its first byte, and To the byte after its last.
type Span struct{ From, To int }

// Spans is the span of each whole credential in text. The end of one can be the start of the next,
// as a token's body takes in the first letters of the token behind it, so the search goes on inside
// each credential it has found. It goes on where the first credential that ends behind this one can
// start (Form.next), not at the next byte: a long text of one repeated prefix would cost the square
// of its length, under the lock of the log.
func Spans(text string) []Span {
	var spans []Span
	for _, form := range Forms {
		spans = append(spans, form.spans(text)...)
	}
	return spans
}

func (form Form) spans(text string) []Span {
	var spans []Span
	for at := 0; strings.Contains(text[at:], form.opens); {
		found := form.Whole.FindStringIndex(text[at:])
		if found == nil {
			break
		}
		from, to := at+found[0], at+found[1]
		spans = append(spans, Span{from, to})
		at = from + max(1, form.next(text[from:to]))
	}
	return spans
}

// Replace is text with one Mark in the place of each run of bytes that spans cover. Spans that
// overlap or touch are one run, so no tail of either is left. It sorts spans.
func Replace(text string, spans []Span) string {
	slices.SortFunc(spans, func(a, b Span) int { return cmp.Compare(a.From, b.From) })
	var out strings.Builder
	end := 0
	for i, span := range spans {
		if i == 0 || span.From > end {
			out.WriteString(text[end:span.From])
			out.WriteString(Mark)
		}
		end = max(end, span.To)
	}
	out.WriteString(text[end:])
	return out.String()
}

const begunSignedToken = `eyJ(?:[A-Za-z0-9_-]*|[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_.\-]*)`

var begunForms = func() []*regexp.Regexp {
	begun := []*regexp.Regexp{regexp.MustCompile(begunSignedToken + `\z`)}
	for _, token := range Tokens {
		begun = append(begun, regexp.MustCompile(token.Prefix+token.Body+`*\z`))
	}
	return begun
}()

// BegunAtEnd is the span of a credential's start that runs to the end of text, and whether text ends
// in one. It is what a cut leaves of a credential that crossed it: too short for the least length of
// its form, and still its first bytes. Ask it only of a text that a cut ended, since other text can
// end this way too, such as base64 text that starts with eyJ. What is left of a signed JWT can end in
// any of its parts: a header that ended before the cut has the least length of a whole one's, and one
// that the cut ran through can have any. A PEM private key needs no rule here, since its whole form
// runs to the text's end.
//
// Each form has an expression of its own, which opens with the form's first letters, so a search
// skips to them. One expression for all of them would open with none and try every byte.
func BegunAtEnd(text string) (Span, bool) {
	from := len(text)
	for _, form := range begunForms {
		if found := form.FindStringIndex(text); found != nil {
			from = min(from, found[0])
		}
	}
	return Span{from, len(text)}, from < len(text)
}

const maskCutReads = 16 << 10

// MaskCut is text with its credentials masked and then cut to at most limit bytes, at the start of a
// character, and whether the cut left anything out. It is for a text that somebody else sent and the
// log keeps in part: a cut before the mask leaves the start of a credential that the mask no longer
// knows. It reads the first 16 KiB of text and no more, since a sender chooses how long the text is,
// and it masks a credential that only begins there too. A text that is cut or masked and is the base64
// of bytes that open a credential keeps nothing, since the mask of a line knows base64 by the whole of
// it. The result is a copy, so keeping it keeps no other part of text in memory.
func MaskCut(text string, limit int) (masked string, cut bool) {
	return maskCut(text, limit, false)
}

// MaskCutAgain is MaskCut for a text that an earlier cut ended before anything masked it, such as an
// id that was stored cut. It masks also the start of a credential that runs to the text's end.
func MaskCutAgain(text string, limit int) string {
	masked, _ := maskCut(text, limit, true)
	return masked
}

func maskCut(text string, limit int, cut bool) (string, bool) {
	read := upTo(text, maskCutReads)
	cut = cut || len(read) < len(text)
	whole := read
	if MayHold(read) {
		spans := Spans(read)
		if cut {
			if begun, ok := BegunAtEnd(read); ok {
				spans = append(spans, begun)
			}
		}
		whole = Replace(read, spans)
	}
	masked := upTo(whole, limit)
	cut = cut || len(masked) < len(whole)
	if (cut || whole != read) && opensInBase64(read) {
		return "", true
	}
	return strings.Clone(masked), cut
}

// MaskBound is MaskCut with the length of the whole text behind a text that it cut: "… (N bytes)".
func MaskBound(text string, limit int) string {
	masked, cut := MaskCut(text, limit)
	if !cut {
		return masked
	}
	return fmt.Sprintf("%s… (%d bytes)", masked, len(text))
}

var lineBreaks = strings.NewReplacer("\r", "", "\n", "")

func opensInBase64(text string) bool {
	text = lineBreaks.Replace(text)
	bytes, err := base64.StdEncoding.DecodeString(text[:len(text)/4*4])
	return err == nil && MayHold(string(bytes))
}

func upTo(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// MaskPrivateKeys is text with each PEM private key block in it replaced by Mark, and no other form
// masked. A writer that splits a text at its line breaks calls it first, since the lines after a
// block's first one do not show what they are.
func MaskPrivateKeys(text string) string { return Replace(text, privateKey.spans(text)) }

// Mask is text with each whole credential in it replaced by Mark, and whether it held one.
func Mask(text string) (masked string, held bool) {
	spans := Spans(text)
	return Replace(text, spans), len(spans) > 0
}
