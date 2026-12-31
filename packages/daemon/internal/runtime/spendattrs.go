package runtime

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const SpendAttributesVariable = "OTEL_RESOURCE_ATTRIBUTES"

const (
	SpendIssueAttribute      = "legion.issue"
	SpendRoleAttribute       = "legion.role"
	SpendRepositoryAttribute = "legion.repository"
	SpendArmsAttribute       = "legion.arms"
)

const SpendAttributeLimit = 255

func SpendArmsValue(variants []Variant) string {
	var b strings.Builder
	for index, variant := range variants {
		if index > 0 {
			b.WriteByte(',')
		}
		b.WriteString(variant.Experiment)
		b.WriteByte(':')
		b.WriteString(variant.Name)
	}
	return b.String()
}

func spendDetectorSpace(r rune) bool {
	return r == '\uFEFF' || (r != '\u0085' && unicode.IsSpace(r))
}

func spendTrailing(r rune) bool {
	return r == ',' || spendDetectorSpace(r)
}

const spendHex = "0123456789ABCDEF"

func SpendResourceAttributes(operator string, spec SpawnSpec) string {
	issue := spendEncode(spec.Issue)
	role := spendEncode(string(spec.Role))
	kept := strings.TrimRightFunc(operator, spendTrailing)

	var b strings.Builder
	b.Grow(len(kept) + len(SpendIssueAttribute) + len(issue) + len(SpendRoleAttribute) + len(role) + 4)
	b.WriteString(kept)
	if spec.Issue != "" {
		spendMember(&b, SpendIssueAttribute, issue)
	}
	if spec.Role != "" {
		spendMember(&b, SpendRoleAttribute, role)
	}
	// The repository of the launch's task, or the issue's for a launch without a task, by GitHub's current name. It is
	// written in lower case: an issue's record holds GitHub's capitals and a task's placement Dispatch's lower case,
	// and one repository must be one value to whoever groups calls by it.
	repository := spec.Repository
	if !spec.CurrentRepository.IsZero() {
		repository = spec.CurrentRepository
	}
	if !repository.IsZero() {
		spendMember(&b, SpendRepositoryAttribute, spendEncode(strings.ToLower(repository.String())))
	}
	if len(spec.Variants) > 0 {
		spendMember(&b, SpendArmsAttribute, spendEncode(SpendArmsValue(spec.Variants)))
	}
	return b.String()
}

func spendMember(b *strings.Builder, key, value string) {
	if b.Len() > 0 {
		b.WriteByte(',')
	}
	b.WriteString(key)
	b.WriteByte('=')
	b.WriteString(value)
}

func SpendAttributesRefusal(value string) string {
	for _, member := range strings.Split(value, ",") {
		trimmed := strings.TrimFunc(member, spendDetectorSpace)
		if trimmed == "" {
			continue
		}
		parts := strings.Split(member, "=")
		if len(parts) != 2 {
			return fmt.Sprintf("its member %q does not split on = into exactly one key and one value", trimmed)
		}
		key := strings.TrimFunc(parts[0], spendDetectorSpace)
		if key == "" {
			return fmt.Sprintf("its member %q has an empty key", trimmed)
		}
		decodedKey, problem := spendDecode(key)
		if problem != "" {
			return fmt.Sprintf("its member %q has a key with %s", trimmed, problem)
		}
		decodedValue, problem := spendDecode(strings.TrimFunc(parts[1], spendDetectorSpace))
		if problem != "" {
			return fmt.Sprintf("its member %q has a value with %s", trimmed, problem)
		}
		if n := spendUTF16Len(decodedKey); n > SpendAttributeLimit {
			return fmt.Sprintf("its member %q has a key of %d characters once percent-decoded, over the detector's 255", trimmed, n)
		}
		if n := spendUTF16Len(decodedValue); n > SpendAttributeLimit {
			return fmt.Sprintf("its member %q has a value of %d characters once percent-decoded, over the detector's 255", trimmed, n)
		}
		if decodedKey == SpendIssueAttribute || decodedKey == SpendRoleAttribute {
			return fmt.Sprintf("its member %q names %s, which the runtime writes into every launch itself", trimmed, decodedKey)
		}
		if decodedKey == SpendRepositoryAttribute {
			return fmt.Sprintf("its member %q names %s, which the runtime writes into every launch that works in a repository", trimmed, decodedKey)
		}
		if decodedKey == SpendArmsAttribute {
			return fmt.Sprintf("its member %q names %s, which the runtime writes into every launch that runs in an experiment's arm", trimmed, decodedKey)
		}
	}
	return ""
}

func spendEncode(s string) string {
	escapes := 0
	for i := range len(s) {
		if !spendUnreserved(s[i]) {
			escapes++
		}
	}
	if escapes == 0 {
		return s
	}
	out := make([]byte, 0, len(s)+2*escapes)
	for i := range len(s) {
		if c := s[i]; spendUnreserved(c) {
			out = append(out, c)
		} else {
			out = append(out, '%', spendHex[c>>4], spendHex[c&0x0f])
		}
	}
	return string(out)
}

func spendUnreserved(c byte) bool {
	switch {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		return true
	}
	return c == '-' || c == '.' || c == '_' || c == '~'
}

func spendDecode(s string) (string, string) {
	if !strings.ContainsRune(s, '%') {
		return s, ""
	}
	var b strings.Builder
	b.Grow(len(s))
	var escaped []byte
	flush := func() bool {
		if len(escaped) == 0 {
			return true
		}
		if !utf8.Valid(escaped) {
			return false
		}
		b.Write(escaped)
		escaped = escaped[:0]
		return true
	}
	for i := 0; i < len(s); {
		if s[i] != '%' {
			if !flush() {
				return "", "percent escapes that are not valid UTF-8"
			}
			b.WriteByte(s[i])
			i++
			continue
		}
		if i+2 >= len(s) {
			return "", "a malformed percent escape"
		}
		hi, hiOK := spendUnhex(s[i+1])
		lo, loOK := spendUnhex(s[i+2])
		if !hiOK || !loOK {
			return "", "a malformed percent escape"
		}
		escaped = append(escaped, hi<<4|lo)
		i += 3
	}
	if !flush() {
		return "", "percent escapes that are not valid UTF-8"
	}
	return b.String(), ""
}

func spendUnhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func spendUTF16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}
