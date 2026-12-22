package going

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// seedHitMax is how many of the seeding search's hits the seed takes: its first 15, in rank order.
// The call names each by a reference number rather than its href, so each hit costs its frame and
// its passage: at 15 hits, 1,000 characters a hit and 12,000 a seed, the first call the provider
// reported over the first try of each of the 30 questions of INFRA-1588's set came to a median of
// 4,525 tokens and a p90 of 5,812, where 20 hits came to 5,488 (INFRA-1588 plan v45).
const seedHitMax = 15

// search makes one search of the run and renders its first seedHitMax hits for the model, with
// each issue the words name joined first where those hits do not hold it (namedIssues). Every hit
// it renders joins the citation set, with or without a passage, under its reference number, the
// next number the run has not given a hit (writeItem); the passages are spent in rank order against
// the run's one rune budget, so a hit past it is still named to the model, with its kind, its title,
// its reference and an issue's fields, and no passage. An issue's fields stand apart from the
// budget (Body).
func (r *answerRun) search(ctx context.Context, q string) (string, error) {
	r.searches++
	hits, err := r.request.Search(ctx, q)
	if err != nil {
		return "", err
	}
	hits = hits[:min(len(hits), seedHitMax)]
	named, err := r.namedIssues(ctx, q, hits)
	if err != nil {
		return "", err
	}
	if len(named) > 0 {
		hits = slices.Concat(named, hits)
		hits = hits[:min(len(hits), seedHitMax)]
	}
	bodies, err := r.request.Bodies(ctx, hits)
	if err != nil {
		return "", err
	}
	var items strings.Builder
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, hit := range hits {
		reference := strconv.Itoa(len(r.citations) + 1)
		r.citations[reference] = hit
		body := bodies[hit.Key()]
		if body.Passage != "" {
			if runes := utf8.RuneCountInString(body.Passage); r.spent || runes > r.runesLeft {
				r.spent = true
				body.Passage = ""
			} else {
				r.runesLeft -= runes
			}
		}
		r.seedBodies = append(r.seedBodies, utf8.RuneCountInString(body.Passage))
		for number := range answerNumbers(body.Passage + "\n" + body.Fields) {
			r.carried = append(r.carried, number)
		}
		writeItem(&items, hit, reference, body)
	}
	return items.String(), nil
}

// namedIssues is each issue the words q name (issueKeys) that hits do not hold, as Request.Named
// answers it: the ones the caller may read. They go first in the seed and the search's lowest
// ranked hits leave it, so the seed stays at seedHitMax hits and the run's token bound holds; first,
// since the words asked about them and a hit's body is spent in rank order. A question such as
// "How many open issues does INFRA-6 have as children?" is answered from INFRA-6's fields even where
// search ranked other items above it: production's search returned 20 hits for it and not INFRA-6
// (INFRA-1588 S3).
func (r *answerRun) namedIssues(ctx context.Context, q string, hits []Hit) ([]Hit, error) {
	if r.request.Named == nil {
		return nil, nil
	}
	var keys []string
	for _, key := range issueKeys.FindAllString(q, -1) {
		held := slices.ContainsFunc(hits, func(hit Hit) bool { return hit.Kind == "issue" && hit.ID == key })
		if !held && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	return r.request.Named(ctx, keys)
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
// a block is filled by a read and the card's call makes none (blockNoneGuide).
func (r *answerRun) blockText() string {
	return blockNoneGuide
}

// writeItem renders one hit as the model reads it: what it is, its id where it is an issue (the key
// the rules have the model name it by), its title, the reference number it is linked by, its own
// passage when the run's budget had room for it, and an issue's fields line whether or not it did.
// No href is sent: the model links a hit by its reference, which the filter and the check read as
// that hit (answerFilter.inline, answerRun.withHrefs), and a document's, an ask's, a comment's or a
// message's id is a UUID the model has no use for.
func writeItem(out *strings.Builder, hit Hit, reference string, body Body) {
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
	if body.Passage == "" && body.Fields == "" {
		return
	}
	out.WriteString("body:\n")
	for _, part := range []string{body.Passage, body.Fields} {
		if part != "" {
			out.WriteString(part)
			out.WriteString("\n")
		}
	}
}
