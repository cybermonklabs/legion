package logmask

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/placeholder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform"
)

const Mark = "[placeholder]"

const markToken = `"` + Mark + `"`

const NotJSON = `{"severity":"ERROR","message":"broker: a log line that was no JSON object was not written"}`

var prefix = regexp.MustCompile(`(?i)` + regexp.QuoteMeta(placeholder.Prefix))

var mintedWord = regexp.MustCompile(`^(?i)[a-z]{1,` + strconv.Itoa(placeholder.MaxMintedWord) + `}-`)

type prefixSet struct {
	kinds   []kindPrefix
	folded  []string
	first   [256]bool
	escaped bool
}

type kindPrefix struct {
	text    string
	pattern *regexp.Regexp
}

var (
	current atomic.Pointer[prefixSet]
	addMu   sync.Mutex
)

func init() { current.Store(newPrefixSet([]string{placeholder.ProxyPasswordPrefix})) }

func AddPrefixes(prefixes []string) {
	addMu.Lock()
	defer addMu.Unlock()
	held := current.Load()
	kinds := make([]string, 0, len(held.kinds)+len(prefixes))
	for _, k := range held.kinds {
		kinds = append(kinds, k.text)
	}
	for _, p := range prefixes {
		read := func(k string) bool { return strings.EqualFold(k, p) }
		if p != "" && !read(placeholder.Prefix) && !slices.ContainsFunc(kinds, read) {
			kinds = append(kinds, p)
		}
	}
	if len(kinds) > len(held.kinds) {
		current.Store(newPrefixSet(kinds))
	}
}

func newPrefixSet(kinds []string) *prefixSet {
	set := &prefixSet{}
	for _, p := range append([]string{placeholder.Prefix}, kinds...) {
		folded := foldASCII(p)
		set.folded = append(set.folded, folded)
		set.first[folded[0]] = true
		if 'a' <= folded[0] && folded[0] <= 'z' {
			set.first[folded[0]-('a'-'A')] = true
		}
	}
	for _, p := range kinds {
		set.kinds = append(set.kinds, kindPrefix{p, regexp.MustCompile(`(?i)` + regexp.QuoteMeta(p))})
		set.escaped = set.escaped || strings.ContainsAny(p, "\"\\/\b\f\n\r\t")
	}
	return set
}

func foldASCII(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == 'ſ':
			return 's'
		case r == '\u212a':
			return 'k'
		case 'A' <= r && r <= 'Z':
			return r + ('a' - 'A')
		}
		return r
	}, text)
}

func Writer(w io.Writer) io.Writer { return maskWriter{w} }

type maskWriter struct{ w io.Writer }

func (m maskWriter) Write(p []byte) (int, error) {
	masked, same := maskLines(p)
	if same {
		return m.w.Write(p)
	}
	if _, err := m.w.Write(masked); err != nil {
		return 0, err
	}
	return len(p), nil
}

// maskLines is p with each of its lines masked (maskLine), and true where that changed nothing:
// then it is p itself, and no line of it was copied. A Write that changed ends in a newline, so a
// line written as NotJSON is a line of its own.
func maskLines(p []byte) ([]byte, bool) {
	if len(p) == 0 {
		return p, true
	}
	var out []byte
	start, rest := 0, bytes.TrimSuffix(p, []byte("\n"))
	for {
		line, after, more := bytes.Cut(rest, []byte("\n"))
		masked, kept := maskLine(line)
		switch {
		case !kept && out == nil:
			out = append(append(make([]byte, 0, len(p)), p[:start]...), masked...)
		case out != nil:
			out = append(out, masked...)
		}
		if !more {
			break
		}
		if out != nil {
			out = append(out, '\n')
		}
		start, rest = start+len(line)+1, after
	}
	if out == nil {
		return p, true
	}
	return append(out, '\n'), false
}

func maskLine(line []byte) ([]byte, bool) {
	if trimmed := bytes.TrimSpace(line); len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(line) {
		return []byte(NotJSON), false
	}
	if !mayHoldPlaceholder(line) {
		return line, true
	}
	var out []byte
	kept := 0
	for i := 0; i < len(line); {
		if line[i] != '"' {
			i++
			continue
		}
		end := stringEnd(line, i)
		if masked, ok := maskString(line[i:end]); ok {
			out = append(append(out, line[kept:i]...), masked...)
			kept = end
		}
		i = end
	}
	if out == nil {
		return line, true
	}
	return append(out, line[kept:]...), false
}

// mayHoldPlaceholder is false only for a line no string of which can hold a placeholder once
// decoded: one of ASCII alone, with no \u escape, that holds no prefix the mask reads
// (placeholder.Prefix and each kind's, AddPrefixes) in any ASCII case. Every other escape JSON has
// (\" \\ \/ \b \f \n \r \t) decodes to a character that is neither one of placeholder.Prefix's nor
// one of a placeholder's after its prefix, so a placeholder the decoded text holds is written in
// the line's own bytes too; where a kind's prefix holds such a character (prefixSet.escaped), a
// line with any escape is read string by string. A line with a \u escape or a byte past ASCII is
// read string by string, so the escape is decoded and a letter Go's case folding reads as one of a
// prefix's, such as ſ, is read as that letter; and where a kind's prefix holds ſ or the Kelvin
// sign, it is looked for as the s or k an ASCII line holds in its place (prefixSet.folded).
func mayHoldPlaceholder(line []byte) bool {
	set := current.Load()
	for i, b := range line {
		switch {
		case b == '\\' && (set.escaped || i+1 < len(line) && line[i+1] == 'u'), b >= utf8.RuneSelf:
			return true
		case set.first[b] && set.opensAt(line[i:]):
			return true
		}
	}
	return false
}

