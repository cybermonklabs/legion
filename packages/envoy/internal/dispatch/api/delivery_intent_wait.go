package api

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// The answers' wait for the relay (dispatch://INFRA-7343, R5; plan v9, Decision 4 and W5).
//
// A request that opened a targeted attempt - a message's create to a target, a Retry of a mention
// and a Retry of a message - sends nothing itself: its write commits the attempt's delivery
// intent, and the outbox's relay sends it after the commit. So that such a request still answers
// the outcome its caller used to get, it waits for the relay's settle of that intent: it reads
// its attempt once after the commit (the relay may have settled it already), waits for the settle
// notice, for one second on the server's clock or for its own request to end, and answers the
// attempt as it then reads - the settled attempt, or pending.
//
// The relay runs in whichever process holds the outbox's hold, so the signal crosses processes:
// the relay's settle transaction ends with a NOTIFY on model.DeliverySettledChannel carrying the
// intent's id, and each envoy-dispatch registers one handler for that channel on its one shared
// LISTEN connection (Deps.Notices, the pglisten.Hub cmd/dispatch builds), which signals the
// waiting requests of that intent here. A LISTEN connection per waiting request would make the
// pool the bound of concurrent sends; this way the process holds the one connection it holds
// today, and each waiting request makes two point reads on the pool and holds no connection while
// it waits.
//
// A comment's create, a broadcast's create and an untargeted message answer at once and wait for
// nothing: no request of theirs is the one request of one attempt's outcome. postSystemMessage,
// which the outbox itself calls, writes an untargeted message and so never waits.
//
// A server with no hub (Deps.Notices nil: a process built without one, and every test server
// but those that set testServerOptions.relay or measure what their own connections send) answers
// the attempt its write committed, with no wait and no read of its own. Nothing could signal such
// a request, so a wait could only end at its bound, and a second of latency would buy an answer
// no notice can improve.

// relayOutcomeBound is how long a request waits for the relay to settle the intent its write
// committed, on the server's clock (server.clock): one second from the commit, as spec R5 asks.
const relayOutcomeBound = time.Second

// settleNotices holds this process's requests waiting for the relay to settle a delivery intent,
// by the intent's id. The hub handler registered in register signals the waiters of the intent
// each dispatch_delivery_settled notice names (settled), and its OnConnected callback signals
// every waiter (connected), because a notice sent while the hub had no connection reached nobody.
// Both run on the hub's one goroutine and never block.
type settleNotices struct {
	mu   sync.Mutex
	next uint64
	// waiting is the signal channel of each waiter, by intent id and then by the number
	// waitFor gave it, so a waiter is forgotten without touching the others of its intent.
	waiting map[string]map[uint64]chan struct{}
}

func newSettleNotices() *settleNotices {
	return &settleNotices{waiting: map[string]map[uint64]chan struct{}{}}
}

// waitFor registers one waiter for each of intents and answers the channel every notice of any
// of them signals, with a buffer of one so a signal is never lost and never blocks the hub, and
// the function that forgets the waiter, which its caller defers.
func (n *settleNotices) waitFor(intents []string) (<-chan struct{}, func()) {
	signal := make(chan struct{}, 1)
	n.mu.Lock()
	defer n.mu.Unlock()
	id := n.next
	n.next++
	for _, intent := range intents {
		waiters := n.waiting[intent]
		if waiters == nil {
			waiters = map[uint64]chan struct{}{}
			n.waiting[intent] = waiters
		}
		waiters[id] = signal
	}
	return signal, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		for _, intent := range intents {
			delete(n.waiting[intent], id)
			if len(n.waiting[intent]) == 0 {
				delete(n.waiting, intent)
			}
		}
	}
}

// settled signals every waiter of the intent one dispatch_delivery_settled notice named.
func (n *settleNotices) settled(intentID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, waiter := range n.waiting[intentID] {
		signal(waiter)
	}
}

// connected signals every waiter: the hub has LISTENed on a new connection, and Postgres replays
// no notification sent while it had none, so each waiting request reads its attempt again. A
// lost notice costs one read, not the answer.
func (n *settleNotices) connected() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, waiters := range n.waiting {
		for _, waiter := range waiters {
			signal(waiter)
		}
	}
}

// awaitRelayOutcome is the wait of a request whose answer is the relay's outcome of the attempt
// its write opened, run once that write has committed: it runs the afterDeliveryCommit seam,
// then reads the attempt through read until read reports it settled, a second has passed on the
// server's clock or the request has ended. read answers whether the attempt has settled and
// leaves the attempt it read where the route answers it from; a read that fails leaves the
// answer as the write committed it, since the write itself stands.
//
// intents are the delivery intents of that attempt, which the notices name: the one the write
// committed, or none for a Retry that resumed an attempt whose intent an earlier request of the
// same attempt committed, which this process cannot be signalled about and so answers at once.
//
// An attempt it reads settled is answered with the receipt the relay's settle appended for it
// among the events the request's write reached its audience through (relayReceipts,
// write_recipients), as the base's request answered with the receipt its own send wrote.
func (s *server) awaitRelayOutcome(
	ctx context.Context, write deliveryWrite, intents []string, read func(context.Context) (bool, error),
) {
	if s.afterDeliveryCommit != nil {
		s.afterDeliveryCommit(ctx, write)
	}
	if s.settleNotices == nil || len(intents) == 0 || ctx.Err() != nil {
		return
	}
	signal, forget := s.settleNotices.waitFor(intents)
	defer forget()
	bound := s.clock().NewTimer(relayOutcomeBound)
	defer bound.Stop()
	// answered reads the attempt once and reports whether the request may answer now.
	answered := func() bool {
		settled, err := read(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("dispatch: read the attempt a request waits for the relay to settle",
					"post_kind", write.PostKind, "post", write.PostID, "error", err)
			}
			return true
		}
		if settled {
			s.relayReceipts(ctx, write, intents)
		}
		return settled
	}
	for !answered() {
		select {
		case <-signal:
			// A settle notice of one of these intents, or the hub's new connection.
		case <-bound.C():
			// The bound: one last read, and the attempt as it stands is the answer.
			answered()
			return
		case <-ctx.Done():
			return
		}
	}
}

// relayReceipts names, among the events the request of ctx reached its audience through
// (events.ObserveCommittedID, which write_recipients reads), the receipt the relay's settle of each
// of intents appended (delivery_intents.receipt_event_id): one read by the intents' ids. A read
// that fails names none and marks the request's audience unknown, since a receipt it reached
// its audience through is then missing from the answer.
func (s *server) relayReceipts(ctx context.Context, write deliveryWrite, intents []string) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select receipt_event_id from delivery_intents
		where id = any($1::uuid[]) and receipt_event_id is not null
		order by receipt_event_id
	`, intents)
	if err == nil {
		var receipts []int64
		if receipts, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err == nil {
			for _, receipt := range receipts {
				events.ObserveCommittedID(ctx, receipt)
			}
			return
		}
	}
	partialWriteRecipients(ctx)
	if ctx.Err() == nil {
		slog.Warn("dispatch: read the receipts the relay appended for a waiting request",
			"post_kind", write.PostKind, "post", write.PostID, "error", err)
	}
}
