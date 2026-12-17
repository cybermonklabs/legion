package entitlement

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pglisten"
)

// Channel is the Postgres channel on which one broker process tells the others to read a roster
// group again, and the one place its name is written. pglisten.Listener splices its Channels into
// a listen statement as written, so a channel name is only ever a compile-time constant.
const Channel = "broker_entitlement_reread"

// rereadNotification is what one announcement sends: the group, and the sender id of the process
// that sent it, so a process can tell its own announcement from another's.
type rereadNotification struct {
	Group  string `json:"group"`
	Sender string `json:"sender"`
}

// Execer is the one call the sending half makes: a pool's own Exec, or a transaction's.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Notifier answers the function that tells every other broker process serving db's database to
// read group again (Config.Notify), stamped with this process's sender id. The statement is
// parameterized, so a group named in a push reaches Postgres as a value. A failure is returned:
// this process has read the group, and the others read it at their next full read.
func Notifier(db Execer, sender string) func(ctx context.Context, group string) error {
	return func(ctx context.Context, group string) error {
		payload, err := json.Marshal(rereadNotification{Group: group, Sender: sender})
		if err != nil {
			return fmt.Errorf("render the entitlement reread of %s: %w", group, err)
		}
		if _, err := db.Exec(ctx, `select pg_notify($1, $2)`, Channel, string(payload)); err != nil {
			return fmt.Errorf("tell the other broker processes to reread %s: %w", group, err)
		}
		return nil
	}
}

// Listener is the receiving half: one LISTEN connection of its own on Channel, which runs Reread
// for every group another process announces.
type Listener struct {
	// Sender is this process's own sender id, the one its Notifier stamps. Postgres delivers a
	// notification to every listening session, this process's own included, so one this id sent
	// is this process's own reread coming back, and is dropped.
	Sender string
	// Dial opens the LISTEN connection: (*store.Store).Listener.
	Dial func(ctx context.Context) (*pgx.Conn, error)
	// Reread reads one group again: View.Reread, which bounds its own reads and notifies no one,
	// so an announcement never comes back round.
	Reread func(ctx context.Context, group string)
	// OnConnected, when set, runs on the listener's goroutine after every successful LISTEN, the
	// first one included: how a caller learns this process is listening rather than about to be.
	OnConnected func()
}

// Run listens until ctx ends, redialing on every failure (pglisten.Listener). An announcement
// sent while it had no connection is lost; the view's hourly full read is the backstop for it.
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
	slog.Info("broker: listening for the other processes' entitlement rereads", "channel", Channel)
	if l.OnConnected != nil {
		l.OnConnected()
	}
}

// notified runs the reread one announcement names, on the listener's goroutine. A payload this
// build cannot read is dropped with one line that carries none of its bytes.
func (l *Listener) notified(ctx context.Context, payload string) {
	var note rereadNotification
	if err := json.Unmarshal([]byte(payload), &note); err != nil || note.Group == "" {
		slog.Warn("broker: dropped an unreadable entitlement reread notification", "payload_bytes", len(payload))
		return
	}
	if note.Sender == l.Sender {
		return
	}
	l.Reread(ctx, note.Group)
}