func (s *prefixSet) opensAt(text []byte) bool {
	for _, folded := range s.folded {
		if len(text) >= len(folded) && opensWithASCIIFold(text, folded) {
			return true
		}
	}
	return false
}

func opensWithASCIIFold(text []byte, lower string) bool {
	for j := range len(lower) {
		c := text[j]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[j] {
			return false
		}
	}
	return true
}

func stringEnd(line []byte, start int) int {
	for i := start + 1; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(line)
}

func maskString(token []byte) ([]byte, bool) {
	text := token[1 : len(token)-1]
	if bytes.IndexByte(text, '\\') >= 0 {
		var decoded string
		if err := json.Unmarshal(token, &decoded); err != nil {
			return []byte(markToken), true
		}
		text = []byte(decoded)
	}
	masked, ok := maskText(text)
	if !ok {
		return nil, false
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(string(masked)); err != nil {
		return []byte(markToken), true
	}
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n")), true
}

func maskText(text []byte) ([]byte, bool) {
	var out []byte
	covered, last := 0, -1
	for _, o := range openingsIn(text, current.Load()) {
		if o.kind && o.start > covered {
			if r, _ := utf8.DecodeLastRune(text[:o.start]); r < utf8.RuneSelf && placeholder.ASCIILetterOrDigit(byte(r)) {
				continue
			}
		}
		if o.start != last {
			if o.start > covered {
				out = append(out, text[covered:o.start]...)
			}
			out = append(out, Mark...)
			last = o.start
		}
		covered = max(covered, o.end)
	}
	if last < 0 {
		return nil, false
	}
	return append(out, text[covered:]...), true
}

type opening struct {
	start, end int
	kind       bool
}

func openingsIn(text []byte, set *prefixSet) []opening {
	var openings []opening
	for _, at := range prefix.FindAllIndex(text, -1) {
		end := at[1]
		if word := mintedWord.FindIndex(text[end:]); word != nil {
			end += word[1]
		}
		end, _ = mintedRun(text, end)
		openings = append(openings, opening{start: at[0], end: end})
	}
	for _, kind := range set.kinds {
		for from := 0; from < len(text); {
			at := kind.pattern.FindIndex(text[from:])
			if at == nil {
				break
			}
			start := from + at[0]
			if end, whole := mintedRun(text, from+at[1]); whole {
				openings = append(openings, opening{start: start, end: end, kind: kind.text != placeholder.ProxyPasswordPrefix})
			}
			_, size := utf8.DecodeRune(text[start:])
			from = start + size
		}
	}
	if len(set.kinds) > 0 {
		slices.SortFunc(openings, func(a, b opening) int { return cmp.Compare(a.start, b.start) })
	}
	return openings
}

func mintedRun(text []byte, start int) (int, bool) {
	end := start
	for range placeholder.Length {
		r, size := utf8.DecodeRune(text[end:])
		if size == 0 || !minted(r) {
			return end, false
		}
		end += size
	}
	return end, true
}

func minted(r rune) bool {
	return strings.ContainsRune(placeholder.Alphabet, r) || r == 'ſ' || r == '\u212a'
}

func SetDefault(handler slog.Handler) {
	logger := slog.New(handler)
	output := log.Writer()
	slog.SetDefault(logger)
	if log.Writer() == output {
		return
	}
	log.SetFlags(0)
	log.SetOutput(StandardLog(logger))
}

const PeerBytesShown = `"[service bytes not shown]"`

// HidePeerBytes is text with each of its lines cut at the first quotation mark, where the bytes that
// a library quotes from a peer start. A PEM private key is masked before the lines are parted, here
// or by a caller, since only the key's BEGIN line shows what the lines after it are. No other
// credential is masked here: a token would take in the first letters of a placeholder directly
// behind it, which Writer has not masked yet.
func HidePeerBytes(text string) string {
	text = credentialform.MaskPrivateKeys(text)
	if !strings.Contains(text, `"`) {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if quote := strings.IndexByte(line, '"'); quote >= 0 {
			lines[i] = line[:quote] + PeerBytesShown
		}
	}
	return strings.Join(lines, "\n")
}

// LibraryLines is the first line of what a library wrote and every line after it, as HidePeerBytes
// writes them.
func LibraryLines(p []byte) (first, stack string) {
	first, stack, _ = strings.Cut(HidePeerBytes(strings.TrimSuffix(string(p), "\n")), "\n")
	return first, stack
}

// StandardLog is the log package's output once SetDefault has run: one line of logger at INFO
// for each write, as slog.SetDefault's own writer makes one. Every write is a library's text
// (LibraryLines). The line's message is the first line cut to answer.FieldBytes (answer.Clip),
// since a library's first line can repeat what a client or a service sent, and its stack is every
// line after it, whole: a recovered panic's stack, which a server with no ErrorLog of its own
// writes here and which the cut would take the frames off.
func StandardLog(logger *slog.Logger) io.Writer { return standardLog{logger} }

type standardLog struct{ log *slog.Logger }

func (w standardLog) Write(p []byte) (int, error) {
	first, stack := LibraryLines(p)
	if stack == "" {
		w.log.Info(answer.Clip(first))
	} else {
		w.log.Info(answer.Clip(first), "stack", stack)
	}
	return len(p), nil
}
