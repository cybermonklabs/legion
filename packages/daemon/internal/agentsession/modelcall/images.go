package modelcall

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

const (
	// Anthropic counts all images in the request, including tool results and earlier turns.
	// https://platform.claude.com/docs/en/build-with-claude/vision#request-limits
	manyImageThreshold = 20
	manyImageMaxSide   = 3000
	imageMarkerPrefix  = "Image not sent: image "
	imageMarkerSuffix  = ". The session log retains the original."
	noVisionReason     = "cannot be shown on a model that does not accept images"
)

type imagePolicy struct {
	route                     Route
	seen, sent                int
	wide                      bool
	providerCount, byteBudget int
	sentBytes                 int
}

// routeImages walks the wire order, keeping the same decision for each image when a turn appends
// to the window. Copy only a slice whose contents change; another route may reuse the originals.
func routeImages(req Request, route Route) (Request, int, bool) {
	count, bytes := providerImageLimits(route)
	p := imagePolicy{route: route, providerCount: count, byteBudget: bytes}
	var historyChanged, inputChanged bool
	req.History, historyChanged = p.messages(req.History)
	req.Input, inputChanged = p.messages(req.Input)
	return req, p.seen, historyChanged || inputChanged
}

func (p *imagePolicy) messages(messages []agentloop.Message) ([]agentloop.Message, bool) {
	copied := false
	for i, msg := range messages {
		if blocks, changed := p.blocks(msg.Blocks); changed {
			if !copied {
				messages = slices.Clone(messages)
				copied = true
			}
			messages[i].Blocks = blocks
		}
	}
	return messages, copied
}

func (p *imagePolicy) blocks(blocks []agentloop.Block) ([]agentloop.Block, bool) {
	copied := false
	for i, block := range blocks {
		switch block.Kind {
		case agentloop.ImageBlock:
			if reason := p.omission(block.Data); reason != "" {
				block = agentloop.Block{Kind: agentloop.TextBlock,
					Text: event.HarnessNotice(fmt.Sprintf(imageMarkerPrefix+"%d (%s) %s"+imageMarkerSuffix, p.seen, block.MediaType, reason))}
			} else {
				continue
			}
		case agentloop.ToolResultBlock:
			var changed bool
			block.Content, changed = p.blocks(block.Content)
			if !changed {
				continue
			}
		default:
			continue
		}
		if !copied {
			blocks = slices.Clone(blocks)
			copied = true
		}
		blocks[i] = block
	}
	return blocks, copied
}

func (p *imagePolicy) omission(data string) string {
	p.seen++
	entry := p.route.Entry
	if !entry.Vision {
		return noVisionReason
	}
	if p.providerCount > 0 && p.sent >= p.providerCount {
		return "would exceed the provider's image count for one request"
	}
	if entry.ImageLimit > 0 && p.sent >= entry.ImageLimit {
		return "exceeds this model's image count limit"
	}
	if p.byteBudget > 0 && len(data) > p.byteBudget-p.sentBytes {
		return "would exceed the provider's request size limit"
	}
	if anthropicImages(p.route.Model.Endpoint.Kind) {
		cfg, err := imageConfig(data)
		wide := err != nil || max(cfg.Width, cfg.Height) > manyImageMaxSide
		if p.sent >= manyImageThreshold && (p.wide || wide) {
			return "would exceed Anthropic's many-image dimension limit"
		}
		p.wide = p.wide || wide
	}
	p.sent++
	p.sentBytes += len(data)
	return ""
}

func providerImageLimits(route Route) (count, bytes int) {
	kind := route.Model.Endpoint.Kind
	// Keep a quarter of the documented body size for text, tools and JSON framing.
	// A fixed budget keeps decisions about earlier images stable as text is appended.
	const mb = 1_000_000
	switch {
	case anthropicImages(kind):
		// https://platform.claude.com/docs/en/build-with-claude/vision#request-limits
		// https://platform.claude.com/docs/en/api/overview#request-size-limits
		count = 100
		if route.Entry.ContextWindow > 200_000 {
			count = 600
		}
		bytes = 96 * mb
		if kind == agentloop.AzureAnthropic {
			bytes = 24 * mb
		}
	case kind == agentloop.OpenAIResponses || kind == agentloop.OpenAIChat:
		// https://developers.openai.com/api/docs/guides/images-vision#image-input-requirements
		count, bytes = 1500, 384*mb
	}
	return count, bytes
}

func anthropicImages(kind agentloop.Kind) bool {
	return kind == agentloop.AnthropicMessages || kind == agentloop.AzureAnthropic
}
