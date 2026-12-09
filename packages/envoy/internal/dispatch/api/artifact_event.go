package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// QueueArtifactEvent queues an upload's event and reference stamp, then the block index's and
// the document node's caused statements, in that order. A nil event records no event and leaves
// those statements at the sentinel, as a conversation's upload does. The returned event is filled
// in during the ledger's write phase, for publication after commit.
//
// A new document's writes are QueueNewArtifact followed by WriteDocumentText, both in docs.
// The upload route keeps its checks between those steps and its recovery point before this one.
// The seed uses the same steps without request checks, commits the ledger itself and settles
// only after it has stored every update it plans for the document.
func QueueArtifactEvent(
	ledger *docs.Ledger, broker *events.Broker, event *model.Event, fromKind, fromID string,
	blocks, node graphstore.Uncaused,
) (*model.Event, error) {
	var appended *model.Event
	cause := graphstore.NoEvent
	if event != nil {
		var err error
		appended, err = queueLoggedEvent(ledger, broker, *event, nil, fromKind, fromID)
		if err != nil {
			return nil, err
		}
		cause = graphstore.LatestEvent
	}
	return appended, ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, blocks, cause)
		graphstore.QueueCaused(b, node, cause)
		return nil
	})
}
