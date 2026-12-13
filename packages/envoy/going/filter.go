package going

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// heldByteMax keeps one unfinished construct from stalling the answer. At the bound its first
// character is literal text and the rest is read again from the next character.
const heldByteMax = 1024

// heldWordMax keeps one word with no whitespace from growing without bound. Such a word is dropped
// whole, because emitting part of it could hand a renderer a link.
const heldWordMax = 1024

// answerFilter keeps the source of every construct the engine could still change in pending. The
// pending text is read inline because it can start mid-line after earlier text was emitted.
type answerFilter struct {
	citations   map[string]Hit
	emit        func(Event) error
	pending     []byte
	word        []byte
	wordDropped bool
	items       []Hit
	out         []byte
	wrote       bool
	words       int
	named       map[string]bool
	dropped     int
	cut         bool
}

func newAnswerFilter(citations map[string]Hit, emit func(Event) error) *answerFilter {
	return &answerFilter{citations: citations, emit: emit, named: make(map[string]bool)}
}

func (f *answerFilter) Write(delta string) error {
	if delta == "" {
		return nil
	}
	if strings.TrimSpace(delta) != "" {
		f.wrote = true
	}
	if f.cut {
		return nil
	}
	f.pending = append(f.pending, delta...)
	if err := f.scan(false, strings.ContainsFunc(delta, unicode.IsSpace)); err != nil {
		return err
	}
	return f.flush()
}

