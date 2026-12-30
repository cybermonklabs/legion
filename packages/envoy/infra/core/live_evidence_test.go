package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type violation struct{ operation, subject string }

var permissionsViolation = regexp.MustCompile(`Permissions Violation for (Publish|Subscription) to "([^"]*)"`)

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

func requireNewViolation(t *testing.T, c *rigClient, before error, operation, subject string) {
	t.Helper()
	require.NoError(t, c.Flush())
	after := c.LastError()
	v, ok := violationOf(after)
	require.True(t, ok && after != before && v == violation{operation: operation, subject: subject},
		"the server sent no permissions violation of %s on %s; the connection's last error: %v", operation, subject, after)
}

func requireAuthorizationViolation(t *testing.T, err error, what string) {
	t.Helper()
	require.ErrorIs(t, err, natsgo.ErrAuthorization, "%s was not refused by the server's authorization violation", what)
}

func jsRequest(t *testing.T, conn *natsgo.Conn, subject string, body []byte) (*natsgo.Msg, error) {
	t.Helper()
	msg, err := jsExchange(t, conn, subject, body)
	var apiErr *jetstream.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode == apiErrorCode(natsserver.JSNotEnabledForAccountErr) {
		require.Failf(t, "JetStream is not enabled for the requesting account", "%s was answered %s", subject, msg.Data)
	}
	return msg, err
}

