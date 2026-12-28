//go:build envoyharnessdrop

package main

import (
	"log/slog"
	"os"
	"strconv"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/harnessdrop"
)

const faultDropAfterStorageEnabled = true

var harnessDropEveryBuild = "100"

var harnessStoredDiscards = struct {
	mu        sync.Mutex
	every     uint64
	seen      uint64
	decisions map[harnessStoredDelivery]bool
}{every: parseHarnessDropEvery(harnessDropEveryBuild)}

type harnessStoredDelivery struct {
	sessionID string
	streamID  string
	seq       uint64
}

func parseHarnessDropEvery(value string) uint64 {
	every, err := strconv.ParseUint(value, 10, 64)
	if err != nil || every == 0 {
		panic("main.harnessDropEveryBuild is " + strconv.Quote(value) + ", which is no positive count")
	}
	return every
}

func faultDropAfterStorage(m *sessionRelays, sessionID, streamID string, msg bus.SessionMessage) bool {
	if streamID == "" || msg.StreamSeq == 0 || !harnessdrop.Droppable(sessionID, harnessdrop.Control(msg.Data)) {
		return false
	}
	key := harnessStoredDelivery{sessionID: sessionID, streamID: streamID, seq: msg.StreamSeq}
	state := &harnessStoredDiscards
	state.mu.Lock()
	selected, seen := state.decisions[key]
	if !seen {
		state.seen++
		selected = state.seen%state.every == 0
		if state.decisions == nil {
			state.decisions = make(map[harnessStoredDelivery]bool)
		}
		state.decisions[key] = selected
	}
	state.mu.Unlock()
	if !selected {
		return false
	}
	err := msg.Ack()
	failure := ""
	if err != nil {
		failure = err.Error()
	}
	processID := ""
	if m.log != nil {
		processID = m.log.processID
	} else {
		processID = strconv.Itoa(os.Getpid())
	}
	m.logger.Info("envoy harness discarded stored delivery",
		slog.String("process_id", processID),
		slog.String("session_id", sessionID),
		slog.String("stream_id", streamID),
		slog.Uint64("stream_seq", msg.StreamSeq),
		slog.String("subject", msg.Subject),
		slog.Time("stored_at", msg.StoredAt),
		slog.Uint64("delivered", msg.Delivered),
		slog.Bool("ack_sent", err == nil),
		slog.String("error", failure))
	return true
}
