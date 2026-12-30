package question

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

const (
	claimAsk      = "numbers"
	claimOther    = "other"
	claimSure     = 0.85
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

// unsupported says which sentence of the answer gives a number that the items give for something
// else. The number itself is in some item, which check has made sure of; only the decision model
// can tell what the number counts there. It judges each claim alone, since claims in one call
// change each other's judgment. Only a sure judgment refuses one: true sentences that also give
// facts the passages leave out were judged to be for something else with up to 0.83.
func (a *answer) unsupported(ctx context.Context, text string) (string, error) {
	claims := a.claims(text)
	for _, said := range claims[:min(len(claims), claimsAsked)] {
		state, err := json.Marshal(claimState{Claims: []claim{said}})
		if err != nil {
			return "", err
		}
		questions := map[string]agentloop.Question{claimAsk: choice(claimJudgments,
			"What does `held` of claim 0 in `claims` give the numbers of `says` for? Judge the numbers alone, and not the other facts of `says`.")}
		found, err := a.run.Decide(ctx, state, questions)
		if err != nil {
			return "", err
		}
		if missed := misanswered(questions, found); missed != "" {
			return "", fmt.Errorf("question: the decision model answered no %s", missed)
		}
		if judged := found[claimAsk]; judged.Choice == claimOther && judged.Confidence >= claimSure {
			return fmt.Sprintf("it says %q, and no fact and no item gives that number for that. Write what they say, or leave it out.", said.Says), nil
		}
	}
	return "", nil
}

func (a *answer) claims(text string) []claim {
	var claims []claim
	first, rest := a.sources(text)
	years := a.years()
	for _, written := range sentences(listMarker.ReplaceAllString(text, "")) {
		says := markdownLink.ReplaceAllString(written, "$2")
		numbers := map[int64]bool{}
		for number := range going.AnswerNumbers(says) {
			if !years[number] {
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
		claims = append(claims, claim{Says: says, Held: passages(numbers, slices.Concat(linked, first, rest))})
	}
	return claims
}

func (a *answer) sources(text string) (first, rest []source) {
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
	first = append(first, source{head: "The question:", sentences: sentences(a.request.Words)})
	for _, turn := range a.request.Earlier {
		first = append(first, source{head: "Earlier the person asked:", sentences: sentences(turn.Words)}, source{head: "Earlier you answered:", sentences: sentences(turn.Answer)})
	}
	return first, rest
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
