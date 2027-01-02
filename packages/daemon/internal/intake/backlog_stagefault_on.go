//go:build legion_stagefault

package intake

import (
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/stagefault"
)

func stagedBacklogDelivery(spec ConsumerSpec, hint IssueHint, message jetstream.Msg, meta *jetstream.MsgMetadata) {
	seam := stagefault.Active()
	if seam == nil || hint.Kind != "issue.updated" {
		return
	}
	backlog, selected := seam.BacklogFor(hint.Issue)
	if !selected || backlog.DispatchSeq != 0 && backlog.DispatchSeq != hint.Revision {
		return
	}
	decoded, err := decodeMessage(message.Subject(), spec.Project, message.Data(), nil)
	fact, ok := decoded.Fact.(DispatchIssue)
	if err != nil || !ok || fact.Status != "backlog" || !fact.StatusChanged {
		return
	}
	spec.Logger.Info("stagefault: backlog delivery", "issue", hint.Issue, "dispatch_seq", hint.Revision, "event_id", decoded.EnvelopeID,
		"consumer", meta.Consumer, "stream_seq", meta.Sequence.Stream, "deliveries", meta.NumDelivered)
}
