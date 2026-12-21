package reqctx

import (
	"bytes"
	"encoding/base64"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

// EstimateTokens uses the same text and image costs as the driver's window estimate.
func EstimateTokens(req modelcall.Request, api agentloop.Kind) int {
	n := TextTokens(req.System)
	for _, t := range req.Tools {
		n += TextTokens(t.Name) + TextTokens(t.Description) + runeTokens(utf8.RuneCount(t.Schema))
	}
	for _, messages := range [][]agentloop.Message{req.History, req.Input} {
		for _, msg := range messages {
			n += blockTokens(msg.Blocks, api)
		}
	}
	return n
}

func blockTokens(blocks []agentloop.Block, api agentloop.Kind) int {
	n := 0
	for _, b := range blocks {
		if b.Kind == agentloop.ImageBlock {
			n += ImageTokens(b.Data, "", api)
			continue
		}
		n += TextTokens(b.Text) + TextTokens(b.Name) + runeTokens(utf8.RuneCount(b.Input))
		n += blockTokens(b.Content, api)
	}
	return n
}

// TextTokens approximates one token per four Unicode characters.
func TextTokens(s string) int {
	return runeTokens(utf8.RuneCountInString(s))
}

func runeTokens(n int) int { return (n + 3) / 4 }

// unknownImageTokens approximates Anthropic's largest image when its dimensions cannot be read.
const unknownImageTokens = 1600

// ImageTokens estimates the cost by the model API's rule: Anthropic bills width×height/750
// after scaling to 1568 px a side and 1.15 megapixels; OpenAI bills 85 tokens plus 170 per
// 512-pixel tile after scaling to 2048 px a side and a short side of 768 (85 alone at low detail).
// Data can be base64 or a data URL.
func ImageTokens(data, detail string, kind agentloop.Kind) int {
	if kind != agentloop.AnthropicMessages && detail == "low" {
		return 85
	}
	if i := strings.Index(data, ";base64,"); strings.HasPrefix(data, "data:") && i >= 0 {
		data = data[i+len(";base64,"):]
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return unknownImageTokens
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return unknownImageTokens
	}
	w, h := float64(cfg.Width), float64(cfg.Height)
	if kind == agentloop.AnthropicMessages {
		scale := math.Min(1, math.Min(1568/math.Max(w, h), math.Sqrt(1.15e6/(w*h))))
		return int(math.Ceil(w * scale * h * scale / 750))
	}
	if scale := 2048 / math.Max(w, h); scale < 1 {
		w, h = w*scale, h*scale
	}
	if scale := 768 / math.Min(w, h); scale < 1 {
		w, h = w*scale, h*scale
	}
	return 85 + 170*int(math.Ceil(w/512)*math.Ceil(h/512))
}
