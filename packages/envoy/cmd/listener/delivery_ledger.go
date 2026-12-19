package main

// The delivery ledger every lane asks before it delivers a pair (internal/dedupe): its timing, the
// ledger a pod starts with, and the wait for its connection.

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dedupe"
)

// deliveryHandlingLimit is the longest one durable message's handling may take while it holds a
// delivery-ledger attempt: its session read, its ledger calls, and, on the role lane, the
// forward's publish and its wait for the stream's acknowledgement (roleForwardTimeout). The
// delivery ledger's take-over age and the unplaceable deferrals' expiry
// (unplaceableDeferralExpiry) count on it.
const deliveryHandlingLimit = 30 * time.Second

// ledgerTakeoverMargin is how much longer than one message's handling (deliveryHandlingLimit) a
// pod waits on another pod's unresolved delivery attempt before it takes the attempt over: the
// other pod may still be settling it until then, and after it, that pod died without resolving it.
const ledgerTakeoverMargin = 5 * time.Second

// ledgerReconnectWait bounds how long the durable lane waits for the delivery ledger's connection
// to come back, to ask the ledger once more, before it NAKs the message for durableRetryDelay;
// ledgerReconnectPoll is how often that wait reads the connection (ledgerConnected).
const (
	ledgerReconnectWait = 5 * time.Second
	ledgerReconnectPoll = 50 * time.Millisecond
)

// ledgerConnected is the delivery handler's ledgerReconnected over the connection of the lease
// current answers, the lease the pod holds or stands by under now (podLease in main): the
// connection the listener state bucket, and so the shared ledger on it (leaseLedger), is on. It
// waits, polling, until that connection is connected, for at most ledgerReconnectWait and while
// ctx lasts. Each poll reads the lease and its bucket's handle afresh (lease.bucket), so it waits
// for the connection the lease dialled again once nats.go closed the old one for good (newLease's
// reopen), and for the lease a pod joined after it started without one (joinDeliveryLease). A pod
// with no lease yet keeps its ledger in process (dedupe.Joining), which asks nothing of a
// connection, so it waits for none and answers false at the bound. An edge listener dials no
// lease connection and its ledger stays in process, so it has none to wait for (current nil, and
// nil).
func ledgerConnected(current func() *lease) func(ctx context.Context) bool {
	if current == nil {
		return nil
	}
	connected := func() bool {
		l := current()
		return l != nil && l.bucket().Conn().IsConnected()
	}
	return func(ctx context.Context) bool {
		ctx, cancel := context.WithTimeout(ctx, ledgerReconnectWait)
		defer cancel()
		poll := time.NewTicker(ledgerReconnectPoll)
		defer poll.Stop()
		for !connected() {
			select {
			case <-ctx.Done():
				return connected()
			case <-poll.C:
			}
		}
		return true
	}
}

// newDeliveryLedger makes the delivery ledger every lane asks before it forwards a role-lane
// message to a session, reports a refusal of one, or gives an unplaceable delivery up: the
// `delivery.` keys of the listener state bucket, shared by every pod of machineID, under the
// lease's boot (leaseLedger). A listener with no lease (its NATS user lacks the grant for the
// bucket) is the machine's one deliverer and keeps the ledger in process, which a restart forgets,
// until it joins its machine's lease once a grant lets it open the bucket (joinDeliveryLease): the
// ledger is the shared one from then on, but for the pairs it delivered or attempted before, which
// it still answers from its own records for as long as each stops a delivery (dedupe.Joining).
// Such a listener's ledger is also returned as the *dedupe.Joining the lease's join hands the
// shared ledger to; a listener with a lease gets nil there, since it has none to join.
//
// A record is keyed by the envelope's dedupe key, not its event id: fan-out normalization can
// produce envelopes with one event id and distinct dedupe keys. Each forward is recorded as
// attempted before it is sent and as delivered once the stream acknowledges that it stored the
// forward, which is the whole of a forward's outcome (startRoleForward), so no pod of the machine
// forwards that pair again.
func newDeliveryLedger(deliveryLease *lease, machineID string, requestLimit time.Duration) (dedupe.Ledger, *dedupe.Joining) {
	if deliveryLease == nil {
		joining := dedupe.NewJoining(requestLimit + ledgerTakeoverMargin)
		return joining, joining
	}
	return leaseLedger(deliveryLease, machineID, requestLimit), nil
}

// leaseLedger is machineID's shared delivery ledger under l's boot (newDeliveryLedger), so a pod
// that takes the lease over neither forwards again what the pod before it delivered nor reports a
// refusal it already reported, and takes at once an attempt a former lease holder
// (lease.FormerHolder) only made. A former holder that released the lease is alive and its role
// lane is finishing the forward it had in flight, so on a pod that has held a term its attempt is
// deferred until ledgerFormerSettle after that term's acquisition, to let it record, give up or
// report that forward; a holder taken over by force, and every former holder on a pod that never
// held a term, is taken over at once. Another pod's young attempt is otherwise deferred until it
// is requestLimit and ledgerTakeoverMargin old.
func leaseLedger(l *lease, machineID string, requestLimit time.Duration) *dedupe.KV {
	return dedupe.NewKV(l.bucket, dedupe.KVConfig{
		Durable:       bus.ListenerDurable(machineID),
		Boot:          l.boot,
		TakeoverAfter: requestLimit + ledgerTakeoverMargin,
		GoneBoot:      l.FormerHolder,
	})
}
