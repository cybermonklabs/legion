package core_test

import (
	"encoding/json"
	"errors"
	"regexp"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The evidence the live tests take. A refusal is the server's own error, read from what the server
// sent: a permissions violation on the connection, an authorization violation at connect, a
// no-responders status or a JetStream API error on a request. Beside it a test reads a sentinel the
// refused operation would have changed (a stream's message count, a consumer's existence, the
// stream list), and an allowed twin of the same operation changes that sentinel.

// violation is a permissions violation the server sent a connection: the operation it refused,
// Publish or Subscription, and the subject.
type violation struct{ operation, subject string }

// permissionsViolation is the protocol form of the server's permissions violation, from which
// nats.go reads the subject of a refused subscription too.
var permissionsViolation = regexp.MustCompile(`Permissions Violation for (Publish|Subscription) to "([^"]*)"`)

// violationOf is the permissions violation err carries, false for any other error.
func violationOf(err error) (violation, bool) {
	if !errors.Is(err, natsgo.ErrPermissionViolation) {
		return violation{}, false
	}
	m := permissionsViolation.FindStringSubmatch(err.Error())
	if m == nil {
		return violation{}, false
	}
	return violation{operation: m[1], subject: m[2]}, true
}

// requireRefusedPublish publishes body on subject from c, with reply where it is not "", and
// requires the server's permissions violation of that publish.
func requireRefusedPublish(t *testing.T, c *rigClient, subject, reply string, body []byte) {
	t.Helper()
	before := c.LastError()
	if reply == "" {
		require.NoError(t, c.Publish(subject, body))
	} else {
		require.NoError(t, c.PublishRequest(subject, reply, body))
	}
	requireNewViolation(t, c, before, "Publish", subject)
}

// requireNewViolation flushes c and requires its last error to be a permissions violation of
// operation on subject, other than before, its last error before the refused call. The server
// sends a violation before its answer to the flush, so once the flush returns the connection holds
// it: a refusal is read at once, and a missing one fails at once.
func requireNewViolation(t *testing.T, c *rigClient, before error, operation, subject string) {
	t.Helper()
	require.NoError(t, c.Flush())
	after := c.LastError()
	v, ok := violationOf(after)
	require.True(t, ok && after != before && v == violation{operation: operation, subject: subject},
		"the server sent no permissions violation of %s on %s; the connection's last error: %v", operation, subject, after)
}

// requireAuthorizationViolation requires err, the error of what's connect, to be the server's
// authorization violation: its refusal of the credential, by its own users or by the callout's
// decision.
func requireAuthorizationViolation(t *testing.T, err error, what string) {
	t.Helper()
	require.ErrorIs(t, err, natsgo.ErrAuthorization, "%s was not refused by the server's authorization violation", what)
}

// jsRequest is jsExchange, failing the test where JetStream answers with its error 10039, JetStream
// not enabled for the requesting account: that answer comes from no store, so no caller of
// jsRequest takes it as JetStream's answer. requireAPIError, which names the one error it needs,
// reads that error through jsExchange.
func jsRequest(t *testing.T, conn *natsgo.Conn, subject string, body []byte) (*natsgo.Msg, error) {
	t.Helper()
	msg, err := jsExchange(t, conn, subject, body)
	var apiErr *jetstream.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode == apiErrorCode(natsserver.JSNotEnabledForAccountErr) {
		require.Failf(t, "JetStream is not enabled for the requesting account", "%s was answered %s", subject, msg.Data)
	}
	return msg, err
}

// jsExchange sends conn's request on subject with body and returns its first answer, or the
// server's refusal as the error: its permissions violation of the request's publish, read once the
// flush after it returns; its no-responders status (natsgo.ErrNoResponders), which it sends where
// no subscription of conn's account takes the subject or the import that takes it delivers it
// nowhere; or JetStream's API error (*jetstream.APIError), beside the answer that carries it.
func jsExchange(t *testing.T, conn *natsgo.Conn, subject string, body []byte) (*natsgo.Msg, error) {
	t.Helper()
	// Not conn.NewRespInbox: a pull's delivery, whose subject the server rewrites to the stream's,
	// would also reach conn's response handler under that prefix, which hands a message with no
	// token to whichever request conn waits on.
	inbox := conn.NewInbox()
	sub, err := conn.SubscribeSync(inbox)
	require.NoError(t, err)
	defer func() { _ = sub.Unsubscribe() }()
	before := conn.LastError()
	require.NoError(t, conn.PublishRequest(subject, inbox, body))
	require.NoError(t, conn.Flush())
	after := conn.LastError()
	if v, ok := violationOf(after); ok && after != before && v == (violation{operation: "Publish", subject: subject}) {
		return nil, after
	}
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	if errors.Is(err, natsgo.ErrNoResponders) {
		return nil, err
	}
	require.NoError(t, err, "no answer to %s", subject)
	if apiErr := apiErrorOf(msg); apiErr != nil {
		return msg, apiErr
	}
	return msg, nil
}

// apiErrorOf is the JetStream API error msg carries, nil where it carries none.
func apiErrorOf(msg *natsgo.Msg) *jetstream.APIError {
	var answer struct {
		Error *jetstream.APIError `json:"error"`
	}
	if json.Unmarshal(msg.Data, &answer) != nil {
		return nil
	}
	return answer.Error
}

// apiErrorCode is the error code nats-server numbers its JetStream API error id by.
func apiErrorCode(id natsserver.ErrorIdentifier) jetstream.ErrorCode {
	return jetstream.ErrorCode(natsserver.ApiErrors[id].ErrCode)
}

// requireNoRespondersTo requires conn's request on subject with body to come back as the server's
// no-responders status.
func requireNoRespondersTo(t *testing.T, conn *natsgo.Conn, subject string, body []byte) {
	t.Helper()
	msg, err := jsRequest(t, conn, subject, body)
	require.ErrorIs(t, err, natsgo.ErrNoResponders, "%s was answered: %v", subject, msg)
}

// requireRefusedBeside sends conn's request on subject with body, runs sentinel, which requires
// what the request would have changed to be as it was, and only then requires the server's
// refusal: natsgo.ErrNoResponders, or natsgo.ErrPermissionViolation for a refused publish. A
// request that acted fails the sentinel's assertion, not the refusal's.
func requireRefusedBeside(t *testing.T, conn *natsgo.Conn, subject string, body []byte, refusal error, sentinel func(t *testing.T)) {
	t.Helper()
	msg, err := jsRequest(t, conn, subject, body)
	sentinel(t)
	require.ErrorIs(t, err, refusal, "%s was not refused: %v", subject, msg)
}

// requireAPIError requires conn's request on subject with body to be answered by JetStream's API
// error id, such as natsserver.JSNotEnabledForAccountErr.
func requireAPIError(t *testing.T, conn *natsgo.Conn, subject string, body []byte, id natsserver.ErrorIdentifier) {
	t.Helper()
	_, err := jsExchange(t, conn, subject, body)
	var apiErr *jetstream.APIError
	require.ErrorAs(t, err, &apiErr, "%s was not refused by a JetStream API error", subject)
	require.Equal(t, apiErrorCode(id), apiErr.ErrorCode, "%s's JetStream API error", subject)
}

// requireAPIAnswer requires conn's request on subject with body to be answered by JetStream with
// no error, and returns the answer.
func requireAPIAnswer(t *testing.T, conn *natsgo.Conn, subject string, body []byte) *natsgo.Msg {
	t.Helper()
	msg, err := jsRequest(t, conn, subject, body)
	require.NoError(t, err, "%s was refused", subject)
	return msg
}

// pubAck is JetStream's acknowledgement of a stored publish: the stream that stored it.
type pubAck struct {
	Stream string `json:"stream"`
}

// requireStored publishes on subject from conn as a JetStream publish, and requires its
// PubAck from s's stream and s's message count risen by one.
func requireStored(t *testing.T, conn *natsgo.Conn, s jetstream.Stream, subject string) {
	t.Helper()
	before := streamMsgs(t, s)
	msg := requireAPIAnswer(t, conn, subject, []byte("stored"))
	var ack pubAck
	require.NoError(t, json.Unmarshal(msg.Data, &ack), "%s's answer %q is no PubAck", subject, msg.Data)
	require.Equal(t, s.CachedInfo().Config.Name, ack.Stream, "%s's PubAck", subject)
	require.Equal(t, before+1, streamMsgs(t, s), "%s's PubAck left %s's message count", subject, ack.Stream)
}

// requireNotStored publishes on subject from conn as a JetStream publish, and requires the
// server's no-responders status and s's message count unchanged.
func requireNotStored(t *testing.T, conn *natsgo.Conn, s jetstream.Stream, subject string) {
	t.Helper()
	before := streamMsgs(t, s)
	requireNoRespondersTo(t, conn, subject, []byte("refused"))
	require.Equal(t, before, streamMsgs(t, s), "a refused publish of %s changed %s", subject, s.CachedInfo().Config.Name)
}

// consumerExists reports whether s holds a consumer named name, pull or push.
func consumerExists(t *testing.T, s jetstream.Stream, name string) bool {
	t.Helper()
	lister := s.ConsumerNames(rigContext(t))
	var found bool
	for consumer := range lister.Name() {
		found = found || consumer == name
	}
	require.NoError(t, lister.Err())
	return found
}

// streamNames are the streams of the account conn's JetStream reaches.
func streamNames(t *testing.T, conn *natsgo.Conn) []string {
	t.Helper()
	var names []string
	lister := rigJetStream(t, conn).StreamNames(rigContext(t))
	for name := range lister.Name() {
		names = append(names, name)
	}
	require.NoError(t, lister.Err())
	return names
}
