package main

import (
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
)

type relayLiveSocketState struct {
	session    string
	arm        listenertest.SocketCheck
	completion *listenertest.SocketCheck
	result     *listenertest.SocketCheck
	exited     bool
	expectExit bool
}

type relayLiveDriver struct {
	now      time.Time
	phaseAt  time.Time
	sockets  map[uint64]*relayLiveSocketState
	pending  map[uint64]uint64
	terminal error
	stepping bool
	calling  bool
}

func newRelayLiveDriver(at time.Time) *relayLiveDriver {
	return &relayLiveDriver{now: at, sockets: make(map[uint64]*relayLiveSocketState), pending: make(map[uint64]uint64)}
}

func (d *relayLiveDriver) stop(err error) {
	if d.terminal == nil {
		d.terminal = err
	}
}

func (d *relayLiveDriver) idle() error {
	if d.stepping || d.calling || len(d.pending) != 0 {
		return fmt.Errorf("lifecycle operation in flight: step=%t call=%t pending=%v", d.stepping, d.calling, d.pending)
	}
	return nil
}

func (d *relayLiveDriver) beginCall() error {
	if err := d.idle(); err != nil {
		return err
	}
	d.calling = true
	return nil
}

func (d *relayLiveDriver) beginStep() error {
	if d.terminal != nil {
		return fmt.Errorf("lifecycle driver stopped: %w", d.terminal)
	}
	if err := d.idle(); err != nil {
		return err
	}
	at := d.now.Add(time.Second)
	for id, socket := range d.sockets {
		if socket.exited {
			continue
		}
		for _, due := range []time.Time{socket.arm.NextWatch, socket.arm.NextExpiry} {
			if !due.IsZero() && due.Before(at) {
				return fmt.Errorf("step to %s would skip socket %d's timer at %s", at, id, due)
			}
		}
	}
	d.stepping = true
	return nil
}

func (d *relayLiveDriver) phase(at time.Time, expiry bool) error {
	if !d.stepping || len(d.pending) != 0 {
		return fmt.Errorf("a clock phase cannot start before the preceding work settles: %v", d.pending)
	}
	if !at.Equal(d.now.Add(time.Second)) {
		return fmt.Errorf("lifecycle step from %s to %s is not one second", d.now, at)
	}
	d.phaseAt = at
	for id, socket := range d.sockets {
		if socket.exited {
			continue
		}
		due := socket.arm.NextWatch
		if expiry {
			due = socket.arm.NextExpiry
		}
		if due.IsZero() || due.After(at) {
			continue
		}
		if !due.Equal(at) {
			return fmt.Errorf("step to %s would skip socket %d's timer at %s", at, id, due)
		}
		d.pending[id] = socket.arm.Ordinal
		socket.completion = nil
	}
	return nil
}

func (d *relayLiveDriver) endStep(at time.Time) {
	d.now = at
	d.stepping = false
}

func (d *relayLiveDriver) add(event listenertest.Event) error {
	if event.Kind != listenertest.EventSocketCheckArmed || event.SocketID == 0 || event.Socket == nil || event.Socket.Ordinal != 1 {
		return fmt.Errorf("socket opened without its first instance-qualified arm: %+v", event)
	}
	if _, exists := d.sockets[event.SocketID]; exists {
		return fmt.Errorf("socket instance %d was opened twice", event.SocketID)
	}
	if !event.Socket.At.Equal(d.now) {
		return fmt.Errorf("socket %d armed at %s, want %s", event.SocketID, event.Socket.At, d.now)
	}
	d.sockets[event.SocketID] = &relayLiveSocketState{session: event.SessionID, arm: *event.Socket}
	return nil
}

func (d *relayLiveDriver) observe(event listenertest.Event) error {
	switch event.Kind {
	case listenertest.EventSocketCheckArmed, listenertest.EventSocketCheckCompleted, listenertest.EventSocketWatchExited:
	default:
		return nil
	}
	socket := d.sockets[event.SocketID]
	if socket == nil || event.Socket == nil || event.SessionID != socket.session {
		return fmt.Errorf("event names an untracked socket instance: %+v", event)
	}
	if socket.exited {
		return nil
	}
	ordinal, pending := d.pending[event.SocketID]
	switch event.Kind {
	case listenertest.EventSocketCheckCompleted:
		if !pending || event.Socket.Ordinal != ordinal || socket.completion != nil || !event.Socket.At.Equal(d.phaseAt) {
			return fmt.Errorf("unexpected socket completion: %+v; pending %v", event, d.pending)
		}
		socket.completion = event.Socket
		switch event.Socket.Outcome {
		case "completed":
		case "context-ended", "broker-unavailable":
			d.stop(fmt.Errorf("socket %d check %d ended %s", event.SocketID, ordinal, event.Socket.Outcome))
		default:
			return fmt.Errorf("socket %d has unknown check outcome %q", event.SocketID, event.Socket.Outcome)
		}
		if event.Socket.Code != 0 {
			socket.result = event.Socket
		}
	case listenertest.EventSocketCheckArmed:
		if !pending || socket.completion == nil || socket.completion.Code != 0 || event.Socket.Ordinal != ordinal+1 || !event.Socket.At.Equal(d.phaseAt) {
			return fmt.Errorf("unexpected socket rearm: %+v; pending %v", event, d.pending)
		}
		socket.arm = *event.Socket
		delete(d.pending, event.SocketID)
	case listenertest.EventSocketWatchExited:
		if pending {
			if socket.completion == nil || event.Socket.Ordinal != ordinal || socket.completion.Code == 0 ||
				!event.Socket.At.Equal(socket.completion.At) || event.Socket.Code != socket.completion.Code ||
				event.Socket.Reason != socket.completion.Reason || event.Socket.Outcome != socket.completion.Outcome {
				return fmt.Errorf("socket %d exited before its pending check completed: %+v", event.SocketID, event)
			}
		} else if !socket.expectExit {
			return fmt.Errorf("socket %d exited unexpectedly: %+v", event.SocketID, event)
		}
		socket.exited = true
		delete(d.pending, event.SocketID)
	}
	return nil
}
