package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func addCICopyStream(t *testing.T, client *Client) int64 {
	t.Helper()
	info, err := client.JS().AddStream(&nats.StreamConfig{
		Name: ciCopyStream, Subjects: []string{topology.CICopiesSubjects}, Storage: nats.MemoryStorage,
	}, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("make the CI copy stream: %v", err)
	}
	return StreamEpoch(info.Created)
}

func heldOnSubject(t *testing.T, stream, subject string) (held, last uint64) {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the server: %v", err)
	}
	info, err := js.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the messages of %s on %s: %v", stream, subject, err)
	}
	if info.State.Subjects[subject] == 0 {
		return 0, 0
	}
	msg, err := js.GetLastMsg(stream, subject)
	if err != nil {
		t.Fatalf("read the newest message of %s on %s: %v", stream, subject, err)
	}
	return info.State.Subjects[subject], msg.Sequence
}

// A CI copy is stored under its message id with no sequence check, so the resend of a stored copy
// whose acknowledgement the drop lost reaches the stream's message id check and is answered as the
// copy the first send stored. A publish with no message id, and a write whose sequence check is on
// its own subject (the test server, one server, checks that before the message id), stay sent once.
func TestACICopyWhoseAckTheDropLostIsSentAgainAndAnsweredAsTheCopyItStored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stream, subject string
		send                  func(ctx context.Context, c *Client, subject string, epoch int64) (StoredAck, error)
		resent                bool
	}{
		{"a CI copy", ciCopyStream, "envoy.ci.copies.acme.widgets.workflow_job.completed", func(ctx context.Context, c *Client, subject string, epoch int64) (StoredAck, error) {
			item := ciTestEnvelope
			item.Topic = subject
			var ack StoredAck
			seq, err := c.PublishCICopyWithin(ctx, item, "resent-copy", epoch, func(_ string, duplicate, resent bool, _ int) {
				ack.Duplicate, ack.Resent = duplicate, resent
			})
			ack.Sequence = seq
			return ack, err
		}, true},
		{"a CI publish with no message id", ciCopyStream, "envoy.ci.copies.acme.widgets.workflow_job.once", func(ctx context.Context, c *Client, subject string, _ int64) (StoredAck, error) {
			item := ciTestEnvelope
			item.Topic = subject
			seq, err := c.PublishStoredOnceWithin(ctx, item, ciCopyStream)
			return StoredAck{Sequence: seq}, err
		}, false},
		{"a write under a message id whose sequence check is on its own subject", Stream, SessionResumeSubject("ses_resend_own_check"), func(ctx context.Context, c *Client, subject string, _ int64) (StoredAck, error) {
			header := expectLastSubjectSequence(0)
			header.Set(nats.MsgIdHdr, "resend-own-check")
			return c.publishStoredRaw(ctx, subject, []byte(`{"floor":3}`), header)
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldClient(t, WithReconnectWait(10*time.Millisecond))
			epoch := addCICopyStream(t, client)
			held := hold.Hold(row.subject)
			type answer struct {
				ack StoredAck
				err error
			}
			answered := make(chan answer, 1)
			ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
			defer cancel()
			go func() {
				ack, err := row.send(ctx, client, row.subject, epoch)
				answered <- answer{ack, err}
			}()
			testwait.Receive(t, "the hold to withhold the write's acknowledgement", held.Withheld())
			hold.Drop()
			got := testwait.Receive(t, "an answer of the write whose acknowledgement the drop lost", answered)
			stored, last := heldOnSubject(t, row.stream, row.subject)
			switch {
			case !row.resent && !errors.Is(got.err, ErrRequestLostWithConnection):
				t.Fatalf("the write answered %+v, %v after the drop, want ErrRequestLostWithConnection: it is sent once", got.ack, got.err)
			case row.resent && got.err != nil:
				t.Fatalf("the copy answered %v after the drop, want it sent again and acknowledged", got.err)
			case row.resent && (!got.ack.Duplicate || !got.ack.Resent || got.ack.Sequence != last):
				t.Fatalf("the copy sent again after the drop answered %+v, want a duplicate marked Resent of sequence %d, the copy its first send stored", got.ack, last)
			}
			if stored != 1 {
				t.Fatalf("%s holds %d messages on %s, want 1", row.stream, stored, row.subject)
			}
		})
	}
}

func TestACICopyGivenNoEpochOfTheCopyStreamIsRefusedAndNothingIsSent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		publish func(ctx context.Context, c *Client) (uint64, error)
	}{
		{"a copy given epoch 0", func(ctx context.Context, c *Client) (uint64, error) {
			item := ciTestEnvelope
			item.Topic = "envoy.ci.copies.acme.widgets.workflow_job.no_epoch"
			return c.PublishCICopyWithin(ctx, item, "no-epoch", 0, nil)
		}},
		{"a copy published as a stored message of any other stream", func(ctx context.Context, c *Client) (uint64, error) {
			item := ciTestEnvelope
			item.Topic = "envoy.ci.copies.acme.widgets.workflow_job.no_receipt_epoch"
			return c.PublishStoredEachWithin(ctx, item, ciCopyStream, "no-receipt-epoch", nil)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, _ := countedClient(t)
			addCICopyStream(t, client)
			if sequence, err := row.publish(rowWait(t), client); !errors.Is(err, errCICopyWithoutEpoch) {
				t.Fatalf("the copy answered sequence %d, %v, want errCICopyWithoutEpoch", sequence, err)
			}
			info, err := client.JS().StreamInfo(ciCopyStream, testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("read the CI copy stream: %v", err)
			}
			if info.State.Msgs != 0 {
				t.Fatalf("the CI copy stream holds %d messages, want none", info.State.Msgs)
			}
		})
	}
}
