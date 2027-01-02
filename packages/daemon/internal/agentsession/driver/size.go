package driver

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/modelcall"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/reqctx"
)

func (s *session) requestTokens() int {
	sizing := s.imageEstimate()
	evs := s.window.Events
	n, from, metered := -1, 0, -1
	for i := len(evs) - 1; i >= 0 && n < 0; i-- {
		if evs[i].Kind != event.KindModelReply {
			continue
		}
		r, err := s.window.Reply(evs[i])
		if err != nil || !r.Usage.Metered || r.Usage.Estimated || r.RequestSeq < s.window.OpenedAt {
			continue
		}
		n, from, metered = r.Usage.Input+r.Usage.CacheRead+r.Usage.CacheWrite, i+1, i
		for r.RequestSeq > 0 && from > 0 && evs[from-1].Seq > r.RequestSeq {
			from--
		}
		if r.Fault == nil {
			n += r.Usage.Output
		}
	}
	if n < 0 {
		n = 0
		if cp := s.window.Checkpoint; cp != nil {
			n = windowHeadTokens(cp.WindowHead) + sizing.itemTokens(cp.WindowItems)
		}
	}
	for i := from; i < len(evs); i++ {
		if i != metered {
			n += sizing.eventTokens(evs[i])
		}
	}
	return n
}

func (s *session) meteredRatio() float64 {
	sizing := s.imageEstimate()
	evs := s.window.Events
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind != event.KindModelReply {
			continue
		}
		r, err := s.window.Reply(evs[i])
		if err != nil || !r.Usage.Metered || r.RequestSeq < s.window.OpenedAt {
			continue
		}
		estimate := 0
		if cp := s.window.Checkpoint; cp != nil {
			estimate = windowHeadTokens(cp.WindowHead) + sizing.itemTokens(cp.WindowItems)
		}
		for _, ev := range evs[:i] {
			if ev.Seq <= r.RequestSeq {
				estimate += sizing.eventTokens(ev)
			}
		}
		if estimate <= 0 {
			return 0
		}
		return float64(r.Usage.Input+r.Usage.CacheRead+r.Usage.CacheWrite) / float64(estimate)
	}
	return 0
}

func (s *session) apiKind() agentloop.Kind {
	if len(s.routes) == 0 {
		return ""
	}
	return s.routes[0].Model.Endpoint.Kind
}

func windowHeadTokens(head *event.WindowHead) int {
	if head == nil {
		return 0
	}
	n := modelcall.TextTokens(head.SystemPrompt)
	for _, tool := range head.Tools {
		n += modelcall.ToolTokens(tool.Name, tool.Description, tool.Schema)
	}
	return n
}

type imageEstimate struct {
	kind   agentloop.Kind
	vision bool
	window *reqctx.Window
}

func (s *session) imageEstimate() imageEstimate {
	return imageEstimate{kind: s.apiKind(), vision: len(s.routes) == 0 || s.routes[0].Entry.Vision, window: &s.window}
}

func (s imageEstimate) imageTokens(data, detail, mediaType string) int {
	if !s.vision {
		if mediaType == "" {
			if url, ok := strings.CutPrefix(data, "data:"); ok {
				mediaType, _, _ = strings.Cut(url, ";base64,")
			}
		}
		return modelcall.NoVisionImageTokens(mediaType)
	}
	return modelcall.ImageTokens(data, detail, s.kind)
}

func (s imageEstimate) eventTokens(ev event.Event) int {
	switch ev.Kind {
	case event.KindInput:
		if in, err := s.window.Input(ev); err == nil {
			return s.itemTokens(in.Items)
		}
	case event.KindModelReply:
		if r, err := s.window.Reply(ev); err == nil && r.Fault == nil {
			return s.itemTokens(r.Items)
		}
	case event.KindToolResult:
		if r, err := s.window.Result(ev); err == nil {
			n := 0
			for _, c := range r.Result.Content {
				switch {
				case c.Type == "image" && c.Data != "":
					n += s.imageTokens(c.Data, "", c.MimeType)
				default:
					n += modelcall.TextTokens(c.Text)
				}
			}
			return n
		}
	}
	return 0
}

func (s imageEstimate) itemTokens(items []event.Item) int {
	n := 0
	for _, item := range items {
		n += modelcall.TextTokens(item.Name) + modelcall.TextTokens(item.Arguments)
		for _, parts := range []event.Parts{item.Content, item.Output, item.Summary} {
			for _, p := range parts {
				n += modelcall.TextTokens(p.Text) + modelcall.TextTokens(p.Refusal)
				if p.ImageURL != "" {
					n += s.imageTokens(p.ImageURL, p.Detail, "")
				}
			}
		}
	}
	return n
}
