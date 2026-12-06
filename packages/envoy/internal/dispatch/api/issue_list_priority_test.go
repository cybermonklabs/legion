package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type recordedEventSnapshot struct {
	id             int64
	issueKey       *string
	kind           string
	rawIssueList   []byte
	sqlHasPriority bool
}

func readRecordedSnapshotsBetween(t *testing.T, database *store.Store, afterID, throughID int64) []recordedEventSnapshot {
	t.Helper()
	query := `
		select id, issue_key, type, issue_list, coalesce(issue_list ? 'resolved_priority', false)
		from events
		where id > $1`
	args := []any{afterID}
	if throughID > 0 {
		query += ` and id <= $2`
		args = append(args, throughID)
	}
	query += ` order by id`
	rows, err := database.Pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("read events after %d: %v", afterID, err)
	}
	defer rows.Close()
	var out []recordedEventSnapshot
	for rows.Next() {
		var row recordedEventSnapshot
		if err := rows.Scan(&row.id, &row.issueKey, &row.kind, &row.rawIssueList, &row.sqlHasPriority); err != nil {
			t.Fatalf("scan recorded event: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate recorded events: %v", err)
	}
	return out
}

func readRecordedSnapshotsAfter(t *testing.T, database *store.Store, afterID int64) []recordedEventSnapshot {
	return readRecordedSnapshotsBetween(t, database, afterID, 0)
}

