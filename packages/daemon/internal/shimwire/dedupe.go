package shimwire

import (
	"encoding/json"
	"slices"
	"sync"
)

// phase is how far one delivery has got. The daemon retries a delivery it has not seen
// confirmed, and what the shim owes the retry depends on this and nothing else
// (worker-shim.ts:223-231).
type phase uint8

const (
	// phaseSent: the prompt is with OMP and unanswered. A retry waits with it.
	phaseSent phase = iota
	// phaseAcked: OMP accepted the prompt. A retry gets that answer.
	phaseAcked
	// phaseStarted: a turn attributable to this delivery was observed. A retry gets the answer
	// and the start.
	phaseStarted
)

// delivery is the one logical task the shim is carrying, and every request id the daemon has
// used to ask for it.
type delivery struct {
	id         string
	requestIDs []string
	phase      phase
	// turnWasIdle records whether OMP was between turns when the prompt went out. Only then can
	// the next agent_start be attributed to this delivery: a turn already running belongs to
	// something else, and OMP does not carry the prompt id in agent_start (LEGION-144).
	turnWasIdle bool
	// result is OMP's prompt_result for this delivery's prompt where its turn ran with no error,
	// nil until then: the one result that keeps the record (observeResult). A retry gets it after
	// the replayed turn, so a daemon that missed the turn, or its result, learns how it ended.
	result *PromptResult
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

// EnableAdmissionTracking is called before the shim's pumps start.
func (d *Dedupe) EnableAdmissionTracking() { d.pending = make(map[turnRequest]struct{}) }

func (d *Dedupe) TurnOrRequestRunning() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.turnInProgress || len(d.pending) != 0
}

// DaemonFrame takes a frame the daemon sent and answers two questions: whether OMP should see it,
// and what goes straight back to the daemon instead.
//
// Everything that is not a prompt carrying a deliveryId is forwarded untouched — including a
// prompt from a daemon that predates the dedupe (worker-shim.ts:347-351). The frames the shim
// answers itself — shutdown, workspace-work, agent-secrets-enrollment, agent-secrets-token and
// model_totals — are handled before this and never reach it.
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
		// A delivery the shim has not seen: record it and let OMP have it. The shim carries one
		// delivery, so a new one supersedes whatever it was carrying (worker-shim.ts:372-377).
		d.delivery = &delivery{
			id:          prompt.DeliveryID,
			requestIDs:  []string{prompt.ID},
			phase:       phaseSent,
			turnWasIdle: !d.turnInProgress,
		}
		return true, nil
	}

	// A retry of the delivery in hand: OMP is never prompted twice for it (worker-shim.ts:352-370).
	if !slices.Contains(d.delivery.requestIDs, prompt.ID) {
		d.delivery.requestIDs = append(d.delivery.requestIDs, prompt.ID)
	}
	if d.delivery.phase == phaseSent {
		// Nothing has come back yet. OMP's own answer will reach this request too, through the
		// fan-out in AgentFrame.
		return false, nil
	}
	replies = []Frame{Response{ID: prompt.ID, Command: TypePrompt, Success: true}}
	if d.delivery.phase == phaseStarted {
		// The replayed start carries the deliveryId, which a real OMP start does not: it is how
		// the daemon knows the turn it is being told about is the one it asked for
		// (worker-shim.ts:365).
		replies = append(replies, AgentStart{DeliveryID: prompt.DeliveryID})
		if !d.turnInProgress {
			// The turn is already over; replaying only its start would leave the daemon waiting
			// for an end that happened before it asked (worker-shim.ts:367).
			replies = append(replies, AgentEnd{})
		}
	}
	if result := d.delivery.result; result != nil {
		// OMP writes a prompt's result after the agent_end of the turn that ran it, and under the
		// request id it was given; the replay names the request asking now, whose id names the
		// delivery as the first one's does.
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

// observeResponse advances the delivery on OMP's own answer and fans that answer out to every
// other request id that asked for it (worker-shim.ts:254-270).
//
// A success answer that finished the prompt locally (finishedLocally) is the prompt's one
// completion: OMP writes no prompt_result after it. The shim writes that result itself, once,
// under the answered request's id, with no turn run, after the fanned-out answers, so the daemon
// reads a prompt that ran no turn on the one path every other such prompt takes (its
// prompt_result) and drops what it knew of this record, which the answer has just ended here.
func (d *Dedupe) observeResponse(response Response, local bool) []Frame {
	if response.Command != TypePrompt || d.delivery == nil ||
		!slices.Contains(d.delivery.requestIDs, response.ID) {
		return nil
	}
	// Read before the refusal clears the record: the requests still waiting are owed the answer
	// either way.
	requestIDs := d.delivery.requestIDs
	if !response.Success || local {
		// A refused prompt is not a delivery, and nor is one OMP finished without a turn: nothing
		// will ever start for either, so the daemon's next send of the id must reach OMP.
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

// observeResult ends the delivery whose prompt OMP's result says ran no turn, or ran a turn that
// ended in an error. The daemon sends that task again under the same delivery id — at once, or
// after a provider error's wait — and that send must reach OMP as a real prompt, not an answer
// from this record. A turn that ran with no error keeps the record, and the result with it: a
// later send of its id is a retry of work already done, which the record answers, that result
// included.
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

// finishedLocally is whether OMP's success answer to a prompt completes it with no turn: its data
// says agentInvoked false, and no prompt_result follows (omp://rpc.md, the prompt payload). An
// answer that does not say so is a prompt whose result is still to come.
func finishedLocally(response Response) bool {
	if !response.Success || len(response.Data) == 0 {
		return false
	}
	var data struct {
		AgentInvoked *bool `json:"agentInvoked"`
	}
	return json.Unmarshal(response.Data, &data) == nil && data.AgentInvoked != nil && !*data.AgentInvoked
}
