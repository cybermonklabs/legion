package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type searchPlan struct {
	Scale float64        `json:"scale"`
	Kinds map[string]int `json:"kinds"`
	Total int            `json:"total"`
}

// planSearch replays the draws in seedRun.do's order for the data set of sizes. Projects and the
// other omitted steps consume no draws from the text stream. The plan keeps no document history
// or database rows.
func planSearch(ctx context.Context, sizes sizes) (searchPlan, error) {
	r := seedRun{sizes: sizes}
	if err := r.startDraw(); err != nil {
		return searchPlan{}, err
	}
	documentKind := refs.DocumentWindowKind
	askKind := refs.ItemAsk.WindowKind()
	commentKind := refs.ItemComment.WindowKind()
	messageKind := refs.ItemMessage.WindowKind()
	counts := searchPlan{Scale: sizes.Scale, Kinds: map[string]int{
		"issue": 0, documentKind: 0, askKind: 0, commentKind: 0, messageKind: 0,
	}}

	for range r.plan.components {
		r.drawComponentText()
	}
	issueTitles := make([]string, len(r.plan.issues))
	for index := range issueTitles {
		title := r.drawIssueTitle()
		issueTitles[index] = title
		if hasEmbeddingText(title) {
			counts.Kinds["issue"]++
		}
	}
	r.priorityPlans()

	for index, document := range r.plan.documents {
		if err := ctx.Err(); err != nil {
			return searchPlan{}, err
		}
		drawn, err := r.drawDocument(index, nil)
		if err != nil {
			return searchPlan{}, fmt.Errorf("document %s: %w", document.RefKey, err)
		}
		counts.Kinds[documentKind] += documentWindowCount(drawn)
		// Coverage uses the issue's title plus its primary document, if it has one.
		if document.Primary && !hasEmbeddingText(issueTitles[document.Issue]) && hasEmbeddingText(drawn.latest().markdown) {
			counts.Kinds["issue"]++
		}
	}

	// Hold open asks until deliveries can add their answers. A decline adds no part.
	openAsks := make(map[int]askRow)
	for index, ask := range r.plan.asks {
		if err := ctx.Err(); err != nil {
			return searchPlan{}, err
		}
		drawn, err := r.drawAsk(index)
		if err != nil {
			return searchPlan{}, err
		}
		if ask.State == "open" && ask.BlockDoc < 0 {
			openAsks[index] = drawn
		} else {
			counts.Kinds[askKind] += askWindowCount(drawn)
		}
	}

	for _, comment := range r.plan.comments {
		if err := ctx.Err(); err != nil {
			return searchPlan{}, err
		}
		body, _, _ := r.drawComment(comment)
		var title string
		if comment.Issue >= 0 {
			title = issueTitles[comment.Issue]
		}
		counts.Kinds[commentKind] += itemWindowCount(title, itemblocks.Split(body))
	}
	for _, message := range r.plan.messages {
		if err := ctx.Err(); err != nil {
			return searchPlan{}, err
		}
		body, _ := r.drawMessage(message)
		counts.Kinds[messageKind] += itemWindowCount(issueTitles[message.Issue], itemblocks.Split(body))
	}

	deliveries := r.expertPressDeliveries
	if !r.sizes.expertPress {
		deliveries = r.planDeliveries()
	}
	for _, delivery := range deliveries {
		if delivery.eventType == "ask.answered" {
			ask := openAsks[delivery.item]
			answer := seedAskAnswer(ask.options, delivery.words, delivery.at)
			ask.answer = &answer
			openAsks[delivery.item] = ask
		}
	}
	for _, ask := range openAsks {
		counts.Kinds[askKind] += askWindowCount(ask)
	}
	for _, count := range counts.Kinds {
		counts.Total += count
	}
	return counts, nil
}

func documentWindowCount(document drawnDocument) int {
	latest := document.latest()
	return countEmbeddingWindows(refs.DocumentWindows(document.title, latest.markdown, latest.blocks))
}

func askWindowCount(ask askRow) int {
	parts := refs.AskParts(model.Ask{Question: ask.question, Options: ask.options, Answer: ask.answer})
	return itemWindowCount(ask.question, parts)
}

func itemWindowCount(context string, blocks []itemblocks.Block) int {
	return countEmbeddingWindows(refs.ItemWindows(context, blocks, nil))
}

func countEmbeddingWindows(windows []itemblocks.Window) int {
	count := 0
	for _, window := range windows {
		if hasEmbeddingText(window.Text) {
			count++
		}
	}
	return count
}

// Coverage's somethingToEmbed test excludes text made entirely of whitespace.
func hasEmbeddingText(text string) bool {
	return strings.TrimSpace(text) != ""
}
