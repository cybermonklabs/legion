package daemon

import (
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// greatGrandchildTodo is an unrecorded todo child of grandchildTodo, the test below's third level
// under writeRoot.
const greatGrandchildTodo = "CAPTURE-894"

// A listing leaves out of admission every unrecorded todo child whose parent chain, up to the first
// issue the workflow records, passes through a todo child the listing left out on a 5xx on that
// child's event log: admission records such a child only under that one, which the pass records
// nothing of. The retry after the boot owes each of them, and once the log reads it records the
// whole chain in writeRoot's tree, though the managing architect can set none of them to todo again.
func TestAListingLeavesOutEveryTodoChildBelowATodoChildItLeftOut(t *testing.T) {
	t.Parallel()
	chain := []string{architectTodo, grandchildTodo, greatGrandchildTodo}
	w, client, logs := writeBoard(t, noIdentity, "", record.DoneStatus, 1, nil, nil)
	putOutboxIssue(t, w.pool, w.records, closedWriteChild())
	client.listed = append(client.listed,
		childTodoSummary(greatGrandchildTodo, grandchildTodo, "A3", false),
		childTodoSummary(grandchildTodo, architectTodo, "A2", false),
		childTodoSummary(architectTodo, writeRoot, "A1", false))
	for _, key := range chain {
		client.logs[key] = childTodoLog(key, "ses_architect", true)
	}
	client.logErrs[architectTodo] = &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "internal error"}

	if err := w.reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile with a 5xx on %s's log = %v, want the boot to end", architectTodo, err)
	}
	for _, key := range chain {
		if got := readIssue(t, w.pool, key); got != nil {
			t.Fatalf("%s after the listing = %+v, want no record while the log of %s is unread", key, got, architectTodo)
		}
	}
	if lines := loggedMessages(t, logs.String(), serverErrorLine); len(lines) != 1 || lines[0]["issue"] != architectTodo {
		t.Fatalf("the lines leaving an issue out on a 5xx = %v, want one naming %s:\n%s", lines, architectTodo, logs.String())
	}

	client.logErrs[architectTodo] = nil
	retried(t, w)

	for _, key := range chain {
		if got := readIssue(t, w.pool, key); got == nil || got.Tree != writeRoot || got.Status != "todo" {
			t.Errorf("%s after the retry = %+v, want it recorded at todo in the tree of %s", key, got, writeRoot)
		}
	}
}

// An event of an unrecorded todo child that is not the change to todo reads the child's Dispatch
// event log for who set the todo only where the event's apply can record the child: under a parent
// the workflow records (the workflow's recordChildUnderLiveTree), or, labelled, as a root of its
// own (admission). Any other child is no one's to record, so a log Dispatch answers 500 for fails
// none of its events. Where the log is read, the 500 fails the preparation, and intake delivers
// the event again.
func TestAnEditOfAnUnrecordedTodoChildReadsItsLogOnlyWhereTheEditCanRecordIt(t *testing.T) {
	t.Parallel()
	const tree, child, stray, middle = "LEGION-260", "LEGION-261", "LEGION-262", "LEGION-263"
	for _, tc := range []struct {
		name, parent string
		handed, read bool
	}{
		{name: "a person's subtask of an issue nothing records", parent: stray},
		{name: "a child of an unrecorded child of the live tree", parent: middle},
		{name: "a child of the live tree", parent: tree, read: true},
		{name: "a labelled child of an issue nothing records", parent: stray, handed: true, read: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := newAncestryLine(t, tree)
			line.client.issues[stray] = shownUnder(stray, "backlog", "", false)
			line.client.issues[middle] = shownUnder(middle, "backlog", tree, false)
			shown := shownUnder(child, "todo", tc.parent, tc.handed)
			shown.LastSeq = 3
			line.client.issues[child] = shown
			line.client.eventsErr = &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "internal error"}
			edit := intake.DispatchIssue{Key: child, Seq: 3, Type: "issue.updated", Status: "todo", Title: "renamed", Parent: tc.parent, Rank: "B",
				HandedOver: tc.handed, ResolvedRepo: "acme/widgets"}

			prepared, err := line.w.prepareRepository(t.Context(), edit)

			reads := len(line.client.afters)
			if !tc.read {
				if err != nil || reads != 0 || prepared.StatusSourced {
					t.Fatalf("the edit of %s under %s prepared as %+v, %v, with %d reads of its event log; want it prepared with no read and no author",
						child, tc.parent, prepared, err, reads)
				}
				return
			}
			var refused *dispatch.Error
			if !errors.As(err, &refused) || refused.Status != http.StatusInternalServerError || reads != 1 {
				t.Fatalf("the edit of %s under %s prepared with %v and %d reads of its event log; want one read, whose 500 fails the preparation",
					child, tc.parent, err, reads)
			}
		})
	}
}

// The boot's listing reads who set an unrecorded todo child's todo before it prepares the child's
// repository, and prepares none for a todo Dispatch did not authorize: admission records nothing of
// it, so a repository only that child names is not left unread at the boot (leaveForRecovery) for a
// recovery that would record nothing. The managing architect's marked todo on that repository
// leaves it unread for the recovery, as every todo the boot leaves to it does.
func TestTheBootListingPreparesNoRepositoryForAnUnprovenChildTodo(t *testing.T) {
	t.Parallel()
	const elsewhere = "acme/gadgets"
	for _, tc := range []struct {
		name       string
		authorized bool
	}{
		{name: "a session's unmarked todo"},
		{name: "the managing architect's marked todo", authorized: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, _ := writeBoard(t, noIdentity, "", record.DoneStatus, 1, nil, nil)
			putOutboxIssue(t, w.pool, w.records, closedWriteChild())
			todo := childTodoSummary(architectTodo, writeRoot, "A1", false)
			todo.ResolvedRepo = elsewhere
			client.listed = append(client.listed, todo)
			client.logs[architectTodo] = childTodoLog(architectTodo, "ses_architect", tc.authorized)

			if err := w.reconcile(t.Context()); err != nil {
				t.Fatalf("reconcile: %v", err)
			}

			if got := w.repositoryUnread(elsewhere); got != tc.authorized {
				t.Fatalf("%s left unread for the recovery after the boot listed %s = %t, want %t", elsewhere, architectTodo, got, tc.authorized)
			}
			if got := readIssue(t, w.pool, architectTodo); got != nil {
				t.Fatalf("%s after the boot = %+v, want no record", architectTodo, got)
			}
		})
	}
}
