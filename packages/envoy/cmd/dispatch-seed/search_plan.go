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

// planSearch replays the draws in seedRun.do's order. Projects and the other omitted steps
// consume no draws from the text stream. The plan keeps no document history or database rows.
func planSearch(ctx context.Context, scale float64) (searchPlan, error) {
	r := seedRun{sizes: newSizes(scale)}
	r.startDraw()
	documentKind := refs.DocumentWindowKind
	askKind := refs.ItemAsk.WindowKind()
	commentKind := refs.ItemComment.WindowKind()
	messageKind := refs.ItemMessage.WindowKind()
	counts := searchPlan{Scale: scale, Kinds: map[string]int{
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
		if document.Primary && !hasEmbeddingText(issueTitles[document.Issue]) && hasEmbeddingText(drawn.latest) {
			counts.Kinds["issue"]++
		}
	}

	// Hold open asks until deliveries can add their answers. A decline adds no part.
	openAsks := make(map[int]askText)
	for index, ask := range r.plan.asks {
		if err := ctx.Err(); err != nil {
			return searchPlan{}, err
		}
		drawn := r.drawAsk(index)
		if ask.State == "open" && ask.BlockDoc < 0 {
			openAsks[index] = drawn.askText
		} else {
			counts.Kinds[askKind] += askWindowCount(drawn.askText)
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

	for _, delivery := range r.planDeliveries() {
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
	blocks := make([]itemblocks.WindowBlock, 0, len(document.blocks))
	end := 0
	for _, block := range document.blocks {
		// As in refs.WriteDocumentWindows, a parent already carries its children's text.
		if block.To <= block.From || block.From < end {
			continue
		}
		end = block.To
		blocks = append(blocks, itemblocks.WindowBlock{
			ID: block.ID, Type: block.Type, Text: document.latest[block.From:block.To],
		})
	}
	return countEmbeddingWindows(itemblocks.DocumentWindows(document.title, blocks))
}

func askWindowCount(ask askText) int {
	parts := refs.AskParts(model.Ask{Question: ask.question, Options: ask.options, Answer: ask.answer})
	return itemWindowCount(ask.question, parts)
}

func itemWindowCount(context string, blocks []itemblocks.Block) int {
	windowBlocks := make([]itemblocks.WindowBlock, len(blocks))
	for index, block := range blocks {
		// Block ids label windows but do not affect the text or where it splits.
		windowBlocks[index] = itemblocks.WindowBlock{Type: block.Type, Text: block.Text}
	}
	return countEmbeddingWindows(itemblocks.Windows(context, windowBlocks))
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
