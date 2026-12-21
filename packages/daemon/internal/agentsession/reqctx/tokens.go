package reqctx

import (
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

// FrameTokenEstimate is Oh My Pi's per-image token allowance for snapcompact.
const FrameTokenEstimate = 5024

// EstimateTokens estimates the request's text at four UTF-8 bytes per token and each image
// at FrameTokenEstimate. Provider-only opaque payloads are not text.
func EstimateTokens(req modelcall.Request) int {
	textBytes := len(req.System)
	for _, t := range req.Tools {
		textBytes += len(t.Name) + len(t.Description) + len(t.Schema)
	}
	var images int
	for _, messages := range [][]agentloop.Message{req.History, req.Input} {
		for _, msg := range messages {
			n, count := blockSize(msg.Blocks)
			textBytes += n
			images += count
		}
	}
	return (textBytes+3)/4 + images*FrameTokenEstimate
}

func blockSize(blocks []agentloop.Block) (textBytes, images int) {
	for _, b := range blocks {
		if b.Kind == agentloop.ImageBlock {
			images++
			continue
		}
		textBytes += len(b.Text) + len(b.Name) + len(b.Input)
		n, count := blockSize(b.Content)
		textBytes += n
		images += count
	}
	return textBytes, images
}
