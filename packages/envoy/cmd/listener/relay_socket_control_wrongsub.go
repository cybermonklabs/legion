package main

import (
	"fmt"
	"os"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// controlWrongSubscription is the planted defect of the live controls wrongsub and B_X, and is
// never merged: on a sub to the other session's relay subject of TestARelaySocketRefusesAnotherSessionsSubjects,
// B also subscribes that subject for this socket, flushes it before it answers
// subject_not_granted, and forwards what it hears through forward's normal filters.
func (socket *relaySocket) controlWrongSubscription(frame relayClientFrame) {
	if frame.Subject != bus.DeliverSubject("ses_live_someone_else") {
		return
	}
	conn := socket.sockets.client.Connection()
	sid := *frame.SID
	sub, err := conn.Subscribe(frame.Subject, func(msg *nats.Msg) { socket.forward(sid, msg) })
	if err != nil {
		socket.endNATS("control subscribe the refused other-session subject", err)
		return
	}
	if err := sub.SetPendingLimits(socket.sockets.pendingMsgs, socket.sockets.pendingBytes); err != nil {
		_ = sub.Unsubscribe()
		socket.endNATS("control bound the refused subscription", err)
		return
	}
	if err := conn.FlushTimeout(relaySocketFlushWait); err != nil {
		_ = sub.Unsubscribe()
		socket.endNATS("control flush the refused subscription", err)
		return
	}
	socket.subsMu.Lock()
	if socket.subs == nil {
		socket.subsMu.Unlock()
		_ = sub.Unsubscribe()
		return
	}
	socket.subs[sid] = sub
	socket.subsMu.Unlock()
	fmt.Fprintf(os.Stderr, "CONTROL wrongsub-subscribed session=%s subject=%s\n", socket.session, frame.Subject)
}
