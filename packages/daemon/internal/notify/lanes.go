package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/publish"
	"github.com/sjawhar/envoy/rolecaller"
)

// Lanes stores the daemon's own state and worker messages in Envoy's stream, over the daemon's own NATS connection.
type Lanes struct {
	connection func() *nats.Conn
	outside    grantRefusals

	mu        sync.Mutex
	conn      *nats.Conn
	publisher *publish.Publisher
}

// LaneMessage is one message to Topic, a StateTopic or a WorkerTopic. ID and Nonce make the id under which the stream
// keeps one copy of it, so each retry repeats both. DedupeKey is the key that the lane's readers know a repeat by.
type LaneMessage struct {
	Topic, Message string
	Payload        any
	DedupeKey      string
	ID, Nonce      string
}

// NewLanes stores over the connection that connection gives, which is nil while the daemon has none.
func NewLanes(connection func() *nats.Conn, now func() time.Time) *Lanes {
	return &Lanes{connection: connection, outside: grantRefusals{now: now}}
}

// Store stores m. Its error is an ErrMessageRefused where no retry of the message can be stored. It is a
// *publish.Refused where the login's grant, the stream's subjects or its limits stand against the message, and nothing
// of it is stored. After any other error the stream may hold the message, and a retry is safe.
func (l *Lanes) Store(ctx context.Context, m LaneMessage) error {
	envelope, err := daemonEnvelope(m.Topic, m.Message, m.Payload, m.DedupeKey)
	if err != nil {
		return unstorable(m.Topic, err)
	}
	id, err := publish.NewPublicationID(m.ID, m.Topic, publish.Nonce(m.Nonce))
	if err != nil {
		return unstorable(m.Topic, err)
	}
	conn := l.connection()
	if conn == nil {
		return fmt.Errorf("publish to %s: the daemon has no NATS connection: %w", m.Topic, nats.ErrDisconnected)
	}
	login := conn.Stats().Reconnects
	if refused := l.outside.standing(conn, m.Topic); refused != nil {
		return refused
	}
	publisher, err := l.publisherOn(conn)
	if err != nil {
		return err
	}
	_, err = publisher.Stored(ctx, m.Topic, id, envelope)
	var refused *publish.Refused
	if !errors.As(err, &refused) {
		return err
	}
	switch refused.Reason {
	case publish.ReasonSubject, publish.ReasonPublicationID, publish.ReasonEnvelope:
		return unstorable(m.Topic, refused)
	case publish.ReasonOutsideGrant:
		l.outside.keep(conn, login, m.Topic, refused)
	}
	return refused
}

func (l *Lanes) publisherOn(conn *nats.Conn) (*publish.Publisher, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != conn {
		publisher, err := publish.New(conn, publish.Options{})
		if err != nil {
			return nil, err
		}
		l.conn, l.publisher = conn, publisher
	}
	return l.publisher, nil
}

func unstorable(topic string, err error) error {
	return fmt.Errorf("publish to %s: %w", topic, ErrMessageRefused{Status: http.StatusBadRequest, Message: err.Error()})
}

func daemonEnvelope(topic, message string, payload any, dedupeKey string) (listenerwire.Envelope, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return listenerwire.Envelope{}, err
	}
	return listenerwire.Envelope{
		EventID: uuid.NewString(), Source: "agent", SourceEventID: uuid.NewString(), TraceID: uuid.NewString(),
		Topic: topic, DedupeKey: dedupeKey, IssuedAt: time.Now().UnixMilli(),
		PayloadSummary: rolecaller.OneLineSummary(message), Payload: string(encoded),
	}, nil
}
