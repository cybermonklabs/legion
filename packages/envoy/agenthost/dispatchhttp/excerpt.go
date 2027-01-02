package dispatchhttp

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	redactedText     = "[redacted]"
	excerptScanLimit = 64 * 1024
	bearerPiece      = 8
	headLength       = 120
)

const jsSpaceClass = `\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`

func asciiFold(word string) string {
	var out strings.Builder
	for _, c := range word {
		if c >= 'a' && c <= 'z' {
			out.WriteString("[" + string(c) + string(c-32) + "]")
			continue
		}
		out.WriteString(regexp.QuoteMeta(string(c)))
	}
	return out.String()
}

func foldAll(words ...string) string {
	folded := make([]string, len(words))
	for i, word := range words {
		folded[i] = asciiFold(word)
	}
	return strings.Join(folded, "|")
}

var (
	jsSpaceRun   = regexp.MustCompile(`[` + jsSpaceClass + `]+`)
	anyTag       = regexp.MustCompile(`<[^<>]*>`)
	authValue    = regexp.MustCompile(`(\b(?:` + foldAll("authorization", "dpop") + `)["']?[` + jsSpaceClass + `]*[:=][` + jsSpaceClass + `]*(?:\[[` + jsSpaceClass + `]*)?["']?(?:(?:` + foldAll("bearer", "basic", "digest", "token", "dpop") + `)[` + jsSpaceClass + `]+)?)[^` + jsSpaceClass + `"'<>,;\]]+`)
	schemeValue  = regexp.MustCompile(`(\b(?:` + foldAll("bearer", "dpop") + `)[` + jsSpaceClass + `]+)[^` + jsSpaceClass + `"'<>,;]+`)
	jwtCandidate = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`)
)

func isHighSurrogate(unit uint16) bool { return unit >= 0xd800 && unit <= 0xdbff }

func isLowSurrogate(unit uint16) bool { return unit >= 0xdc00 && unit <= 0xdfff }

func cutUnits(text []uint16, limit int) []uint16 {
	if limit <= 0 {
		return nil
	}
	end := min(len(text), limit)
	for ; end > 0; end-- {
		last := text[end-1]
		unmatched := isHighSurrogate(last) || (isLowSurrogate(last) && !(end >= 2 && isHighSurrogate(text[end-2])))
		if !unmatched {
			break
		}
	}
	return text[:end]
}

func characterStart(text []uint16, at int) int {
	if at > 0 && at < len(text) && isHighSurrogate(text[at-1]) && isLowSurrogate(text[at]) {
		return at - 1
	}
	return at
}

func indexUnits(text, piece []uint16, from int) int {
	for at := from; at+len(piece) <= len(text); at++ {
		match := true
		for k, unit := range piece {
			if text[at+k] != unit {
				match = false
				break
			}
		}
		if match {
			return at
		}
	}
	return -1
}

func redactTokens(text string, tokens []string) string {
	units := hookkit.UTF16(text)
	tokenUnits := make([][]uint16, len(tokens))
	lengths := make([]int, len(tokens))
	longest := 0
	for i, token := range tokens {
		tokenUnits[i] = hookkit.UTF16(token)
		lengths[i] = min(bearerPiece, len(tokenUnits[i]))
		longest = max(longest, lengths[i])
	}
	if longest == 0 {
		return hookkit.FromUTF16(cutUnits(units, excerptScanLimit))
	}
	scanned := units[:min(len(units), excerptScanLimit+longest-1)]
	covered := make([]bool, len(scanned))
	for i, token := range tokenUnits {
		length := lengths[i]
		if length == 0 {
			continue
		}
		seen := map[string]bool{}
		for at := 0; at+length <= len(token); at++ {
			piece := token[at : at+length]
			name := unitsKey(piece)
			if seen[name] {
				continue
			}
			seen[name] = true
			for found := indexUnits(scanned, piece, 0); found != -1 && found < excerptScanLimit; found = indexUnits(scanned, piece, found+1) {
				for k := found; k < found+length; k++ {
					covered[k] = true
				}
			}
		}
	}
	for i := 1; i < len(covered); i++ {
		if covered[i] != covered[i-1] && characterStart(scanned, i) < i {
			covered[i-1] = true
			covered[i] = true
		}
	}
	var out []uint16
	kept := 0
	for start := indexBool(covered, true, 0); start != -1; start = indexBool(covered, true, kept) {
		out = append(out, scanned[kept:start]...)
		out = append(out, hookkit.UTF16(redactedText)...)
		end := indexBool(covered, false, start)
		if end == -1 {
			kept = len(scanned)
		} else {
			kept = end
		}
	}
	if kept < excerptScanLimit && kept < len(scanned) {
		out = append(out, scanned[kept:min(len(scanned), excerptScanLimit)]...)
	}
	return hookkit.FromUTF16(cutUnits(out, excerptScanLimit))
}

func unitsKey(units []uint16) string {
	var out strings.Builder
	for _, unit := range units {
		out.WriteString(strconv.Itoa(int(unit)))
		out.WriteByte(',')
	}
	return out.String()
}

func indexBool(values []bool, want bool, from int) int {
	for i := from; i < len(values); i++ {
		if values[i] == want {
			return i
		}
	}
	return -1
}

func isWordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func hasPrefixFold(text, prefix string) bool {
	return len(text) >= len(prefix) && strings.EqualFold(text[:len(prefix)], prefix)
}

func dropScriptBlocks(text string) string {
	var out strings.Builder
	at := 0
	for at < len(text) {
		open := strings.IndexByte(text[at:], '<')
		if open < 0 {
			break
		}
		open += at
		end, ok := scriptBlockEnd(text, open)
		if !ok {
			out.WriteString(text[at : open+1])
			at = open + 1
			continue
		}
		out.WriteString(text[at:open])
		out.WriteByte(' ')
		at = end
	}
	out.WriteString(text[at:])
	return out.String()
}

func scriptBlockEnd(text string, open int) (int, bool) {
	for _, name := range []string{"script", "style"} {
		nameEnd := open + 1 + len(name)
		if !hasPrefixFold(text[open+1:], name) {
			continue
		}
		if nameEnd < len(text) && isWordByte(text[nameEnd]) {
			continue
		}
		close := strings.IndexAny(text[nameEnd:], "<>")
		if close < 0 || text[nameEnd+close] != '>' {
			continue
		}
		bodyStart := nameEnd + close + 1
		for search := bodyStart; ; {
			rel := strings.Index(text[search:], "</")
			if rel < 0 {
				return len(text), true
			}
			tag := search + rel + 2
			if hasPrefixFold(text[tag:], name) {
				after := skipJSSpace(text, tag+len(name))
				if after < len(text) && text[after] == '>' {
					return after + 1, true
				}
			}
			search = search + rel + 1
		}
	}
	return 0, false
}

func skipJSSpace(text string, at int) int {
	for at < len(text) {
		r, size := utf8.DecodeRuneInString(text[at:])
		if !hookkit.IsJSSpace(r) {
			break
		}
		at += size
	}
	return at
}

func redactJWTs(text string) string {
	var out strings.Builder
	from, copied := 0, 0
	for from < len(text) {
		loc := jwtCandidate.FindStringIndex(text[from:])
		if loc == nil {
			break
		}
		start, end := from+loc[0], from+loc[1]
		if start > 0 && (isWordByte(text[start-1]) || text[start-1] == '-') {
			from = start + 1
			continue
		}
		out.WriteString(text[copied:start])
		out.WriteString(redactedText)
		copied, from = end, end
	}
	out.WriteString(text[copied:])
	return out.String()
}

func textHead(text string) string {
	flat := hookkit.TrimJS(jsSpaceRun.ReplaceAllString(text, " "))
	units := hookkit.UTF16(flat)
	if len(units) <= headLength {
		return flat
	}
	return hookkit.FromUTF16(cutUnits(units, headLength)) + "…"
}

func trimmedTokens(tokens []string) []string {
	out := make([]string, len(tokens))
	for i, token := range tokens {
		out[i] = hookkit.TrimJS(token)
	}
	return out
}

func excerpt(text string, tokens []string) string {
	plain := redactTokens(text, trimmedTokens(tokens))
	plain = dropScriptBlocks(plain)
	plain = anyTag.ReplaceAllString(plain, " ")
	plain = authValue.ReplaceAllString(plain, "${1}"+redactedText)
	plain = schemeValue.ReplaceAllString(plain, "${1}"+redactedText)
	return textHead(redactJWTs(plain))
}

func bodyForText(text string, tokens []string, notWhat string) string {
	if quoted := excerpt(text, tokens); quoted != "" {
		return "a body that is not " + notWhat + " (" + hookkit.QuoteJS(quoted) + ")"
	}
	if text == "" {
		return "an empty body"
	}
	within := ""
	if hookkit.UTF16Len(text) > excerptScanLimit {
		within = " in its first 64 KiB"
	}
	return "a body of " + groupDigits(len(text)) + " bytes and no readable text" + within
}

func groupDigits(n int) string {
	digits := strconv.Itoa(n)
	var out strings.Builder
	for i, c := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			out.WriteByte(',')
		}
		out.WriteRune(c)
	}
	return out.String()
}

func redirectOrigin(status int, location string, hasLocation bool, requestURL string, tokens []string) (string, bool) {
	if status < 300 || status > 399 || !hasLocation || hookkit.TrimJS(location) == "" {
		return "", false
	}
	base, err := hookkit.ParseURL(requestURL, nil)
	if err != nil {
		return "", false
	}
	target, err := hookkit.ParseURL(location, base)
	if err != nil {
		return "", false
	}
	origin := target.Origin()
	if origin == "null" {
		return "", false
	}
	shown := excerpt(origin, tokens)
	return shown, shown != ""
}

type sentTokens struct {
	tokens []string
}

func (s *sentTokens) note(presented http.Header) {
	header := ""
	for name, values := range presented {
		if strings.EqualFold(name, "authorization") && len(values) > 0 {
			header = values[0]
			break
		}
	}
	token := hookkit.TrimJS(leadingScheme.ReplaceAllString(hookkit.TrimJS(header), ""))
	if token == "" || (len(s.tokens) > 0 && s.tokens[0] == token) {
		return
	}
	for i, known := range s.tokens {
		if known == token {
			s.tokens = append(s.tokens[:i], s.tokens[i+1:]...)
			break
		}
	}
	s.tokens = append([]string{token}, s.tokens...)
}

var leadingScheme = regexp.MustCompile(`^[^` + jsSpaceClass + `]+[` + jsSpaceClass + `]+`)

func (s *sentTokens) with(current string) []string {
	held := hookkit.TrimJS(current)
	if held == "" {
		return append([]string(nil), s.tokens...)
	}
	out := []string{held}
	for _, token := range s.tokens {
		if token != held {
			out = append(out, token)
		}
	}
	return out
}
