package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
)

// ErrRefused is returned for an envelope that is refused the same way however often it is
// published, or a KV key or value refused however often a call names it, so a caller answers it as
// a refusal rather than a failure to retry. It is ErrTooLarge, ErrInvalidSubject, ErrInvalidKey,
// ErrNoForwardMsgID, ErrNoPublicationID, ErrNoStreamSubjects, or internal/kvchunk's ReservedKey, a
// KV key under the chunk keys' prefix that a store laying its records out in chunks takes for no
// record.
var ErrRefused = errors.New("refused")

// refusal is a kind of ErrRefused. Its text names only the kind, since every line and answer that
// reports a refusal already says it is one (`github publish refused: too large to publish whole`).
type refusal string

func (r refusal) Error() string { return string(r) }

func (r refusal) Is(target error) bool { return target == ErrRefused }

// ErrTooLarge is the ErrRefused of an envelope too large to publish whole: a message past the NATS
// server's max payload, which nats.go refuses before sending it, a subject past maxSubjectBytes, a
// KV key whose subject would be, a KV value past the server's max payload or its bucket's largest
// value (KeyValue.tooLarge), or a CI record or settlement past the bound its store keeps below
// those. Its error names the size and the bound.
var ErrTooLarge error = refusal("too large to publish whole")

// ErrInvalidSubject is the ErrRefused of a subject NATS does not accept: an empty one or one holding
// whitespace, which nats.go refuses, or one holding an empty token (`a..b`, or a leading or trailing
// dot), which no stream's subjects match, so a JetStream publish waits out its deadline for an
// answer that never comes and a core publish is dropped. Its error names the subject, or the KV key
// that would have made it.
var ErrInvalidSubject error = refusal("not a subject NATS accepts")

// ErrInvalidKey is the ErrRefused of a KV key outside nats.go's key alphabet (`ses:bad`), which
// nats.go refuses on every read, write, delete and watch before sending anything, wherever the key
// came from: no build writes one, but a direct bucket write can store one, and a stored claim can
// name one as its holder. Its error names the key, and still matches nats.ErrInvalidKey.
var ErrInvalidKey error = refusal("not a key nats.go accepts")

// ErrStreamFull is wrapped by the error of a JetStream publish the stream did not store because it
// holds its byte limit (WithStreamMaxBytes): a full stream refuses new messages rather than drop
// stored ones (streamCfg). It is not an ErrRefused: the same publish is taken once age has made
// room or an operator raised the limit, so a caller retries it as any other failure, and the
// webhook listener answers it 503, which GitHub redelivers. The error still matches nats-server's
// *nats.APIError.
var ErrStreamFull = errors.New("stream " + Stream + " is full")

// jsStreamStoreFailed is nats-server's code for a message the stream did not store
// (JSStreamStoreFailedF), and maxBytesExceeded its description when the store refused the message
// because a DiscardNew stream holds its byte limit (nats-server's ErrMaxBytes). nats.go names
// neither.
const (
	jsStreamStoreFailed = 10077
	maxBytesExceeded    = "maximum bytes exceeded"
)

// streamFull names the server's answer to a JetStream publish that a full stream refused as the
// ErrStreamFull it is, and returns any other error as it is.
func streamFull(err error) error {
	var apiErr *nats.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode == jsStreamStoreFailed && apiErr.Description == maxBytesExceeded {
		return fmt.Errorf("%w: %w", ErrStreamFull, err)
	}
	return err
}

// ErrDuplicateInProcess is wrapped by the error of a JetStream publish under a message id that a
// clustered stream refused because an earlier publish under the same id is still in process: the
// stream holds that id's dedupe entry with no sequence yet, so it neither stores this copy nor
// names the one it will hold (nats-server's JSStreamDuplicateMessageConflict). It is not an
// ErrRefused: the same publish sent again once the earlier one is stored is answered as a
// duplicate with that copy's sequence, which is what a caller that reads the acknowledgement
// retries for (PublishStoredAck, PublishAckWithin, PublishRetained; cmd/listener's
// publishPastInProcess, which the listener's message routes, role forwards, hand-offs to a
// stopped Legion agent's daemon, keep and takeover copy take, and whose doc names the publishes
// that do not, the webhook routes' among them). The error still matches nats-server's
// *nats.APIError.
var ErrDuplicateInProcess = errors.New("a publish under the same message id is still in process")

// jsStreamDuplicateMessageConflict is nats-server's code for a publish whose message id is a
// duplicate of one still in process (JSStreamDuplicateMessageConflict). nats.go v1.55.0 names no
// constant for it.
const jsStreamDuplicateMessageConflict = 10158

