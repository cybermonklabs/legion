// The stored writes under the publication id the caller gives: Store, of an envelope on
// ENVOY_NOTIFICATIONS, and StoreMessage, of one message to a stream the caller names. The catch-up
// service stores its queued requests on ENVOY_CATCHUP_REQUESTS with StoreMessage. Each id is the
// message's Nats-Msg-Id, so the stream keeps one copy of a logical publication however often its
// writer sends it within the stream's duplicate window.

package bus

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
)

// PublicationID is the id of one logical publication: the Nats-Msg-Id of each message a stored
// write sends for it. The bus mints none. A publication keeps one id across its retries (an
// envelope's EventID, an outbox row's id, a record's stored nonce); a write that must be a new
// message on each attempt takes a fresh id of 128 random bits for each attempt, drawn by its
// caller.
type PublicationID string

// ErrNoPublicationID is the ErrRefused of a stored write that names no publication id: it stores
// nothing and is refused before anything is sent, since a write with no id would be stored again
// at each retry.
var ErrNoPublicationID error = refusal("a stored write with no publication id")

// Store stores item, an envelope, on ENVOY_NOTIFICATIONS on subject under the publication id id,
// and answers the stream's acknowledgement: it is PublishStoredAck with the id the caller gives, so
// it has that publish's refusals (PublishStoredAs's), and a message the stream already holds under
// id comes back Duplicate, with that copy's sequence. An empty id stores nothing and is refused
// before anything is sent (ErrNoPublicationID). A subject this build stores that the deployed
// stream does not capture is ErrSubjectNotDeployed, and a client made WithoutStreamSubjects, which
// holds no deployed subjects to judge the subject by, refuses every Store with ErrNoStreamSubjects,
// an ErrRefused, each before anything is sent. A refusal of the stream that none of those values
// names (a refusal other than ErrStreamFull and ErrDuplicateInProcess, such as an envelope past
// the stream's max_msg_size) is ErrStreamRefused beside the server's answer: nothing was stored
// (storeRefusal). A send nothing answered is ErrUnacknowledged; the caller sends the envelope again
// under the same id.
func (c *Client) Store(ctx context.Context, subject string, id PublicationID, item contracts.Envelope) (StoredAck, error) {
	if id == "" {
		return StoredAck{}, fmt.Errorf("bus: store on %s: %w", subject, ErrNoPublicationID)
	}
	ack, err := c.PublishStoredAck(ctx, subject, item, string(id))
	if err != nil {
		return StoredAck{}, storeRefusal(err)
	}
	return ack, nil
}

// storeRefusal is err, the error of Store's stored publish, wrapped in ErrStreamRefused where it is
// the stream's answer refusing the write (a *nats.APIError) that no other error value names: not
// ErrStreamFull or ErrDuplicateInProcess, which the stored publish has named already
// (storedRefusal), and not the answer to a resend after a send nothing answered
// (ErrUnacknowledged), which the first send may have stored. Any other error is returned as it is.
func storeRefusal(err error) error {
	var answer *nats.APIError
	if !errors.As(err, &answer) || errors.Is(err, ErrStreamFull) || errors.Is(err, ErrDuplicateInProcess) || errors.Is(err, ErrUnacknowledged) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrStreamRefused, err)
}

