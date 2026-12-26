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
}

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

func (d *Dedupe) AgentFrame(frame Frame) []Frame {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch f := frame.(type) {
	case Response:
		return d.observeResponse(f)
	case PromptResult:
		return d.observeResult(f)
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
	count := len(requestIDs) - 1
	if local {
		count += len(requestIDs)
	}
	var owed []Frame
	if count > 0 {
		owed = make([]Frame, 0, count)
	}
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
		for _, requestID := range requestIDs {
			if requestID != response.ID {
				owed = append(owed, PromptResult{ID: requestID, AgentInvoked: false})
			}
		}
	}
	return owed
}

func (d *Dedupe) observeResult(result PromptResult) []Frame {
	if d.delivery == nil || !slices.Contains(d.delivery.requestIDs, result.ID) {
		return nil
	}
	var owed []Frame
	if !result.AgentInvoked && len(d.delivery.requestIDs) > 1 {
		owed = make([]Frame, 0, len(d.delivery.requestIDs)-1)
		for _, requestID := range d.delivery.requestIDs {
			if requestID == result.ID {
				continue
			}
			duplicate := result
			duplicate.ID = requestID
			owed = append(owed, duplicate)
		}
	}
	if !result.AgentInvoked || result.Reason() != "" {
		d.delivery = nil
		return owed
	}
	d.delivery.result = &result
	return nil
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