func assertAPIEventLogMatchesPriorityPresence(t *testing.T, handler http.Handler, afterID int64, snapshots []recordedEventSnapshot) {
	t.Helper()
	page := decodeBody[struct {
		Items []rawLoggedEvent `json:"items"`
	}](t, dispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v2/events?after=%d", afterID), nil, "alice"))
	byID := map[int64]rawLoggedEvent{}
	for _, item := range page.Items {
		id, _ := rawLoggedEventHead(t, item)
		byID[id] = item
	}
	for _, snap := range snapshots {
		apiEvent, ok := byID[snap.id]
		if !ok {
			t.Errorf("GET /api/v2/events?after=%d missed event %d (%s)", afterID, snap.id, snap.kind)
			continue
		}
		raw, carried := apiEvent["issue_list"]
		if snap.issueKey == nil {
			if carried {
				t.Errorf("issue-less event %d (%s) carried issue_list %s", snap.id, snap.kind, raw)
			}
			continue
		}
		if !carried {
			t.Errorf("issue event %d (%s) missed issue_list in API response", snap.id, snap.kind)
			continue
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(raw, &members); err != nil {
			t.Fatalf("decode API issue_list for event %d: %v", snap.id, err)
		}
		_, apiHasPriority := members["resolved_priority"]
		if apiHasPriority != snap.sqlHasPriority {
			t.Errorf("event %d (%s) API resolved_priority present=%t, SQL present=%t (%s)",
				snap.id, snap.kind, apiHasPriority, snap.sqlHasPriority, raw)
		}
	}
}

// TestEventsOfAPriorityOrParentWriteCarryNoResolvedPriority inventories every production writer of
// issues.priority and issues.parent_key — PATCH priority, PATCH reparent between two parents,
// PATCH priority+close with open asks and claim, status-only reopen with restorable asks followed
// by a separate priority PATCH, status-change with unlink_children (delimited by
// statusChangeRig.afterStep), RunParentStatusFixAtBoot on a single broken done-parent/open-child
// pair, and issue creates — proving the store.WriteBatch mark omits resolved_priority on every
// issue-owned event in a priority/parent-changing transaction while unmarked controls retain their
// stored resolved_priority.
func TestEventsOfAPriorityOrParentWriteCarryNoResolvedPriority(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{parentStatusRule: true})

	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "PRIO", "name": "Priority test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	createIssue := func(fields map[string]any) string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %v: status=%d body=%s", fields, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			Key string `json:"key"`
		}](t, response).Key
	}
	patchIssue := func(key string, fields map[string]any) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, fields, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("patch %s %v: status=%d body=%s", key, fields, response.Code, response.Body.String())
		}
	}

	parent := createIssue(map[string]any{"project": "PRIO", "title": "Root priority holder", "priority": 1})
	inheritingChild := createIssue(map[string]any{"project": "PRIO", "title": "Inheriting child", "parent": parent})
	oldParent := createIssue(map[string]any{"project": "PRIO", "title": "Old parent", "priority": 1})
	reparentTarget := createIssue(map[string]any{"project": "PRIO", "title": "Target parent", "priority": 2})
	movedMid := createIssue(map[string]any{"project": "PRIO", "title": "Moved mid", "parent": oldParent})
	movedLeaf := createIssue(map[string]any{"project": "PRIO", "title": "Moved leaf", "parent": movedMid})
	closeParent := createIssue(map[string]any{"project": "PRIO", "title": "Close parent", "priority": 1})
	closingIssue := createIssue(map[string]any{"project": "PRIO", "title": "Closing issue", "parent": closeParent})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+closingIssue+"/claim", map[string]any{}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("claim closingIssue: status=%d body=%s", response.Code, response.Body.String())
	}
	createIssueAsk(t, handler, closingIssue, "Open ask withdrawn on close?")
	noPriorityRoot := createIssue(map[string]any{"project": "PRIO", "title": "No priority root"})

	hasEvent := func(snaps []recordedEventSnapshot, key, kind string) bool {
		for _, snap := range snaps {
			if snap.issueKey != nil && *snap.issueKey == key && snap.kind == kind {
				return true
			}
		}
		return false
	}

	t.Run("1 PATCH priority on issue with inheriting child omits resolved_priority on both", func(t *testing.T) {
		after := eventHead(t, database)
		patchIssue(parent, map[string]any{"priority": 3})
		snaps := readRecordedSnapshotsAfter(t, database, after)
		assertAPIEventLogMatchesPriorityPresence(t, handler, after, snaps)
		if !hasEvent(snaps, parent, "issue.updated") || !hasEvent(snaps, inheritingChild, "issue.updated") {
			t.Fatalf("expected issue.updated on %s and %s, got %+v", parent, inheritingChild, snaps)
		}
		for _, snap := range snaps {
			if snap.issueKey != nil && snap.sqlHasPriority {
				t.Errorf("event %d (%s on %s) stored resolved_priority (%s), want absent", snap.id, snap.kind, *snap.issueKey, snap.rawIssueList)
			}
		}
	})

	t.Run("2 PATCH reparent between two parents omits resolved_priority on moved, both unchanged parents and inheriting descendant", func(t *testing.T) {
		after := eventHead(t, database)
		patchIssue(movedMid, map[string]any{"parent": reparentTarget})
		snaps := readRecordedSnapshotsAfter(t, database, after)
		assertAPIEventLogMatchesPriorityPresence(t, handler, after, snaps)
		for _, want := range [][2]string{
			{movedMid, "issue.updated"},
			{oldParent, "child.removed"},
			{reparentTarget, "child.added"},
			{movedLeaf, "issue.updated"},
		} {
			if !hasEvent(snaps, want[0], want[1]) {
				t.Fatalf("expected %s on %s, got %+v", want[1], want[0], snaps)
			}
		}
		for _, snap := range snaps {
			if snap.issueKey != nil && snap.sqlHasPriority {
				t.Errorf("event %d (%s on %s) stored resolved_priority (%s), want absent", snap.id, snap.kind, *snap.issueKey, snap.rawIssueList)
			}
		}
	})

	t.Run("3 PATCH priority and close with open ask and claim omits resolved_priority on every event", func(t *testing.T) {
		after := eventHead(t, database)
		patchIssue(closingIssue, map[string]any{"priority": 2, "status": "done"})
		snaps := readRecordedSnapshotsAfter(t, database, after)
		assertAPIEventLogMatchesPriorityPresence(t, handler, after, snaps)
		for _, want := range [][2]string{
			{closingIssue, "ask.resolved"},
			{closingIssue, "issue.closed"},
			{closingIssue, "issue.released"},
			{closeParent, "child.status"},
		} {
			if !hasEvent(snaps, want[0], want[1]) {
				t.Fatalf("expected %s on %s, got %+v", want[1], want[0], snaps)
			}
		}
		for _, snap := range snaps {
			if snap.issueKey != nil && snap.sqlHasPriority {
				t.Errorf("event %d (%s on %s) stored resolved_priority (%s), want absent", snap.id, snap.kind, *snap.issueKey, snap.rawIssueList)
			}
		}
	})

	t.Run("4 status-only reopen with restorable and retained-resolution asks keeps stored priority, followed by separate marked priority PATCH", func(t *testing.T) {
		tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
		if response := dispatchRequest(t, tree.handler, http.MethodPatch, "/api/v1/issues/"+tree.root,
			map[string]any{"priority": 1}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("set spec root priority: status=%d body=%s", response.Code, response.Body.String())
		}
		fault := formFaults[0]
		reopened := createFormIssue(t, tree.handler, tree.outside, "Reopened under the root", fault.document(fault.broken))
		_ = requireFormRequestOpened(t, requestFormApproval(t, tree.handler, reopened.PrimaryArtifactID, nil))
		_ = createSessionAsk(t, tree.handler, reopened.Key, "Question restored on reopen?")
		reparentFormIssue(t, tree.handler, reopened.Key, tree.root)
		closeIssue(t, tree.handler, reopened.Key)

		afterReopen := eventHead(t, tree.database)
		if response := dispatchRequest(t, tree.handler, http.MethodPatch, "/api/v1/issues/"+reopened.Key,
			map[string]any{"status": "todo"}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("reopen issue: status=%d body=%s", response.Code, response.Body.String())
		}
		reopenSnaps := readRecordedSnapshotsAfter(t, tree.database, afterReopen)
		assertAPIEventLogMatchesPriorityPresence(t, tree.handler, afterReopen, reopenSnaps)
		for _, want := range [][2]string{
			{reopened.Key, "ask.opened"},
			{reopened.Key, "ask.resolved"},
			{reopened.Key, "issue.updated"},
			{tree.root, "child.status"},
		} {
			if !hasEvent(reopenSnaps, want[0], want[1]) {
				t.Fatalf("expected %s on %s, got %+v", want[1], want[0], reopenSnaps)
			}
		}
		for _, snap := range reopenSnaps {
			if snap.issueKey != nil && !snap.sqlHasPriority {
				t.Errorf("status-only reopen event %d (%s on %s) omitted resolved_priority (%s), want stored value",
					snap.id, snap.kind, *snap.issueKey, snap.rawIssueList)
			}
		}

		// Follow with a separate priority PATCH after reopening: that transaction is marked and omits resolved_priority.
		afterPriority := eventHead(t, tree.database)
		if response := dispatchRequest(t, tree.handler, http.MethodPatch, "/api/v1/issues/"+reopened.Key,
			map[string]any{"priority": 3}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("post-reopen priority PATCH: status=%d body=%s", response.Code, response.Body.String())
		}
		prioritySnaps := readRecordedSnapshotsAfter(t, tree.database, afterPriority)
		assertAPIEventLogMatchesPriorityPresence(t, tree.handler, afterPriority, prioritySnaps)
		if !hasEvent(prioritySnaps, reopened.Key, "issue.updated") {
			t.Fatalf("expected issue.updated on %s after priority PATCH", reopened.Key)
		}
		for _, snap := range prioritySnaps {
			if snap.issueKey != nil && snap.sqlHasPriority {
				t.Errorf("post-reopen priority event %d (%s on %s) stored resolved_priority (%s), want absent",
					snap.id, snap.kind, *snap.issueKey, snap.rawIssueList)
			}
		}
	})

	t.Run("5 status-change unlink_children omits resolved_priority on every event of the unlink step", func(t *testing.T) {
		rig := newStatusChangeRig(t, true)
		detachParent := rig.file(t, "Detach parent", "triage", "")
		if response := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+detachParent,
			map[string]any{"priority": 1}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("set detachParent priority: status=%d body=%s", response.Code, response.Body.String())
		}
		detachedChild := rig.file(t, "Detached child", "triage", detachParent)
		detachedGrandchild := rig.file(t, "Detached grandchild", "triage", detachedChild)

		before := eventHead(t, rig.database)
		var unlinkEnd int64
		rig.afterStep(t, func(_ context.Context, step int) {
			if step == 0 {
				unlinkEnd = eventHead(t, rig.database)
			}
		})
		write := statusChangeOf(detachParent, map[string]any{"status": "done", "unlink_children": true})
		if response := rig.send(t, write); response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", write.String(), response.Code, response.Body.String())
		}
		if unlinkEnd <= before {
			t.Fatalf("statusChangeRig.afterStep did not record unlink step end (before=%d, unlinkEnd=%d)", before, unlinkEnd)
		}
		unlinkSnaps := readRecordedSnapshotsBetween(t, rig.database, before, unlinkEnd)
		assertAPIEventLogMatchesPriorityPresence(t, rig.handler, before, unlinkSnaps)
		for _, want := range [][2]string{
			{detachedChild, "issue.updated"},
			{detachedChild, "comment.created"},
			{detachParent, "child.removed"},
			{detachedGrandchild, "issue.updated"},
		} {
			if !hasEvent(unlinkSnaps, want[0], want[1]) {
				t.Fatalf("expected %s on %s in unlink step, got %+v", want[1], want[0], unlinkSnaps)
			}
		}
		for _, snap := range unlinkSnaps {
			if snap.issueKey != nil && snap.sqlHasPriority {
				t.Errorf("unlink step event %d (%s on %s) stored resolved_priority (%s), want absent",
					snap.id, snap.kind, *snap.issueKey, snap.rawIssueList)
			}
		}
	})

	t.Run("6 RunParentStatusFixAtBoot unlinking broken done-parent open-child pair omits resolved_priority on every event", func(t *testing.T) {
		fixHandler, fixDB, fixDeps, _ := newRegisteredTestServer(t, testServerOptions{parentStatusRule: false})
		if response := dispatchRequest(t, fixHandler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": "FIXP", "name": "Parent status fix project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create FIXP project: status=%d body=%s", response.Code, response.Body.String())
		}
		file := func(fields map[string]any) string {
			response := dispatchRequest(t, fixHandler, http.MethodPost, "/api/v1/issues", fields, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("create %v: status=%d body=%s", fields, response.Code, response.Body.String())
			}
			return decodeBody[struct {
				Key string `json:"key"`
			}](t, response).Key
		}
		doneParent := file(map[string]any{"project": "FIXP", "title": "Done parent", "priority": 1})
		openChild := file(map[string]any{"project": "FIXP", "title": "Open child", "parent": doneParent})
		grandchild := file(map[string]any{"project": "FIXP", "title": "Inheriting grandchild", "parent": openChild})
		if response := dispatchRequest(t, fixHandler, http.MethodPatch, "/api/v1/issues/"+doneParent,
			map[string]any{"status": "done"}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("close doneParent with rule off: status=%d body=%s", response.Code, response.Body.String())
		}

		after := eventHead(t, fixDB)
		rule, err := RunParentStatusFixAtBoot(t.Context(), fixDeps, storetest.Leases(t, fixDB.Pool), true)
		if err != nil || !rule.On() {
			t.Fatalf("RunParentStatusFixAtBoot: on=%t err=%v", rule.On(), err)
		}
		snaps := readRecordedSnapshotsAfter(t, fixDB, after)
		assertAPIEventLogMatchesPriorityPresence(t, fixHandler, after, snaps)
		for _, want := range [][2]string{
			{openChild, "issue.updated"},
			{openChild, "comment.created"},
			{doneParent, "child.removed"},
			{grandchild, "issue.updated"},
		} {
			if !hasEvent(snaps, want[0], want[1]) {
				t.Fatalf("expected boot fix %s on %s, got %+v", want[1], want[0], snaps)
			}
		}
		for _, snap := range snaps {
			if snap.issueKey != nil && snap.sqlHasPriority {
				t.Errorf("boot fix event %d (%s on %s) stored resolved_priority (%s), want absent",
					snap.id, snap.kind, *snap.issueKey, snap.rawIssueList)
			}
		}
	})

	t.Run("7 POST create with parent and create with own priority omit resolved_priority", func(t *testing.T) {
		for name, body := range map[string]map[string]any{
			"with parent":       {"project": "PRIO", "title": "New child", "parent": reparentTarget},
			"with own priority": {"project": "PRIO", "title": "New own priority", "priority": 2},
		} {
			t.Run(name, func(t *testing.T) {
				after := eventHead(t, database)
				created := createIssue(body)
				snaps := readRecordedSnapshotsAfter(t, database, after)
				assertAPIEventLogMatchesPriorityPresence(t, handler, after, snaps)
				if !hasEvent(snaps, created, "issue.created") {
					t.Fatalf("expected issue.created for %s", created)
				}
				for _, snap := range snaps {
					if snap.issueKey != nil && snap.sqlHasPriority {
						t.Errorf("create event %d (%s) stored resolved_priority (%s), want absent", snap.id, snap.kind, snap.rawIssueList)
					}
				}
			})
		}
	})

	assertKnownPriority := func(t *testing.T, after int64, key, kind, wantPriority string) {
		t.Helper()
		snaps := readRecordedSnapshotsAfter(t, database, after)
		assertAPIEventLogMatchesPriorityPresence(t, handler, after, snaps)
		found := false
		for _, snap := range snaps {
			if snap.issueKey == nil || *snap.issueKey != key || snap.kind != kind {
				continue
			}
			found = true
			if !snap.sqlHasPriority {
				t.Fatalf("event %d (%s on %s) omitted resolved_priority (%s), want %s", snap.id, snap.kind, key, snap.rawIssueList, wantPriority)
			}
			var decoded model.EventIssueList
			if err := json.Unmarshal(snap.rawIssueList, &decoded); err != nil {
				t.Fatalf("decode stored issue_list %s: %v", snap.rawIssueList, err)
			}
			if string(decoded.ResolvedPriority) != wantPriority {
				t.Fatalf("event %d (%s on %s) stored resolved_priority=%s, want %s", snap.id, snap.kind, key, decoded.ResolvedPriority, wantPriority)
			}
		}
		if !found {
			t.Fatalf("no %s event found for %s after %d", kind, key, after)
		}
	}

	t.Run("non-priority and no-op priority or parent writes keep stored resolved_priority", func(t *testing.T) {
		// inheritingChild now inherits 3 from parent (after the committed PATCH above).
		after := eventHead(t, database)
		patchIssue(inheritingChild, map[string]any{"title": "Retitled child"})
		assertKnownPriority(t, after, inheritingChild, "issue.updated", "3")

		// Input names priority with its unchanged value alongside a title edit: must NOT mark batch.
		after = eventHead(t, database)
		patchIssue(parent, map[string]any{"title": "Retitled parent", "priority": 3})
		assertKnownPriority(t, after, parent, "issue.updated", "3")

		// Input names parent with its unchanged value alongside a title edit: must NOT mark batch.
		after = eventHead(t, database)
		patchIssue(inheritingChild, map[string]any{"title": "Retitled child again", "parent": parent})
		assertKnownPriority(t, after, inheritingChild, "issue.updated", "3")

		// Comment, issue message and ask on inheritingChild carry the new inherited priority 3.
		after = eventHead(t, database)
		createThreadComment(t, handler, inheritingChild, map[string]any{"body": "Comment after priority commit."}, "alice")
		assertKnownPriority(t, after, inheritingChild, "comment.created", "3")

		after = eventHead(t, database)
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+inheritingChild+"/messages",
			map[string]any{"body": "Message on child."}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("post message: status=%d body=%s", response.Code, response.Body.String())
		}
		assertKnownPriority(t, after, inheritingChild, "message.created", "3")

		after = eventHead(t, database)
		createIssueAsk(t, handler, inheritingChild, "Ask on child?")
		assertKnownPriority(t, after, inheritingChild, "ask.opened", "3")

		// Comment on root with no priority carries explicit JSON null (not absent).
		after = eventHead(t, database)
		createThreadComment(t, handler, noPriorityRoot, map[string]any{"body": "Comment on no-priority root."}, "alice")
		assertKnownPriority(t, after, noPriorityRoot, "comment.created", "null")
	})

	t.Run("Ledger.Queue batch mark covers events queued before and after the mark step", func(t *testing.T) {
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer tx.Rollback(ctx)
		_, ledger := served.deps.Docs.Join(ctx, tx)
		defer ledger.Discard()

		alice := model.Actor{Kind: "user", ID: "alice"}
		beforeMark, err := served.queueEvent(ledger, issueOwner(parent).event("ask.opened", alice, model.AskEventPayload{}))
		if err != nil {
			t.Fatalf("queue event before mark: %v", err)
		}
		if _, err := tx.Exec(ctx, `update issues set priority = 0 where key = $1`, parent); err != nil {
			t.Fatalf("update parent priority: %v", err)
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			b.MarkResolvedPriorityPending()
			return nil
		}); err != nil {
			t.Fatalf("queue batch mark: %v", err)
		}
		afterMark, err := served.queueEvent(ledger, issueOwner(parent).event("comment.created", alice, map[string]any{"id": "after"}))
		if err != nil {
			t.Fatalf("queue event after mark: %v", err)
		}
		if err := ledger.Commit(ctx); err != nil {
			t.Fatalf("commit ledger: %v", err)
		}

		for name, event := range map[string]*model.Event{
			"queued before mark": beforeMark,
			"queued after mark":  afterMark,
		} {
			if event.IssueList == nil || len(event.IssueList.ResolvedPriority) != 0 {
				t.Errorf("%s event issue_list = %+v, want absent resolved_priority", name, event.IssueList)
			}
			var hasPriority bool
			if err := database.Pool.QueryRow(ctx, `select issue_list ? 'resolved_priority' from events where id = $1`, event.ID).Scan(&hasPriority); err != nil {
				t.Fatalf("read SQL priority presence for %s: %v", name, err)
			}
			if hasPriority {
				t.Errorf("%s event %d stored resolved_priority in SQL, want absent", name, event.ID)
			}
		}
	})
}
