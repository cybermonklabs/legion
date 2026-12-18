package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// With the parent-status rule off, Dispatch judges no status write on a child, so the managing
// architect's todo on a child the daemon holds no record of reaches the daemon whatever status the
// child stood at. Dispatch takes that todo only from triage (R35: before the child starts and while
// no person or controller parked it), so the daemon reads the status before it from the child's log
// and records the child only from triage: a person's backlog and then the architect's todo records
// nothing, while the same todo straight from triage records the child in the running tree.
func TestTheManagingArchitectsTodoOnAChildAPersonParkedRecordsNothing(t *testing.T) {
	t.Parallel()
	const tree, child, architect = "LEGION-168", "LEGION-169", "ses-tree-architect"
	for _, tc := range []struct {
		name     string
		parked   bool
		recorded bool
	}{
		{name: "from triage", recorded: true},
		{name: "from a person's backlog", parked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := newAncestryLine(t, tree)
			project, err := claim.ProjectToken("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			token, err := claim.NewToken(project, tree, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			seedSessionClaim(t, line.pool, string(token), "LEGION", tree, tree, architect)
			event := func(seq int64, actor, status string, changed bool) json.RawMessage {
				payload := map[string]any{"key": child, "status": status, "parent": tree, "title": child, "rank": "B", "labels": []string{},
					"resolved_repo": "acme/widgets"}
				if changed {
					payload["changed"] = []string{"status"}
				}
				kind := "user"
				if actor == architect {
					kind = "session"
				}
				raw, err := json.Marshal(map[string]any{"id": seq + 10, "seq": seq, "issue_key": child, "type": "issue.updated", "notify": true,
					"actor": map[string]string{"kind": kind, "id": actor}, "payload": payload})
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			line.client.eventLog = []json.RawMessage{event(1, "alice", "triage", false)}
			if tc.parked {
				line.client.eventLog = append(line.client.eventLog, event(2, "alice", "backlog", true))
			}
			todo := event(int64(len(line.client.eventLog)+1), architect, "todo", true)
			line.client.eventLog = append(line.client.eventLog, todo)
			shown := shownUnder(child, "todo", tree, false)
			shown.LastSeq = int64(len(line.client.eventLog))
			line.client.issues[child] = shown
			fact, _, err := intake.DecodeDispatchEvent("LEGION", child, todo)
			if err != nil {
				t.Fatal(err)
			}
			line.deliver(fact.(intake.DispatchIssue))
			got := readIssue(t, line.pool, child)
			if (got != nil) != tc.recorded {
				t.Fatalf("%s after its architect's todo %s = %+v, want recorded %t", child, tc.name, got, tc.recorded)
			}
			if got != nil && got.Tree != tree {
				t.Fatalf("%s recorded in %s, want it in %s", child, got.Tree, tree)
			}
			if tc.parked {
				var notices int
				if err := line.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'notice'
					and payload->>'kind' = 'child-not-recorded'`, tree).Scan(&notices); err != nil {
					t.Fatal(err)
				}
				if notices != 1 {
					t.Fatalf("child-not-recorded notices on %s after the todo from a person's backlog = %d, want one", tree, notices)
				}
			}
		})
	}
}

// The boot's listing, and the issue reconcile that reads a child waiting on its parent, record an
// unrecorded todo child by the status change that made it todo, read from its log (listedTodo),
// and so take the managing architect's todo only from triage too: the same todo after a person's
// backlog records nothing, and straight from triage records the child.
func TestABootListingTakesTheManagingArchitectsTodoOnlyFromTriage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		log      []json.RawMessage
		recorded bool
	}{
		{name: "from triage", log: []json.RawMessage{writeEvent(1, "person", "triage", ""), writeEvent(2, "session", "todo", "")}, recorded: true},
		{name: "from a person's backlog", log: []json.RawMessage{writeEvent(1, "person", "triage", ""), writeEvent(2, "person", "backlog", ""),
			writeEvent(3, "session", "todo", "")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, _ := writeBoard(t, noIdentity, "", "todo", int64(len(tc.log)), tc.log, nil)
			if _, err := w.pool.Exec(context.Background(), `delete from issues where key = $1`, writeChild); err != nil {
				t.Fatalf("take %s's record away: %v", writeChild, err)
			}
			project, err := claim.ProjectToken("CAPTURE")
			if err != nil {
				t.Fatal(err)
			}
			token, err := claim.NewToken(project, writeRoot, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			// childEvent's "session" writer, ses_worker, is the root's architect here.
			seedSessionClaim(t, w.pool, string(token), "CAPTURE", writeRoot, writeRoot, "ses_worker")

			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile: %v", err)
			}

			if got := client.logReads[writeChild]; got != 1 {
				t.Fatalf("the event log of %s was read %d times, want once", writeChild, got)
			}
			if got := readIssue(t, w.pool, writeChild); (got != nil) != tc.recorded {
				t.Fatalf("%s after the listing of its architect's todo %s = %+v, want recorded %t", writeChild, tc.name, got, tc.recorded)
			}
		})
	}
}
