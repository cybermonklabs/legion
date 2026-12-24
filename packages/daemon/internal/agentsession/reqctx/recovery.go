package reqctx

import (
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

type rejection struct {
	opaque int64
	plain  RefusedHistory
}

// RefusedHistory identifies a durable refusal of portable context in this window.
type RefusedHistory struct {
	Seq          int64
	Turn         int
	Provider     string
	RepairFailed bool
}

// RefusedHistory returns a plain refusal in the current window, not a refusal whose
// request a later checkpoint has already replaced. The portable items stay intact.
func (w *Window) RefusedHistory(target Target) RefusedHistory {
	refused := w.rejectionFor(target).plain
	refused.RepairFailed = refused.Seq != 0 && w.failedRepair >= refused.Seq
	return refused
}

// rejectionFor indexes fault records once per window. A later successful retry does not
// reinstate inputs that the provider already refused. Other routes keep their own history.
func (w *Window) rejectionFor(target Target) rejection {
	for i := w.refusalsRead; i < len(w.Events); i++ {
		if ev := w.Events[i]; ev.Kind == event.KindCompactionFailed && ev.Seq > w.OpenedAt {
			if failure, err := event.Decode[event.CompactionFailed](ev.Body); err == nil {
				w.failedRepair = max(w.failedRepair, failure.HistoryRefusalSeq)
			}
			continue
		}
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
			if b.seq > w.OpenedAt && b.seq > reject.plain.Seq {
				reject.plain = RefusedHistory{Seq: b.seq, Turn: r.Turn, Provider: r.Provider}
			}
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

func (r rejection) target(target Target, digest string, openedAt int64) Target {
	target.headDigest = digest
	target.openedAt = openedAt
	target.opaqueThrough = r.opaque
	return target
}

func anthropicFamily(kind agentloop.Kind) bool {
	return kind == agentloop.AnthropicMessages || kind == agentloop.AzureAnthropic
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
