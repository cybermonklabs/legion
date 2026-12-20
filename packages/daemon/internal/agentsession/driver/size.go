package driver

import (
	"bytes"
	"encoding/base64"
	"image"
	_ "image/gif"  // decode the dimensions of a GIF image the request carries
	_ "image/jpeg" // and of a JPEG
	_ "image/png"  // and of a PNG
	"math"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// unknownImageTokens is what an image whose dimensions cannot be read is counted as: Anthropic's
// largest image, about 1600 tokens.
const unknownImageTokens = 1600

// requestTokens is the size, in input tokens, of the request the window builds next. The newest
// metered model reply of the window says what its own request held, cache reads and writes
// included, and an answered reply's output is sent back as history; what the window gained after
// it is estimated from what a request carries of it: text at four characters a token, each image
// by the API's own image rule, and no signature, encrypted payload or event a request does not
// send. With no such reply in the window, the request is estimated whole the same way. The size
// trigger and the routes' context windows both read this number.
func (s *session) requestTokens() int {
	if old := 0; true { // CONTROL
		for _, ev := range s.window.Events {
			old += len(ev.Body)
		}
		return old / 4
	}
	kind := s.apiKind()
	evs := s.window.Events
	n, from := -1, 0
	for i := len(evs) - 1; i >= 0 && n < 0; i-- {
		if evs[i].Kind != event.KindModelReply {
			continue
		}
		r, err := event.Decode[event.ModelReply](evs[i].Body)
		if err != nil || !r.Usage.Metered {
			continue
		}
		n, from = r.Usage.Input+r.Usage.CacheRead+r.Usage.CacheWrite, i+1
		if r.Fault == nil {
			n += r.Usage.Output
		}
	}
	if n < 0 {
		n = 0
		if cp := s.window.Checkpoint; cp != nil {
			if cp.WindowHead != nil {
				n += textTokens(cp.WindowHead.SystemPrompt)
			}
			n += itemTokens(cp.WindowItems, kind)
		}
	}
	for _, ev := range evs[from:] {
		n += eventTokens(ev, kind)
	}
	return n
}

// apiKind is the API the first route calls, whose image rule the estimate follows.
func (s *session) apiKind() agentloop.Kind {
	if len(s.routes) == 0 {
		return ""
	}
	return s.routes[0].Model.Endpoint.Kind
}

// eventTokens is what a request carries of one event: the items of an input or an answered reply,
// and a tool's result.
func eventTokens(ev event.Event, kind agentloop.Kind) int {
	switch ev.Kind {
	case event.KindInput:
		if in, err := event.Decode[event.Input](ev.Body); err == nil {
			return itemTokens(in.Items, kind)
		}
	case event.KindModelReply:
		if r, err := event.Decode[event.ModelReply](ev.Body); err == nil && r.Fault == nil {
			return itemTokens(r.Items, kind)
		}
	case event.KindToolResult:
		if r, err := event.Decode[event.ToolResult](ev.Body); err == nil {
			n := 0
			for _, c := range r.Result.Content {
				switch {
				case c.Type == "image" && c.Data != "":
					n += imageTokens(c.Data, "", kind)
				default:
					n += textTokens(c.Text)
				}
			}
			return n
		}
	}
	return 0
}

// itemTokens is what a request carries of items: their text, call arguments and outputs, and
// their images, with no signature or encrypted payload.
func itemTokens(items []event.Item, kind agentloop.Kind) int {
	n := 0
	for _, item := range items {
		n += textTokens(item.Name) + textTokens(item.Arguments)
		for _, parts := range []event.Parts{item.Content, item.Output, item.Summary} {
			for _, p := range parts {
				n += textTokens(p.Text) + textTokens(p.Refusal)
				if p.ImageURL != "" {
					n += imageTokens(p.ImageURL, p.Detail, kind)
				}
				if p.FileData != "" {
					n += len(p.FileData) * 3 / 4 / 4
				}
			}
		}
	}
	return n
}

func textTokens(s string) int {
	return (utf8.RuneCountInString(s) + 3) / 4
}

// imageTokens is an image's tokens by the API's rule, from its dimensions: Anthropic's
// width×height/750 once the image is scaled into 1568 pixels a side and 1.15 megapixels, and
// OpenAI's 85 tokens and 170 a 512-pixel tile once it is scaled into 2048 pixels and its short
// side to 768 (85 alone at low detail). data is base64, or a data URL; an image whose
// dimensions cannot be read counts unknownImageTokens.
func imageTokens(data, detail string, kind agentloop.Kind) int {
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
