// Package reread carries one secret's reread from the broker pod that was asked for it to every
// other pod serving the same database, over Postgres LISTEN/NOTIFY. A reread is how a write to
// the secret store reaches the broker before its next policy reload: the pod that handles
// POST /v1/secrets/{name}/reread rereads that one name at once, and until this fan-out existed
// every other pod went on serving the old tags for up to a reload interval. A retag that narrows
// who may have a secret is therefore enforced fleet-wide within seconds rather than at each pod's
// next five-minute reload.
//
// Notifier sends, and Register attaches the receiving worker to the process's shared
// pglisten.Hub. The worker rereads secrets in order without holding up that Hub's other
// channels. Neither half imports the API or policy; the caller supplies the reread function.
package reread

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pglisten"
)

// Channel is the Postgres channel both halves speak on, and the one place its name is written.
// pglisten.Listener splices its Channels into a listen statement as written, so a channel name
// may only ever be a compile-time constant of the package that listens on it - never a value
// read from a database, a request or the environment, which would be a statement a caller wrote.
const Channel = "broker_secret_reread"

// refreshTimeout bounds the reread one notification drives, so a store that never answers
// cannot hold every queued secret indefinitely. The five-minute reload remains the
// backstop for a reread that cannot finish within this bound.
const refreshTimeout = 30 * time.Second

// ReadMessage is the line a pod logs once it has run the reread of a secret a peer fanned out to
// it, and CauseFanOut the cause it names. A pod reads a secret again for one of three reasons: its
// own POST /v1/secrets/{name}/reread, this fan-out, or its own policy reload. Each counts in
// broker_policy_store_reads_total (policy.NewStoreReads), a reread of either kind as a
// read="describe" and a reload as a read="list" (with a describe for each name it re-describes),
// and neither the route nor the reload logs a line for a read that ran, so this line is what tells
// a reader which of a pod's reads a peer fanned out to it. It is written for every Refresh that
// answers nil (notified), a name the policy refuses included. Nothing but the cause is new: the
// read itself is the worker's Refresh.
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

// marshal renders the payload one reread sends.
func marshal(name, sender string) (string, error) {
	payload, err := json.Marshal(notification{Name: name, Sender: sender})
	if err != nil {
		return "", fmt.Errorf("render the secret-reread notification of %s: %w", name, err)
	}
	return string(payload), nil
}

// parse reads a payload back, refusing one that is not this package's own JSON object or that
// names no secret. A notification naming no sender is kept: it can only come from a process that
// is not this build, and dropping the reread would be worse than running it.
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

// Execer is the one call the sending half makes: the shared pool's own Exec, or a transaction's.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Notifier answers the function that tells every other pod to reread name: cmd/cipherd makes one
// from the shared pool and this process's own sender id and hands it to the HTTP layer, which
// calls it after a reread of its own. The statement is parameterized, so no caller's secret name
// reaches Postgres as text of a statement.
//
// A failure is returned rather than logged, because what a failed fan-out means belongs to the
// caller: the pod's own reread has already happened and its answer stands, and only the caller
// knows at what level to say that the other pods will not learn of it before their next reload.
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

// Worker runs one secret reread at a time, coalescing names still queued in their
// first-pending order. A notification received during a reread queues one further pass:
// that hint may describe a write the current pass did not see.
type Worker struct {
	hub     *pglisten.Hub
	sender  string
	refresh func(context.Context, string) error
	wake    chan struct{}

	mu      sync.Mutex
	queue   []notification
	pending map[string]struct{}
	stopped bool
}

// Register attaches the secret channel to hub before Run. Its callback only decodes
// and queues names; it never reads the store. Own-sender hints are suppressed here so
// they cannot displace a peer's pending reread. A peer refresh never notifies again.
// Register every other channel and readiness hook before calling the returned Run.
func Register(hub *pglisten.Hub, sender string, refresh func(context.Context, string) error) *Worker {
	w := &Worker{
		hub: hub, sender: sender, refresh: refresh,
		wake: make(chan struct{}, 1), pending: make(map[string]struct{}),
	}
	hub.Handle(Channel, w.enqueue)
	hub.OnConnected(func() {
		// Reconnect catches nothing up: the five-minute reload covers lost secret hints.
		slog.Info("broker: listening for the other pods' secret rereads", "channel", Channel)
	})
	return w
}

// Run runs the shared Hub beside the ordered worker until ctx ends, then waits for
// the current reread to return. Queued names are released on shutdown, not run.
func (w *Worker) Run(ctx context.Context) {
	done := make(chan struct{})
	go func() { defer close(done); w.run(ctx) }()
	w.hub.Run(ctx)
	<-done
}

func (w *Worker) enqueue(payload string) {
	note, err := parse(payload)
	if err != nil {
		slog.Warn("broker: dropped an unreadable secret-reread notification", "error", err, "payload_bytes", len(payload))
		return
	}
	if note.Sender == w.sender {
		return
	}
	w.mu.Lock()
	if !w.stopped {
		if _, queued := w.pending[note.Name]; !queued {
			w.pending[note.Name] = struct{}{}
			w.queue = append(w.queue, note)
		}
	}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *Worker) run(ctx context.Context) {
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.stopped = true
		w.queue, w.pending = nil, nil
	}()
	for {
		w.mu.Lock()
		if ctx.Err() != nil {
			w.mu.Unlock()
			return
		}
		if len(w.queue) == 0 {
			w.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-w.wake:
			}
			continue
		}
		note := w.queue[0]
		w.queue[0] = notification{}
		w.queue = w.queue[1:]
		delete(w.pending, note.Name)
		w.mu.Unlock()
		w.notified(ctx, note)
	}
}

// notified preserves the fan-out's WARN and INFO lines. Neither warning includes raw
// payload text. A policy refusal that Refresh reports with nil is still a read that ran.
func (w *Worker) notified(ctx context.Context, note notification) {
	refresh, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	if err := w.refresh(refresh, note.Name); err != nil {
		slog.Warn("broker: a notification's reread of a secret did not run", "secret", note.Name, "sender", note.Sender, "error", err)
		return
	}
	slog.Info(ReadMessage, "secret", note.Name, "sender", note.Sender, "cause", CauseFanOut)
}
