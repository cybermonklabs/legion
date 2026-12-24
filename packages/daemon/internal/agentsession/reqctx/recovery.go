package reqctx

import (
	"sort"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

type rejection struct{ opaque, plain int64 }

// rejectionFor indexes fault records once per window. A later successful retry does not
// reinstate inputs that the provider already refused. Other routes keep their own history.
func (w *Window) rejectionFor(target Target) rejection {
	for i := w.refusalsRead; i < len(w.Events); i++ {
		if w.Events[i].Kind != event.KindModelReply {
			continue
		}
		b := w.body(i)
		if b.reply == nil || b.reply.Fault == nil || b.reply.ReplayScope == "" {
			continue
		}
		r := b.reply
		key := Target{API: agentloop.Kind(r.API), Model: r.Model, ReplayScope: r.ReplayScope}
		reject := w.refusals[key]
		switch r.Fault.HistoryRefusal {
		case event.HistoryRefusedOpaque:
			reject.opaque = max(reject.opaque, r.RequestSeq)
		case event.HistoryRefusedPlain:
			reject.plain = max(reject.plain, r.RequestSeq)
		default:
			continue
		}
		if w.refusals == nil {
			w.refusals = make(map[Target]rejection)
		}
		w.refusals[key] = reject
	}
	w.refusalsRead = len(w.Events)
	return w.refusals[target]
}

func (w Window) forRequest(target Target, digest string, rejected rejection) (Window, Target) {
	target.headDigest = digest
	target.opaqueThrough = rejected.opaque
	if rejected.plain == 0 {
		return w, target
	}
	// The rejected prefix remains in the log, but not in further requests to this
	// destination. Results for a call made before this boundary have no pending call.
	i := sort.Search(len(w.Events), func(i int) bool { return w.Events[i].Seq > rejected.plain })
	w.Events, w.bodies = w.Events[i:], w.bodies[min(i, len(w.bodies)):]
	w.Checkpoint = nil
	return w, target
}

func (f *itemFold) checkpoint(items []event.Item) {
	for _, item := range items {
		switch item.Type {
		case event.ItemFunctionCall:
			if f.seenCalls == nil {
				f.seenCalls = make(map[string]bool)
			}
			f.seenCalls[item.CallID] = true
			f.out = append(f.out, item)
		case event.ItemReasoning, modelcall.ItemAnthropicThinking, modelcall.ItemAnthropicRedactedThinking:
			// Checkpoints and forks cross prompt heads and do not retain opaque authority.
		default:
			f.out = append(f.out, item)
		}
	}
}

func lastReplyOutput(items []event.Item) int {
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if item.Type == event.ItemFunctionCall {
			return i
		}
		if item.Type == event.ItemMessage && item.Role == event.RoleAssistant {
			for _, p := range item.Content {
				if strings.TrimSpace(p.Text) != "" || strings.TrimSpace(p.Refusal) != "" {
					return i
				}
			}
		}
	}
	return -1
}
