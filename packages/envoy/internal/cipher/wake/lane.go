package wake

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

// LaneInbox is the inbox prefix of the lane's connection, under which the stream's acknowledgements
// come back: the one subject family the connection's grant must let it subscribe to.
const LaneInbox = "_INBOX_envoy._broker_wake"

// Lane publishes wakes on the broker's wake lane, notifications.envoy.brokerwake.<session>, over a
// connection of its own.
type Lane struct {
	conn *nats.Conn
	js   jetstream.JetStream
}

// OpenLane connects to the hub at urls as the service whose platform token stands in tokenFile, the
// file that setting names, read again at each login. It returns before the connection stands, since
// the broker's own auth service can be the one that admits it.
func OpenLane(urls []string, tokenFile, setting string) (*Lane, error) {
	token := natscred.ServiceFile(tokenFile, setting)
	if _, err := token.Read(); err != nil {
		return nil, fmt.Errorf("the broker's wake lane: %w", err)
	}
	conn, err := bus.Dial("envoy-broker-wake", urls, func(string) (string, bool) { return "", false },
		bus.WithCredential(natscred.Service(token), nil), bus.WithInboxPrefix(LaneInbox),
		bus.WithRemoteNATSAuthorization(true), bus.WithConnectInBackground(), bus.WithSilentCutDetection())
	if err != nil {
		return nil, fmt.Errorf("the broker's wake lane: %w", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("the broker's wake lane: %w", err)
	}
	return &Lane{conn: conn, js: js}, nil
}

func (l *Lane) send(ctx context.Context, owed owedWake) error {
	subject, err := native.BrokerWakeSubject(owed.SessionID)
	if err != nil {
		return refusedError{err}
	}
	msgID, err := native.BrokerWakeMessageID(owed.Nonce)
	if err != nil {
		return refusedError{err}
	}
	message, err := owed.message()
	if err != nil {
		return refusedError{err}
	}
	item := contracts.MessageEnvelope(message, contracts.LegacyAgentSubject(owed.SessionID), owed.DedupeKey)
	item.EventID, item.IssuedAt = owed.EventID, owed.RecordedAt.UnixMilli()
	body, err := json.Marshal(item)
	if err != nil {
		return refusedError{fmt.Errorf("encode the envelope: %w", err)}
	}
	if _, err := l.js.PublishMsg(ctx, &nats.Msg{
		Subject: subject,
		Header:  nats.Header{jetstream.MsgIDHeader: {msgID}, jetstream.ExpectedStreamHeader: {bus.Stream}},
		Data:    body,
	}, jetstream.WithRetryAttempts(0)); err != nil {
		return fmt.Errorf("publish on %s: %w", subject, err)
	}
	return nil
}