// StoreMessage stores msg in stream under the publication id id, with Nats-Expected-Stream naming
// stream, so a subject another stream captures is refused rather than stored there, and answers the
// stream's acknowledgement. A message the stream already holds under id is no error: it comes back
// Duplicate, with the sequence of the copy the stream holds.
//
// It sends once for each call and never sends again by itself. A send that went out under a live
// ctx and drew no answer, ctx's end before the answer among them, is ErrUnacknowledged: the stream
// may hold the message, and the caller sends it again under the same id, which the stream drops as
// a duplicate where the first landed. Nothing is sent, and nothing stored, for an empty id
// (ErrNoPublicationID), a header of msg that carries Nats-Msg-Id beside id
// (ErrPublishCarriesMsgID), a subject NATS does not accept (ErrInvalidSubject, ErrTooLarge), a
// message past the server's max payload (ErrTooLarge) or a send nats.go refused while it
// reconnects the connection (ErrReconnecting). A publish the server refused under the connection's
// own publish permissions is ErrPublishDenied, answered as soon as the client records the refusal
// (refusedBy). The stream's refusal is ErrDuplicateInProcess while a clustered stream still stores
// an earlier write under id, ErrStreamFull for ENVOY_NOTIFICATIONS at its byte limit, ErrSubjectHeld
// beside ErrStreamRefused for a subject that holds its messages on a stream that discards a new one
// per subject, and ErrStreamRefused for any other (refusedWrite): nothing was stored. A subject no
// stream captures is ErrNoStreamResponder beside nats.ErrNoResponders, never ErrUnacknowledged:
// nothing was stored.
// Every other header of msg goes out as given, and msg is left as it came.
//
// ctx bounds the publish and its acknowledgement; one carrying no deadline is bounded by the
// client's request wait (jetStreamWait). Each error names the subject, the stream and the id.
func (c *Client) StoreMessage(ctx context.Context, stream string, msg SubjectWrite, id PublicationID) (StoredAck, error) {
	named := func(err error) error {
		return fmt.Errorf("bus: store on %s of stream %s under the publication id %q: %w", msg.Subject, stream, id, err)
	}
	if id == "" {
		return StoredAck{}, named(ErrNoPublicationID)
	}
	if _, ok := msg.Header[jetstream.MsgIDHeader]; ok {
		return StoredAck{}, named(ErrPublishCarriesMsgID)
	}
	if err := checkSubject(msg.Subject); err != nil {
		return StoredAck{}, named(err)
	}
	header := nats.Header(maps.Clone(msg.Header))
	if header == nil {
		header = make(nats.Header, 2)
	}
	header.Set(jetstream.MsgIDHeader, string(id))
	header.Set(jetstream.ExpectedStreamHeader, stream)
	out := &nats.Msg{Subject: msg.Subject, Header: header, Data: msg.Data}
	if err := c.checkSend(out); err != nil {
		return StoredAck{}, named(err)
	}
	conn, err := c.liveConnection()
	if err != nil {
		return StoredAck{}, named(err)
	}
	ctx, cancel := c.requestBound(ctx)
	defer cancel()
	if err := c.storeGate.open(ctx); err != nil {
		return StoredAck{}, named(err)
	}
	// nats.go's request waits for the connection's lock with nothing of ctx's to end the wait, so a
	// send handed to it during a held reconnect handshake would outlive ctx and go out once the lock
	// is let go. A read under that lock within ctx answers ctx's end first, and nothing is sent.
	if _, free := readWithin(ctx, conn.Status); !free {
		return StoredAck{}, named(ctx.Err())
	}
	if err := c.connectionReady(ctx, conn); err != nil {
		return StoredAck{}, named(err)
	}
	live := ctx.Err() == nil
	reply, err := refusedBy(clientOwning(conn), []string{msg.Subject}, func() (*nats.Msg, error) {
		return conn.RequestMsgWithContext(ctx, out)
	})
	switch {
	case errors.Is(err, ErrPublishDenied):
		return StoredAck{}, named(err)
	case errors.Is(err, nats.ErrNoResponders):
		return StoredAck{}, named(fmt.Errorf("%w: %w", ErrNoStreamResponder, err))
	case err != nil:
		return StoredAck{}, named(unacknowledged(c.refused(err, out), live && sendUnanswered(err)))
	}
	ack, err := readStoredAnswer(reply.Data)
	if err != nil {
		return StoredAck{}, named(unacknowledged(err, true))
	}
	if ack.Error != nil {
		return StoredAck{}, named(refusedWrite(stream, ack.Error))
	}
	return StoredAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate}, nil
}
