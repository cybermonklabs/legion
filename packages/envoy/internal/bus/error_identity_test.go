package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func closedNotLost(err error) bool {
	return errors.Is(err, nats.ErrConnectionClosed) && !errors.Is(err, ErrRequestLostWithConnection)
}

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

func TestAStoredWriteWhoseAckTheDropLostIsSentAgainOnlyWhenASecondSendAnswersAlike(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		send          func(context.Context, *Client, string) (StoredAck, error)
		lost          bool
		verdict       bool
		stored        uint64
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
			_, err := c.publishStoredRaw(ctx, subject, []byte(`{"floor":3}`), msgIDHeader("lost-raw-id"))
			return StoredAck{}, err
		}, false, false, 1},
		{"a raw write with no message id and no precondition", SessionResumeSubject("ses_lost_raw"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			_, err := c.publishStoredRaw(ctx, subject, []byte(`{"floor":3}`), nil)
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
		{"a delivery exception, its id its event id", ExceptionTopicPrefix + contracts.AgentSubject(contracts.NoProject, "ses_lost_exception"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			return StoredAck{}, c.PublishWithin(ctx, contracts.Envelope{EventID: "lost-exception", Topic: subject, Source: "envoy", DedupeKey: "envoy.exception.lost-exception"})
		}, false, false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldClient(t, WithReconnectWait(10*time.Millisecond))
			held := hold.Hold(row.subject)
			type answer struct {
				ack StoredAck
				err error
			}
			answered := make(chan answer, 1)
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
