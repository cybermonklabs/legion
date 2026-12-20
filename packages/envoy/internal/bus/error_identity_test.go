package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// closedNotLost reports whether err is nats.ErrConnectionClosed and not ErrRequestLostWithConnection.
func closedNotLost(err error) bool {
	return errors.Is(err, nats.ErrConnectionClosed) && !errors.Is(err, ErrRequestLostWithConnection)
}

// A request a client's stop cut off, and one made on a client already stopped, answer
// nats.ErrConnectionClosed, which their callers read as lasting: cistore's write retry gives up on
// it at once (kvErrorLasts), and sendStored takes its closed branch. ErrRequestLostWithConnection is
// a running client's, whose caller waits for a reconnect, which a stopped client never makes; a
// running client's loss still answers it (TestARequestWhoseReplyTheDropLostFailsAtTheDrop).
//
// The control is the same row at 2b8a5d7cbb: every request answered ErrRequestLostWithConnection,
// so a CI record write on a stopped client spent its whole budget retrying.
func TestARequestOnAStoppedClientAnswersConnectionClosed(t *testing.T) {
	t.Parallel()
	client, hold := heldClient(t)
	kv := lostReplyBucket(t, client)
	held := hold.Hold("$JS.API.DIRECT.GET.KV_envoy_lost_reply")
	answered := make(chan error, 1)
	go func() {
		_, _, err := BoundedOn(t.Context(), kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
		answered <- err
	}()
	testwait.Receive(t, "the hold to withhold a reply", held.Withheld())
	client.Close()
	if err := testwait.Receive(t, "an answer of the read the client's stop cut off", answered); !closedNotLost(err) {
		t.Fatalf("the read the client's stop cut off answered %v, want nats.ErrConnectionClosed and not ErrRequestLostWithConnection", err)
	}
	if _, _, err := BoundedOn(t.Context(), kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") }); !closedNotLost(err) {
		t.Fatalf("a KV read on the stopped client answered %v, want nats.ErrConnectionClosed and not ErrRequestLostWithConnection", err)
	}
	if _, err := client.JS().StreamInfo(Stream); !closedNotLost(err) {
		t.Fatalf("a JetStream call on the stopped client answered %v, want nats.ErrConnectionClosed and not ErrRequestLostWithConnection", err)
	}
}

// A stored write whose acknowledgement the connection's drop lost, the write itself stored, is sent
// again on the new connection only when a second send answers its caller what the first would have
// and the stream stores it once (sendStored): a write under a Nats-Msg-Id and no precondition. The
// stream's duplicate window keeps the one copy the first send stored, whether the caller reads the
// duplicate verdict (PublishStoredAck, PublishAckWithin, PublishAckOn,
// PublishReportingDuplicateWithin, PublishRetained) or not (PublishStoredAs, a raw write under one
// and no precondition, as the session resume record is written, and PublishWithin of an envelope
// under a key its caller chose, whose id is its event id: envelopeMsgID). An acknowledgement the
// caller reads is then a duplicate marked Resent, which tells it the copy may be its own first
// send's. A cursor write under an expected last sequence (PublishCursorAt) answers
// ErrRequestLostWithConnection and is not sent again, since a second send of one that landed would
// be refused for the cursor it moved itself; its caller reads the cursor back
// (roleKeepLaneCursor.confirm). A write with no message id - a raw write with none and no
// precondition, a PublishStoredAs given none, and an envelope with no event id under a key its
// caller chose - answers ErrRequestLostWithConnection and is not sent again, since a second send
// would be a second copy. Each publish's bound (publishBound) runs on the client's acknowledgement
// clock, which the row holds until its give-up (WithPublishAcknowledgementClock), so a late answer
// ends no write before the row's own context does. The hold drops the connection and lets it
// reconnect (testnats.ReplyHold.Drop), so a write sent again would be: a cut would hold it until
// that context ended.
//
// The controls: the same rows at 7a49d38c1c, which sent every such write again: the cursor write
// answered ErrCursorMoved, the stream refusing the second send because the first had landed; the
// no-id rows with sendStored sending a write with no id again, each of which stores a second copy;
// sendStored sending a publish whose caller reads the verdict once, so each of those rows answers
// ErrRequestLostWithConnection; and the event-id row with envelopeMsgID giving it none, and the raw
// row under a message id with publishStoredRaw passing sendStored none, each of which sendStored
// then sends once, so it answers ErrRequestLostWithConnection and the stream holds the one copy its
// first send stored; and PublishReportingDuplicateWithin answering no duplicate whatever the stream
// says, which fails its row with the copy stored.
func TestAStoredWriteWhoseAckTheDropLostIsSentAgainOnlyWhenASecondSendAnswersAlike(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		// send makes the write and returns the stream's acknowledgement where its caller reads
		// it, and the zero StoredAck where it does not.
		send func(context.Context, *Client, string) (StoredAck, error)
		// lost says the write is sent once and answers ErrRequestLostWithConnection; otherwise it
		// is sent again and acknowledged.
		lost bool
		// verdict says the caller reads the acknowledgement, which then answers the second send:
		// a duplicate of the copy the first send stored, marked Resent.
		verdict bool
		stored  uint64
	}{
		{"a publish under a message id whose caller reads the verdict", contracts.AgentSubject(contracts.NoProject, "ses_lost_stored"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			item := contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "lost-stored"}
			return c.PublishStoredAck(ctx, subject, item, "lost-stored")
		}, false, true, 1},
		{"PublishAckWithin reads the duplicate verdict", contracts.AgentSubject(contracts.NoProject, "ses_lost_ack_within"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			return c.PublishAckWithin(ctx, contracts.Envelope{EventID: "lost-ack-within", Topic: subject, Source: "agent"})
		}, false, true, 1},
		{"PublishAckOn reads the duplicate verdict", contracts.AgentSubject(contracts.NoProject, "ses_lost_ack_on"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			return c.PublishAckOn(ctx, contracts.Envelope{EventID: "lost-ack-on", Topic: subject, Source: "agent"}, true)
		}, false, true, 1},
		{"PublishReportingDuplicateWithin reads the duplicate verdict", contracts.AgentSubject(contracts.NoProject, "ses_lost_reporting"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			// It answers the verdict alone, with no Resent beside it, so the row reads it here.
			duplicate, err := c.PublishReportingDuplicateWithin(ctx, contracts.Envelope{EventID: "lost-reporting", Topic: subject, Source: "agent"})
			if err == nil && !duplicate {
				return StoredAck{}, errors.New("the write sent again after the drop reported no duplicate, though the stream holds the copy its first send stored")
			}
			return StoredAck{}, err
		}, false, false, 1},
		{"PublishRetained reads the duplicate verdict", contracts.AgentSubject(contracts.NoProject, "ses_lost_retained"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			return c.PublishRetained(ctx, subject, []byte(`{"copy":1}`), "lost-retained")
		}, false, true, 1},
		{"a publish under a message id whose caller reads no verdict", contracts.AgentSubject(contracts.NoProject, "ses_lost_stored_as"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			item := contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "lost-stored-as"}
			return StoredAck{}, c.PublishStoredAs(ctx, subject, item, "lost-stored-as")
		}, false, false, 1},
		{"a cursor write under an expected last sequence", KeptRoleCursorSubject("lost-cursor"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			_, err := c.PublishCursorAt(ctx, subject, []byte(`{"kept":7}`), 0)
			if errors.Is(err, ErrCursorMoved) {
				return StoredAck{}, fmt.Errorf("the cursor write was refused as the cursor having moved, though the first send landed: %w", err)
			}
			return StoredAck{}, err
		}, true, false, 1},
		{"a raw write under a message id and no precondition", SessionResumeSubject("ses_lost_raw_id"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			_, err := c.publishStoredRaw(ctx, subject, []byte(`{"floor":3}`), "lost-raw-id", nil)
			return StoredAck{}, err
		}, false, false, 1},
		{"a raw write with no message id and no precondition", SessionResumeSubject("ses_lost_raw"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			_, err := c.publishStoredRaw(ctx, subject, []byte(`{"floor":3}`), "", nil)
			return StoredAck{}, err
		}, true, false, 1},
		{"a publish given no message id whose caller reads no verdict", contracts.AgentSubject(contracts.NoProject, "ses_lost_no_id"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			item := contracts.Envelope{EventID: "lost-no-id", Topic: subject, Source: "test", DedupeKey: "lost-no-id"}
			return StoredAck{}, c.PublishStoredAs(ctx, subject, item, "")
		}, true, false, 1},
		{"an envelope with no event id under a key its caller chose", contracts.AgentSubject(contracts.NoProject, "ses_lost_no_event"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			return StoredAck{}, c.PublishWithin(ctx, contracts.Envelope{Topic: subject, Source: "agent", DedupeKey: "caller.no-event"})
		}, true, false, 1},
		{"an envelope under a key its caller chose, its id its event id", contracts.AgentSubject(contracts.NoProject, "ses_lost_event_id"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			return StoredAck{}, c.PublishWithin(ctx, contracts.Envelope{EventID: "lost-event-id", Topic: subject, Source: "agent", DedupeKey: "caller.event-id"})
		}, false, false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, hold := heldClient(t, WithPublishAcknowledgementClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))))
			held := hold.Hold(row.subject)
			type answer struct {
				ack StoredAck
				err error
			}
			answered := make(chan answer, 1)
			// The write's own context is made here, on the test's goroutine: ownWait fails the
			// test when the binary's deadline leaves it no span.
			ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
			defer cancel()
			go func() {
				ack, err := row.send(ctx, client, row.subject)
				answered <- answer{ack, err}
			}()
			testwait.Receive(t, "the hold to withhold an acknowledgement", held.Withheld())
			dropped := time.Now()
			hold.Drop()
			got := testwait.Receive(t, "an answer of the write whose acknowledgement the drop lost", answered)
			switch {
			case row.lost && !errors.Is(got.err, ErrRequestLostWithConnection):
				t.Fatalf("the write answered %v %s after the drop, want ErrRequestLostWithConnection: it is sent once, so a nil answer is a second send", got.err, time.Since(dropped))
			case !row.lost && got.err != nil:
				t.Fatalf("the write answered %v %s after the drop, want it sent again and acknowledged", got.err, time.Since(dropped))
			case row.verdict && (!got.ack.Resent || !got.ack.Duplicate):
				t.Fatalf("the write sent again after the drop answered %+v, want a duplicate of the first send's copy marked Resent", got.ack)
			}
			t.Logf("the write answered %s after the drop: %+v, %v", time.Since(dropped), got.ack, got.err)
			if got := storedOn(t, row.subject); got != row.stored {
				t.Fatalf("the stream holds %d messages on %s, want %d", got, row.subject, row.stored)
			}
		})
	}
}

// storedOn is how many messages the stream holds on subject, read on a connection of its own.
func storedOn(t *testing.T, subject string) uint64 {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the server: %v", err)
	}
	info, err := js.StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream's messages on %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}
