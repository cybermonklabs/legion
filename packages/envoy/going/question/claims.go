package question

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

const (
	claimAsk      = "numbers"
	claimOther    = "other"
	claimSure     = 0.55
	claimsAsked   = 32
	passagesHeld  = 12
	passageChars  = 600
	sentenceChars = 300
	besideChars   = 100
	headChars     = 100
)

type claim struct {
	Number int      `json:"number"`
	Says   string   `json:"says"`
	Held   []string `json:"held"`

	written string
}

type claimState struct {
	Claims []claim `json:"claims"`
}

type source struct {
	head      string
	sentences []string
}

var claimJudgments = map[string]string{
	"same":     "each number is for the same thing in `held` as in `says`",
	claimOther: "`held` gives a number of `says` for something else, or gives another number for the same thing",
	"unclear":  "`held` does not show what a number of `says` counts or measures",
}

// unsupported gives each sentence of the answer whose number the items give for something else.
// The number itself is in some item, which check has made sure of; only the decision model can
// tell what the number counts there. It judges each claim alone, since claims in one call change
// each other's judgment. The bar is so low that it refuses a true sentence now and then: a false
// number is worse than one draft more, and write keeps the rest of an answer that is refused again.
func (a *answer) unsupported(ctx context.Context, text string) ([]claim, error) {
	var refused []claim
	claims := a.claims(text)
	for _, said := range claims[:min(len(claims), claimsAsked)] {
		if !a.spare(0) {
			refused = append(refused, said)
			continue
		}
		state, err := json.Marshal(claimState{Claims: []claim{said}})
		if err != nil {
			return nil, err
		}
		questions := map[string]agentloop.Question{claimAsk: choice(claimJudgments,
			"What does `held` of claim 0 in `claims` give the numbers of `says` for? Judge the numbers alone, and not the other facts of `says`.")}
		found, err := a.run.Decide(ctx, state, questions)
		if err != nil {
			return nil, err
		}
		if missed := misanswered(questions, found); missed != "" {
			return nil, fmt.Errorf("question: the decision model answered no %s", missed)
		}
		if judged := found[claimAsk]; judged.Choice == claimOther && judged.Confidence >= claimSure {
			refused = append(refused, said)
		}
	}
	return refused, nil
}

func refusalOf(refused []claim) string {
	if len(refused) == 0 {
		return ""
	}
	said := make([]string, len(refused))
	for at, each := range refused {
		said[at] = fmt.Sprintf("%q", each.Says)
	}
	return "it says " + strings.Join(said, " and ") + ", and no fact and no item gives the number for that. Write what they say, or leave it out."
}

var (
	bareMarker = regexp.MustCompile(`(?m)^[ \t]*(?:[-*+]|\d+[.)])[ \t]*(?:\n|\z)`)
	bareTable  = regexp.MustCompile(`(?:\A|\n)\|[^\n]*\|[ \t]*\n\|[-:| \t]+\|\s*\z`)
	refersBack = regexp.MustCompile(`(?i)\A[\s*_>-]*(?:(?:[\p{L}\p{N}]+\s+)?of\s+(?:those|these|them|which)|(?:those|these|both)\s+(?:\p{N}+|are|were|have|had)|they|the\s+rest|the\s+others?)\b`)
	bareLeadIn = regexp.MustCompile(`(\A|\n|[.!?]["')\]*_]*\s)[^\n.!?]*:\s*\z`)
)

// without is the answer with no sentence of the refused claims. It says that a number is left out,
// so that nobody takes the rest for the whole. It is empty when no answer is left.
func (a *answer) without(refused []claim, text string) string {
	var about []string
	for _, said := range refused {
		for rest, gone := cutSentence(text, said.written); gone != ""; rest, gone = cutSentence(text, said.written) {
			text = rest
			for _, link := range markdownLink.FindAllString(gone, -1) {
				if !slices.Contains(about, link) {
					about = append(about, link)
				}
			}
		}
	}
	text = bareTable.ReplaceAllString(bareMarker.ReplaceAllString(text, ""), "")
	text = strings.TrimSpace(bareLeadIn.ReplaceAllString(text, "$1"))
	if a.check(text) != "" {
		return ""
	}
	of := "of this answer"
	if len(about) > 0 {
		of = "about " + strings.Join(about, " and ")
	}
	return text + "\n\nDispatch could not confirm a number " + of + ", so it is left out."
}

// cutSentence takes out the first sentence that a claim was written as, and those after it that
// speak of what it counts. A claim of a long sentence is only a part of it.
func cutSentence(text, written string) (rest, gone string) {
	from, ends := 0, append(sentenceEnd.FindAllStringIndex(text, -1), []int{len(text), len(text)})
	for at, end := range ends {
		sentence := text[from:end[1]]
		whole, unnumbered := strings.TrimSpace(sentence), strings.TrimSpace(listMarker.ReplaceAllString(sentence, ""))
		if whole != written && unnumbered != written && (len(whole) <= sentenceChars || !strings.Contains(whole, written)) {
			from = end[1]
			continue
		}
		for _, next := range ends[at+1:] {
			if !refersBack.MatchString(text[end[1]:next[1]]) {
				break
			}
			end = next
		}
		before, between := strings.TrimRight(text[:from], " \n"), " "
		if lines := max(strings.Count(text[len(before):from], "\n"), strings.Count(text[end[0]:end[1]], "\n")); lines > 0 {
			between = strings.Repeat("\n", min(lines, 2))
		}
		return before + between + text[end[1]:], text[from:end[1]]
	}
	return text, ""
}

