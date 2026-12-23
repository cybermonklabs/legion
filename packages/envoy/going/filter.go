package going

import (
	"bytes"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
)

const heldByteMax = 1024

const heldWordMax = 1024

var linkifyMarks = [][]byte{[]byte("://"), []byte("www."), []byte("mailto:"), []byte("xmpp:")}

const timeScheme = "dispatch-time:"

var timeShape = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`)

type timeMark struct {
	at     int
	markup string
}

const timeOpener = "["

type answerFilter struct {
	citations map[string]Hit
	emit      func(Event) error

	pending     []byte
	word        []byte
	wordDropped bool
	items       []Hit
	out         []byte

	wrote   bool
	words   int
	shown   []byte
	named   map[string]bool
	dropped int
	settled bool

	cut bool

	marks    []timeMark
	opened   int
	linkText bool
}

func newAnswerFilter(citations map[string]Hit, emit func(Event) error) *answerFilter {
	return &answerFilter{citations: citations, emit: emit, named: make(map[string]bool), opened: -1}
}

func (f *answerFilter) reset() {
	*f = *newAnswerFilter(f.citations, f.emit)
}

// Write takes one content delta, of any size and on any boundary, and emits the text of it that
// is cleared. The word the delta ends in is held until the next whitespace completes it, which
// is what lets every word be judged before a reader sees it; the words before it go out at once,
// so the answer still reaches the reader while the model is writing it.
func (f *answerFilter) Write(delta string) error {
	if delta == "" {
		return nil
	}
	if !f.wrote && strings.TrimSpace(delta) != "" {
		f.wrote = true
	}
	if f.cut {
		return nil
	}
	f.pending = append(f.pending, delta...)
	if err := f.scan(false); err != nil {
		return err
	}
	return f.flush()
}

// Close settles the answer (Settle) and ends the stream with what it came to.
func (f *answerFilter) Close() error {
	if err := f.Settle(); err != nil {
		return err
	}
	return f.emit(End(f.words, len(f.named)))
}

// Cite names hit as a source the whole answer rests on, once Settle has said what the answer came
// to: an item frame of its own, after every frame of the answer's text, which the end counts as
// it counts the items the answer linked. A hit whose href the answer already named is not named
// again.
func (f *answerFilter) Cite(hit Hit) error {
	if f.named[hit.Href] {
		return nil
	}
	f.named[hit.Href] = true
	return f.emit(Item(hit))
}

// Shown is the words of the answer a reader was given, as they read them: none the filter dropped
// and none past the cut.
func (f *answerFilter) Shown() string {
	return string(f.shown)
}

// Settle decides what the model's last span and last word left held, then says what the whole
// answer came to short of its end: what the server changed, and the absence of an answer. It is
// what lets a frame that follows the answer's text, such as the block, follow every frame of
// it. Only its first call emits anything.
func (f *answerFilter) Settle() error {
	if f.settled {
		return nil
	}
	f.settled = true
	if !f.cut {
		if err := f.scan(true); err != nil {
			return err
		}
		if err := f.complete(); err != nil {
			return err
		}
		if err := f.flush(); err != nil {
			return err
		}
	}
	if f.dropped > 0 {
		if err := f.emit(Changed(f.dropped)); err != nil {
			return err
		}
	}
	if !f.wrote {
		if err := f.emit(None()); err != nil {
			return err
		}
	}
	return nil
}

func (f *answerFilter) scan(final bool) error {
	b := f.pending
	at, err := f.decide(b, final)
	if at > 0 {
		f.pending = append(f.pending[:0], b[at:]...)
	}
	return err
}

func (f *answerFilter) decide(b []byte, final bool) (int, error) {
	at := 0
	for at < len(b) && !f.cut {
		next, err := f.unit(b, at, final)
		if err != nil {
			return next, err
		}
		if next == at {
			if len(b)-at < heldByteMax {
				break
			}
			if next, err = f.unit(b, at, true); err != nil {
				return next, err
			}
		}
		at = next
	}
	return at, nil
}

func (f *answerFilter) unit(b []byte, i int, final bool) (int, error) {
	if size := spaceAt(b, i); size > 0 {
		return f.spaces(b, i, size)
	}
	if !spanStart(b, i) {
		return f.text(b, i, final), nil
	}
	if b[i] == '<' {
		return f.angle(b, i, final)
	}
	return f.bracket(b, i, final)
}

func (f *answerFilter) spaces(b []byte, i, size int) (int, error) {
	end := i + size
	for end < len(b) {
		size := spaceAt(b, end)
		if size == 0 {
			break
		}
		end += size
	}
	if err := f.complete(); err != nil {
		return end, err
	}
	f.cleared(b[i:end])
	return end, nil
}

func (f *answerFilter) text(b []byte, i int, final bool) int {
	end := i + 1
	for end < len(b) && spaceAt(b, end) == 0 && !spanStart(b, end) {
		end++
	}
	if !final && end == len(b) && b[end-1] == '!' {
		end--
		if end == i {
			return i
		}
	}
	f.add(b[i:end])
	return end
}

func (f *answerFilter) add(text []byte) {
	if f.wordDropped {
		return
	}
	if len(f.word)+len(text) >= heldWordMax {
		f.word, f.wordDropped = f.word[:0], true
		return
	}
	f.word = append(f.word, text...)
}

func (f *answerFilter) complete() error {
	if len(f.word) == 0 && !f.wordDropped && len(f.marks) == 0 {
		return f.release()
	}
	var err error
	switch {
	case f.wordDropped || linkifiable(f.word):
		f.dropped++
		f.dropMarks()
	case len(f.word) == 0:
		f.clearedWord()
	case f.words == contracts.GoingAnswerWordMax:
		f.cut = true
		f.unopen()
		if err = f.flush(); err == nil {
			err = f.emit(Cut(f.words))
		}
	default:
		f.words++
		f.shown = append(append(f.shown, f.word...), ' ')
		f.clearedWord()
	}
	f.word, f.wordDropped, f.marks = f.word[:0], false, f.marks[:0]
	if err != nil {
		return err
	}
	return f.release()
}

func (f *answerFilter) dropMarks() {
	opening := false
	for _, mark := range f.marks {
		switch {
		case mark.markup == timeOpener:
			opening = true
		case opening:
			opening = false
			f.dropped++
		case f.unopen():
			f.dropped++
		}
	}
}

func (f *answerFilter) unopen() bool {
	if f.opened < 0 {
		return false
	}
	f.out = append(f.out[:f.opened], f.out[f.opened+1:]...)
	f.opened = -1
	return true
}

func (f *answerFilter) clearedWord() {
	if f.cut {
		return
	}
	from := 0
	for _, mark := range f.marks {
		f.cleared(f.word[from:mark.at])
		from = mark.at
		f.opened = -1
		if mark.markup == timeOpener {
			f.opened = len(f.out)
		}
		f.out = append(f.out, mark.markup...)
	}
	f.cleared(f.word[from:])
}

func (f *answerFilter) release() error {
	if len(f.items) == 0 || len(f.word) > 0 || f.wordDropped || f.opened >= 0 {
		return nil
	}
	items := f.items
	f.items = f.items[:0]
	if f.cut {
		for _, hit := range items {
			delete(f.named, hit.Href)
		}
		return nil
	}
	if err := f.flush(); err != nil {
		return err
	}
	for _, hit := range items {
		if err := f.emit(Item(hit)); err != nil {
			return err
		}
	}
	return nil
}

func (f *answerFilter) bracket(b []byte, i int, final bool) (int, error) {
	open := i
	if b[i] == '!' {
		open++
	}
	textEnd := linkEnd(b, open)
	if textEnd < 0 {
		return f.ordinary(b, i)
	}
	if textEnd == len(b) || textEnd+1 == len(b) {
		return f.undecided(b, i, final)
	}
	if bytes.IndexByte(b[open+1:textEnd], '`') >= 0 {
		return f.ordinary(b, i)
	}
	switch b[textEnd+1] {
	case '(':
		return f.inline(b, i, open, textEnd, final)
	case '[':
		return f.reference(b, i, open, textEnd, final)
	}
	return f.ordinary(b, i)
}

