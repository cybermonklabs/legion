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

type Dedupe struct {
	mu             sync.Mutex
	delivery       *delivery
	turnInProgress bool
	pending        map[turnRequest]struct{}
}

type turnRequest struct {
	command string
	id      string
}

func turnRequestOf(frame Frame) turnRequest {
	switch f := frame.(type) {
	case Prompt:
		return turnRequest{TypePrompt, f.ID}
	case Handoff:
		return turnRequest{TypeHandoff, f.ID}
	default:
		return turnRequest{}
	}
}

func StartsTurn(frame Frame) bool { return turnRequestOf(frame).command != "" }

func (d *Dedupe) EnableAdmissionTracking() { d.pending = make(map[turnRequest]struct{}) }

func (d *Dedupe) TurnOrRequestRunning() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.turnInProgress || len(d.pending) != 0
}

func (d *Dedupe) DaemonFrame(frame Frame) (forward bool, replies []Frame) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending != nil {
		request := turnRequestOf(frame)
		if request.command != "" {
			defer func() {
				if forward {
					d.pending[request] = struct{}{}
				}
			}()
		}
	}
	prompt, ok := frame.(Prompt)
	if !ok || prompt.ID == "" || prompt.DeliveryID == "" {
		return true, nil
	}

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

func (d *Dedupe) AgentFrame(frame Frame) []Frame {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch f := frame.(type) {
	case Response:
		local := f.Command == TypePrompt && (d.pending != nil || d.delivery != nil) && finishedLocally(f)
		if f.Command == TypeHandoff || (f.Command == TypePrompt && (!f.Success || local)) {
			delete(d.pending, turnRequest{f.Command, f.ID})
		}
		return d.observeResponse(f, local)
	case PromptResult:
		delete(d.pending, turnRequest{TypePrompt, f.ID})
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

func (d *Dedupe) observeResponse(response Response, local bool) []Frame {
	if response.Command != TypePrompt || d.delivery == nil ||
		!slices.Contains(d.delivery.requestIDs, response.ID) {
		return nil
	}
	requestIDs := d.delivery.requestIDs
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
