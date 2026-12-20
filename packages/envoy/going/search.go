package going

import (
	"context"
	"strings"
	"unicode/utf8"
)

// search makes one search of the run and renders its hits for the model. Every hit found joins
// the citation set, with or without a body; the bodies are spent in rank order against the run's
// one rune budget, so a hit past it is still named to the model, with its kind, its id and its
// title and no body.
func (r *answerRun) search(ctx context.Context, q string) (string, error) {
	r.searches++
	hits, err := r.request.Search(ctx, q)
	if err != nil {
		return "", err
	}
	bodies, err := r.request.Bodies(ctx, hits)
	if err != nil {
		return "", err
	}
	var items strings.Builder
	r.mu.Lock()
	defer r.mu.Unlock()
	seeding := r.searches == 1
	for _, hit := range hits {
		r.citations[hit.Href] = hit
		body := bodies[hit.Key()]
		if body != "" {
			if runes := utf8.RuneCountInString(body); r.spent || runes > r.runesLeft {
				r.spent = true
				body = ""
			} else {
				r.runesLeft -= runes
			}
		}
		if seeding {
			r.seedBodies = append(r.seedBodies, utf8.RuneCountInString(body))
			for number := range answerNumbers(body) {
				r.carried = append(r.carried, number)
			}
		}
		writeItem(&items, hit, body)
	}
	return items.String(), nil
}

// ask is the question as the model is asked it: the words, then every item the seeding search
// found, said to be stored data.
func (r *answerRun) ask(items string) string {
	var out strings.Builder
	out.WriteString("question: ")
	out.WriteString(r.request.Words)
	out.WriteString("\n\nThe items Dispatch holds for it " + storedDataNote + ":\n")
	if items == "" {
		out.WriteString("\nNone: the search for this question found nothing.\n")
		return out.String()
	}
	out.WriteString(items)
	return out.String()
}

// blockText is what the structured call is told beside the question: that it draws no block, since
// a block is filled by a read and the card's call makes none (BlockGuide).
func (r *answerRun) blockText() string {
	return BlockGuide(nil)
}

// writeItem renders one hit as the model reads it: what it is, how it is linked, and its own text
// when the run's budget had room for it.
func writeItem(out *strings.Builder, hit Hit, body string) {
	out.WriteString("\n--- item\nkind: ")
	out.WriteString(hit.Kind)
	out.WriteString("\nid: ")
	out.WriteString(hit.ID)
	out.WriteString("\ntitle: ")
	out.WriteString(hit.Title)
	out.WriteString("\nhref: ")
	out.WriteString(hit.Href)
	out.WriteString("\n")
	if body == "" {
		return
	}
	out.WriteString("body:\n")
	out.WriteString(body)
	out.WriteString("\n")
}
