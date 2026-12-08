// Package reread carries one secret's reread from the broker pod that was asked for it to every
// other pod serving the same database, over Postgres LISTEN/NOTIFY. The pod that handles
// POST /v1/secrets/{name}/reread rereads that one name at once, and this fan-out tells its peers to
// read that same name, so a retag that narrows who may have a secret reaches the fleet within
// seconds, without waiting for the next scheduled full load.
//
// The two halves are deliberately apart: Notifier is the sending half, which cmd/cipherd hands the
// HTTP layer, and Listener is the receiving half, which it registers on the process's one listener
// hub for the life of the process. Neither imports internal/cipher/api or internal/cipher/policy;
// the caller wires a reread function in, so this package can be tested against a real database
// with no secret store anywhere near it.
package reread

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pglisten"
)

// Channel is the Postgres channel both halves speak on, and the one place its name is written.
// pglisten.Listener splices its Channels into a listen statement as written, so a channel name
// may only ever be a compile-time constant of the package that listens on it - never a value
// read from a database, a request or the environment, which would be a statement a caller wrote.
const Channel = "broker_secret_reread"

// refreshTimeout bounds the reread one notification drives. The reread worker runs one at a time,
// in arrival order, and the notifications behind it wait, so the reread cannot be left to run for
// as long as the process does: a store that accepts the connection and never answers would stop
// the fan-out for this pod entirely. Thirty seconds is long enough for a reread that waits out a
// full policy reload holding the writer lock and then reads one secret, and a reread that needs
// more than that is one the operation fences' catch-up and the pod's scheduled load backstop.
const refreshTimeout = 30 * time.Second

// ReadMessage is the line a pod logs once it has run the reread of a secret a peer fanned out to
// it, and CauseFanOut the cause it names. A pod reads a secret again for one of three reasons: its
// own POST /v1/secrets/{name}/reread, this fan-out, or its own policy reload. Each counts in
// broker_policy_store_reads_total (policy.NewStoreReads), a reread of either kind as a
// read="describe" and a reload as a read="list" (with a describe for each name it re-describes),
// and neither the route nor the reload logs a line for a read that ran, so this line is what tells
// a reader which of a pod's reads a peer fanned out to it. It is written for every Refresh that
// answers nil (notified), a name the policy refuses included. Nothing but the cause is new: the
// read itself is the Listener's Refresh.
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
// knows at what level to say that the peers did not hear it. Their operation fences' catch-up,
// reconnect head checks and the fleet's scheduled load remain the backstop.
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

// Listener is the receiving half: a subscriber on Channel, registered on the process's one
// listener hub (Register), which rereads every secret another pod announces.
type Listener struct {
	// Sender is this process's own sender id, the one its Notifier stamps on what it sends.
	// Postgres delivers a notification to every session listening on the channel, the one this
	// process holds included - the LISTEN connection is not the connection that ran pg_notify -
	// so a notification this id sent is this pod's own reread coming back, and is dropped.
	Sender string
	// Refresh rereads one secret. It is (*policy.Current).RefreshOne without its Lookup, kept a
	// plain function field so this package imports no policy: the fan-out decides nothing about
	// a secret, it only says which name to read again.
	//
	// A reread this drives never notifies. The fan-out is one hop by construction - only a
	// caller of the HTTP reread sends, and a notification's reread sends nothing - so no
	// notification can come back round, and nothing here needs to recognize or break a cycle.
	Refresh func(ctx context.Context, name string) error
	// OnConnected, when set, runs on the hub's goroutine after every successful LISTEN, the first
	// one included, beside the line onConnected logs. It is how a caller learns that this process
	// is listening on Channel rather than merely about to be, which a hook on the dial could not
	// say: pglisten.Listener runs its LISTEN statement after Dial has returned. cmd/cipherd waits
	// on it before it binds, so that a pod the load balancer can reach is one a peer's reread can
	// reach, and this package's own test uses it to know its listener's session is listening
	// before it sends the notification that session must not miss. It must not block: every
	// channel of the hub waits behind it.
	OnConnected func()
}

