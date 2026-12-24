package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// A PATCH reads that the issue it patches, and each issue its body names, exists before it takes
// any lock. Another session holds the owner lock of the next issue key of a project, which no issue
// has yet, as the create that numbers that issue does: a PATCH of that key, one that names the key
// as its parent, and one that names it as a rank neighbour, each answer their refusal while the
// lock is still held, and write nothing. A PATCH that took the key's lock before it read whether
// the issue exists would wait for that create, so the create's new issue would not be a lock class
// of its own (advisorystore's README).
func TestAPatchNamingAnIssueNotYetCreatedAnswersWithoutItsLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newScopedRig(t)
	issue := rig.issueIn(t, "BETA", "An issue whose patch names one not yet created")
	var next int64
	if err := rig.database.Pool.QueryRow(ctx, `select next_number from projects where key = 'BETA'`).Scan(&next); err != nil {
		t.Fatalf("read BETA's next issue number: %v", err)
	}
	unborn := fmt.Sprintf("BETA-%d", next)
	lastSeq := func() (seq int64) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(ctx, `select last_seq from issues where key = $1`, issue).Scan(&seq); err != nil {
			t.Fatalf("read %s's last_seq: %v", issue, err)
		}
		return seq
	}
	for _, tc := range []struct {
		name, patched string
		body          map[string]any
		status        int
		code          string
	}{
		{"as itself", unborn, map[string]any{"title": "A title for an issue not yet created"}, http.StatusNotFound, "NOT_FOUND"},
		{"as its parent", issue, map[string]any{"parent": unborn}, http.StatusBadRequest, "PARENT_INPUT"},
		{"as a rank neighbour", issue, map[string]any{"rank": map[string]any{"after": unborn}}, http.StatusBadRequest, "RANK_INPUT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: unborn + "'s owner lock"}, store.IssueOwner(unborn))
			before := lastSeq()
			answered, backend := rig.asPersonAsync(t, http.MethodPatch, "/api/v1/issues/"+tc.patched, tc.body)
			answer := requireAnsweredWhileHeld(t, hold, backend, answered, "the PATCH naming "+unborn+" "+tc.name)
			requireRefusedAs(t, "a PATCH naming "+unborn+" "+tc.name, answer, tc.status, tc.code)
			if after := lastSeq(); after != before {
				t.Fatalf("%s's last_seq moved from %d to %d, want nothing written", issue, before, after)
			}
		})
	}
}

func requireAnsweredWhileHeld(t *testing.T, hold *lockstep.Hold, pid uint32, answered <-chan *httptest.ResponseRecorder, what string) *httptest.ResponseRecorder {
	t.Helper()
	answer, early := storetest.WaitForQueuedBehind(t, hold.Tx, pid, answered)
	if !early {
		_ = hold.Tx.Rollback(context.Background())
		t.Fatalf("%s queued behind %s, want its refusal at once", what, hold.Name)
	}
	return answer
}