// duplicateInProcess names the server's answer to a JetStream publish whose message id is still
// in process under an earlier publish as the ErrDuplicateInProcess it is, and returns any other
// error as it is.
func duplicateInProcess(err error) error {
	var apiErr *nats.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode == jsStreamDuplicateMessageConflict {
		return fmt.Errorf("%w: %w", ErrDuplicateInProcess, err)
	}
	return err
}

// storedRefusal names the server's answer to a publish of the stored path as the ErrStreamFull or
// the ErrDuplicateInProcess it is, and returns any other error as it is. It is the mapping
// sendStored makes after c.refused, in a function of its own so that its test
// (duplicate_in_process_test.go) reads the mapping sendStored makes and not a copy of it.
func storedRefusal(err error) error {
	return duplicateInProcess(streamFull(err))
}

// maxSubjectBytes bounds a subject the bus publishes on, or a KV call builds from a key. The server
// closes a connection whose protocol line runs past its max control line (4 KiB by default) and
// nats.go does not check it, so a longer subject would close the connection every subscription and
// watcher of the client runs on, a core publish reporting success first. Besides the subject, the
// longest line nats.go sends here, `HPUB <subject> <reply> <header size> <total size>`, holds a
// 38-byte reply inbox (`_INBOX.<nuid>.<token>`), two sizes of at most seven digits (the 1 MiB max
// payload), its verb, spaces and line ending: 62 bytes, which 64 covers.
const maxSubjectBytes = 4<<10 - 64

// checkSubject refuses, before anything is sent, a subject the server would close the connection
// over (ErrTooLarge) and one NATS does not accept (ErrInvalidSubject).
func checkSubject(subject string) error {
	if len(subject) > maxSubjectBytes {
		return fmt.Errorf("%w: a subject of %d bytes, past %d", ErrTooLarge, len(subject), maxSubjectBytes)
	}
	if !validSubject(subject) {
		return fmt.Errorf("%w: %q", ErrInvalidSubject, subject)
	}
	return nil
}

// validSubject reports whether NATS accepts subject: it is not empty, holds no whitespace, and has
// no empty token.
func validSubject(subject string) bool {
	return subject != "" && subject[0] != '.' && subject[len(subject)-1] != '.' &&
		!strings.Contains(subject, "..") && !strings.ContainsAny(subject, " \t\r\n")
}

// refused names nats.go's refusal of a message past the server's max payload as the ErrTooLarge it
// is, and its refusal of a send while it reconnects the connection as the ErrReconnecting it is
// (Reconnecting): a send can still meet that refusal after its wait for the connection, when the
// connection drops again before the send. checkSubject has already refused every subject nats.go
// would. sent is the message the send handed nats.go, holding every header nats.go wrote into it
// from the send's options, and the ErrTooLarge names its size against that limit (envelopeSize).
// sent is read for that refusal alone, which comes back only once nats.go has returned from the
// send and writes into sent no more.
func (c *Client) refused(err error, sent *nats.Msg) error {
	if errors.Is(err, nats.ErrMaxPayload) {
		size := envelopeSize(sent)
		maxPayload := c.maxPayload.Load()
		if maxPayload == 0 {
			return fmt.Errorf("%w: an envelope of %d bytes exceeds the server's max payload", ErrTooLarge, size)
		}
		return envelopeTooLarge(size, maxPayload)
	}
	return Reconnecting(err)
}

func envelopeTooLarge(size int, maxPayload int64) error {
	return fmt.Errorf("%w: an envelope of %d bytes against the server's max payload of %d bytes",
		ErrTooLarge, size, maxPayload)
}

// advertisedMaxPayload reads the max payload conn's server advertised, through readWithin under
// ctx, and reports whether that read answered with a limit above 0. It reports false for a nil
// conn, a read that did not answer and a limit of 0 or less. It is the one read of the live limit,
// and only its answer may refuse a message (checkEnvelopePayload, TooLargeToPublish): the cached
// limit (Client.maxPayload) can lag a reconnect or an INFO update.
func advertisedMaxPayload(ctx context.Context, conn *nats.Conn) (int64, bool) {
	if conn == nil {
		return 0, false
	}
	maxPayload, answered := readWithin(ctx, conn.MaxPayload)
	return maxPayload, answered && maxPayload > 0
}

