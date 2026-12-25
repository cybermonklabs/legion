package modelcall

import (
	"encoding/base64"
	"encoding/json"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	_ "golang.org/x/image/webp"
)

// TextTokens is the driver's general estimate for a model request or compaction.
func TextTokens(s string) int {
	return (utf8.RuneCountInString(s) + 3) / 4
}

// ToolTokens estimates the input cost of a tool's name, description and schema.
func ToolTokens(name, description string, schema json.RawMessage) int {
	return TextTokens(name) + TextTokens(description) + (utf8.RuneCount(schema)+3)/4
}

// AdmissionTokens estimates the irreducible input on this route. Count images the same way
// the call will send them, including the text markers for images this route cannot show.
func AdmissionTokens(req Request, kind agentloop.Kind, entry agentdef.ModelEntry) int {
	req, _, _ = routeImages(req, Route{Entry: entry, Model: agentloop.Model{Endpoint: agentloop.Endpoint{Kind: kind}}})
	n := admissionTextTokens(req.System)
	for _, msg := range req.Input {
		n += 4
		for _, b := range msg.Blocks {
			if b.Kind == agentloop.ImageBlock {
				n += ImageTokens(b.Data, "", kind)
			} else {
				n += admissionTextTokens(b.Text, b.Pieces...)
			}
		}
	}
	return n
}

// Admission has no provider tokenizer. Keep the prose estimate based on byte length,
// and account for structural delimiters in code or JSON when they dominate it. The text is text
// and then pieces, one after another (agentloop.Block.Pieces).
func admissionTextTokens(text string, pieces ...string) int {
	size, symbols := 0, 0
	count := func(s string) {
		size += len(s)
		for i := range len(s) {
			switch s[i] {
			case '{', '}', '[', ']', '(', ')', '<', '>', ':', ';', ',', '"', '\\', '=', '/':
				symbols++
			}
		}
	}
	count(text)
	for _, piece := range pieces {
		count(piece)
	}
	return max((size+3)/4, symbols)
}

var noVisionMarkerFixed = len(event.HarnessNotice(imageMarkerPrefix + "0000 () " + noVisionReason + imageMarkerSuffix))

// NoVisionImageTokens estimates the text marker, with room for four ordinal digits.
func NoVisionImageTokens(mediaType string) int {
	return (noVisionMarkerFixed + utf8.RuneCountInString(mediaType) + 3) / 4
}

func imageConfig(data string) (image.Config, error) {
	cfg, _, err := image.DecodeConfig(base64.NewDecoder(base64.StdEncoding, strings.NewReader(data)))
	return cfg, err
}

// ImageTokens estimates an image's tokens from the provider's dimensions rule. data is base64
// or a data URL; only the image header is needed, not the decoded raster.
func ImageTokens(data, detail string, kind agentloop.Kind) int {
	if !anthropicImages(kind) && detail == "low" {
		return 85
	}
	if url, ok := strings.CutPrefix(data, "data:"); ok {
		_, data, _ = strings.Cut(url, ";base64,")
	}
	cfg, err := imageConfig(data)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 1600 // The dimensions are unknown; use an estimate for a large image.
	}
	w, h := float64(cfg.Width), float64(cfg.Height)
	if anthropicImages(kind) {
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

// RequestTokens estimates the input size of an assembled request.
func RequestTokens(req Request, kind agentloop.Kind) int {
	n := TextTokens(req.System)
	for _, tool := range req.Tools {
		n += ToolTokens(tool.Name, tool.Description, tool.Schema)
	}
	for _, messages := range [2][]agentloop.Message{req.History, req.Input} {
		for _, msg := range messages {
			n += blockTokens(msg.Blocks, kind)
		}
	}
	return n
}

func blockTokens(blocks []agentloop.Block, kind agentloop.Kind) int {
	var n int
	for _, b := range blocks {
		switch b.Kind {
		case agentloop.ImageBlock:
			n += ImageTokens(b.Data, "", kind)
		case agentloop.ToolCallBlock:
			n += TextTokens(b.Name) + TextTokens(string(b.Input))
		default:
			n += textTokens(b.Text, b.Pieces...) + blockTokens(b.Content, kind)
		}
	}
	return n
}

// textTokens is TextTokens of text and then pieces, one after another (agentloop.Block.Pieces),
// counted without writing them out.
func textTokens(text string, pieces ...string) int {
	runes := utf8.RuneCountInString(text)
	for _, piece := range pieces {
		runes += utf8.RuneCountInString(piece)
	}
	return (runes + 3) / 4
}
