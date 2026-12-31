package going

import (
	"context"
	"regexp"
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
	if hits, err = r.pageLeads(ctx, q, hits); err != nil {
		return "", false, err
	}
	keys := issueKeys.FindAllString(r.request.Words+"\n"+q, -1)
	for at, hit := range hits {
		hits[at].Lead = hit.Kind == "issue" && (hit.ID == r.onPage || slices.Contains(keys, hit.ID))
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

// pageLeads puts the issue of the person's page first among the hits when the words say "this
// issue" or name no issue, so that the model reads "this issue" as the page's issue and not as the
// search's first hit. The issue is read by key, as the person may see it; one the person may not
// see, or a page with no issue, leaves the hits as they are.
func (r *answerRun) pageLeads(ctx context.Context, q string, hits []Hit) ([]Hit, error) {
	page := r.request.Page
	if page == "" || issueKeys.FindString(page) != page || (issueKeys.MatchString(q) && !thisIssue.MatchString(q)) {
		return hits, nil
	}
	isPage := func(hit Hit) bool { return hit.Kind == "issue" && hit.ID == page }
	if at := slices.IndexFunc(hits, isPage); at >= 0 {
		r.onPage = page
		return slices.Concat(hits[at:at+1], slices.Delete(slices.Clone(hits), at, at+1)), nil
	}
	if r.request.Named == nil {
		return hits, nil
	}
	found, err := r.request.Named(ctx, []string{page})
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(found, isPage)
	if at < 0 {
		return hits, nil
	}
	r.onPage = page
	hits = slices.Concat(found[at:at+1], hits)
	return hits[:min(len(hits), seedHitMax)], nil
}

var thisIssue = regexp.MustCompile(`(?i)\bthis (issue|epic|task|bug|ticket)\b`)

func (r *answerRun) ask(items string, incomplete bool) string {
	var out strings.Builder
	out.WriteString("question: ")
	out.WriteString(r.request.Words)
	if r.onPage != "" {
		out.WriteString("\n\nThe person asks this on the page of the issue " + r.onPage + ". Where the question says this issue, here or it, and names no other issue, it means " + r.onPage + ", the first item below.")
	}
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
