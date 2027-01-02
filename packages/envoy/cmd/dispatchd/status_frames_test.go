//go:build testhooks

package main

import (
	"fmt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
)

const (
	roomMessageSync           = 0
	roomMessageAwareness      = 1
	roomMessageAuth           = 2
	roomMessageQueryAwareness = 3
	roomMessageStateless      = 5
	roomMessageSyncStatus     = 8
)

const (
	roomAuthToken            = 0
	roomAuthPermissionDenied = 1
	roomAuthAuthenticated    = 2
)

type roomFrame struct {
	document  string
	kind      uint64
	syncKind  uint64
	applied   bool
	stateless string
	scope     string
}

func (frame roomFrame) answeredWithStatus() bool {
	return frame.kind == roomMessageSync && (frame.syncKind == ygsync.MsgSyncStep2 || frame.syncKind == ygsync.MsgUpdate)
}

func readRoomFrame(message []byte) (roomFrame, error) {
	decoder := encoding.NewDecoder(message)
	document, err := decoder.ReadVarString()
	if err != nil {
		return roomFrame{}, fmt.Errorf("read the document's name: %w", err)
	}
	kind, err := decoder.ReadVarUint()
	if err != nil {
		return roomFrame{}, fmt.Errorf("read the message type: %w", err)
	}
	frame := roomFrame{document: document, kind: kind}
	switch kind {
	case roomMessageSync:
		if frame.syncKind, err = decoder.ReadVarUint(); err != nil {
			return roomFrame{}, fmt.Errorf("read the sync message's kind: %w", err)
		}
		switch frame.syncKind {
		case ygsync.MsgSyncStep1, ygsync.MsgSyncStep2, ygsync.MsgUpdate:
		default:
			return roomFrame{}, fmt.Errorf("a sync message of kind %d, which is no SyncStep1, SyncStep2 or Update", frame.syncKind)
		}
		if _, err := decoder.ReadVarBytes(); err != nil {
			return roomFrame{}, fmt.Errorf("read the payload of a sync message of kind %d: %w", frame.syncKind, err)
		}
	case roomMessageAwareness:
		update, err := decoder.ReadVarBytes()
		if err != nil {
			return roomFrame{}, fmt.Errorf("read the awareness update: %w", err)
		}
		if err := readAwarenessUpdate(update); err != nil {
			return roomFrame{}, fmt.Errorf("read the awareness update: %w", err)
		}
	case roomMessageAuth:
		authKind, err := decoder.ReadVarUint()
		if err != nil {
			return roomFrame{}, fmt.Errorf("read the auth message's kind: %w", err)
		}
		switch authKind {
		case roomAuthToken, roomAuthPermissionDenied, roomAuthAuthenticated:
		default:
			return roomFrame{}, fmt.Errorf("an auth message of kind %d, which is no token, refusal or grant", authKind)
		}
		text, err := decoder.ReadVarString()
		if err != nil {
			return roomFrame{}, fmt.Errorf("read the text of an auth message of kind %d: %w", authKind, err)
		}
		if authKind == roomAuthAuthenticated {
			frame.scope = text
		}
	case roomMessageQueryAwareness:
	case roomMessageStateless:
		if frame.stateless, err = decoder.ReadVarString(); err != nil {
			return roomFrame{}, fmt.Errorf("read the stateless payload: %w", err)
		}
	case roomMessageSyncStatus:
		flag, err := decoder.ReadVarUint()
		if err != nil {
			return roomFrame{}, fmt.Errorf("read the SyncStatus's flag: %w", err)
		}
		if flag > 1 {
			return roomFrame{}, fmt.Errorf("a SyncStatus whose flag is %d, which is neither 1, applied, nor 0, not applied", flag)
		}
		frame.applied = flag == 1
	default:
		return roomFrame{}, fmt.Errorf("a message of type %d, which no document socket carries", kind)
	}
	if left := decoder.Remaining(); left > 0 {
		return roomFrame{}, fmt.Errorf("%d bytes after the body of a message of type %d", left, kind)
	}
	return frame, nil
}

func readAwarenessUpdate(update []byte) error {
	decoder := encoding.NewDecoder(update)
	clients, err := decoder.ReadVarUint()
	if err != nil {
		return fmt.Errorf("read the count of clients: %w", err)
	}
	for client := range clients {
		if _, err := decoder.ReadVarUint(); err != nil {
			return fmt.Errorf("read the ID of client %d of %d: %w", client+1, clients, err)
		}
		if _, err := decoder.ReadVarUint(); err != nil {
			return fmt.Errorf("read the clock of client %d of %d: %w", client+1, clients, err)
		}
		if _, err := decoder.ReadVarString(); err != nil {
			return fmt.Errorf("read the state of client %d of %d: %w", client+1, clients, err)
		}
	}
	if left := decoder.Remaining(); left > 0 {
		return fmt.Errorf("%d bytes after the update's %d clients", left, clients)
	}
	return nil
}

type traceFrame struct {
	sent  bool
	frame roomFrame
}

type editState string

const (
	editAcknowledged editState = "acknowledged"
	editNotStored    editState = "not-stored"
	editNoAnswer     editState = "no-answer"
	editPending      editState = "pending"
)

func pairStatuses(trace []traceFrame, ended bool) ([]editState, error) {
	var states []editState
	var unpaired []int
	for index, message := range trace {
		switch {
		case message.sent && message.frame.answeredWithStatus():
			unpaired = append(unpaired, len(states))
			states = append(states, "")
		case !message.sent && message.frame.kind == roomMessageSyncStatus:
			if len(unpaired) == 0 {
				return nil, fmt.Errorf("message %d of the trace is a SyncStatus (applied %t) with no frame sent before it left to pair it with", index+1, message.frame.applied)
			}
			state := editNotStored
			if message.frame.applied {
				state = editAcknowledged
			}
			states[unpaired[0]] = state
			unpaired = unpaired[1:]
		}
	}
	for _, index := range unpaired {
		states[index] = editPending
		if ended {
			states[index] = editNoAnswer
		}
	}
	return states, nil
}
