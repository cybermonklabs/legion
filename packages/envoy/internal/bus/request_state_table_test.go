//go:build testhooks

package bus

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestEachRequestFormAnswersEachConnectionEvent(t *testing.T) {
	t.Parallel()
	forms, events := stateForms(), stateEvents()
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			for _, event := range events {
				run := event.cell(form)
				if run == nil {
					continue
				}
				t.Run(event.name, func(t *testing.T) {
					t.Parallel()
					url := testnats.URL(t)
					rig := newStateRig(t, url)
					if form.rooms {
						rig.openRooms(t, url)
					}
					own, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t, ownWaitSpare()))
					defer cancel()
					run(&stateCell{rig: rig, form: form, own: own}, t)
				})
			}
		})
	}
}

type connectionEvent struct {
	name  string
	of    func(requestForm) bool
	run   func(*stateCell, *testing.T)
	rooms func(*stateCell, *testing.T)
}

func (e connectionEvent) cell(form requestForm) func(*stateCell, *testing.T) {
	if form.rooms {
		return e.rooms
	}
	if e.of != nil && !e.of(form) {
		return nil
	}
	return e.run
}

func stateEvents() []connectionEvent {
	return []connectionEvent{
		{name: "the reply arrives before any event", run: (*stateCell).replyArrives, rooms: (*stateCell).replyArrives},
		{name: "reply_already_queued_when_connection_is_lost", of: func(f requestForm) bool { return f.call != nil }, run: (*stateCell).replyAlreadyQueued},
		{name: "a drop that loses the reply, the reconnect held", run: (*stateCell).dropWithTheReconnectHeld, rooms: (*stateCell).roomsDropWithTheReconnectHeld},
		{name: "a drop that loses the reply, the reconnect and nats.go's callbacks held", run: (*stateCell).dropWithTheCallbacksHeld, rooms: (*stateCell).roomsDropWithTheCallbacksHeld},
		{name: "a reconnect in place after the reply was sent", run: (*stateCell).reconnectInPlace, rooms: (*stateCell).roomsReconnectInPlace},
		{name: "ForceReconnect", run: (*stateCell).forceReconnect, rooms: (*stateCell).roomsForceReconnect},
		{name: "a replacement", run: (*stateCell).replacement, rooms: (*stateCell).replacement},
		{name: "a close of a running client's connection", run: (*stateCell).closeOfARunningClientsConnection, rooms: (*stateCell).closeOfARunningClientsConnection},
		{name: "the client's own stop, the request cut off and one made after it", of: func(f requestForm) bool { return !f.unowned }, run: (*stateCell).ownStop, rooms: (*stateCell).roomsOwnStop},
		{name: "a close answer read in the request's own run, the connection still connected", of: func(f requestForm) bool { return f.onHandle && !f.unowned }, run: (*stateCell).closeAnswerInTheRequestsOwnRun},
		{name: "the flush of the confirmed publish failed by a drop", of: func(f requestForm) bool { return bool(f.flush) }, run: (*stateCell).flushFailedByADrop, rooms: (*stateCell).roomsFlushFailedByADrop},
		{name: "a ForceReconnect while the flush of the confirmed publish waits", of: func(f requestForm) bool { return bool(f.flush) }, run: (*stateCell).forceReconnectUnderTheFlush, rooms: (*stateCell).roomsForceReconnectUnderTheFlush},
		{name: "a request made while the connection is down", run: (*stateCell).madeWhileDown, rooms: (*stateCell).roomsMadeWhileDown},
		{name: "the caller's context ends first", run: (*stateCell).contextEndsFirst, rooms: (*stateCell).contextEndsFirst},
	}
}
