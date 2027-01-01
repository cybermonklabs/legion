package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const listedOwner = "ses_root_architect"

func ownersDoneEvent(seq int64, proven bool) json.RawMessage {
	raw, err := json.Marshal(map[string]any{"id": seq, "issue_key": writeChild, "seq": seq, "type": "issue.closed", "notify": true,
		"actor":   map[string]any{"kind": "session", "id": listedOwner, "proven": proven},
		"payload": map[string]any{"key": writeChild, "status": record.DoneStatus, "title": writeChild, "external_links": []any{}, "changed": []string{"status", "closed_at"}}})
	if err != nil {
		panic(err)
	}
	return raw
}

func TestABootListingsDoneByTheOwningArchitectsSessionClosesAWaitingChildOnlyWhenDispatchProvedTheSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		proven bool
	}{
		{name: "a session Dispatch marks unproven is set back"},
		{name: "control: a session Dispatch proved closes it", proven: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _, _ := writeBoard(t, noIdentity, "", record.DoneStatus, 2, []json.RawMessage{ownersDoneEvent(2, tc.proven)}, nil)
			project, err := claim.ProjectToken("CAPTURE")
			if err != nil {
				t.Fatalf("project token: %v", err)
			}
			token, err := claim.NewToken(project, writeRoot, claim.RoleArchitect)
			if err != nil {
				t.Fatalf("the architect claim token of %s: %v", writeRoot, err)
			}
			if _, err := w.pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation,
				session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, $2, $3, $3, 'architect', 1, $4, '', 'working', 0, 0, 0, 0)`, string(token), project, writeRoot, listedOwner); err != nil {
				t.Fatalf("record the architect claim of %s: %v", writeRoot, err)
			}
			if before := readIssue(t, w.pool, writeChild); before == nil || !record.OnNextChange(*before) {
				t.Fatalf("premise: %s before the listing = %+v, want it waiting on its next change", writeChild, before)
			}

			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile the listing's done: %v", err)
			}

			got := readIssue(t, w.pool, writeChild)
			if tc.proven {
				if got.Phase != phase.Done || got.Status != record.DoneStatus || got.NextChange != 0 {
					t.Fatalf("%s after the listing's done by its owning architect's proven session = phase %s, status %s, change %d; want done with no change open",
						writeChild, got.Phase, got.Status, got.NextChange)
				}
				return
			}
			if got.Phase != phase.Planning || got.Status != "in_progress" || got.NextChange != 2 {
				t.Fatalf("%s after the listing's done by an unproven session = phase %s, status %s, change %d; want it kept planning at in_progress on change 2",
					writeChild, got.Phase, got.Status, got.NextChange)
			}
			setBack := record.ReassertStatusWrite("in_progress", record.DoneStatus, 2)
			if writes := writeReasserts(t, w.pool); !slices.Contains(writes, setBack) {
				t.Fatalf("the re-assert rows of %s = %+v, want the set-back %+v among them", writeChild, writes, setBack)
			}
		})
	}
}