// queueLength bounds the rereads waiting for the worker (Register): a notification that finds it
// full is dropped with one WARN, as an unreadable one is, and the dropped name is caught up by the
// operation fences' catch-up and the fleet's scheduled load, the fan-out's documented backstop.
const queueLength = 256

// Register puts the receiving half on hub, before hub's Run: a handler for Channel that parses
// each notification, drops the ones this process sent (Sender) and queues the rest without
// blocking, an OnConnected callback (onConnected), and one worker goroutine that runs the queued
// rereads in arrival order until ctx ends, each bounded by refreshTimeout. The hub's callbacks
// never wait on a reread, so a slow reread holds no other channel of the process, the policy
// head's hints among them, and no ping. It answers a channel closed once the worker has stopped.
func (l *Listener) Register(ctx context.Context, hub *pglisten.Hub) <-chan struct{} {
	queue := make(chan notification, queueLength)
	hub.Handle(Channel, func(payload string) { l.enqueue(queue, payload) })
	hub.OnConnected(l.onConnected)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-ctx.Done():
				return
			case note := <-queue:
				l.notified(ctx, note)
			}
		}
	}()
	return stopped
}

// enqueue is the hub's handler for one notification on Channel, on the hub's goroutine: a payload
// this build cannot read is dropped with one WARN, one this process sent is dropped, and any other
// is queued for the worker, or dropped with one WARN when the queue is full. It never blocks.
func (l *Listener) enqueue(queue chan<- notification, payload string) {
	note, err := parse(payload)
	if err != nil {
		slog.Warn("broker: dropped an unreadable secret-reread notification", "error", err, "payload_bytes", len(payload))
		return
	}
	if note.Sender == l.Sender {
		return
	}
	select {
	case queue <- note:
	default:
		slog.Warn("broker: secret-reread queue is full. The notification was dropped. Fenced catch-up and shared scheduled loads remain active", "secret", note.Name, "sender", note.Sender, "queued", queueLength)
	}
}

// onConnected logs that the listener has its connection and calls OnConnected, the caller's
// nonblocking callback. The broker's shared hub separately wakes the policy's head follower after
// each LISTEN, the first included, so a notification lost while the connection was down costs a
// head check, not an unconditional whole-namespace read on every pod. Operation fences' catch-up
// and the fleet's scheduled load remain the backstop for a differing view.
func (l *Listener) onConnected() {
	slog.Info("broker: listening for the other pods' secret rereads", "channel", Channel)
	if l.OnConnected != nil {
		l.OnConnected()
	}
}

// notified rereads the secret one queued notification names, on the reread worker's goroutine.
// A Refresh that fails is dropped with one WARN and nothing else: a notification is a hint to read
// a secret again, so there is nothing to retry and nobody to answer. A Refresh that answers nil is
// a reread that ran, and writes one ReadMessage line naming the secret, the sender and
// CauseFanOut. A name the policy refuses is such a reread: RefreshOne answers it with a Lookup
// carrying the reason and a nil error, and the Refresh this package is given (cmd/cipherd's
// peerReread) discards the Lookup and answers nil, so the policy's own refusal line records the
// refusal and ReadMessage the read. Neither WARN line carries the payload's own text, which an
// unreadable payload makes arbitrary bytes, and each names the fan-out rather than repeating the
// HTTP reread's own "broker: reread secret failed", so a reader filtering on that line still reads
// one pod's own request path alone.
func (l *Listener) notified(ctx context.Context, note notification) {
	refresh, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	if err := l.Refresh(refresh, note.Name); err != nil {
		slog.Warn("broker: a notification's reread of a secret did not run", "secret", note.Name, "sender", note.Sender, "error", err)
		return
	}
	slog.Info(ReadMessage, "secret", note.Name, "sender", note.Sender, "cause", CauseFanOut)
}
