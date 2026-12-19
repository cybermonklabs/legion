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

// A stream at its consumer limit refuses every new consumer until one is deleted: no retry of the
// same create clears it.
var natsConsumerLimit = rule[error]{input: "maximum_consumers_limit", class: Permanent, matches: func(err error) bool {
	var api *jetstream.APIError
	return errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeMaximumConsumersLimit
}}

var natsPolicy = [...]ruleRow[error]{
	{NATSConnect, Log, []rule[error]{
		busError("permission_violation", Permanent, nats.ErrPermissionViolation),
		busError("authorization_violation", Permanent, nats.ErrAuthorization),
		{input: "tls_alert", class: Permanent, matches: tlsalert.In},
		busError("no_servers", Transient, nats.ErrNoServers),
		// A daemon connection keeps no reconnect buffer (natsauth.Connect), so a request made
		// while it is cut fails at once, and a version read made then ends not connected: the
		// boot waits a cut out as it waits for a server not up yet.
		busError("reconnect_buffer_exceeded", Transient, nats.ErrReconnectBufExceeded),
		busError("not_connected", Transient, natsversion.ErrNotConnected),
		{input: "network_operation", class: Transient, matches: func(err error) bool {
			var opErr *net.OpError
			return errors.As(err, &opErr)
		}},
	}},
	// A seed or no credential cannot wait out a refused connection. A daemon
	// service token can: the auth service may be unable to read the issuer's
	// keys, and the NATS server answers that as any other authorization refusal.
	{NATSServiceAuth, Log, []rule[error]{busError("authorization_violation", Transient, nats.ErrAuthorization)}},
	{NATSAsync, Log, []rule[error]{busError("permission_violation", Permanent, nats.ErrPermissionViolation)}},
	{NATSStreamGet, Controller, []rule[error]{busError("stream_not_found", Gone, jetstream.ErrStreamNotFound)}},
	{NATSConsumerGet, Controller, []rule[error]{natsConsumerGone}},
	{NATSConsumerCreate, Controller, []rule[error]{natsConsumerLimit}},
	// No answer before the deadline is ambiguous: NATS does not answer a
	// delete the user's grant denies, and a slow server may yet delete it.
	{NATSConsumerDelete, Controller, []rule[error]{natsConsumerGone, busError("deadline_exceeded", Transient, context.DeadlineExceeded)}},
	{NATSMessageGet, Controller, []rule[error]{busError("message_not_found", Gone, jetstream.ErrMsgNotFound)}},
	// A progress signal does not set ackd (nats.go's ackReply does that only
	// for other ack types). This means the handler already ended the message.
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