func (a *answer) claims(text string) []claim {
	var claims []claim
	first, rest := a.sources(text)
	read := slices.Concat(a.itemSources(text))
	years := a.years()
	for _, written := range sentences(listMarker.ReplaceAllString(text, "")) {
		if a.general[written] {
			continue
		}
		says := markdownLink.ReplaceAllString(written, "$2")
		numbers := map[int64]bool{}
		for number, unit := range going.AnswerUnits(says) {
			if !years[number] && !heldWithUnit(number, unit, says, read) {
				numbers[number] = true
			}
		}
		if len(numbers) == 0 {
			continue
		}
		var linked []source
		for _, cited := range a.cites {
			if strings.Contains(written, "]("+cited.Href+")") {
				linked = append(linked, citedSource(cited))
			}
		}
		claims = append(claims, claim{Says: says, Held: passages(numbers, slices.Concat(linked, first, rest)), written: written})
	}
	return claims
}

func (a *answer) sources(text string) (first, rest []source) {
	first, rest = a.itemSources(text)
	first = append(first, source{head: "The question:", sentences: sentences(a.request.Words)})
	for _, turn := range a.request.Earlier {
		first = append(first, source{head: "Earlier the person asked:", sentences: sentences(turn.Words)}, source{head: "Earlier you answered:", sentences: sentences(turn.Answer)})
	}
	return first, rest
}

func (a *answer) itemSources(text string) (first, rest []source) {
	for _, fact := range a.facts {
		first = append(first, source{sentences: sentences(itemRef.ReplaceAllString(fact, ""))})
	}
	for _, block := range a.blocks {
		rows := rowsText(block.Rows, a.request.Now)
		first = append(first, source{head: fmt.Sprintf("A %s titled %q:", blockWords(block.Kind), block.Title), sentences: sentences(rows)})
	}
	for _, cited := range a.cites {
		if strings.Contains(text, "]("+cited.Href+")") {
			first = append(first, citedSource(cited))
		} else {
			rest = append(rest, citedSource(cited))
		}
	}
	return first, rest
}

// heldWithUnit says whether a sentence of what was read gives number with the same unit as says
// and shares another word of its subject: code then knows what the number is for, and no model is
// asked about it.
func heldWithUnit(number int64, unit string, says string, read []source) bool {
	unit, words := singular(unit), contentWords(says)
	for _, from := range read {
		for _, sentence := range from.sentences {
			for held, heldUnit := range going.AnswerUnits(sentence) {
				if held != number || singular(heldUnit) != unit {
					continue
				}
				for word := range contentWords(sentence) {
					if words[word] && word != unit && !unicode.IsDigit([]rune(word)[0]) {
						return true
					}
				}
			}
		}
	}
	return false
}

func citedSource(cited citation) source {
	head, _, _ := strings.Cut(cited.text, "\n")
	if about, _, held := strings.Cut(head, ": "); held {
		head = about + ":"
	}
	return source{head: cut(head, headChars), sentences: sentences(cited.text)}
}

func passages(numbers map[int64]bool, sources []source) []string {
	held := []string{}
	for _, from := range sources {
		for at, sentence := range from.sentences {
			if !givesNumber(sentence, numbers) {
				continue
			}
			passage := sentence
			if at > 0 {
				passage = joined(tail(from.sentences[at-1], besideChars), passage)
			}
			if at+1 < len(from.sentences) {
				passage = joined(passage, cut(from.sentences[at+1], besideChars))
			}
			if from.head != "" && !strings.HasPrefix(passage, from.head) {
				passage = from.head + " " + passage
			}
			if passage = cut(passage, passageChars); !slices.Contains(held, passage) {
				held = append(held, passage)
			}
			if len(held) == passagesHeld {
				return held
			}
		}
	}
	return held
}

func joined(first, then string) string {
	if first == "" || strings.ContainsRune(".!?:", rune(first[len(first)-1])) {
		return strings.TrimSpace(first + " " + then)
	}
	return first + "; " + then
}

func givesNumber(text string, numbers map[int64]bool) bool {
	for number := range going.AnswerNumbers(text) {
		if numbers[number] {
			return true
		}
	}
	return false
}

var sentenceEnd = regexp.MustCompile(`[.!?]["')\]*_]*\s+|\n+`)

func sentences(text string) []string {
	var all []string
	add := func(sentence string) {
		for len(sentence) > sentenceChars {
			at := strings.LastIndexByte(sentence[:sentenceChars], ' ')
			if at <= 0 {
				break
			}
			all = append(all, sentence[:at])
			sentence = sentence[at+1:]
		}
		all = append(all, sentence)
	}
	at := 0
	for _, end := range sentenceEnd.FindAllStringIndex(text, -1) {
		if sentence := strings.TrimSpace(text[at:end[1]]); sentence != "" {
			add(sentence)
		}
		at = end[1]
	}
	if sentence := strings.TrimSpace(text[at:]); sentence != "" {
		add(sentence)
	}
	return all
}

func tail(text string, chars int) string {
	if len(text) <= chars {
		return text
	}
	if _, whole, held := strings.Cut(text[len(text)-chars:], " "); held {
		return whole
	}
	return ""
}