func (f *answerFilter) inline(b []byte, i, open, textEnd int, final bool) (int, error) {
	at := closerAt(b, textEnd+2, ')', 0)
	if at < 0 {
		return f.ordinary(b, i)
	}
	if at == len(b) {
		return f.undecided(b, i, final)
	}
	target := b[textEnd+2 : at]
	if b[i] == '[' && !f.linkText && timeTarget(target) {
		return at + 1, f.timeLink(b[open+1:textEnd], target)
	}
	hit, cited := f.citations[string(target)]
	if err := f.inner(b[open+1 : textEnd]); err != nil {
		return at + 1, err
	}
	if b[i] == '!' || !cited {
		return f.drop(at + 1)
	}
	if f.cut || f.named[hit.Href] {
		return at + 1, nil
	}
	f.named[hit.Href] = true
	f.items = append(f.items, hit)
	return at + 1, f.release()
}

func timeTarget(target []byte) bool {
	value, ok := bytes.CutPrefix(target, []byte(timeScheme))
	if !ok || !timeShape.Match(value) {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, string(value))
	return err == nil
}

func (f *answerFilter) timeLink(text, target []byte) error {
	f.marks = append(f.marks, timeMark{at: len(f.word), markup: timeOpener})
	if err := f.inner(text); err != nil {
		return err
	}
	if f.cut {
		return nil
	}
	if f.opened < 0 && (len(f.marks) == 0 || f.marks[len(f.marks)-1].markup != timeOpener) {
		f.dropped++
		return nil
	}
	f.marks = append(f.marks, timeMark{at: len(f.word), markup: "](" + string(target) + ")"})
	return nil
}

