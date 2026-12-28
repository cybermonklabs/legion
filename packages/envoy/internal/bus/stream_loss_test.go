package bus

import (
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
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

func TestStreamLossMemoryKeepsThePresentEndWhenACheckEndsAtALoss(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, consumers := streamOwner(t, uri), sessionListener(t, uri, nil)
	ctx := testwait.Context(t)
	store := func(body string) uint64 {
		t.Helper()
		return publishStored(t, owner, contracts.LegacyAgentSubject("ses_loss_present_end"), body)
	}
	read := func() {
		t.Helper()
		if _, err := consumers.streamState(ctx); err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		consumers.awaitLossCheck(ctx, 0, lossCheckWait)
	}
	store("survives both losses")
	lose := loseBackTo(t, uri)
	read()
	pulled, err := owner.storedAt(ctx, store("pulled, then lost"))
	if err != nil {
		t.Fatalf("read the message to remember as pulled: %v", err)
	}
	consumers.rememberPulled(pulled.seq, pulled.time)
	lose()
	store("the end when the first loss is found, then lost")
	read()
	lose()
	store("stored after the second loss")
	read()
	if losses := consumers.carriedLosses(); len(losses) != 2 {
		t.Fatalf("the listener knows the losses %v, want both: the second took only the message that was the end when the first was found", losses)
	}
}
