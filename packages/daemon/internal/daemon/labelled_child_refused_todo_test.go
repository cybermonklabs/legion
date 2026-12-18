package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// A child that carries the legion label is a child of the live tree its parent runs in, as an
// unlabelled one is: the workflow records it from a writer that may set a child todo
// (workflow's childWriteTaken). With the parent-status rule off, Dispatch judges no status write
// on a child, so the managing architect's todo after a person's backlog reaches the daemon, and
// the engine refuses it. Admission then takes nothing of that child: it puts no root of its own,
// which its sweep would adopt into the parent's live tree (adoptQueuedRoots), on the live event
// or at the boot's listing. The same todo straight from triage records the child in the tree.
func TestALabelledChildWhoseTodoTheEngineRefusesIsNotAdopted(t *testing.T) {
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
				payload := map[string]any{"key": child, "status": status, "parent": tree, "title": child, "rank": "B", "labels": []string{"legion"},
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
			shown := shownUnder(child, "todo", tree, true)
			shown.LastSeq = int64(len(line.client.eventLog))
			line.client.issues[child] = shown
			fact, _, err := intake.DecodeDispatchEvent("LEGION", child, todo)
			if err != nil {
				t.Fatal(err)
			}
			line.deliver(fact.(intake.DispatchIssue))
			got := readIssue(t, line.pool, child)
			if (got != nil) != tc.recorded {
				t.Fatalf("labelled %s after its architect's todo %s = %+v, want recorded %t", child, tc.name, got, tc.recorded)
			}
			if got != nil && got.Tree != tree {
				t.Fatalf("labelled %s recorded in %s, want it in %s", child, got.Tree, tree)
			}
		})
	}
}

// The boot's listing applies a labelled todo child the daemon holds no record of by the status
// change that made it todo (listedTodo), so the engine refuses the managing architect's todo
// after a person's backlog there too, and admission's listing puts no root of its own for it
// (its putNewRoot), which its sweep would adopt into the live tree.
func TestABootListingDoesNotAdoptALabelledChildWhoseTodoTheEngineRefuses(t *testing.T) {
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
			for i := range client.listed {
				if client.listed[i].Key == writeChild {
					client.listed[i].HandedOver = true
				}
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

			if got := readIssue(t, w.pool, writeChild); (got != nil) != tc.recorded {
				t.Fatalf("labelled %s after the listing of its architect's todo %s = %+v, want recorded %t", writeChild, tc.name, got, tc.recorded)
			}
		})
	}
}
