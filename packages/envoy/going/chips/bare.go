package chips

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts/keyshape"
)

func LinkBareKeys(answer string, returned func(key string) bool) string {
	return rewriteMarkdown(answer, writeLink, func(out *strings.Builder, markdown string, start, end int) {
		written := start
		for _, found := range issueKey.FindAllStringIndex(markdown[start:end], -1) {
			keyStart, keyEnd := start+found[0], start+found[1]
			key := markdown[keyStart:keyEnd]
			if !wholeKey(markdown, keyStart, keyEnd) || !returned(key) {
				continue
			}
			out.WriteString(markdown[written:keyStart])
			out.WriteString("[" + key + "](dispatch://" + key + ")")
			written = keyEnd
		}
		out.WriteString(markdown[written:end])
	})
}

func HoldsKey(text, key string) bool {
	for at := 0; at < len(text); {
		found := strings.Index(text[at:], key)
		if found < 0 {
			return false
		}
		start := at + found
		if wholeKey(text, start, start+len(key)) {
			return true
		}
		at = start + 1
	}
	return false
}

func writeLink(out *strings.Builder, written, _, _ string) {
	out.WriteString(written)
}

var issueKey = regexp.MustCompile(keyshape.IssueKeyShape)

func wholeKey(text string, start, end int) bool {
	before, _ := utf8.DecodeLastRuneInString(text[:start])
	after, _ := utf8.DecodeRuneInString(text[end:])
	return !joinsKey(before, "/:-_.#@$") && !joinsKey(after, "-_/")
}

func joinsKey(r rune, marks string) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(marks, r)
}
