//go:build natslive

package bus

import (
	"errors"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

// StoreUnconditional stores each send as a new message with no Nats-Msg-Id and no expectation of a
// last sequence: two sends of the same record land at two sequences, the expectation headers the
// caller's message carries do not travel, and the caller's headers stay as they came. A header that
// carries a Nats-Msg-Id is refused before anything is sent.
func TestStoreUnconditionalStoresEachSendWithNoIDOrExpectation(t *testing.T) {
	t.Parallel()
	const stream = "STORE_UNCONDITIONAL"
	const subject = "control.catchup.visibility"
	client, _ := subjectStream(t, stream, "control.>")
	ctx := testwait.Context(t)
	msg := SubjectWrite{Subject: subject, Header: map[string][]string{jetstream.ExpectedLastSubjSeqHeader: {"41"}}, Data: []byte("record")}

	first, err := client.StoreUnconditional(ctx, stream, msg)
	if err != nil {
		t.Fatalf("the first StoreUnconditional, whose header names an expectation the subject does not meet: %v", err)
	}
	second, err := client.StoreUnconditional(ctx, stream, msg)
	if err != nil {
		t.Fatalf("the second StoreUnconditional: %v", err)
	}
	if first.Duplicate || second.Duplicate || second.Sequence != first.Sequence+1 {
		t.Fatalf("two sends answered %+v and %+v, want two new copies at consecutive sequences", first, second)
	}
	if !slices.Equal(msg.Header[jetstream.ExpectedLastSubjSeqHeader], []string{"41"}) || len(msg.Header) != 1 {
		t.Errorf("the caller's header after the write = %v, want it as it came", msg.Header)
	}
	for _, seq := range []uint64{first.Sequence, second.Sequence} {
		stored, err := client.MessageAt(ctx, stream, seq)
		if err != nil {
			t.Fatalf("read the copy at %d: %v", seq, err)
		}
		if string(stored.Data) != "record" || len(stored.Header[jetstream.MsgIDHeader]) != 0 || len(stored.Header[jetstream.ExpectedLastSubjSeqHeader]) != 0 {
			t.Errorf("the copy at %d = %+v, want the record with no Nats-Msg-Id and no expectation", seq, stored)
		}
	}

	sent := watchSubject(t, client.Connection(), subject)
	withID := SubjectWrite{Subject: subject, Header: map[string][]string{jetstream.MsgIDHeader: {"id"}}, Data: []byte("refused")}
	if _, err := client.StoreUnconditional(ctx, stream, withID); !errors.Is(err, ErrPublishCarriesMsgID) {
		t.Errorf("StoreUnconditional whose header carries a Nats-Msg-Id = %v, want ErrPublishCarriesMsgID", err)
	}
	if messages := heldBefore(t, client.Connection(), sent); len(messages) != 0 {
		t.Errorf("the refused write sent %d messages on %s, want none", len(messages), subject)
	}
}
