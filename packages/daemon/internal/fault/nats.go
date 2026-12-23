package fault

import (
	"context"
	"errors"
	"net"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/tlsalert"
)

const NATSBoundary Boundary = "nats"

const (
	NATSConnect        Op = "nats_connect"
	NATSServiceAuth    Op = "nats_service_auth"
	NATSAsync          Op = "nats_async"
	NATSStreamGet      Op = "nats_stream_get"
	NATSConsumerGet    Op = "nats_consumer_get"
	NATSConsumerCreate Op = "nats_consumer_create"
	NATSConsumerDelete Op = "nats_consumer_delete"
	NATSMessageGet     Op = "nats_message_get"
	NATSAckProgress    Op = "nats_ack_progress"
)

func busError(input string, class Class, target error) rule[error] {
	return rule[error]{input: input, class: class, matches: func(err error) bool { return errors.Is(err, target) }}
}

var natsConsumerGone = busError("consumer_not_found", Gone, jetstream.ErrConsumerNotFound)

var natsPolicy = [...]ruleRow[error]{
	{NATSConnect, Log, []rule[error]{
		busError("permission_violation", Permanent, nats.ErrPermissionViolation),
		busError("authorization_violation", Permanent, nats.ErrAuthorization),
		{input: "tls_alert", class: Permanent, matches: tlsalert.In},
		busError("no_servers", Transient, nats.ErrNoServers),
		busError("reconnect_buffer_exceeded", Transient, nats.ErrReconnectBufExceeded),
		busError("server_version_not_connected", Transient, natsversion.ErrNotConnected),
		{input: "network_operation", class: Transient, matches: func(err error) bool {
			var opErr *net.OpError
			return errors.As(err, &opErr)
		}},
	}},
	{NATSServiceAuth, Log, []rule[error]{busError("authorization_violation", Transient, nats.ErrAuthorization)}},
	{NATSAsync, Log, []rule[error]{busError("permission_violation", Permanent, nats.ErrPermissionViolation)}},
	{NATSStreamGet, Controller, []rule[error]{busError("stream_not_found", Gone, jetstream.ErrStreamNotFound)}},
	{NATSConsumerGet, Controller, []rule[error]{natsConsumerGone}},
	{NATSConsumerCreate, Controller, []rule[error]{busError("maximum_consumers_limit", Permanent, jetstream.ErrMaximumConsumersLimit)}},
	{NATSConsumerDelete, Controller, []rule[error]{natsConsumerGone, busError("deadline_exceeded", Transient, context.DeadlineExceeded)}},
	{NATSMessageGet, Controller, []rule[error]{busError("message_not_found", Gone, jetstream.ErrMsgNotFound)}},
	{NATSAckProgress, Controller, []rule[error]{busError("message_already_acknowledged", Gone, jetstream.ErrMsgAlreadyAckd)}},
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
	return classifyErrorValue(NATSBoundary, op, err, natsPolicy[:], err)
}

func natsOperations() []Operation {
	return ruleOperations(NATSBoundary, natsPolicy[:])
}
