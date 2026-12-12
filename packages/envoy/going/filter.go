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

const heldByteMax = 1024
const heldWordMax = 1024

// A span can still acquire a closer in the next delta. Its source stays pending until the
// parser settles it or the byte bound forces its first character to be literal.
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
	if err := f.scan(false); err != nil {
		return err
	}
	return f.flush()
}

func (f *answerFilter) Close() error {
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
			// The filter accepts citations only on one physical line, and never on the strength
			// of a label containing code. These are answer policies, not Markdown syntax rules.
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
		for _, label := range root.Data.InlineSource {
			if label.Type != "labelUnresolved" || label.LabelEnd == nil {
				continue
			}
			for _, attempt := range root.Data.InlineSource {
				if attempt.Type != "referenceAttempt" || !attempt.Closed || attempt.Start != label.End {
					continue
				}
				if strings.Contains(source[label.Start:attempt.End], "\n") {
					continue
				}
				span := answerSpan{from: label.Start, to: attempt.End, words: label.Start + 1, wordsEnd: *label.LabelEnd, image: label.Image}
				if span.image {
					span.words++
				}
				spans = append(spans, span)
			}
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
	for _, fact := range facts {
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

func (f *answerFilter) scan(final bool) error {
	for len(f.pending) > 0 && !f.cut {
		if !final && len(f.pending) < heldByteMax && !strings.ContainsFunc(string(f.pending), unicode.IsSpace) {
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

func renderedAnswerWord(word string) (string, bool, error) {
	doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: word}}}}}
	written, err := pmdoc.Render(doc)
	if err != nil {
		return "", false, err
	}
	written = strings.TrimSuffix(written, "\n")
	root, err := pmdoc.ReadInlineSyntax(written)
	if err != nil {
		return "", false, err
	}
	linked := false
	pmdoc.WalkSyntax(root, func(node *pmdoc.SyntaxNode) bool {
		switch node.Type {
		case "link", "image":
			linked = true
		}
		return !linked
	})
	if !linked && pmdoc.SyntaxText(root) != word {
		return "", false, fmt.Errorf("going: the Markdown serializer changed an answer word")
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
