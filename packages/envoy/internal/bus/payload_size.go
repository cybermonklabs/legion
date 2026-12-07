// What NATS takes whole: the one size rule every send of this client holds its message to, the
// headers it counts, and the refusal a message past the server's max payload earns. The rest of
// the package's refusals keep files of their own the same way (confirm.go, denials.go).

package bus

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

// checkSend is the size check every send of the client makes of msg before it waits on a
// reconnect, reads its context or deadline, or sends anything: the ErrTooLarge of a message whose
// data and headers (messageBytes) are past the max payload the client last read, and nil
// otherwise. nats.go refuses such a message before sending it (nats.ErrMaxPayload, which refused
// names), but a JetStream publish reads its context first (nats.go v1.55.0 requestWithContext), a
// core one is refused on an ended context first (publishConfirmed), and a wait for a reconnect
// comes before either, so a caller whose time had run out read the refusal as a bus that did not
// answer, though the bus was never asked. The sends that make it are every one a caller's payload
// reaches: the stored and core publishes of an envelope (envelopeToSend: PublishStoredAck,
// PublishAckOn, PublishCoreContext, StartRequestStoredTo, StartRequestStoredWithin), the raw
// stored writes (publishStoredRaw, PublishRetained), a window's sends (window.send,
// window.request) and SessionConsumers.Publish; PublishAckWithin asks TooLargeToPublish first
// where its transport's judgement reads. A publish window reads its deadline before this check
// (WindowUntil). It reads Client.maxPayload, whose comment says why that field and not
// nats.Conn.MaxPayload.
func (c *Client) checkSend(msg *nats.Msg) error {
	// Planted defect C-5701-headers: the size counts the data alone, not the headers.
	return payloadTooLarge(int64(len(msg.Data)), c.maxPayload.Load())
}

// TooLargeToPublish answers the ErrTooLarge a publish of item on its own topic (PublishAckWithin)
// would meet because the message - the envelope as that publish encodes it, and the Nats-Msg-Id
// header it carries where the envelope earns one (storedMsgID) and the publish takes JetStream -
// is past the max payload the client last read, and nil for a message within it or while the
// client knows none. The transport is the one PublishTakesJetStream answers without a read: a
// topic the subjects the client holds send over core NATS (UsesCoreTransport) carries no header,
// and if a read of the subjects sends it over JetStream after all, that publish's own check counts
// the header (PublishAckOn). It sends nothing and reads no state of nats.go's, as checkSend does
// not, so a caller asks it before any other bus work for the message. The envelope is counted as
// it is encoded rather than kept.
//
// A caller may add fields to the envelope before it publishes (cmd/listener's sender stamp), and a
// forward of it carries another dedupe key and header (StartRequestStoredTo), so nil does not
// promise every later send of the message fits: each send makes its own check (checkSend).
func (c *Client) TooLargeToPublish(item contracts.Envelope) error {
	maxPayload := c.maxPayload.Load()
	if maxPayload <= 0 {
		return nil
	}
	var encoded byteCount
	if err := json.NewEncoder(&encoded).Encode(item); err != nil {
		// An envelope that does not encode is refused by the publish's own encoding, which
		// names the failure.
		return nil
	}
	// Encode ends what it writes with a newline, which json.Marshal, and so the publish, leaves
	// out.
	size := int64(encoded) - 1
	// Planted defect C-5701-headers: the size counts the encoded envelope alone, not the
	// Nats-Msg-Id header its publish carries.
	return payloadTooLarge(size, maxPayload)
}

// refused names nats.go's refusal of msg for its size as the ErrTooLarge it is, in the words of
// every size refusal (pastMaxPayload), and its refusal of a send while it reconnects the
// connection as the ErrReconnecting it is (Reconnecting): a send can still meet that refusal after
// its wait for the connection, when the connection drops again before the send. It takes the
// message rather than a size so that no caller can measure it by another rule than checkSend's
// (messageBytes). A send meets the size refusal only when its own check let the message through
// because the client's max payload was not the one of the server the message went to: none yet,
// or a reconnect to a server that takes less, in the moment before that connection's connect
// event reads it (noteConnection). So the bound it names is Client.maxPayload as it reads now,
// loaded without a lock as the checks load it, which is the server's once that event has run, and
// it names none while that bound is one the message is within (pastMaxPayload). checkSubject has
// already refused every subject nats.go would.
func (c *Client) refused(err error, msg *nats.Msg) error {
	if errors.Is(err, nats.ErrMaxPayload) {
		// Planted defect C-5701-headers: the size counts the data alone, not the headers.
		return pastMaxPayload(int64(len(msg.Data)), c.maxPayload.Load())
	}
	return Reconnecting(err)
}

// payloadTooLarge is the ErrTooLarge of a message of size bytes, headers included, past
// maxPayload, and nil for one within it or for a maxPayload of 0, which a client whose first
// connection has not connected reads.
func payloadTooLarge(size, maxPayload int64) error {
	if maxPayload <= 0 || size <= maxPayload {
		return nil
	}
	return pastMaxPayload(size, maxPayload)
}

// pastMaxPayload is the ErrTooLarge of a message of size bytes past the server's max payload of
// maxPayload bytes, in the one wording every refusal of one uses (payloadTooLarge before a send,
// refused after nats.go's), so a caller reads one answer whichever made it. A maxPayload of 0, or
// one the message is within, is no bound nats.go refused the message by - the client had not read
// the bound of the server the message went to (refused) - and the words name none.
func pastMaxPayload(size, maxPayload int64) error {
	if maxPayload <= 0 || size <= maxPayload {
		return fmt.Errorf("%w: a message of %d bytes, its headers included, exceeds the server's max payload", ErrTooLarge, size)
	}
	return fmt.Errorf("%w: a message of %d bytes, its headers included, against the server's max payload of %d bytes", ErrTooLarge, size, maxPayload)
}

// messageBytes is what nats.go holds msg to against the server's max payload: its data and its
// headers as nats.go encodes them (nats.go v1.55.0 Conn.publish counts len(data)+len(hdr)), which
// nats.Msg.Size counts with the subject and the reply, which the max payload leaves out.
func messageBytes(msg *nats.Msg) int {
	return msg.Size() - len(msg.Subject) - len(msg.Reply)
}

// msgIDHeader is the header a stored publish under msgID carries: Nats-Msg-Id, or none for an
// empty msgID. The stored writes carry it on the message rather than as a publish option, so the
// size check counts the bytes nats.go counts.
func msgIDHeader(msgID string) nats.Header {
	if msgID == "" {
		return nil
	}
	return nats.Header{nats.MsgIdHdr: []string{msgID}}
}

// byteCount is an io.Writer that counts the bytes written to it and keeps none of them.
type byteCount int64

func (n *byteCount) Write(p []byte) (int, error) {
	*n += byteCount(len(p))
	return len(p), nil
}
