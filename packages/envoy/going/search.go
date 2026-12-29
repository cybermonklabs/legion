package going

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const seedHitMax = 15

func (r *answerRun) search(ctx context.Context, q string) (seed string, incomplete bool, err error) {
	r.searches++
	found, err := r.request.Search(ctx, q)
	if err != nil {
		return "", false, err
	}
	hits := found.Hits[:min(len(found.Hits), seedHitMax)]
	named, err := r.namedIssues(ctx, q, hits)
	if err != nil {
		return "", false, err
	}
	if len(named) > 0 {
		hits = slices.Concat(named, hits)
		hits = hits[:min(len(hits), seedHitMax)]
	}
	bodies, err := r.request.Bodies(ctx, hits)
	if err != nil {
		return "", false, err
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
	return items.String(), found.Incomplete, nil
}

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

func (r *answerRun) ask(items string, incomplete bool) string {
	var out strings.Builder
	out.WriteString("question: ")
	out.WriteString(r.request.Words)
	if incomplete && items == "" {
		out.WriteString("\n\n" + incompleteSearchFoundNone + "\n")
		return out.String()
	}
	if incomplete {
		out.WriteString("\n\n" + incompleteSearch)
	}
	out.WriteString("\n\nThe items Dispatch holds for it " + storedDataNote + ":\n")
	if items == "" {
		out.WriteString("\nNone: the search for this question found nothing.\n")
		return out.String()
	}
	out.WriteString(items)
	return out.String()
}

func (r *answerRun) blockText() string {
	return blockNoneGuide
}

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
