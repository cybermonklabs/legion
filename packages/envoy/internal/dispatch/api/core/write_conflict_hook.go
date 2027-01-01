//go:build testhooks

package core

import (
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const writeAttemptTracesKept = 1024

type WriteConflictHook struct {
	Mu        sync.Mutex           `json:"-" dispatch:"private"`
	Cases     []WriteConflictCase  `json:"-" dispatch:"private"`
	Traces    []*WriteAttemptTrace `json:"-" dispatch:"private"`
	roomHolds map[string]chan struct{}
}

type WriteConflictCase struct {
	Id      string              `json:"-" dispatch:"private"`
	Route   string              `json:"-" dispatch:"private"`
	Attempt int                 `json:"-" dispatch:"private"`
	Fault   store.ConflictFault `json:"-" dispatch:"private"`
}

type WriteAttemptTrace struct {
	Route               string               `json:"-" dispatch:"private"`
	RequestID           string               `json:"request_id"`
	Attempt             int                  `json:"attempt"`
	StartedAt           time.Time            `json:"started_at"`
	EndedAt             time.Time            `json:"ended_at"`
	Status              int                  `json:"status"`
	CaseID              string               `json:"case_id,omitempty"`
	WritingTransactions int                  `json:"writing_transactions"`
	Refusals            []store.Refusal      `json:"refusals"`
	Durable             []string             `json:"durable"`
	Rooms               []store.RoomRecovery `json:"rooms"`
}

func (h *WriteConflictHook) ArmRoomHold(artifactID string, arm bool) <-chan struct{} {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	if earlier, held := h.roomHolds[artifactID]; held {
		close(earlier)
		delete(h.roomHolds, artifactID)
	}
	if !arm {
		return nil
	}
	if h.roomHolds == nil {
		h.roomHolds = make(map[string]chan struct{})
	}
	released := make(chan struct{})
	h.roomHolds[artifactID] = released
	return released
}

type WriteAttemptTraces struct {
	hook      *WriteConflictHook
	now       func() time.Time
	route     string
	requestID string
	current   *WriteAttemptTrace
}

func (h *WriteConflictHook) Request(r *http.Request, now func() time.Time) *WriteAttemptTraces {
	if h == nil {
		return nil
	}
	return &WriteAttemptTraces{hook: h, now: now, route: r.Method + " " + r.URL.Path, requestID: uuid.NewString()}
}

func (t *WriteAttemptTraces) Start(number int, attempt *store.Attempt) {
	if t == nil {
		return
	}
	t.current = &WriteAttemptTrace{Route: t.route, RequestID: t.requestID, Attempt: number, StartedAt: t.now()}
	t.hook.Mu.Lock()
	defer t.hook.Mu.Unlock()
	for _, armed := range slices.Backward(t.hook.Cases) {
		if armed.Route == t.route && (armed.Attempt == 0 || armed.Attempt == number) && attempt.ArmConflict(armed.Fault) == nil {
			t.current.CaseID = armed.Id
			return
		}
	}
}

func (t *WriteAttemptTraces) End(status int, attempt *store.Attempt) (struck bool) {
	struck = attempt.ConflictFired()
	if t == nil {
		return struck
	}
	trace := t.current
	trace.EndedAt, trace.Status = t.now(), status
	if !struck {
		trace.CaseID = ""
	}
	trace.WritingTransactions = attempt.WritingTransactions()
	trace.Refusals = append([]store.Refusal{}, attempt.Refusals()...)
	trace.Durable = append([]string{}, attempt.Durable()...)
	trace.Rooms = attempt.Rooms()
	t.hook.Mu.Lock()
	defer t.hook.Mu.Unlock()
	t.hook.Traces = append(t.hook.Traces, trace)
	if excess := len(t.hook.Traces) - writeAttemptTracesKept; excess > 0 {
		t.hook.Traces = slices.Delete(t.hook.Traces, 0, excess)
	}
	return struck
}

func (t *WriteAttemptTraces) Recovered(attempt *store.Attempt) {
	if t == nil {
		return
	}
	rooms := attempt.Rooms()
	t.hook.Mu.Lock()
	defer t.hook.Mu.Unlock()
	t.current.Rooms = rooms
}
