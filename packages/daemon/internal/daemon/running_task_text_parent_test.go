package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func lineAfterFence(t *testing.T, who, task, text string) string {
	t.Helper()
	_, after, found := strings.Cut(task, "\n```\n"+text+"\n```\n")
	if !found {
		t.Fatalf("the %s's start task %q has no fenced task text %q", who, task, text)
	}
	return after
}

func addDoneChildForParentTesting(r *ownerStepsRig) {
	t := r.t
	t.Helper()
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": "Finished prerequisite", "parent": r.key,
	}, http.StatusCreated, &child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{"status": "done"}, http.StatusOK, nil)

	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the Dispatch mirror to hold "+child.Key+" as a done child of "+r.key, func() bool {
		var done bool
		if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			children, err := r.records.DispatchChildren(ctx, tx, []string{r.key})
			if err != nil {
				return err
			}
			rows := children[r.key]
			done = len(rows) == 1 && rows[0].Key == child.Key && rows[0].Status == "done"
			return nil
		}); err != nil {
			t.Fatalf("read the Dispatch mirror of %s's children: %v", r.key, err)
		}
		return done
	})
}
