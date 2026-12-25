package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const copyStoreCap = 4 << 10

func copyStoreClient(t *testing.T) *Client {
	t.Helper()
	client, err := Connect([]string{testnats.URL(t)}, WithName(t.Name()), WithMaxPayloadCap(copyStoreCap))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func copyOfSize(t *testing.T, size int, msgID string, keep Keep) contracts.Envelope {
	t.Helper()
	item := sizeEnvelope(contracts.RoleTopicPrefix+"copy-store", "")
	headers := MessageBytes(&nats.Msg{Header: forwardHeader(msgID, keep)})
	item.Payload = "p"
	fixed := len(mustEncode(t, item)) - 1
	item.Payload = strings.Repeat("p", size-headers-fixed)
	if got := len(mustEncode(t, item)) + headers; got != size {
		t.Fatalf("UNKNOWN: the copy takes %d bytes, want %d", got, size)
	}
	return item
}

type copyPublishes struct {
	calls  int
	refuse error
}

func (p *copyPublishes) publish(_ context.Context, _ string, _ contracts.Envelope, _ string, _ Keep) (StoredAck, error) {
	p.calls++
	return StoredAck{Sequence: 1}, p.refuse
}

func (p *copyPublishes) start(_ context.Context, _ string, _ contracts.Envelope, _ string, _ time.Duration, _ Keep) (func() (StoredAck, error), error) {
	p.calls++
	return func() (StoredAck, error) { return StoredAck{Sequence: 1}, p.refuse }, nil
}

func TestAStoredCopyIsMeasuredWithEveryHeaderItsStoreWrites(t *testing.T) {
	t.Parallel()
	client := copyStoreClient(t)
	const subject, msgID = "notifications.agent.ses_copy_store", "copy-store-id"
	keep := ForwardKeep(contracts.RoleTopicPrefix+"copy-store", Keep{For: time.Hour, Key: "copy-store-key"})
	originBytes := int64(MessageBytes(&nats.Msg{Header: forwardHeader(msgID, keep)}) - MessageBytes(&nats.Msg{Header: forwardHeader(msgID, ForwardKeep("", keep))}))
	for _, row := range []struct {
		name          string
		size          int
		refused       bool
		originRefused bool
	}{
		{"at the max with its origin header", copyStoreCap, false, false},
		{"one byte past the max only for its origin header", copyStoreCap + 1, true, true},
		{"as far past the max as its origin header takes", copyStoreCap + int(originBytes), true, true},
		{"one byte past the max without its origin header", copyStoreCap + int(originBytes) + 1, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := copyOfSize(t, row.size, msgID, keep)
			for _, form := range []string{"kept", "forwarded"} {
				publishes := &copyPublishes{}
				var err error
				if form == "kept" {
					_, err = client.StoreCopy(context.Background(), subject, item, msgID, keep, publishes.publish)
				} else {
					var wait func() (StoredAck, error)
					if wait, err = client.StartCopy(context.Background(), subject, item, msgID, keep, time.Second, publishes.start); err == nil {
						_, err = wait()
					}
				}
				var refusal *CopyTooLargeError
				switch {
				case !row.refused:
					if err != nil || publishes.calls != 1 {
						t.Fatalf("%s: a copy of %d bytes answered %v after %d publishes, want it stored once", form, row.size, err, publishes.calls)
					}
				case !errors.As(err, &refusal) || !errors.Is(err, ErrTooLarge) || publishes.calls != 0:
					t.Fatalf("%s: a copy of %d bytes answered %v after %d publishes, want *CopyTooLargeError before any publish", form, row.size, err, publishes.calls)
				case refusal.Size != int64(row.size) || refusal.MaxPayload != copyStoreCap || refusal.WithoutOrigin != int64(row.size)-originBytes:
					t.Fatalf("%s: the refusal is %+v, want %d bytes, %d without the origin header, against %d", form, refusal, row.size, int64(row.size)-originBytes, copyStoreCap)
				case refusal.OriginTooLarge() != row.originRefused:
					t.Fatalf("%s: the refusal of %d bytes says only its origin header takes it past the max: %t, want %t", form, row.size, refusal.OriginTooLarge(), row.originRefused)
				case row.originRefused != strings.Contains(err.Error(), native.HeaderOriginSubject):
					t.Fatalf("%s: the refusal reads %q; naming the origin header is %t, want %t", form, err, !row.originRefused, row.originRefused)
				case !row.originRefused && !strings.Contains(err.Error(), fmt.Sprintf("a message of %d bytes, its headers included", int64(row.size)-originBytes)):
					t.Fatalf("%s: the refusal reads %q, want it to name the %d bytes the copy takes without its origin header, the bound it fails without it", form, err, int64(row.size)-originBytes)
				}
			}
		})
	}
}

