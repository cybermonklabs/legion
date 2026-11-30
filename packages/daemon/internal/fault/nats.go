package fault

import (
	"context"
	"errors"
	"net"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const NATSBoundary Boundary = "nats"

const (
	NATSConnect        Op = "nats_connect"
	NATSServiceAuth    Op = "nats_service_auth"
	NATSAsync          Op = "nats_async"
	NATSStreamGet      Op = "nats_stream_get"
	NATSConsumerGet    Op = "nats_consumer_get"
	NATSConsumerDelete Op = "nats_consumer_delete"
	NATSMessageGet     Op = "nats_message_get"
	NATSAckProgress    Op = "nats_ack_progress"
)

type natsRule struct {
	code  string
	class Class
	match func(error) bool
}

func busError(code string, class Class, target error) natsRule {
	return natsRule{code, class, func(err error) bool { return errors.Is(err, target) }}
}

var natsConsumerGone = busError("consumer_not_found", Gone, jetstream.ErrConsumerNotFound)

var natsPolicy = [...]struct {
	op        Op
	recipient Recipient
	rules     []natsRule
}{
	{NATSConnect, Log, []natsRule{
		busError("permission_violation", Permanent, nats.ErrPermissionViolation),
		busError("authorization_violation", Permanent, nats.ErrAuthorization),
		{"tls_alert", Permanent, TLSAlert},
		busError("no_servers", Transient, nats.ErrNoServers),
		{"network_operation", Transient, func(err error) bool { var opErr *net.OpError; return errors.As(err, &opErr) }},
	}},
	// A seed or no credential cannot wait out a refused connection. A daemon
	// service token can: the auth service may be unable to read the issuer's
	// keys, and the NATS server answers that as any other authorization refusal.
	{NATSServiceAuth, Log, []natsRule{busError("authorization_violation", Transient, nats.ErrAuthorization)}},
	{NATSAsync, Log, []natsRule{busError("permission_violation", Permanent, nats.ErrPermissionViolation)}},
	{NATSStreamGet, Controller, []natsRule{busError("stream_not_found", Gone, jetstream.ErrStreamNotFound)}},
	{NATSConsumerGet, Controller, []natsRule{natsConsumerGone}},
	// No answer before the deadline is ambiguous: NATS does not answer a
	// delete the user's grant denies, and a slow server may yet delete it.
	{NATSConsumerDelete, Controller, []natsRule{natsConsumerGone, busError("deadline_exceeded", Transient, context.DeadlineExceeded)}},
	{NATSMessageGet, Controller, []natsRule{busError("message_not_found", Gone, jetstream.ErrMsgNotFound)}},
	// A progress signal does not set ackd (nats.go's ackReply does that only
	// for other ack types). This means the handler already ended the message.
	{NATSAckProgress, Controller, []natsRule{busError("message_already_acknowledged", Gone, jetstream.ErrMsgAlreadyAckd)}},
}

// NATS sorts bus errors without replacing the error the caller returns or logs.
// In the connect operation, server refusals and TLS alerts take precedence over
// a failed dial in the same error chain. Check concrete dial shapes, not
// net.Error: context.DeadlineExceeded and *url.Error also satisfy net.Error.
// A malformed seed is refused before dialing. A permission failure can arrive
// asynchronously, so callers join the connection's last error when applicable.
// Without it a bare deadline is indistinguishable from a JetStream call that
// got no answer. Neither makes startup wait. Only a recognized transient does.
func NATS(op Op, err error) Error {
	f := Error{Boundary: NATSBoundary, Op: op, Err: err}
	if err == nil {
		return f
	}
	f.Class, f.Code = Transient, UnknownCode
	for _, operation := range natsPolicy {
		if operation.op != op {
			continue
		}
		for _, rule := range operation.rules {
			if rule.match(err) {
				f.Class, f.Code = rule.class, rule.code
				return f
			}
		}
		break
	}
	return f
}

func natsOperations() []Operation {
	ops := make([]Operation, 0, len(natsPolicy))
	for _, row := range natsPolicy {
		known := make([]KnownError, 0, len(row.rules))
		for _, rule := range row.rules {
			known = append(known, KnownError{rule.code, rule.class})
		}
		ops = append(ops, Operation{NATSBoundary, row.op, row.recipient, known})
	}
	return ops
}
