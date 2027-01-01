//go:build multiprocess

package main

import (
	"slices"
	"time"
)

func (l *mpFrameLog) took(sessionID, event string, seq uint64, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.frames == nil {
		l.frames = map[string][]mpFrame{}
	}
	l.frames[sessionID] = append(l.frames[sessionID], mpFrame{event: event, seq: seq, at: at})
}

func (l *mpFrameLog) framesTo(sessionID string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.frames[sessionID])
}

func (l *mpFrameLog) first(sessionID, event string) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, frame := range l.frames[sessionID] {
		if frame.event == event {
			return frame.at, true
		}
	}
	return time.Time{}, false
}

func (l *mpFrameLog) order(sessionID string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var order []string
	for _, frame := range l.frames[sessionID] {
		if !slices.Contains(order, frame.event) {
			order = append(order, frame.event)
		}
	}
	return order
}
