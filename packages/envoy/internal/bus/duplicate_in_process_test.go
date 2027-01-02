package bus

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/nats-io/nats.go"
)

func TestAPublishWhoseMessageIDIsStillInProcessIsNamedErrDuplicateInProcess(t *testing.T) {
	t.Parallel()
	inProcess := &nats.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"}
	full := &nats.APIError{Code: 503, ErrorCode: jsStreamStoreFailed, Description: maxBytesExceeded}
	for _, row := range []struct {
		name            string
		err             error
		inProcess, full bool
	}{
		{name: "the server's refusal of an id still in process", err: inProcess, inProcess: true},
		{name: "that refusal wrapped on its way up", err: fmt.Errorf("publish the kept copy: %w", inProcess), inProcess: true},
		{name: "the refusal of a stream at its limit of bytes", err: full, full: true},
		{name: "the refusal of a stream at its limit of messages", err: &nats.APIError{Code: 503, ErrorCode: jsStreamStoreFailed, Description: "maximum messages exceeded"}, full: true},
		{name: "a store failure at neither limit", err: &nats.APIError{Code: 503, ErrorCode: jsStreamStoreFailed, Description: "write failed"}},
		{name: "a write under a last sequence that moved", err: &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 3"}},
		{name: "a refusal under the code before it", err: &nats.APIError{Code: 400, ErrorCode: 10157, Description: "pedantic mode: refused"}},
		{name: "an acknowledgement that did not come", err: nats.ErrTimeout},
	} {
		t.Run(row.name, func(t *testing.T) {
			named := storedRefusal(row.err)
			if got := errors.Is(named, ErrDuplicateInProcess); got != row.inProcess {
				t.Fatalf("%v names ErrDuplicateInProcess: %t, want %t", named, got, row.inProcess)
			}
			if got := errors.Is(named, ErrStreamFull); got != row.full {
				t.Fatalf("%v names ErrStreamFull: %t, want %t", named, got, row.full)
			}
			if !errors.Is(named, row.err) {
				t.Fatalf("%v no longer matches the error it named, %v", named, row.err)
			}
			var apiErr *nats.APIError
			if errors.As(row.err, &apiErr) {
				var still *nats.APIError
				if !errors.As(named, &still) || still.ErrorCode != apiErr.ErrorCode {
					t.Fatalf("%v no longer carries the server's *nats.APIError with code %d", named, apiErr.ErrorCode)
				}
			}
			if errors.Is(named, ErrRefused) {
				t.Fatalf("%v is an ErrRefused, which no retry passes: the same publish is answered once the earlier one is stored", named)
			}
			if !row.inProcess && !row.full && named != row.err {
				t.Fatalf("%v came back as %v, want it as it was", row.err, named)
			}
		})
	}
}

func TestPublishUnansweredHoldsNoRefusal(t *testing.T) {
	t.Parallel()
	const topic = "notifications.agent.ses_unanswered"
	denied := deniedPublishError(topic, nats.ErrPermissionViolation)
	for _, row := range []struct {
		name       string
		err        error
		unanswered bool
	}{
		{name: "no acknowledgement of a publish that was sent", err: unacknowledged(nats.ErrTimeout, true), unanswered: true},
		{name: "a denied resend of a publish that may be stored", err: unacknowledged(denied, true), unanswered: true},
		{name: "an earlier publish under the id still in process", err: storedRefusal(&nats.APIError{Code: 409, ErrorCode: StreamDuplicateInProcess}), unanswered: true},
		{name: "no leader of the stream", err: nats.ErrNoStreamResponse, unanswered: true},
		{name: "a send refused while the client reconnects", err: Reconnecting(nats.ErrConnectionReconnecting), unanswered: true},
		{name: "a connection lost before the send", err: &connectionLost{unsent: true}, unanswered: true},
		{name: "a connection lost after the send", err: &connectionLost{}, unanswered: true},
		{name: "a dial or a write that failed", err: &net.OpError{Op: "write", Net: "tcp", Err: net.ErrClosed}, unanswered: true},
		{name: "a client that is stopped", err: errStopped, unanswered: true},
		{name: "a caller that ended before the send", err: context.Canceled, unanswered: true},
		{name: "a message past the server's limit", err: pastMaxPayload(2<<20, 1<<20)},
		{name: "a subject NATS does not accept", err: checkSubject("notifications.agent.a b")},
		{name: "a subject the deployed stream lacks", err: subjectNotDeployed(topic)},
		{name: "a full stream", err: storedRefusal(&nats.APIError{Code: 503, ErrorCode: jsStreamStoreFailed, Description: maxBytesExceeded})},
		{name: "a denied publish", err: denied},
		{name: "another refusal of the server", err: &nats.APIError{Code: 400, ErrorCode: 10157, Description: "pedantic mode: refused"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := PublishUnanswered(fmt.Errorf("queue the message: %w", row.err)); got != row.unanswered {
				t.Fatalf("PublishUnanswered(%v) = %t, want %t", row.err, got, row.unanswered)
			}
		})
	}
}