func (f *answerFilter) reference(b []byte, i, open, textEnd int, final bool) (int, error) {
	at := closerAt(b, textEnd+2, ']', '[')
	if at < 0 {
		return f.ordinary(b, i)
	}
	if at == len(b) {
		return f.undecided(b, i, final)
	}
	if err := f.inner(b[open+1 : textEnd]); err != nil {
		return at + 1, err
	}
	return f.drop(at + 1)
}

func (f *answerFilter) angle(b []byte, i int, final bool) (int, error) {
	if i+1 == len(b) {
		return f.undecided(b, i, final)
	}
	if !tagStart(b[i+1]) {
		return f.ordinary(b, i)
	}
	at := closerAt(b, i+2, '>', 0)
	if at < 0 {
		return f.ordinary(b, i)
	}
	if at == len(b) {
		return f.undecided(b, i, final)
	}
	return f.drop(at + 1)
}

func (f *answerFilter) inner(text []byte) error {
	outer := f.linkText
	f.linkText = true
	_, err := f.decide(text, true)
	f.linkText = outer
	return err
}

func (f *answerFilter) undecided(b []byte, i int, final bool) (int, error) {
	if !final {
		return i, nil
	}
	return f.ordinary(b, i)
}

func (f *answerFilter) ordinary(b []byte, i int) (int, error) {
	f.add(b[i : i+1])
	return i + 1, nil
}

func (f *answerFilter) drop(next int) (int, error) {
	f.dropped++
	return next, nil
}

func (f *answerFilter) cleared(text []byte) {
	if f.cut {
		return
	}
	f.out = escape(f.out, text)
}

func (f *answerFilter) flush() error {
	if len(f.out) == 0 || f.opened >= 0 {
		return nil
	}
	text := string(f.out)
	f.out = f.out[:0]
	return f.emit(Text(text))
}

func escape(dst, text []byte) []byte {
	for _, letter := range text {
		if asciiPunctuation(letter) {
			dst = append(dst, '\\')
		}
		dst = append(dst, letter)
	}
	return dst
}

func asciiPunctuation(letter byte) bool {
	return letter >= '!' && letter <= '/' ||
		letter >= ':' && letter <= '@' ||
		letter >= '[' && letter <= '`' ||
		letter >= '{' && letter <= '~'
}

func linkifiable(word []byte) bool {
	for _, mark := range linkifyMarks {
		if containsFold(word, mark) {
			return true
		}
	}
	return hasEmail(word)
}

func containsFold(b, mark []byte) bool {
	for i := 0; i+len(mark) <= len(b); i++ {
		if bytes.EqualFold(b[i:i+len(mark)], mark) {
			return true
		}
	}
	return false
}

func hasEmail(word []byte) bool {
	for at, letter := range word {
		if letter != '@' || at == 0 || !emailLocal(word[at-1]) {
			continue
		}
		if emailHost(word[at+1:]) {
			return true
		}
	}
	return false
}

func emailLocal(letter byte) bool {
	return letter == '.' || letter == '-' || letter == '_' || letter == '+' || alphanumeric(letter)
}

func emailHost(b []byte) bool {
	for at, letter := range b {
		switch {
		case letter == '.':
			if at+1 < len(b) && hostLabel(b[at+1]) {
				return true
			}
		case hostLabel(letter):
		default:
			return false
		}
	}
	return false
}

func hostLabel(letter byte) bool {
	return letter == '-' || letter == '_' || alphanumeric(letter)
}

func alphanumeric(letter byte) bool {
	return 'a' <= letter && letter <= 'z' || 'A' <= letter && letter <= 'Z' || '0' <= letter && letter <= '9'
}

func spanStart(b []byte, i int) bool {
	return b[i] == '[' || b[i] == '<' || (b[i] == '!' && i+1 < len(b) && b[i+1] == '[')
}

func linkEnd(b []byte, open int) int {
	depth := 0
	for at := open; at < len(b); at++ {
		switch b[at] {
		case '\\':
			at++
		case '\n':
			return -1
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return at
			}
		}
	}
	return len(b)
}

func closerAt(b []byte, i int, closer, stop byte) int {
	for at := i; at < len(b); at++ {
		switch letter := b[at]; {
		case letter == '\\':
			at++
		case letter == closer:
			return at
		case letter == '\n' || (stop != 0 && letter == stop):
			return -1
		}
	}
	return len(b)
}

func tagStart(letter byte) bool {
	return letter == '/' || letter == '!' || letter == '?' ||
		('a' <= letter && letter <= 'z') || ('A' <= letter && letter <= 'Z')
}

func spaceAt(b []byte, i int) int {
	if letter := b[i]; letter < utf8.RuneSelf {
		if unicode.IsSpace(rune(letter)) {
			return 1
		}
		return 0
	}
	letter, size := utf8.DecodeRune(b[i:])
	if unicode.IsSpace(letter) {
		return size
	}
	return 0
}
