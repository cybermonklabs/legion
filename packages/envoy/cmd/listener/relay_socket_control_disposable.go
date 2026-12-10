package main

import (
	"fmt"
	"os"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// This file is disposable. The same listener binary serves every mode; only the
// environment passed to one listener process chooses a control.
const controlLiveModeEnv = "ENVOY_DISPOSABLE_RELAY_CONTROL"

func controlLiveReceiptWait() time.Duration {
	if os.Getenv(controlLiveModeEnv) == "framehold" {
		return 30 * time.Second
	}
	return relayReceiptWait
}

func (socket *relaySocket) controlLiveWrongSubscription(frame relayClientFrame) {
	if os.Getenv(controlLiveModeEnv) != "wrongsub" || frame.Subject != bus.DeliverSubject("ses_live_someone_else") {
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
	fmt.Fprintf(os.Stderr, "CONTROL wrongsub-subscribed session=%s subject=%s at=%s\n", socket.session, frame.Subject, time.Now().UTC().Format(time.RFC3339Nano))
}

// Only the first publish_not_granted is delayed, on its own goroutine. Earlier
// subject_not_granted answers stay synchronous and the socket reader stays free.
func (socket *relaySocket) controlLiveDelayRefusal(sid *int64, code string) bool {
	if os.Getenv(controlLiveModeEnv) != "framehold" || code != relayErrPublishNotGranted || !socket.controlRefusalHeld.CompareAndSwap(false, true) {
		return false
	}
	fmt.Fprintf(os.Stderr, "CONTROL publish-refusal-held session=%s hold=6s at=%s\n", socket.session, time.Now().UTC().Format(time.RFC3339Nano))
	go func() {
		timer := time.NewTimer(6 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-socket.done:
			return
		}
		// Call the original path again; the one-shot bit now prevents recursion.
		socket.refuse(sid, code)
	}()
	return true
}

// This call sits after the header, receipt and edge verdict checks in forward.
func (socket *relaySocket) controlLiveHoldFrame() bool {
	if os.Getenv(controlLiveModeEnv) != "framehold" {
		return true
	}
	if !socket.controlFrameHeld.CompareAndSwap(false, true) {
		return true
	}
	fmt.Fprintf(os.Stderr, "CONTROL frame-held session=%s hold=16s at=%s\n", socket.session, time.Now().UTC().Format(time.RFC3339Nano))
	timer := time.NewTimer(16 * time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
		fmt.Fprintf(os.Stderr, "CONTROL frame-released session=%s at=%s\n", socket.session, time.Now().UTC().Format(time.RFC3339Nano))
		return true
	case <-socket.done:
		return false
	}
}
