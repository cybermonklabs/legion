package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	sub, err := jsSend(t, conn, subject, body)
	defer func() { _ = sub.Unsubscribe() }()
	if err != nil {
		return nil, err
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

func jsSend(t *testing.T, conn *natsgo.Conn, subject string, body []byte) (*natsgo.Subscription, error) {
	t.Helper()
	inbox := conn.NewInbox()
	sub, err := conn.SubscribeSync(inbox)
	require.NoError(t, err)
	before := conn.LastError()
	require.NoError(t, conn.PublishRequest(subject, inbox, body))
	require.NoError(t, conn.Flush())
	after := conn.LastError()
	if v, ok := violationOf(after); ok && after != before && v == (violation{operation: "Publish", subject: subject}) {
		return sub, after
	}
	return sub, nil
}

func requireWholeBatch(t *testing.T, conn *natsgo.Conn, subject string, keys []string) []*natsgo.Msg {
	t.Helper()
	body, err := json.Marshal(map[string][]string{"multi_last": keys})
	require.NoError(t, err)
	sub, err := jsSend(t, conn, subject, body)
	defer func() { _ = sub.Unsubscribe() }()
	require.NoError(t, err, "%s was refused", subject)
	ctx := testwait.Context(t)
	var messages []*natsgo.Msg
	var subjects []string
	for range keys {
		msg, err := sub.NextMsgWithContext(ctx)
		require.NoError(t, err, "a message of %s's batch was lost", subject)
		messages = append(messages, msg)
		subjects = append(subjects, msg.Header.Get("Nats-Subject"))
	}
	require.ElementsMatch(t, keys, subjects, "the messages of %s's batch", subject)
	end, err := sub.NextMsgWithContext(ctx)
	require.NoError(t, err, "the end of %s's batch was lost", subject)
	require.Empty(t, end.Data)
	require.Equal(t, "204", end.Header.Get("Status"), "the end of %s's batch", subject)
	require.Equal(t, "0", end.Header.Get("Nats-Num-Pending"), "the messages that %s's batch left out", subject)
	return messages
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

func requireDeletesOne(t *testing.T, conn *natsgo.Conn, request string, side *natsgo.Conn, s jetstream.Stream, subject string) {
	t.Helper()
	stored := storeOn(t, side, subject, "deleted")
	answer := requireAPIAnswer(t, conn, request, fmt.Appendf(nil, `{"seq":%d}`, stored))
	require.True(t, succeeded(t, answer), "%s: %s", request, answer.Data)
	_, err := s.GetMsg(rigContext(t), stored)
	require.ErrorIs(t, err, jetstream.ErrMsgNotFound, "%s left the message", request)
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
	Seq    uint64 `json:"seq"`
}

func requireStored(t *testing.T, conn *natsgo.Conn, s jetstream.Stream, subject string) {
	t.Helper()
	before := streamMsgs(t, s)
	msg := requireAPIAnswer(t, conn, subject, []byte("stored"))
	var ack pubAck
	require.NoError(t, json.Unmarshal(msg.Data, &ack), "%s's answer %q is no PubAck", subject, msg.Data)
	require.Equal(t, s.CachedInfo().Config.Name, ack.Stream, "%s's PubAck", subject)
	require.Equal(t, before+1, streamMsgs(t, s), "%s's PubAck left %s's message count", subject, ack.Stream)
	stored, err := s.GetMsg(rigContext(t), ack.Seq)
	require.NoError(t, err, "read %s's message %d", ack.Stream, ack.Seq)
	require.Equal(t, subject, stored.Subject, "the subject of %s's message %d", ack.Stream, ack.Seq)
	require.Equal(t, "stored", string(stored.Data), "%s's message %d", ack.Stream, ack.Seq)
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
