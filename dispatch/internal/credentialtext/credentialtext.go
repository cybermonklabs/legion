// Package credentialtext replaces what looks like a credential or a login code in a text that
// Dispatch sends to a model or shows to an agent.
//
// Its rules decide what a model reads, and the model's error rates were measured with them. So a
// change of one, a stricter one too, makes those rates unknown. The rules are stricter than the
// measured ones in two cases: they also replace an agent token of Dispatch, and MaskWithCodes six
// to eight digits before the full stop of a sentence. Neither changes a measured request, so the
// rates stand. The letters, digits and spaces of the rules are Unicode's, where \b, \d and \s of
// regexp are ASCII's alone.
package credentialtext

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const redacted = "[redacted]"

// Masked is a text whose credentials are replaced. Only this package makes one that is not empty,
// so a function that takes a Masked cannot be given a text that nobody masked.
type Masked struct{ text string }

// String is the masked text.
func (m Masked) String() string { return m.text }

type fixed string

// Labelled is m after label, and empty where m is. Outside this package label can only be a
// constant, so no text from elsewhere becomes a Masked through it.
func (m Masked) Labelled(label fixed) Masked {
	if m.text == "" {
		return m
	}
	return Masked{string(label) + m.text}
}

// Join is those of parts that are not empty, with separator between them. Outside this package
// separator can only be a constant, as Labelled's label.
func Join(separator fixed, parts ...Masked) Masked {
	var texts []string
	for _, part := range parts {
		if part.text != "" {
			texts = append(texts, part.text)
		}
	}
	return Masked{strings.Join(texts, string(separator))}
}

const (
	space   = `\s\v\x{85}\p{Z}`
	outside = `[^\p{L}\p{N}_]`

	upTo80Between = `(?:` + outside + `|` + outside + `.{0,78}` + outside + `)`
)

var (
	privateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`)
	codeState  = regexp.MustCompile(`[A-Za-z0-9_-]{16,}#[A-Za-z0-9_-]{16,}`)
	knownToken = regexp.MustCompile(`\b(?:gh[pousr]_|github_pat_|sk-|xox[abeprs]-|xapp-|AKIA|ASIA|ya29\.|glpat-|AIza|hf_|npm_|pypi-|dckr_pat_|tskey-|ops_|lin_api_|dp\.st\.|dsp_)[A-Za-z0-9_\-.]{8,}`)
	webToken   = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}(?:\.[A-Za-z0-9_-]*){1,2}`)
	linkSecret = regexp.MustCompile(`(?i)([?&#](?:code|state|token|access_token|id_token|refresh_token|key|sig|signature|secret|password|code_challenge|X-Goog-Signature|X-Amz-Signature)=)[^` + space + `&#)\]>"']+`)
	secretName = regexp.MustCompile(`(?i)\b(?:password|passwd|passphrase|secret|api[_ -]?key|token|bearer)(?:[` + space + `]*[:=][` + space + `]*|[` + space + `]+is[` + space + `]+)["'` + "`" + `]?`)
	longString = regexp.MustCompile(`[A-Za-z0-9_-]{20,}`)

	pairedCode = regexp.MustCompile(`\b[A-Z0-9]{4}-[A-Z0-9]{4}`)
	digitCode  = regexp.MustCompile(`\p{Nd}{6,8}`)

	hexOrUUID = regexp.MustCompile(`^[0-9a-fA-F-]+$`)
	digits    = regexp.MustCompile(`[0-9]+`)
	flip      = regexp.MustCompile(`[a-z][A-Z]|[A-Z][a-z]|[0-9][A-Za-z]|[A-Za-z][0-9]`)

	loginCode = regexp.MustCompile(`(?is)` +
		`(?:\A|` + outside + `)(?:login|sign[- ]?in|device|verification|one[- ]time|2fa|otp)` + upTo80Between + `code(?:` + outside + `|\z)` +
		`|(?:\A|` + outside + `)code` + upTo80Between + `(?:login|sign[- ]?in|paste|answer)(?:` + outside + `|\z)`)
)

// Mask is text with each credential in it replaced: known forms of tokens and private keys,
// code#state pairs, secrets in links, values after words such as "password:", and long strings of
// mixed letters and digits. A commit id and a UUID stay.
func Mask(text string) Masked { return Masked{maskCredentials(text)} }

// MaskWithCodes is Mask that also replaces short codes: six to eight digits, and two groups of four
// capitals or digits. It is for the answer to a question about a login code (AboutLoginCode), since
// in any other text such a string is mostly a number that the reader needs.
func MaskWithCodes(text string) Masked {
	text = replaceWhole(maskCredentials(text), pairedCode, inWord, func(after string) bool {
		next, _ := utf8.DecodeRuneInString(after)
		return inWord(next)
	})
	return Masked{replaceWhole(text, digitCode,
		func(r rune) bool { return inWord(r) || strings.ContainsRune("#/.-", r) },
		func(after string) bool {
			next, size := utf8.DecodeRuneInString(after)
			if next == '.' {
				next, _ = utf8.DecodeRuneInString(after[size:])
				return unicode.IsLetter(next) || unicode.IsNumber(next)
			}
			return inWord(next) || next == '/' || next == '-'
		})}
}

// AboutLoginCode reports whether question asks for a login code, so that its answer may be one.
func AboutLoginCode(question string) bool { return loginCode.MatchString(question) }

func maskCredentials(text string) string {
	text = privateKey.ReplaceAllString(text, redacted)
	text = codeState.ReplaceAllString(text, redacted)
	text = replaceWhole(text, knownToken, inWord, nil)
	text = replaceWhole(text, webToken, inWord, nil)
	text = linkSecret.ReplaceAllString(text, "${1}"+redacted)
	text = replaceNamedSecrets(text)
	return longString.ReplaceAllStringFunc(text, func(s string) string {
		if looksRandom(s) {
			return redacted
		}
		return s
	})
}

func inWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }

