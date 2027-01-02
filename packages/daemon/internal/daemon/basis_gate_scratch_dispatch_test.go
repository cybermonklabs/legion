package daemon

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func refusedAs(t *testing.T, what string, status int, body []byte, wantStatus int, wantCode string) string {
	t.Helper()
	var failure api.Failure
	if err := json.Unmarshal(body, &failure); err != nil || status != wantStatus || failure.Code != wantCode {
		t.Fatalf("%s = %d %s, want %d %s", what, status, body, wantStatus, wantCode)
	}
	return failure.Error
}

type outboxHold struct {
	mu       sync.Mutex
	held     map[string]map[record.OutboxKind]bool
	released map[int64]bool
}

func (h *outboxHold) hold(issue string, kind record.OutboxKind) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held == nil {
		h.held = map[string]map[record.OutboxKind]bool{}
	}
	if h.held[issue] == nil {
		h.held[issue] = map[record.OutboxKind]bool{}
	}
	h.held[issue][kind] = true
}

func (h *outboxHold) release(issue string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.held, issue)
}

func (h *outboxHold) releaseKind(issue string, kind record.OutboxKind) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.held[issue], kind)
}

func (h *outboxHold) releaseRow(id int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released == nil {
		h.released = map[int64]bool{}
	}
	h.released[id] = true
}

func (h *outboxHold) holds(row record.OutboxRow) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[row.Issue][row.Kind] && !h.released[row.ID]
}

func insertAtEnd(markdown string) map[string]string {
	return map[string]string{"op": "insert", "after": "end", "markdown": markdown}
}

func (r *personHandoverRig) dispatchRowsDone(key string) {
	t := r.t
	t.Helper()
	testwait.Eventually(t, "the outbox to finish its Dispatch rows of "+key, func() bool {
		var rows int
		if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = any($2)`, key,
			[]string{string(record.OutboxKindDispatchStatus), string(record.OutboxKindDispatchMessage), string(record.OutboxKindDesignGatesPublish),
				string(record.OutboxKindGateSeed), string(record.OutboxKindPendingBasisSeed), string(record.OutboxKindReparentSeed)}).Scan(&rows); err != nil {
			t.Fatalf("count the Dispatch rows of %s: %v", key, err)
		}
		return rows == 0
	})
}
