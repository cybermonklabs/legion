package driver

import (
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
)

// requestTokens is the size, in input tokens, of the request the window builds next. The newest
// metered model reply of the window says what its own request held, cache reads and writes
// included, and an answered reply's output is sent back as history; what the window gained after
// it is estimated from what a request carries of it: text at four characters a token, each image
// by the API's own image rule, and no signature, encrypted payload or event a request does not
// send. With no such reply in the window, the request is estimated whole the same way. The size
// trigger and the routes' context windows both read this number.
func (s *session) requestTokens() int {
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
				n += reqctx.TextTokens(cp.WindowHead.SystemPrompt)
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
					n += reqctx.ImageTokens(c.Data, "", kind)
				default:
					n += reqctx.TextTokens(c.Text)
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
		n += reqctx.TextTokens(item.Name) + reqctx.TextTokens(item.Arguments)
		for _, parts := range []event.Parts{item.Content, item.Output, item.Summary} {
			for _, p := range parts {
				n += reqctx.TextTokens(p.Text) + reqctx.TextTokens(p.Refusal)
				if p.ImageURL != "" {
					n += reqctx.ImageTokens(p.ImageURL, p.Detail, kind)
				}
				if p.FileData != "" {
					n += len(p.FileData) * 3 / 4 / 4
				}
			}
		}
	}
	return n
}