func (f *answerFilter) Close() error {
	if !f.cut {
		if err := f.scan(true, true); err != nil {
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
	return f.emit(End(f.words, len(f.named)))
}

type answerSpan struct {
	from, to        int
	words, wordsEnd int
	target          string
	image, dropped  bool
}

func answerSpans(source string, root *pmdoc.SyntaxNode) []answerSpan {
	var spans []answerSpan
	pmdoc.WalkSyntax(root, func(node *pmdoc.SyntaxNode) bool {
		if node.From < 0 || node.To > len(source) || node.From >= node.To {
			return true
		}
		switch node.Type {
		case "html":
			spans = append(spans, answerSpan{from: node.From, to: node.To, dropped: true})
		case "link", "image":
			if source[node.From] == '<' {
				spans = append(spans, answerSpan{from: node.From, to: node.To, dropped: true})
				return false
			}
			if node.Data == nil || node.Data.Resource == nil {
				return true
			}
			// Multi-line labels remain literal, so text carried across answer lines cites
			// nothing ("a newline inside the link text" in TestFilterEmitsNoLinkInATextFrame).
			if strings.Contains(source[node.From:node.To], "\n") {
				return false
			}
			code := false
			pmdoc.WalkSyntax(node, func(child *pmdoc.SyntaxNode) bool {
				if child.Type == "inlineCode" {
					code = true
				}
				return !code
			})
			// A label that holds code remains literal rather than naming an item by its
			// Markdown spelling ("a code span inside the link text" in that same test).
			if code {
				return false
			}
			resource := node.Data.Resource
			span := answerSpan{from: node.From, to: node.To, words: node.From + 1, wordsEnd: resource.LabelEnd, image: node.Type == "image"}
			if span.image {
				span.words++
			}
			span.target = source[resource.Destination.Start:resource.Destination.End]
			spans = append(spans, span)
		}
		return true
	})
	if root.Data != nil {
		facts := root.Data.InlineSource
		for _, label := range facts {
			if label.Type != "labelUnresolved" || label.LabelEnd == nil {
				continue
			}
			attempted, end := false, -1
			for _, next := range facts {
				switch {
				case next.Type == "referenceAttempt" && next.Start == label.End:
					attempted = true
					if next.Closed {
						end = next.End
					}
				case next.Type == "labelUnresolved" && next.Start == label.End &&
					next.LabelEnd != nil && *next.LabelEnd == next.Start+1:
					end = max(end, next.End)
				}
			}
			if !attempted || end < 0 {
				continue
			}
			span := answerSpan{from: label.Start, to: end, words: label.Start + 1, wordsEnd: *label.LabelEnd, image: label.Image}
			if span.image {
				span.words++
			}
			spans = append(spans, span)
		}
	}
	slices.SortFunc(spans, func(a, b answerSpan) int {
		if a.from != b.from {
			return a.from - b.from
		}
		return b.to - a.to
	})
	return spans
}

func answerHold(source string, root *pmdoc.SyntaxNode, spans []answerSpan) int {
	hold := len(source)
	if root.Data == nil {
		return hold
	}
	facts := root.Data.InlineSource
	paragraph := 0
	if last := len(root.Children) - 1; last >= 0 && root.Children[last].From >= 0 {
		paragraph = root.Children[last].From
	}
	for _, fact := range facts {
		if fact.Start < paragraph {
			continue
		}
		switch fact.Type {
		case "codeTextUnclosed":
			hold = min(hold, fact.Start)
		case "htmlTextAttempt", "autolinkAttempt":
			if !fact.Closed && fact.End == len(source) {
				hold = min(hold, fact.Start)
			}
		case "imagePrefix":
			if fact.End == len(source) {
				hold = min(hold, fact.Start)
			}
		case "labelMarker":
			if fact.Kind != "labelLink" && fact.Kind != "labelImage" {
				continue
			}
			closed := false
			for _, label := range facts {
				if label.Type != "labelUnresolved" || label.Start != fact.Start {
					continue
				}
				closed = true
				if label.End == len(source) {
					hold = min(hold, fact.Start)
				}
				for _, attempt := range facts {
					if (attempt.Type == "resourceAttempt" || attempt.Type == "referenceAttempt") &&
						attempt.Start == label.End && !attempt.Closed && attempt.End == len(source) {
						hold = min(hold, fact.Start)
					}
				}
			}
			if !closed {
				hold = min(hold, fact.Start)
			}
		}
	}
	for _, span := range spans {
		if span.from < hold && hold < span.to {
			hold = span.from
		}
	}
	return hold
}

func (f *answerFilter) scan(final, spaced bool) error {
	for len(f.pending) > 0 && !f.cut {
		if !final && len(f.pending) < heldByteMax && !spaced {
			return nil
		}
		source := string(f.pending)
		if !final {
			for len(source) > 0 && !utf8.ValidString(source) {
				_, size := utf8.DecodeLastRuneInString(source)
				source = source[:len(source)-size]
			}
			if source == "" {
				return nil
			}
		}
		root, err := pmdoc.ReadInlineSyntax(source)
		if err != nil {
			return err
		}
		spans := answerSpans(source, root)
		limit := len(source)
		if !final {
			limit = answerHold(source, root, spans)
			if limit == len(source) && len(source) < heldByteMax {
				for limit > 0 {
					char, size := utf8.DecodeLastRuneInString(source[:limit])
					if unicode.IsSpace(char) {
						break
					}
					limit -= size
				}
				for _, span := range spans {
					if span.from < limit && limit < span.to {
						limit = span.from
					}
				}
				pmdoc.WalkSyntax(root, func(node *pmdoc.SyntaxNode) bool {
					if node.Type == "inlineCode" && node.From < limit && limit < node.To {
						limit = node.From
					}
					return true
				})
			}
			if limit == 0 && len(source) >= heldByteMax {
				_, size := utf8.DecodeRuneInString(source)
				f.add([]byte(source[:size]))
				f.pending = f.pending[size:]
				continue
			}
		}
		if limit == 0 {
			return nil
		}
		if err := f.readAnswer(source, spans, 0, limit); err != nil {
			return err
		}
		f.pending = append(f.pending[:0], f.pending[limit:]...)
		if !final && limit < len(source) && len(f.pending) < heldByteMax {
			return nil
		}
	}
	return nil
}

func (f *answerFilter) readAnswer(source string, spans []answerSpan, from, to int) error {
	at := from
	for _, span := range spans {
		if span.from < at || span.to > to {
			continue
		}
		if err := f.literal(source[at:span.from]); err != nil {
			return err
		}
		if f.cut {
			return nil
		}
		if span.dropped {
			f.dropped++
		} else {
			if err := f.readAnswer(source, spans, span.words, span.wordsEnd); err != nil {
				return err
			}
			hit, cited := f.citations[span.target]
			if span.image || !cited {
				f.dropped++
			} else if !f.cut && !f.named[hit.Href] {
				f.named[hit.Href] = true
				f.items = append(f.items, hit)
				if err := f.release(); err != nil {
					return err
				}
			}
		}
		at = span.to
	}
	return f.literal(source[at:to])
}

func (f *answerFilter) literal(source string) error {
	start := 0
	for at, char := range source {
		if !unicode.IsSpace(char) {
			continue
		}
		f.add([]byte(source[start:at]))
		if err := f.complete(); err != nil {
			return err
		}
		if f.cut {
			return nil
		}
		end := at + utf8.RuneLen(char)
		f.out = append(f.out, source[at:end]...)
		start = end
	}
	f.add([]byte(source[start:]))
	return nil
}

func (f *answerFilter) add(text []byte) {
	if f.wordDropped || f.cut {
		return
	}
	if len(f.word)+len(text) >= heldWordMax {
		f.word, f.wordDropped = f.word[:0], true
		return
	}
	f.word = append(f.word, text...)
}

// renderedAnswerWord returns the serializer's spelling of one output word and whether a reader
// would read anything but that literal word. Escapes do not stop GFM literal autolinks, so the
// written word is read back by the same assembly before it reaches a reader.
func renderedAnswerWord(word string) (string, bool, error) {
	doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: word}}}}}
	written, err := pmdoc.Render(doc)
	if err != nil {
		return "", false, err
	}
	written = strings.TrimSuffix(written, "\n")
	root, err := pmdoc.ReadSyntax(written)
	if err != nil {
		return "", false, err
	}
	linked, literal := false, len(root.Children) == 1 && root.Children[0].Type == "paragraph"
	pmdoc.WalkSyntax(root, func(node *pmdoc.SyntaxNode) bool {
		if node.Type == "link" || node.Type == "image" {
			linked = true
		}
		literal = literal && (node.Type == "root" || node.Type == "paragraph" || node.Type == "text")
		return true
	})
	if !linked && (!literal || pmdoc.SyntaxText(root) != word) {
		return "", false, fmt.Errorf("going: the Markdown serializer changed an answer word's literal reading")
	}
	return written, linked, nil
}

func (f *answerFilter) complete() error {
	if len(f.word) == 0 && !f.wordDropped {
		return f.release()
	}
	var err error
	written, linked := "", false
	if !f.wordDropped {
		written, linked, err = renderedAnswerWord(string(f.word))
		if err != nil {
			return err
		}
	}
	switch {
	case f.wordDropped || linked:
		f.dropped++
	case f.words == contracts.GoingAnswerWordMax:
		f.cut = true
		if err = f.flush(); err == nil {
			err = f.emit(Cut(f.words))
		}
	default:
		f.words++
		f.out = append(f.out, written...)
	}
	f.word, f.wordDropped = f.word[:0], false
	if err != nil {
		return err
	}
	return f.release()
}

func (f *answerFilter) release() error {
	if len(f.items) == 0 || len(f.word) > 0 || f.wordDropped {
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

func (f *answerFilter) flush() error {
	if len(f.out) == 0 {
		return nil
	}
	text := string(f.out)
	f.out = f.out[:0]
	return f.emit(Text(text))
}
