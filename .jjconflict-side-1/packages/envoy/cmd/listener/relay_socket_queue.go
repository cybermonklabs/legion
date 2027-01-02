package main

import (
	"encoding/base64"
	"errors"
	"log/slog"
	"sync/atomic"

	"github.com/nats-io/nats.go"
)

const (
	relayHeaderBlockBytes = len("NATS/1.0\r\n\r\n")
	relayHeaderLineBytes  = len(": \r\n")
)

type queuedFrame struct {
	sid   int64
	msg   *nats.Msg
	bytes int
}

func (socket *relaySocket) enqueue(sid int64, msg *nats.Msg) {
	bytes := len(msg.Subject) + len(msg.Reply) + len(msg.Data)
	if len(msg.Header) > 0 {
		bytes += relayHeaderBlockBytes
	}
	for key, values := range msg.Header {
		for _, value := range values {
			bytes += len(key) + len(value) + relayHeaderLineBytes
		}
	}
	bytes = max(bytes, msg.Size())
	sockets := socket.sockets
	socket.queueMu.Lock()
	if socket.ended.Load() {
		socket.queueMu.Unlock()
		return
	}
	if socket.heldMsgs+1 > sockets.pendingMsgs || socket.heldBytes+bytes > sockets.pendingBytes {
		socket.queueMu.Unlock()
		socket.endSlowConsumer("it holds the most a socket holds for its client")
		return
	}
	if !reserveBytes(&socket.caller.buffered, bytes, sockets.callerBudget) {
		socket.queueMu.Unlock()
		socket.endSlowConsumer("its caller's sockets hold the most one caller's sockets hold together")
		return
	}
	if !reserveBytes(&sockets.buffered, bytes, sockets.budget) {
		socket.caller.buffered.Add(-int64(bytes))
		socket.queueMu.Unlock()
		socket.endSlowConsumer("the replica's sockets hold the most they hold together")
		return
	}
	socket.queue = append(socket.queue, queuedFrame{sid: sid, msg: msg, bytes: bytes})
	socket.heldMsgs++
	socket.heldBytes += bytes
	socket.queueMu.Unlock()
	select {
	case socket.wake <- struct{}{}:
	default:
	}
}

func reserveBytes(count *atomic.Int64, bytes int, bound int64) bool {
	for {
		held := count.Load()
		if held+int64(bytes) > bound {
			return false
		}
		if count.CompareAndSwap(held, held+int64(bytes)) {
			return true
		}
	}
}

func (socket *relaySocket) pump() {
	defer close(socket.pumped)
	for {
		select {
		case <-socket.done:
			return
		case <-socket.wake:
		}
		for {
			socket.queueMu.Lock()
			if socket.ended.Load() || len(socket.queue) == 0 {
				socket.queueMu.Unlock()
				break
			}
			next := socket.queue[0]
			socket.queue[0] = queuedFrame{}
			socket.queue = socket.queue[1:]
			socket.queueMu.Unlock()

			socket.remember(next.msg.Reply)
			headers := next.msg.Header
			if headers == nil {
				headers = nats.Header{}
			}
			err := socket.write(relayMsgFrame{
				Op: "msg", SID: next.sid, Subject: next.msg.Subject, Reply: next.msg.Reply, Headers: headers,
				Data: base64.StdEncoding.EncodeToString(next.msg.Data),
			})
			socket.settle(1, next.bytes)
			if err != nil {
				if !errors.Is(err, errRelaySocketEnded) {
					socket.sockets.logger.Warn("listener: the relay socket could not write a frame; it is closed",
						slog.String("session_id", socket.session), slog.String("error", err.Error()))
					socket.end(0, "")
				}
				return
			}
		}
	}
}

func (socket *relaySocket) settle(frames, bytes int) {
	socket.queueMu.Lock()
	socket.heldMsgs -= frames
	socket.heldBytes -= bytes
	socket.queueMu.Unlock()
	socket.caller.buffered.Add(-int64(bytes))
	socket.sockets.buffered.Add(-int64(bytes))
}

func (socket *relaySocket) drop() {
	socket.queueMu.Lock()
	frames, bytes := len(socket.queue), 0
	for _, frame := range socket.queue {
		bytes += frame.bytes
	}
	socket.queue = nil
	socket.queueMu.Unlock()
	socket.settle(frames, bytes)
}

func (socket *relaySocket) held() (int, int) {
	socket.queueMu.Lock()
	defer socket.queueMu.Unlock()
	return socket.heldMsgs, socket.heldBytes
}
