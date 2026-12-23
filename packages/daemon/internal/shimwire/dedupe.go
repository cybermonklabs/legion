package shimwire

import (
	"encoding/json"
	"slices"
	"sync"
)

type phase uint8

const (
	phaseSent phase = iota
	phaseAcked
	phaseStarted
)

type delivery struct {
	id          string
	requestIDs  []string
	phase       phase
	turnWasIdle bool
	result      *PromptResult
}

// Dedupe is the shim's delivery dedupe: it answers a retried prompt itself instead of prompting
// OMP twice, and it makes OMP's one answer reach every request that asked for the same delivery
// (worker-shim.ts:184-195). The daemon sends one task under one delivery id for as long as the
// task waits, so the record ends where OMP's answer leaves the task still to do: a refusal, an
// answer or a result that ran no turn, and a result whose turn ended in an error
// (observeResponse, observeResult).
//
// Its zero value is ready. Unlike the single-threaded shim it is ported from, it is safe for the
// shim's two pumps — the daemon's stream and the wrapped process's stdout are read on separate
// goroutines here, and they share this one record.
type Dedupe struct {
	mu             sync.Mutex
	delivery       *delivery
	turnInProgress bool
}

// DaemonFrame takes a frame the daemon sent and answers two questions: whether OMP should see it,
// and what goes straight back to the daemon instead.
//
// Everything that is not a prompt carrying a deliveryId is forwarded untouched — including a
// prompt from a daemon that predates the dedupe (worker-shim.ts:347-351). The frames the shim
// answers itself — shutdown, workspace-work, agent-secrets-enrollment, agent-secrets-token and
// model_totals — are handled before this and never reach it.
func (d *Dedupe) DaemonFrame(frame Frame) (forward bool, replies []Frame) {
	prompt, ok := frame.(Prompt)
	if !ok || prompt.ID == "" || prompt.DeliveryID == "" {
		return true, nil
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.delivery == nil || d.delivery.id != prompt.DeliveryID {
		d.delivery = &delivery{
			id:          prompt.DeliveryID,
			requestIDs:  []string{prompt.ID},
			phase:       phaseSent,
			turnWasIdle: !d.turnInProgress,
		}
		return true, nil
	}

	if !slices.Contains(d.delivery.requestIDs, prompt.ID) {
		d.delivery.requestIDs = append(d.delivery.requestIDs, prompt.ID)
	}
	if d.delivery.phase == phaseSent {
		return false, nil
	}
	replies = []Frame{Response{ID: prompt.ID, Command: TypePrompt, Success: true}}
	if d.delivery.phase == phaseStarted {
		replies = append(replies, AgentStart{DeliveryID: prompt.DeliveryID})
		if !d.turnInProgress {
			replies = append(replies, AgentEnd{})
		}
	}
	if result := d.delivery.result; result != nil {
		replay := *result
		replay.ID = prompt.ID
		replies = append(replies, replay)
	}
	return false, replies
}

// AgentFrame takes a whole frame the wrapped process emitted, on its way to the daemon. It
// returns the frames to write after it: the answers owed to requests that shared its delivery,
// and the result of a prompt OMP's answer finished locally (observeResponse). The frame itself is
// forwarded by the caller, unchanged (worker-shim.ts:249-292).
//
// The caller joins an rpc_chunk sequence before it shows the dedupe the frame. A chunk is part of
// some frame, so it ends no turn here. Oh My Pi chunks a large get_state answer as readily as a
// large agent_end. A chunk of that answer must not end a turn that still runs.
func (d *Dedupe) AgentFrame(frame Frame) []Frame {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch f := frame.(type) {
	case Response:
		return d.observeResponse(f)
	case PromptResult:
		d.observeResult(f)
	case AgentStart:
		if !d.turnInProgress && d.delivery != nil && d.delivery.turnWasIdle &&
			(d.delivery.phase == phaseSent || d.delivery.phase == phaseAcked) {
			d.delivery.phase = phaseStarted
		}
		d.turnInProgress = true
	case AgentEnd:
		d.turnInProgress = false
	}
	return nil
}

func (d *Dedupe) observeResponse(response Response) []Frame {
	if response.Command != TypePrompt || d.delivery == nil ||
		!slices.Contains(d.delivery.requestIDs, response.ID) {
		return nil
	}
	requestIDs := d.delivery.requestIDs
	local := finishedLocally(response)
	if !response.Success || local {
		d.delivery = nil
	} else if d.delivery.phase == phaseSent {
		d.delivery.phase = phaseAcked
	}
	var owed []Frame
	for _, requestID := range requestIDs {
		if requestID == response.ID {
			continue
		}
		duplicate := response
		duplicate.ID = requestID
		owed = append(owed, duplicate)
	}
	if local {
		owed = append(owed, PromptResult{ID: response.ID, AgentInvoked: false})
	}
	return owed
}

func (d *Dedupe) observeResult(result PromptResult) {
	if d.delivery == nil || !slices.Contains(d.delivery.requestIDs, result.ID) {
		return
	}
	if !result.AgentInvoked || result.Reason() != "" {
		d.delivery = nil
		return
	}
	d.delivery.result = &result
}

func finishedLocally(response Response) bool {
	if !response.Success || len(response.Data) == 0 {
		return false
	}
	var data struct {
		AgentInvoked *bool `json:"agentInvoked"`
	}
	return json.Unmarshal(response.Data, &data) == nil && data.AgentInvoked != nil && !*data.AgentInvoked
}
