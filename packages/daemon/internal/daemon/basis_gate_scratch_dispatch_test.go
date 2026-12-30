package daemon

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func refusedAs(t *testing.T, what string, status int, body []byte, wantStatus int, wantCode string) string {
	t.Helper()
	var failure api.Failure
	if err := json.Unmarshal(body, &failure); err != nil || status != wantStatus || failure.Code != wantCode {
		t.Fatalf("%s = %d %s, want %d %s", what, status, body, wantStatus, wantCode)
	}
	return failure.Error
}

const reparentToldLine = "workflow: a re-parented root that ran is told it stays its own tree"

func (r *personHandoverRig) linkUnder(root, parent scratchIssue, live bool, basisVersion int) {
	t := r.t
	t.Helper()
	posted := len(r.daemonPosts(root.Key))
	r.patch(root.Key, asPerson, map[string]any{"parent": parent.Key})
	if !live {
		r.quiet(root.Key)
		return
	}
	told := func(line map[string]any) bool { return line["issue"] == root.Key && line["parent"] == parent.Key }
	testwait.Eventually(t, "the daemon to tell "+root.Key+" and the architect of "+parent.Key+" that "+root.Key+" stays its own tree", func() bool {
		return len(r.daemonPosts(root.Key)) > posted && slices.ContainsFunc(loggedMessages(t, r.logs.String(), reparentToldLine), told)
	})
	if told := r.record(root.Key).ToldParent; told != parent.Key {
		t.Fatalf("%s's record names %q as the parent it was told under, want %s", root.Key, told, parent.Key)
	}
	lines := slices.DeleteFunc(loggedMessages(t, r.logs.String(), reparentToldLine), func(line map[string]any) bool { return !told(line) })
	if version, _ := lines[len(lines)-1]["basis_version"].(float64); int(version) != basisVersion {
		t.Fatalf("the re-parent read of %s under %s found version %v of %s's document as the one that opens R1's path, want %d, the latest version the person's approval stands for: %v",
			root.Key, parent.Key, lines[len(lines)-1]["basis_version"], parent.Key, basisVersion, lines)
	}
	t.Logf("%s, set under %s, was told it stays its own tree and can be a view on its version %d, and so was the architect of %s", root.Key, parent.Key, basisVersion, parent.Key)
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
