package going

import (
	"context"
	"strconv"
	"strings"
	"unicode/utf8"
)

// seedHitMax is how many of the seeding search's hits the seed takes: its first 15, in rank order.
// The call names each by a reference number rather than its href, so a hit costs its frame and its
// body: 15 hits and the 8,000-character budget brought the head's 30 captured first calls to a
// median of 3,715 tokens and a p90 of 4,370, where 20 hits came to 4,482 and 5,148 (count_tokens,
// INFRA-1588 plan v43).
const seedHitMax = 15

// search makes one search of the run and renders its first seedHitMax hits for the model. Every
// hit it renders joins the citation set, with or without a body, under its reference number, the
// next number the run has not given a hit (writeItem); the bodies are spent in rank order against
// the run's one rune budget, so a hit past it is still named to the model, with its kind, its
// title and its reference and no body.
func (r *answerRun) search(ctx context.Context, q string) (string, error) {
	r.searches++
	hits, err := r.request.Search(ctx, q)
	if err != nil {
		return "", err
	}
	hits = hits[:min(len(hits), seedHitMax)]
	bodies, err := r.request.Bodies(ctx, hits)
	if err != nil {
		return "", err
	}
	var items strings.Builder
	r.mu.Lock()
	defer r.mu.Unlock()
	seeding := r.searches == 1
	for _, hit := range hits {
		reference := strconv.Itoa(len(r.citations) + 1)
		r.citations[reference] = hit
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
		writeItem(&items, hit, reference, body)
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

// writeItem renders one hit as the model reads it: what it is, its id where it is an issue (the key
// the rules have the model name it by), its title, the reference number it is linked by, and its
// own text when the run's budget had room for it. No href is sent: the model links a hit by its
// reference, which the filter and the check read as that hit (answerFilter.inline,
// answerRun.withHrefs), and a document's, an ask's, a comment's or a message's id is a UUID the
// model has no use for.
func writeItem(out *strings.Builder, hit Hit, reference, body string) {
	out.WriteString("\n--- item\nkind: ")
	out.WriteString(hit.Kind)
	if hit.Kind == "issue" {
		out.WriteString("\nid: ")
		out.WriteString(hit.ID)
	}
	out.WriteString("\ntitle: ")
	out.WriteString(hit.Title)
	out.WriteString("\nref: ")
	out.WriteString(reference)
	out.WriteString("\n")
	if body == "" {
		return
	}
	out.WriteString("body:\n")
	out.WriteString(body)
	out.WriteString("\n")
}
