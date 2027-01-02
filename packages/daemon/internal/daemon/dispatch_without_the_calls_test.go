package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestADaemonAtADispatchWithoutItsCallsKeepsEachWaitingIssue(t *testing.T) {
	t.Parallel()
	roots := []string{"CAPTURE-1", "CAPTURE-2", "CAPTURE-3"}
	pool := isolatedOutboxPool(t)
	board := &copyBoard{issues: map[string]map[string]any{}, workflows: map[string]map[string]any{}}
	for i, root := range roots {
		rank := string(rune('A' + i))
		board.listing = append(board.listing, boardSummary(root, "todo", 2, []string{"legion"}, rank))
		board.issues[root] = boardIssue(root, "todo", 2, []string{"legion"}, rank)
		board.workflows[root] = map[string]any{"issue": root, "project": "CAPTURE", "revision": 2, "status": "todo", "open": true,
			"labeled": true, "admission": map[string]any{"eligible": true}}
		seedWaitingRoot(t, pool, root, rank)
	}
	serve := board.serve(t)
	var older atomic.Bool
	w := bootRuntimeOn(t, pool, func(rw http.ResponseWriter, r *http.Request) {
		switch {
		case older.Load() && strings.HasPrefix(r.URL.Path, "/api/internal/"):
			answerNoRoute(rw, r)
		case serveRankOrder(t, rw, r, dispatch.RankOrder{Project: "CAPTURE", Revision: 1, Keys: roots}):
		default:
			serve(rw, r)
		}
	})
	queue, err := newTaskIssueQueue(w, w.dispatch.(dispatch.TaskIssueClient), func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	w.taskIssues = queue
	boot := func(when string) {
		t.Helper()
		if err := w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
			t.Fatalf("the boot %s: %v", when, err)
		}
		for pass := range 4 {
			_, _, last := w.admission.OwedPasses()
			if _, err := w.applyOwedAdmissionPass(t.Context(), fmt.Sprintf("%s:%d", when, pass), intake.OwedPass{Since: last.Began}); err != nil {
				t.Fatalf("the owed pass %d %s: %v", pass, when, err)
			}
		}
	}
	requireKept := func(when string, holders ...string) {
		t.Helper()
		held, line := slotHolders(t, pool), startingLine(t, w)
		kept := slices.Sorted(slices.Values(slices.Concat(held, line)))
		if !slices.Equal(held, holders) || !slices.Equal(kept, roots) {
			t.Fatalf("%s the slots are held by %v and %v wait, want the holders %v and each of %v kept", when, held, line, holders, roots)
		}
	}
	event := int64(0)
	change := func(issue, kind string) error {
		t.Helper()
		event++
		done := make(chan error, 1)
		if !queue.offer(t.Context(), intake.IssueHint{Issue: issue, Kind: kind, Event: event, Reload: true}, func(err error) { done <- err }) {
			t.Fatalf("the queue refused the change of %s", issue)
		}
		return testwait.ReceiveWithin(t, taskCutoverObservation, "the change", "reconcile "+issue, done)
	}

	older.Store(true)
	boot("at a Dispatch without the calls")
	requireKept("after the boot at a Dispatch without the calls")
	for _, root := range roots {
		for _, kind := range []string{report.TaskDependencyChangedEvent, "issue.updated"} {
			if err := change(root, kind); !dispatch.NoRoute(err) {
				t.Errorf("the change %s of %s = %v, want the NO_ROUTE answer, so it is read again", kind, root, err)
			}
		}
	}
	requireKept("after the changes at a Dispatch without the calls")

	older.Store(false)
	boot("once Dispatch serves the calls")
	requireKept("once Dispatch serves the calls", roots[0])
	for _, root := range roots {
		if err := change(root, report.TaskDependencyChangedEvent); err != nil {
			t.Errorf("the change of %s once Dispatch serves the calls: %v", root, err)
		}
	}
	requireKept("after the changes that Dispatch answers", roots[0])
}