func jsExchange(t *testing.T, conn *natsgo.Conn, subject string, body []byte) (*natsgo.Msg, error) {
	t.Helper()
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

func apiErrorOf(msg *natsgo.Msg) *jetstream.APIError {
	var answer struct {
		Error *jetstream.APIError `json:"error"`
	}
	if json.Unmarshal(msg.Data, &answer) != nil {
		return nil
	}
	return answer.Error
}

func apiErrorCode(id natsserver.ErrorIdentifier) jetstream.ErrorCode {
	return jetstream.ErrorCode(natsserver.ApiErrors[id].ErrCode)
}

func requireNoRespondersTo(t *testing.T, conn *natsgo.Conn, subject string, body []byte) {
	t.Helper()
	msg, err := jsRequest(t, conn, subject, body)
	require.ErrorIs(t, err, natsgo.ErrNoResponders, "%s was answered: %v", subject, msg)
}

// requireNoStoreAnswers sends each of subjects from conn, whose account imports nothing of the
// JetStream API, and requires that no store answers one: the server refuses the calls that it takes
// itself, for the account of the client that asks, and answers another that no responder hears it,
// or nothing.
func requireNoStoreAnswers(t *testing.T, conn *natsgo.Conn, body []byte, subjects ...string) {
	t.Helper()
	inbox, before := conn.NewInbox(), conn.LastError()
	answers, err := conn.SubscribeSync(inbox + ".*")
	require.NoError(t, err)
	defer func() { _ = answers.Unsubscribe() }()
	for i, subject := range subjects {
		require.NoError(t, conn.PublishRequest(subject, inbox+"."+strconv.Itoa(i), body))
	}
	requireAPIError(t, conn, "$JS.API.INFO", nil, natsserver.JSNotEnabledForAccountErr)
	testwait.Span(t, noAnswer, "a call that nobody takes draws no word of the server, so the test listens for the wait before it reads what came")
	require.True(t, conn.LastError() == before, "the server refused a call for the client's grant: %v", conn.LastError())
	n, _, err := answers.Pending()
	require.NoError(t, err)
	for range n {
		msg, err := answers.NextMsg(testwait.UntilGiveUp(t))
		if errors.Is(err, natsgo.ErrNoResponders) {
			continue
		}
		require.NoError(t, err)
		refusal := apiErrorOf(msg)
		require.NotNil(t, refusal, "%s was answered %s", msg.Subject, msg.Data)
		require.Equal(t, apiErrorCode(natsserver.JSNotEnabledForAccountErr), refusal.ErrorCode, "%s was answered %s", msg.Subject, msg.Data)
	}
}

func requireRefusedBeside(t *testing.T, conn *natsgo.Conn, subject string, body []byte, refusal error, sentinel func(t *testing.T)) {
	t.Helper()
	msg, err := jsRequest(t, conn, subject, body)
	sentinel(t)
	require.ErrorIs(t, err, refusal, "%s was not refused: %v", subject, msg)
}

func requireAPIError(t *testing.T, conn *natsgo.Conn, subject string, body []byte, id natsserver.ErrorIdentifier) {
	t.Helper()
	_, err := jsExchange(t, conn, subject, body)
	var apiErr *jetstream.APIError
	require.ErrorAs(t, err, &apiErr, "%s was not refused by a JetStream API error", subject)
	require.Equal(t, apiErrorCode(id), apiErr.ErrorCode, "%s's JetStream API error", subject)
}

func requireAPIAnswer(t *testing.T, conn *natsgo.Conn, subject string, body []byte) *natsgo.Msg {
	t.Helper()
	msg, err := jsRequest(t, conn, subject, body)
	require.NoError(t, err, "%s was refused", subject)
	return msg
}

func pullUntilDelivered(t *testing.T) []byte {
	t.Helper()
	return fmt.Appendf(nil, `{"batch":1,"expires":%d}`, testwait.UntilGiveUp(t)-time.Second)
}

func requireDeliveredBy(t *testing.T, stream, consumer string, msg *natsgo.Msg) {
	t.Helper()
	require.True(t, strings.HasPrefix(msg.Reply, "$JS.ACK."+stream+"."+consumer+"."), "%s's pull delivered %s (reply %s, status %s %s)", consumer, msg.Subject, msg.Reply, msg.Header.Get("Status"), msg.Header.Get("Description"))
}

type pubAck struct {
	Stream string `json:"stream"`
}

func requireStored(t *testing.T, conn *natsgo.Conn, s jetstream.Stream, subject string) {
	t.Helper()
	before := streamMsgs(t, s)
	msg := requireAPIAnswer(t, conn, subject, []byte("stored"))
	var ack pubAck
	require.NoError(t, json.Unmarshal(msg.Data, &ack), "%s's answer %q is no PubAck", subject, msg.Data)
	require.Equal(t, s.CachedInfo().Config.Name, ack.Stream, "%s's PubAck", subject)
	require.Equal(t, before+1, streamMsgs(t, s), "%s's PubAck left %s's message count", subject, ack.Stream)
}

func requireNotStored(t *testing.T, conn *natsgo.Conn, s jetstream.Stream, subject string) {
	t.Helper()
	before := streamMsgs(t, s)
	requireNoRespondersTo(t, conn, subject, []byte("refused"))
	require.Equal(t, before, streamMsgs(t, s), "a refused publish of %s changed %s", subject, s.CachedInfo().Config.Name)
}

func consumerNames(ctx context.Context, s jetstream.Stream) ([]string, error) {
	lister := s.ConsumerNames(ctx)
	var names []string
	for name := range lister.Name() {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, lister.Err()
}

func consumerExists(t *testing.T, s jetstream.Stream, name string) bool {
	t.Helper()
	names, err := consumerNames(rigContext(t), s)
	require.NoError(t, err)
	return slices.Contains(names, name)
}

func requireStreamGone(t *testing.T, s jetstream.Stream) {
	t.Helper()
	name, ctx := s.CachedInfo().Config.Name, rigContext(t)
	err := testnats.AwaitReply(t, "the info of the deleted stream "+name, func(time.Duration) error {
		send, cancel := context.WithTimeout(ctx, noAnswer)
		defer cancel()
		_, err := s.Info(send)
		return err
	})
	require.ErrorIs(t, err, jetstream.ErrStreamNotFound, "the store side's delete left %s", name)
}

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
