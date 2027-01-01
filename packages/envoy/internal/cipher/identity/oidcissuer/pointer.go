package oidcissuer

import (
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxClaimBytes is the longest account or instance value a token's claim may hold.
const maxClaimBytes = 256

// Pointer is an RFC 6901 JSON Pointer into a token's verified claims, such as
// /actor.example/account: its text and its reference tokens, unescaped.
type Pointer struct {
	text   string
	tokens []string
}

// ParsePointer reads text as a JSON Pointer that names a member: it opens with "/", holds no empty
// reference token, and escapes "~" only as ~0 and "/" only as ~1. The error words complete a
// sentence that names the pointer.
func ParsePointer(text string) (Pointer, error) {
	if !strings.HasPrefix(text, "/") {
		return Pointer{}, errors.New("is no JSON Pointer to a claim: it opens with /")
	}
	var tokens []string
	for raw := range strings.SplitSeq(text[1:], "/") {
		if raw == "" {
			return Pointer{}, errors.New("holds an empty reference token")
		}
		token, ok := unescape(raw)
		if !ok {
			return Pointer{}, errors.New("holds a ~ that is not ~0 or ~1")
		}
		tokens = append(tokens, token)
	}
	return Pointer{text: text, tokens: tokens}, nil
}

func unescape(raw string) (string, bool) {
	if !strings.Contains(raw, "~") {
		return raw, true
	}
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] != '~' {
			b.WriteByte(raw[i])
			continue
		}
		if i+1 == len(raw) {
			return "", false
		}
		switch raw[i+1] {
		case '0':
			b.WriteByte('~')
		case '1':
			b.WriteByte('/')
		default:
			return "", false
		}
		i++
	}
	return b.String(), true
}

// String is the pointer as its setting wrote it.
func (p Pointer) String() string { return p.text }

// Resolve is the string the pointer names in claims, a verified token's claims as JSON decodes
// them, and "" and false where it names nothing, something other than a string, or a string no
// account or instance is (claimValue), so a caller that reads only the string reads none. An
// object's member is named by its key, an array's element by its decimal index.
func (p Pointer) Resolve(claims map[string]any) (string, bool) {
	var value any = claims
	for _, token := range p.tokens {
		switch node := value.(type) {
		case map[string]any:
			next, ok := node[token]
			if !ok {
				return "", false
			}
			value = next
		case []any:
			i, err := strconv.Atoi(token)
			if err != nil || i < 0 || i >= len(node) || strconv.Itoa(i) != token {
				return "", false
			}
			value = node[i]
		default:
			return "", false
		}
	}
	text, ok := value.(string)
	if !ok || !claimValue(text) {
		return "", false
	}
	return text, true
}

// claimValue reports whether text is a value an account or an instance may be: non-empty, at most
// maxClaimBytes bytes of UTF-8, printable, with no white space, so the account it makes is one
// BROKER_OIDC_ACCOUNTS can name and neither is a string the broker's store refuses.
func claimValue(text string) bool {
	if text == "" || len(text) > maxClaimBytes || !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if !unicode.IsPrint(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}
