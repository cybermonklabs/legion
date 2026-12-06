package api

import (
	"context"
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The event-hold test hook (INFRA-7334), mounted only under Deps.TestHooksEnabled. PUT
// /api/v1/live/_test/event-holds/{name} arms the hold name with {type, issue}: the first event
// write on this process whose appended event has that type and names that issue parks in its
// transaction just after its event row is inserted (events.Broker.AfterAppend, which every append
// passes: an ask's open, an issue's patch and a claim among them), so its event id stays open and
// it holds this database's event horizon back. It parks there until DELETE
// /api/v1/live/_test/event-holds/{name} releases it, DELETE /api/v1/live/_test/event-holds releases
// every hold (a browser row's reset, e2e/seed.ts), or the server's lifetime ends, which its
// shutdown ends before it drains the requests in flight. GET /api/v1/live/_test/event-holds/{name}
// answers at once whether the hold is armed and whether a write parked at it, which a browser row
// polls.
//
// A hold acts on the process that serves the write and is not fanned out (runTestHookEverywhere):
// the write parks where it runs. A browser row that holds a write runs on the one-process stack,
// since the harness's proxy copies each /_test/ request to both processes, so a GET answered by the
// process that holds nothing would say nothing parked.

// eventHoldInput is the body of PUT /api/v1/live/_test/event-holds/{name}.
type eventHoldInput struct {
	// Type is the type of the appended event that parks, such as ask.opened or issue.updated.
	Type string `json:"type" required:"true"`
	// Issue is the key of the issue that event names.
	Issue string `json:"issue" required:"true"`
}

// eventHoldState is what GET /api/v1/live/_test/event-holds/{name} answers, and what the DELETE of
// one hold answers of it as it stood before its release: whether it is armed, and whether a write
// parked at it.
type eventHoldState struct {
	Armed  bool `json:"armed"`
	Parked bool `json:"parked"`
}

// eventHolds is one process's holds, by name. park waits on a hold's release or on lifetime.
type eventHolds struct {
	lifetime context.Context

	mu    sync.Mutex
	holds map[string]*eventHold
}

// eventHold is one armed hold: the event it parks, whether a write parked at it, and released,
// closed as it is released.
type eventHold struct {
	eventType, issue string
	parked           bool
	released         chan struct{}
}

// startEventHolds is the server's holds, on lifetime, and has the event broker park each append
// at them (events.Broker.AfterAppend). register calls it under Deps.TestHooksEnabled alone.
func (s *server) startEventHolds(lifetime context.Context) *eventHolds {
	holds := &eventHolds{lifetime: lifetime, holds: map[string]*eventHold{}}
	if s.deps.Events != nil {
		park := holds.park
		s.deps.Events.AfterAppend.Store(&park)
	}
	return holds
}

// arm arms the hold name with input, and answers false when name is armed already.
func (holds *eventHolds) arm(name string, input eventHoldInput) bool {
	holds.mu.Lock()
	defer holds.mu.Unlock()
	if holds.holds[name] != nil {
		return false
	}
	holds.holds[name] = &eventHold{eventType: input.Type, issue: input.Issue, released: make(chan struct{})}
	return true
}

// state is the hold name as it stands.
func (holds *eventHolds) state(name string) eventHoldState {
	holds.mu.Lock()
	defer holds.mu.Unlock()
	hold := holds.holds[name]
	return eventHoldState{Armed: hold != nil, Parked: hold != nil && hold.parked}
}

// release disarms the hold name, lets the write parked at it go on, and answers it as it stood.
func (holds *eventHolds) release(name string) eventHoldState {
	holds.mu.Lock()
	defer holds.mu.Unlock()
	hold := holds.holds[name]
	if hold == nil {
		return eventHoldState{}
	}
	delete(holds.holds, name)
	close(hold.released)
	return eventHoldState{Armed: true, Parked: hold.parked}
}

// releaseAll releases every hold.
func (holds *eventHolds) releaseAll() {
	holds.mu.Lock()
	defer holds.mu.Unlock()
	for name, hold := range holds.holds {
		delete(holds.holds, name)
		close(hold.released)
	}
}

// park is the broker's AfterAppend: an appended event an armed hold that has parked no write yet
// names, by its type and its issue, parks the write that appended it here, in its open
// transaction, until that hold is released or the lifetime ends. Any other event goes on at once.
func (holds *eventHolds) park(event model.Event) {
	if event.IssueKey == nil {
		return
	}
	holds.mu.Lock()
	var held *eventHold
	for _, hold := range holds.holds {
		if !hold.parked && hold.eventType == event.Type && hold.issue == *event.IssueKey {
			held = hold
			break
		}
	}
	if held != nil {
		held.parked = true
	}
	holds.mu.Unlock()
	if held == nil {
		return
	}
	select {
	case <-held.released:
	case <-holds.lifetime.Done():
	}
}

// putEventHold is PUT /api/v1/live/_test/event-holds/{name}: it arms the hold on this process and
// answers {"ok": true}, 409 PAUSE_ARMED when the hold is armed already. Test-only: mounted only
// under Deps.TestHooksEnabled.
func (s *server) putEventHold(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input eventHoldInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Type == "" || input.Issue == "" {
		writeError(w, r, apicode.InvalidBody, "want {type: the appended event's type, issue: the key of the issue it names}")
		return
	}
	name := r.PathValue("name")
	if !s.eventHolds.arm(name, input) {
		writeError(w, r, apicode.PauseArmed, "the event hold "+name+" is armed already; release it first")
		return
	}
	WriteJSON(w, http.StatusOK, testHookOK{OK: true})
}

// getEventHold is GET /api/v1/live/_test/event-holds/{name}: {armed, parked} of the hold on this
// process, at once. Test-only: mounted only under Deps.TestHooksEnabled.
func (s *server) getEventHold(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, s.eventHolds.state(r.PathValue("name")))
}

// releaseEventHold is DELETE /api/v1/live/_test/event-holds/{name}: it disarms the hold on this
// process, lets the write parked at it commit, and answers {armed, parked} as the hold stood.
// Test-only: mounted only under Deps.TestHooksEnabled.
func (s *server) releaseEventHold(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, s.eventHolds.release(r.PathValue("name")))
}

// releaseEventHolds is DELETE /api/v1/live/_test/event-holds: it releases every hold on this
// process. Test-only: mounted only under Deps.TestHooksEnabled.
func (s *server) releaseEventHolds(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.eventHolds.releaseAll()
	WriteJSON(w, http.StatusOK, testHookOK{OK: true})
}