// checkEnvelopePayload refuses an envelope the connected transport cannot take before cancellation
// can hide that verdict in the send. The diagnostic cache can lag a reconnect or an INFO update,
// so only an answered read of the connection's advertised limit can refuse anything
// (advertisedMaxPayload). readWithin bounds that read even when nats.go holds its lock, and lets
// a free lock answer an ended ctx. A missing connection, unanswered read or unknown limit leaves
// the send's errors intact.
func checkEnvelopePayload(ctx context.Context, conn *nats.Conn, msg *nats.Msg) error {
	maxPayload, known := advertisedMaxPayload(ctx, conn)
	if !known {
		return nil
	}
	size := envelopeSize(msg)
	if int64(size) > maxPayload {
		return envelopeTooLarge(size, maxPayload)
	}
	return nil
}

// envelopeSize is the size of msg that a send weighs against the server's max payload: the size
// checkEnvelopePayload refuses by, and the size refused names for the message a send handed
// nats.go, with the headers nats.go wrote into it, so an overflow the headers cause is named with
// them.
func envelopeSize(msg *nats.Msg) int {
	// NATS counts the encoded headers and data, but neither address, against MaxPayload.
	return msg.Size() - len(msg.Subject) - len(msg.Reply)
}

// TooLargeToPublish returns ErrTooLarge when the message a publish of item on its own topic sends
// is past both the cached limit and the server's max payload, and nil when it fits either or the
// server's limit cannot be read. That message is the envelope as the publish encodes it, with the
// Nats-Msg-Id header a stored publish carries where the envelope earns one (publishJetStream),
// measured as envelopeSize measures a send, so the refusal names the size the send's own check
// names. It sends nothing.
//
// The last limit the client observed (maxPayload) is a prefilter read with no lock: while no limit
// is known, or when the message fits that limit, the check reads nothing more and returns nil.
// That cache can lag a reconnect or an INFO update, so a message past it is refused only when an
// answered read of the advertised limit of the connection the client is connected over
// (ConnectedConn, advertisedMaxPayload) finds it past that limit, which the refusal names. The read
// takes nats.go's connection lock, bounded under ctx by readWithin: once ctx has ended, readWithin
// still waits up to its floor, ConnLockWait, so a free lock answers an expired deadline, and a
// reconnect or a write that holds the lock past that leaves the read unanswered. A stale cache, an
// unanswered read or a client with no connected connection refuses nothing; the check before each
// send (checkEnvelopePayload) still refuses whatever this lets through.
//
// The envelope is counted rather than kept. A caller may add fields before it publishes (the
// listener's sender stamp), and a keep adds headers of its own (Keep), so nil does not promise the
// publish fits.
func (c *Client) TooLargeToPublish(ctx context.Context, item contracts.Envelope) error {
	cached := c.maxPayload.Load()
	if cached <= 0 {
		return nil
	}
	var encoded byteCount
	if err := json.NewEncoder(&encoded).Encode(item); err != nil {
		// The publish's own encoding names the failure of an envelope that does not encode.
		return nil
	}
	// Encode appends a newline, which json.Marshal, and so the publish, leaves out.
	size := int(encoded) - 1
	if contracts.DedupeKeyNamesTheUpstreamEvent(item) && !c.UsesCoreTransport(item.Topic) {
		size += envelopeSize(&nats.Msg{Header: nats.Header{nats.MsgIdHdr: []string{ForwardMsgID(item.DedupeKey, item.Topic)}}})
	}
	if int64(size) <= cached {
		return nil
	}
	maxPayload, known := advertisedMaxPayload(ctx, c.ConnectedConn())
	if !known || int64(size) <= maxPayload {
		return nil
	}
	return envelopeTooLarge(size, maxPayload)
}

// byteCount is an io.Writer that counts the bytes written to it and keeps none of them.
type byteCount int64

func (n *byteCount) Write(p []byte) (int, error) {
	*n += byteCount(len(p))
	return len(p), nil
}

// publishBound bounds each publish that goes through publishStoredEnvelope, publishStoredRaw or
// PublishCoreContext: its wait for a reconnect and its flush or JetStream acknowledgement
// together. Each of the three takes the earlier of its ctx's own deadline and publishBound, since
// WithTimeout keeps the parent's deadline when that is the earlier one, so publishBound is what
// bounds Publish and PublishReportingDuplicate, which pass no deadline of their own, and the most
// a Within form below waits, on its JetStream path and its core NATS path alike. A publish
// window's sends take publishAcknowledgementTimeout instead. It is also the HTTP client's
// per-attempt deadline (packages/envoy-client/src/transport.ts), which a publish that spends the
// whole bound can never be answered inside, and that is what the Within forms below exist for: a
// caller whose ctx ends sooner. The bound runs on the client's clock (WithClock) where Publish and
// PublishReportingDuplicate arm it and where PublishCoreContext does, and on the acknowledgement
// clock (WithPublishAcknowledgementClock) where a stored publish does (publishStoredEnvelope,
// publishStoredRaw).
const publishBound = 5 * time.Second