func TestACopyAtTheMaxIsStoredWholeAtTheSizeItWasMeasuredAt(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithName(t.Name()), WithMaxPayloadCap(copyStoreCap))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	const subject, msgID = "notifications.agent.ses_copy_store_real", "copy-store-real-id"
	keep := ForwardKeep(contracts.RoleTopicPrefix+"copy-store", Keep{For: time.Hour, Key: "copy-store-key"})
	item := copyOfSize(t, copyStoreCap, msgID, keep)
	ack, err := client.StoreCopy(t.Context(), subject, item, msgID, keep, client.PublishStoredAckKeptFor)
	if err != nil || ack.Duplicate {
		t.Fatalf("the copy at the max answered %+v, %v; want it stored", ack, err)
	}
	stored, err := client.JS().GetMsg(Stream, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if got := MessageBytes(&nats.Msg{Header: stored.Header, Data: stored.Data}); got != copyStoreCap {
		t.Fatalf("the stream holds the copy in %d bytes with its headers %v, want the %d it was measured at", got, stored.Header, copyStoreCap)
	}
}

func TestAStoredCopyRefusedByItsPublishLimitIsTheCopysOwnRefusal(t *testing.T) {
	t.Parallel()
	client := copyStoreClient(t)
	const subject, msgID, tighter = "notifications.agent.ses_copy_store_hooked", "copy-store-hooked", copyStoreCap / 2
	keep := ForwardKeep(contracts.RoleTopicPrefix+"copy-store", Keep{})
	originBytes := MessageBytes(&nats.Msg{Header: forwardHeader(msgID, keep)}) - MessageBytes(&nats.Msg{Header: forwardHeader(msgID, Keep{})})
	for _, row := range []struct {
		name          string
		size          int
		originRefused bool
	}{
		{"in the band of the publish's limit", tighter + 1, true},
		{"past the publish's limit without the origin header", tighter + originBytes + 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := copyOfSize(t, row.size, msgID, keep)
			limited := &copyPublishes{refuse: &MessageTooLargeError{Size: int64(row.size), MaxPayload: tighter}}
			for _, form := range []string{"kept", "forwarded"} {
				var err error
				if form == "kept" {
					_, err = client.StoreCopy(context.Background(), subject, item, msgID, keep, limited.publish)
				} else {
					var wait func() (StoredAck, error)
					if wait, err = client.StartCopy(context.Background(), subject, item, msgID, keep, time.Second, limited.start); err == nil {
						_, err = wait()
					}
				}
				var refusal *CopyTooLargeError
				if !errors.As(err, &refusal) || refusal.MaxPayload != tighter || refusal.Size != int64(row.size) ||
					refusal.WithoutOrigin != int64(row.size-originBytes) || refusal.OriginTooLarge() != row.originRefused {
					t.Fatalf("%s: a copy of %d bytes its publish refused against %d answered %v (%+v), want *CopyTooLargeError of %d bytes, %d without the origin header, against %d",
						form, row.size, tighter, err, refusal, row.size, row.size-originBytes, tighter)
				}
			}
		})
	}
	other := errors.New("the stream did not answer")
	failing := &copyPublishes{refuse: other}
	if _, err := client.StoreCopy(context.Background(), subject, copyOfSize(t, copyStoreCap/2, msgID, keep), msgID, keep, failing.publish); !errors.Is(err, other) || errors.As(err, new(*CopyTooLargeError)) {
		t.Fatalf("a publish error that is no size refusal answered %v, want it unchanged", err)
	}
}