func replaceWhole(text string, pattern *regexp.Regexp, notBefore func(rune) bool, notAfter func(after string) bool) string {
	var b strings.Builder
	written := 0
	for from := 0; ; {
		match := pattern.FindStringIndex(text[from:])
		if match == nil {
			b.WriteString(text[written:])
			return b.String()
		}
		start, end := from+match[0], from+match[1]
		before, beforeSize := utf8.DecodeLastRuneInString(text[:start])
		if beforeSize > 0 && notBefore(before) || notAfter != nil && notAfter(text[end:]) {
			_, size := utf8.DecodeRuneInString(text[start:])
			from = start + size
			continue
		}
		b.WriteString(text[written:start] + redacted)
		written, from = end, end
	}
}

func replaceNamedSecrets(text string) string {
	var b strings.Builder
	written, runEnd, lastDigit := 0, 0, 0
	for _, match := range secretName.FindAllStringIndex(text, -1) {
		start := match[1]
		before, size := utf8.DecodeLastRuneInString(text[:match[0]])
		if match[0] < written || size > 0 && inWord(before) {
			continue
		}
		if start >= runEnd {
			run := upTo(text[start:], func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("\"'`", r) })
			runEnd, lastDigit = start+len(run), start+strings.LastIndexFunc(run, unicode.IsDigit)
		}
		if lastDigit < start {
			continue
		}
		value := upTo(text[start:runEnd], func(r rune) bool { return strings.ContainsRune(",;)", r) })
		if utf8.RuneCountInString(value) < 8 {
			continue
		}
		b.WriteString(text[written:start] + redacted)
		written = start + len(value)
	}
	b.WriteString(text[written:])
	return b.String()
}

func upTo(text string, stop func(rune) bool) string {
	if end := strings.IndexFunc(text, stop); end >= 0 {
		return text[:end]
	}
	return text
}

func looksRandom(s string) bool {
	if hexOrUUID.MatchString(s) || !strings.ContainsFunc(s, unicode.IsUpper) || !strings.ContainsFunc(s, unicode.IsLower) {
		return false
	}
	groups := len(digits.FindAllStringIndex(s, -1))
	return groups > 0 && len(s) >= 40 || groups > 1 && 3*len(flip.FindAllStringIndex(s, -1)) >= len(s)
}
