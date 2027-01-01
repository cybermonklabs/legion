package question

import (
	"cmp"
	"regexp"
	"strings"
)

const (
	matchedLeast    = 2
	matchedShareOf  = 3
	matchedShareTop = 2
)

var titleWord = regexp.MustCompile(`[\p{L}\p{N}]+`)

var plainWords = func() map[string]bool {
	words := map[string]bool{}
	for _, word := range strings.Fields(`a about above after again against all also am an and any are as at be because been before
		being below between both but by can could did do does doing done down during each either else ever every few for from get
		gets getting go goes going got had has have having he her here hers him his how however i if in into is it its just kind know
		let like made make makes many may me mean means meant might mine more most much must my need needs no nor not now of off
		often on once one ones only or other our ours over own please quite rather really said same say says she should show since
		so some something sort stuff such tell than thank thanks that the their them then there these they thing things this those
		though through to too under until up us use used using very want wants was way ways we well went were what whats when where
		wheres which while who whom whos whose why will with within without work works working would yes yet you your yours explain`) {
		words[word] = true
	}
	return words
}()

// contentWords are the words of text that name its subject, in lower case and without a plural s.
func contentWords(text string) map[string]bool {
	words := map[string]bool{}
	for _, word := range titleWord.FindAllString(strings.ToLower(text), -1) {
		if len([]rune(word)) < 2 || plainWords[word] {
			continue
		}
		if word = singular(word); !plainWords[word] {
			words[word] = true
		}
	}
	return words
}

func singular(word string) string {
	switch {
	case len(word) > 4 && strings.HasSuffix(word, "ies"):
		return strings.TrimSuffix(word, "ies") + "y"
	case len(word) > 3 && strings.HasSuffix(word, "s") && !strings.HasSuffix(word, "ss") && !strings.HasSuffix(word, "us"):
		return strings.TrimSuffix(word, "s")
	}
	return word
}

// searchMatches says whether the first search found, in the question's scope, an item whose title
// holds most of the question's content words: at least two of them and two thirds. Such a question
// asks about what Dispatch holds too, however general its words sound.
func (a *answer) searchMatches() bool {
	asked := contentWords(a.request.Words)
	scope := a.pageProject()
	for _, found := range a.ownHits() {
		if scope != "" && found.project() != scope {
			continue
		}
		if holdsMost(asked, contentWords(found.title())) {
			return true
		}
	}
	return false
}

func (a *answer) hitAnswers(found hit) bool {
	if scope := cmp.Or(a.pageProject(), a.scope()); scope != "" && found.project() != scope {
		return false
	}
	return holdsMost(contentWords(a.request.Words), contentWords(found.title()+" "+snippetWords(found.Snippet)))
}

func holdsMost(asked, held map[string]bool) bool {
	matched := heldCount(asked, held)
	return matched >= matchedLeast && matched*matchedShareOf >= len(asked)*matchedShareTop
}

func heldCount(asked, held map[string]bool) int {
	matched := 0
	for word := range asked {
		if held[word] {
			matched++
		}
	}
	return matched
}

func (h hit) project() string {
	if h.Owner.Kind == "issue" {
		return projectOf(h.Owner.Key)
	}
	return h.Owner.Project
}

func (h hit) title() string {
	title := h.Owner.Title + " " + h.Owner.Name
	if h.Artifact != nil {
		title += " " + h.Artifact.Name
	}
	return title
}
