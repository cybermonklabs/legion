package chips

import (
	"slices"
	"strings"
	"unicode"
)

func KeepLinkWords(answer string, items Items) string {
	return RewriteLinks(answer, func(out *strings.Builder, written, words, href string) {
		named, ok := ParseTarget(href)
		if !ok || !strings.HasPrefix(written, "[") || !named.says(words, href, items) {
			out.WriteString(written)
			return
		}
		out.WriteString(strings.TrimRightFunc(words, unicode.IsSpace))
		out.WriteString(" ([")
		out.WriteString(named.Short())
		out.WriteString(written[1+len(words):])
		out.WriteString(")")
	})
}

func (t Target) says(words, href string, items Items) bool {
	said := terms(words)
	if len(said) == 0 {
		return false
	}
	drawn, key, title := t.drawn(items)
	for _, shown := range []string{drawn, key + " " + title, title + " " + key, href, t.Reference(), t.Short()} {
		if holdsRun(terms(shown), said) {
			return false
		}
	}
	return true
}

func terms(written string) []string {
	return strings.FieldsFunc(strings.ToLower(written), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func holdsRun(words, run []string) bool {
	for at := 0; at+len(run) <= len(words); at++ {
		if slices.Equal(words[at:at+len(run)], run) {
			return true
		}
	}
	return false
}
