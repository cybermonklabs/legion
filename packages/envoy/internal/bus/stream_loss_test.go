package bus

import (
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStreamLossMemoryChecksAnOlderMessageAfterANewerPulledMessageIsIntact(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	r := startTwoSessions(t, uri, consumernames.ModeFixed)
	r.loseEveryMessage(t, srv)
	publishStored(t, r.owner, r.first.agent, "replaces the remembered end")
	intact := publishStored(t, r.owner, r.first.agent, "newer and intact")
	pull := pullSessionNamed(t, r.listener, r.first.id, r.first.consumer)
	if err := requireNext(t, pull, intact, "the intact message pulled after the loss").Ack(); err != nil {
		t.Fatalf("ack the intact message: %v", err)
	}
	pull.Stop()
	if _, err := r.listener.streamState(testwait.Context(t)); err != nil {
		t.Fatalf("read the stream after the newer message was pulled: %v", err)
	}
	r.delete(t, r.first)
	_, record := lastRecordAt(t, r.owner, r.first.id)
	if losses, ok := record["losses"].([]any); !ok || len(losses) != 1 {
		t.Fatalf("the record holds %v; want the loss of the older remembered message, despite the newer intact pulled message", record)
	}
}
