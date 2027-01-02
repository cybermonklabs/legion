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

// Lane publishes wakes on the broker's wake lane, notifications.envoy.brokerwake.<session>, over a
// connection of its own.
type Lane struct {
	urls  []string
	token natscred.TokenReader
	conn  *nats.Conn
	js    jetstream.JetStream
}

// NewLane returns a lane to the hub at urls for the service whose platform token stands in tokenFile,
// the file that setting names, read again at each login. It refuses a file that holds no token and
// connects to nothing: Dial does.
func NewLane(urls []string, tokenFile, setting string) (*Lane, error) {
	token := natscred.ServiceFile(tokenFile, setting)
	if _, err := token.Read(); err != nil {
		return nil, fmt.Errorf("the broker's wake lane: %w", err)
	}
	return &Lane{urls: urls, token: token}, nil
}

// Dial connects the lane. It tries once, for up to the connection's timeout, and returns also where
// the connection does not stand yet, since the broker's own auth service can be the one that admits
// it. So a caller starts that service first.
func (l *Lane) Dial() error {
	conn, err := bus.Dial("envoy-broker-wake", l.urls, func(string) (string, bool) { return "", false },
		bus.WithCredential(natscred.Service(l.token)), bus.WithInboxPrefix(bus.BrokerWakeInbox),
		bus.WithRemoteNATSAuthorization(true), bus.WithConnectInBackground(), bus.WithSilentCutDetection())
	if err != nil {
		return fmt.Errorf("the broker's wake lane: %w", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return fmt.Errorf("the broker's wake lane: %w", err)
	}
	l.conn, l.js = conn, js
	return nil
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
	item := contracts.MessageEnvelope(message, contracts.AgentSubject(contracts.NoProject, owed.SessionID), owed.DedupeKey)
	item.EventID, item.IssuedAt = owed.EventID, owed.RecordedAt.UnixMilli()
	body, err := json.Marshal(item)
	if err != nil {
		return refusedError{fmt.Errorf("encode the envelope: %w", err)}
	}
	// arch: sends id=broker-listener-session-wake in="Secrets broker" to="Envoy listener" via="NATS (JetStream)" crosses="The secret request ID and its final status" when="BROKER_ENVOY_WAKE_LANE=brokerwake for new notices"
	if _, err := l.js.PublishMsg(ctx, &nats.Msg{
		Subject: subject,
		Header:  nats.Header{jetstream.MsgIDHeader: {msgID}, jetstream.ExpectedStreamHeader: {bus.Stream}},
		Data:    body,
	}, jetstream.WithRetryAttempts(0)); err != nil {
		return fmt.Errorf("publish on %s: %w", subject, err)
	}
	return nil
}
