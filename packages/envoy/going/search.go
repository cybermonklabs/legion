package going

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/contracts"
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
		}
		writeItem(&items, hit, body)
	}
	return items.String(), nil
}

// searchTool is the one tool the model may call. Its own Run closure holds the search budget,
// because a tool's budget is the tool's own logic: a search past contracts.GoingSearchMax is
// refused back to the model, in words it can act on, and ends no run. A search the store could
// not serve is the one thing that does end it: the alternative is telling the model to answer
// from what it has and then disowning the answer it writes, which is an answer a reader was
// given and then told to ignore. agentloop runs a turn's calls one at a time, so the budget
// needs no lock of its own. Each call joins the run's steps by the tool's name.
func (r *answerRun) searchTool() agentloop.Tool {
	return agentloop.Tool{
		Name: contracts.GoingSearchTool,
		Description: fmt.Sprintf(
			"Search Dispatch again for the words q. One run searches at most %d times, and the search that found the items you were given was the first.",
			contracts.GoingSearchMax),
		Schema: searchToolSchema,
		Run: func(ctx context.Context, call agentloop.ToolCall) (string, bool) {
			begun := r.toolBegins()
			output, isError := r.searchCall(ctx, call)
			r.steps.toolCall(contracts.GoingSearchTool, begun, time.Now(), ctx.Err() != nil)
			r.toolChars.Add(int64(len(output)))
			return output, isError
		},
	}
}

// toolBegins marks the model call that invoked a tool as ended and records its end on steps.
func (r *answerRun) toolBegins() time.Time {
	r.callOut.Store(false)
	return r.steps.toolBegins()
}

// searchCall answers one call of the search tool.
func (r *answerRun) searchCall(ctx context.Context, call agentloop.ToolCall) (string, bool) {
	// The calls of one turn stop where the run does: a call that ended it (a search the store
	// could not serve) cancels the context, and a search made after it would run against a
	// store that can only answer context.Canceled. The run is over, so no result is owed.
	if r.readErr != nil || ctx.Err() != nil {
		return "This run has ended.", true
	}
	var arguments struct {
		Q string `json:"q"`
	}
	if err := json.Unmarshal(call.Input, &arguments); err != nil || strings.TrimSpace(arguments.Q) == "" {
		return "That call named no words to search for. Call it again with q, the words to search Dispatch for.", true
	}
	if r.searches >= contracts.GoingSearchMax {
		return fmt.Sprintf(
			"No search is left: one run searches Dispatch at most %d times, and the search that found the items you were given was the first. Answer from the items you have, or say that Dispatch holds no answer.",
			contracts.GoingSearchMax), false
	}
	items, err := r.search(ctx, arguments.Q)
	if err != nil {
		// The run ends on this read, so no further call is made and this result reaches no
		// model (Answerer.Run reads readErr before the call's own fault).
		r.readErr = err
		r.stop()
		return "That search could not be served. This run ends here.", true
	}
	if items == "" {
		return "That search found no item. Answer from the items you have, or say that Dispatch holds no answer.", false
	}
	return "That search found these items " + storedDataNote + ":\n" + items, false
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

// blockText is what the structured call is told beside the question: the blocks it may draw, the
// kinds the words name, each only where one of the run's reads fills it (BlockGuide).
func (r *answerRun) blockText() string {
	return BlockGuide(OfferedKinds(r.request.Words, r.request.Reads))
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
