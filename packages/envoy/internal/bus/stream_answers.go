// The bus's names for a stream's error answers to the operations a service makes on any stream it
// names (subject_messages.go, store_message.go, stream_status.go, consume.go, reader.go): a message,
// a stream or a durable that is not there, and a refusal of a stored write that none of the other
// error values names. A service reads each with errors.Is and holds no type of nats.go's; the
// server's own answer stays wrapped beside the bus value, so its code and description stay in the
// error's text.

package bus

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go/jetstream"
)

// ErrNoMessage is wrapped by the error of a read the stream answered with no message:
// LastBySubject on a subject that holds none, NextBySubject past a filter's last message,
// MessageAt and StoredHeaderBlock at a sequence that holds none, and DirectLastBySubject,
// whichever copy of the stream answered it. It never proves the message absent: nats-server
// v2.15.4 gives the same answer for a load error and from a leader that lost its quorum
// (server/jetstream_api.go). A caller proves absence only by a bound it reads after the miss that
// a stale answer can only weaken, such as the stream's first sequence above the place searched.
var ErrNoMessage = errors.New("bus: the stream's leader holds no such message")

// ErrNoStream is wrapped by the error of an operation that names a stream the server does not
// hold.
var ErrNoStream = errors.New("bus: the stream does not exist")

// ErrNoStreamResponder is wrapped by StoreMessage and PublishIfLastSubjectSequence when the
// server answers that no stream captures the write's subject. Nothing was stored. The error also
// wraps nats.ErrNoResponders and is not ErrUnacknowledged or the room API's ErrNoResponders.
var ErrNoStreamResponder = errors.New("bus: no stream answers the write's subject")

// ErrNoConsumer is wrapped by the error of an operation that names a durable the stream does not
// hold.
var ErrNoConsumer = errors.New("bus: the durable does not exist")

// ErrStreamRefused is wrapped by the error of a stored write (Store, StoreMessage,
// PublishIfLastSubjectSequence) that the stream refused for a reason none of the other error
// values names but ErrSubjectHeld: a subject that already holds its one message on a stream that
// discards a new one (ErrSubjectHeld beside it), an expected stream that does not capture the
// subject, a Nats-TTL on a stream that allows none, a message past the stream's max_msg_size, and
// the rest. Nothing was stored, and the same write sent again as it is is refused again until the
// stream's state changes. The server's answer is wrapped beside it, so its text names the server's
// error code and description.
var ErrStreamRefused = errors.New("bus: the stream refused the write")

// streamAnswer is the server's error answer to a stream API request, named as the bus value it
// is: ErrNoMessage, ErrNoStream or ErrNoConsumer beside answer, or answer as it is.
func streamAnswer(answer *jetstream.APIError) error {
	switch answer.ErrorCode {
	case jetstream.JSErrCodeMessageNotFound:
		return fmt.Errorf("%w: %w", ErrNoMessage, answer)
	case jetstream.JSErrCodeStreamNotFound:
		return fmt.Errorf("%w: %w", ErrNoStream, answer)
	case jetstream.JSErrCodeConsumerNotFound:
		return fmt.Errorf("%w: %w", ErrNoConsumer, answer)
	}
	return answer
}

// jetStreamAnswer is err, an error of a call through nats.go's jetstream package, named as the
// ErrNoStream or ErrNoConsumer it is, and as ErrReconnecting where nats.go refused the send while
// it reconnects (Reconnecting).
func jetStreamAnswer(err error) error {
	switch {
	case errors.Is(err, jetstream.ErrConsumerNotFound):
		return fmt.Errorf("%w: %w", ErrNoConsumer, err)
	case errors.Is(err, jetstream.ErrStreamNotFound):
		return fmt.Errorf("%w: %w", ErrNoStream, err)
	}
	return Reconnecting(err)
}

// refusedWrite is answer, the stream's refusal of a stored write to stream, named as the bus value
// it is: ErrDuplicateInProcess while a clustered stream still stores an earlier write under the same
// id, ErrStreamFull for ENVOY_NOTIFICATIONS at its byte limit (as a stored publish names them,
// storedRefusal), ErrBucketFull beside ErrStreamRefused for any other stream at its byte limit,
// ErrSubjectHeld beside ErrStreamRefused for a subject that holds its messages on a stream that
// discards a new one per subject, and ErrStreamRefused for every other refusal.
func refusedWrite(stream string, answer *jetstream.APIError) error {
	full := answer.ErrorCode == jsStreamStoreFailed && answer.Description == maxBytesExceeded
	switch {
	case answer.ErrorCode == jsStreamDuplicateMessageConflict:
		return fmt.Errorf("%w: %w", ErrDuplicateInProcess, answer)
	case full && stream == Stream:
		return fmt.Errorf("%w: %w", ErrStreamFull, answer)
	case full:
		return fmt.Errorf("%w: %w: %w", ErrBucketFull, ErrStreamRefused, answer)
	case answer.ErrorCode == jsStreamStoreFailed && answer.Description == maxMsgsPerSubjectExceeded:
		return fmt.Errorf("%w: %w: %w", ErrSubjectHeld, ErrStreamRefused, answer)
	}
	return fmt.Errorf("%w: %w", ErrStreamRefused, answer)
}

// checkName refuses, before anything is sent, a stream or durable name that would not stay one
// token of the JetStream API subject it is sent on: an empty one, or one holding a dot, a wildcard
// or whitespace.
func checkName(kind, name string) error {
	if name == "" || strings.ContainsAny(name, ".*> \t\r\n") {
		return fmt.Errorf("%w: the %s name %q", ErrInvalidSubject, kind, name)
	}
	return nil
}
