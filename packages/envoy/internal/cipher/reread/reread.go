package reread

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

const Channel = "broker_secret_reread"

const refreshTimeout = 30 * time.Second

const (
	ReadMessage = "broker: reread a secret a peer fanned out"
	CauseFanOut = "fan-out"
)

// notification is what one reread sends: the secret's name, and the sender id of the process that
// sent it, so a pod can tell its own notification from another's. Both halves marshal and parse it
// through this one definition.
type notification struct {
	Name   string `json:"name"`
	Sender string `json:"sender"`
}

func marshal(name, sender string) (string, error) {
	payload, err := json.Marshal(notification{Name: name, Sender: sender})
	if err != nil {
		return "", fmt.Errorf("render the secret-reread notification of %s: %w", name, err)
	}
	return string(payload), nil
}

func parse(payload string) (notification, error) {
	var note notification
	if err := json.Unmarshal([]byte(payload), &note); err != nil {
		return notification{}, fmt.Errorf("read a secret-reread notification: %w", err)
	}
	if note.Name == "" {
		return notification{}, fmt.Errorf("read a secret-reread notification: it names no secret")
	}
	return note, nil
}

type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func Notifier(db Execer, sender string) func(ctx context.Context, name string) error {
	return func(ctx context.Context, name string) error {
		payload, err := marshal(name, sender)
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `select pg_notify($1, $2)`, Channel, payload); err != nil {
			return fmt.Errorf("tell the other broker pods to reread %s: %w", name, err)
		}
		return nil
	}
}

type Listener struct {
	Sender      string
	Dial        func(ctx context.Context) (*pgx.Conn, error)
	Refresh     func(ctx context.Context, name string) error
	OnConnected func()
}

func (l *Listener) Run(ctx context.Context) {
	listener := &pglisten.Listener{
		Owner:       "broker",
		Dial:        l.Dial,
		Channels:    []string{Channel},
		OnConnected: l.onConnected,
		OnNotify:    func(_, payload string) { l.notified(ctx, payload) },
	}
	listener.Run(ctx)
}

func (l *Listener) onConnected() {
	slog.Info("broker: listening for the other pods' secret rereads", "channel", Channel)
	if l.OnConnected != nil {
		l.OnConnected()
	}
}

// notified rereads the secret one notification names, on the listener's goroutine. A payload this
// build cannot read, and a Refresh that fails, are each dropped with one WARN and nothing else: a
// notification is a hint to read a secret again, so there is nothing to retry and nobody to
// answer. A Refresh that answers nil is a reread that ran, and writes one ReadMessage line naming
// the secret, the sender and CauseFanOut. A name the policy refuses is such a reread: RefreshOne
// answers it with a Lookup carrying the reason and a nil error, and the Refresh this package is
// given (cmd/cipherd's peerReread) discards the Lookup and answers nil, so the policy's own refusal
// line records the refusal and ReadMessage the read. Neither WARN line carries the payload's own
// text, which an unreadable payload makes arbitrary bytes, and each names the fan-out rather than
// repeating the HTTP reread's own "broker: reread secret failed", so a reader filtering on that
// line still reads one pod's own request path alone.
func (l *Listener) notified(ctx context.Context, payload string) {
	note, err := parse(payload)
	if err != nil {
		slog.Warn("broker: dropped an unreadable secret-reread notification", "error", err, "payload_bytes", len(payload))
		return
	}
	if note.Sender == l.Sender {
		return
	}
	refresh, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	if err := l.Refresh(refresh, note.Name); err != nil {
		slog.Warn("broker: a notification's reread of a secret did not run", "secret", note.Name, "sender", note.Sender, "error", err)
		return
	}
	slog.Info(ReadMessage, "secret", note.Name, "sender", note.Sender, "cause", CauseFanOut)
}
