package question

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

const (
	askHeld          = "held"
	heldItemsGiven   = 15
	heldPassageChars = 300
	heldBound        = 0.4

	heldAsked = "Do `items` show that what `request` asks about is a thing of this team's own work, such as a part, a tool, a table, a cache, a process or a role that the items name and describe? Answer no when `request` asks about something widely known, such as a fact about the world, a standard or a common idea, and the items only use its words."
)

type heldItem struct {
	Kind    string `json:"kind"`
	Key     string `json:"key,omitempty"`
	Title   string `json:"title,omitempty"`
	Passage string `json:"passage,omitempty"`
}

type heldState struct {
	Request string     `json:"request"`
	Items   []heldItem `json:"items"`
}

// HitsHold asks the decision model whether one of a search's hits says something about what a
// question asks, as the team whose records they are uses its words. It is asked before an answer
// says that Dispatch holds nothing about a question that general knowledge alone answers, and it
// reads only what the search gave of each hit.
func HitsHold(ctx context.Context, decide func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error),
	words string, hits []going.Hit) (bool, error) {
	items := make([]heldItem, 0, len(hits))
	for _, found := range hits {
		items = append(items, heldItem{Kind: found.Kind, Key: cmpKey(found.Owner.Key, found.ID), Title: found.Title, Passage: found.Snippet})
	}
	return askHeldOf(ctx, decide, words, items)
}

func cmpKey(owner, id string) string {
	if owner != "" {
		return owner
	}
	return id
}

func askHeldOf(ctx context.Context, decide func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error),
	words string, items []heldItem) (bool, error) {
	if len(items) == 0 {
		return false, nil
	}
	items = items[:min(len(items), heldItemsGiven)]
	for at := range items {
		items[at].Passage = shortened(snippetWords(items[at].Passage), heldPassageChars)
	}
	state, err := json.Marshal(heldState{Request: words, Items: items})
	if err != nil {
		return true, err
	}
	questions := map[string]agentloop.Question{askHeld: noul("%s", heldAsked)}
	found, err := decide(ctx, state, questions)
	if err != nil {
		return true, err
	}
	if missed := misanswered(questions, found); missed != "" {
		return true, fmt.Errorf("question: the decision model answered no %s", missed)
	}
	return found[askHeld].Noul > heldBound, nil
}

func (a *answer) hitsHold(ctx context.Context) bool {
	items := make([]heldItem, 0, len(a.hits))
	for _, found := range a.ownHits() {
		items = append(items, heldItem{Kind: found.Kind, Key: cmpKey(found.Owner.Key, found.ID), Title: found.title(), Passage: found.Snippet})
	}
	held, err := askHeldOf(ctx, a.decideHeld, a.request.Words, items)
	return held || err != nil
}

func (a *answer) ownHits() []hit {
	earlier := map[string]bool{}
	for _, turn := range a.request.Earlier {
		for _, key := range issueKey.FindAllString(turn.Words+" "+turn.Answer, -1) {
			earlier[strings.ToUpper(key)] = true
		}
	}
	for _, key := range issueKey.FindAllString(a.request.Words, -1) {
		delete(earlier, strings.ToUpper(key))
	}
	return slices.DeleteFunc(slices.Clone(a.hits), func(found hit) bool { return earlier[strings.ToUpper(found.issue())] })
}

func (a *answer) decideHeld(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	if !a.spare(a.kept()) {
		return nil, errNoCall
	}
	return a.run.Decide(ctx, state, questions)
}
