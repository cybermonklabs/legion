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

// LaneRefusalLasts bounds how long Lanes takes a lane as outside the login's grant without asking the server again. A
// new login asks at once, and the bound is for a server that changes the grant of a login that stands.
const LaneRefusalLasts = 15 * time.Minute

// Lanes stores the daemon's own state and worker messages in Envoy's stream, over the daemon's own NATS connection.
type Lanes struct {
	connection func() *nats.Conn
	now        func() time.Time

	mu        sync.Mutex
	conn      *nats.Conn
	publisher *publish.Publisher
	outside   map[string]laneRefusal
}

type laneRefusal struct {
	refused *publish.Refused
	login   uint64
	until   time.Time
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
	return &Lanes{connection: connection, now: now, outside: map[string]laneRefusal{}}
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
	publisher, login, err := l.login(m.Topic)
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
		l.mu.Lock()
		defer l.mu.Unlock()
		l.outside[m.Topic] = laneRefusal{refused: refused, login: login, until: l.now().Add(LaneRefusalLasts)}
	}
	return refused
}

func (l *Lanes) login(topic string) (*publish.Publisher, uint64, error) {
	conn := l.connection()
	if conn == nil {
		return nil, 0, fmt.Errorf("publish to %s: the daemon has no NATS connection: %w", topic, nats.ErrDisconnected)
	}
	login := conn.Stats().Reconnects
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != conn {
		publisher, err := publish.New(conn, publish.Options{})
		if err != nil {
			return nil, 0, err
		}
		l.conn, l.publisher = conn, publisher
		clear(l.outside)
	}
	if known, ok := l.outside[topic]; ok && known.login == login && l.now().Before(known.until) {
		return nil, 0, known.refused
	}
	return l.publisher, login, nil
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
