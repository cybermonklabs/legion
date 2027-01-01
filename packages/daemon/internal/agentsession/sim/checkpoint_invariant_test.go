//go:build linux

package sim

import "github.com/sjawhar/legion/daemon/internal/agentsession/event"

type checkpointCall struct {
	opening int64
	planned int64
	result  int64
}

type checkpointPairs map[string]*checkpointCall

func (pairs checkpointPairs) reply(seq int64, items []event.Item) {
	for _, item := range items {
		if item.Type != event.ItemFunctionCall {
			continue
		}
		if _, exists := pairs[item.CallID]; !exists {
			pairs[item.CallID] = &checkpointCall{opening: seq}
		}
	}
	for _, item := range items {
		if item.Type == event.ItemFunctionCallOutput {
			pairs.result(seq, item.CallID)
		}
	}
}

func (pairs checkpointPairs) plan(seq int64, callID string) {
	c := pairs[callID]
	if c == nil {
		c = &checkpointCall{opening: seq}
		pairs[callID] = c
	}
	c.planned = seq
}

func (pairs checkpointPairs) result(seq int64, callID string) {
	if c := pairs[callID]; c != nil && c.result == 0 {
		c.result = seq
	}
}

func (pairs checkpointPairs) check(seq, covers int64, add violationSink) {
	for id, c := range pairs {
		if c.opening <= covers && (c.result == 0 || c.result > covers) {
			add("CheckpointKeepsPairs", "the checkpoint at seq %d covers to seq %d, which splits call %s (planned %d, result %d)", seq, covers, id, c.planned, c.result)
		}
	}
}
