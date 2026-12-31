package daemon

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A retry of the outbox's write of a person's handover reads the issue at triage with its label
// on. Where the first attempt's todo never reached Dispatch and a person then edited the issue,
// the retry writes the todo. Where Dispatch took the first attempt's todo, the reply was lost, and
// a person then moved the issue back to triage, the person's triage stands: the retry writes no
// second todo.
func TestOutboxWritesNoSecondHandoverOverAPersonsTriageAfterTheReplyToItsTodoWasLost(t *testing.T) {
	t.Parallel()
	lost := errors.New("the reply to the status write was lost")
	event := func(seq int64, status, actorKind, actorID string, changed ...string) json.RawMessage {
		raw, err := json.Marshal(map[string]any{"id": 700 + seq, "issue_key": "LEGION-208", "seq": seq, "type": "issue.updated", "notify": true,
			"created_at": time.Now().UTC(), "actor": map[string]string{"kind": actorKind, "id": actorID},
			"payload": map[string]any{"key": "LEGION-208", "title": "Workflow", "status": status, "rank": "U", "labels": []string{"legion"},
				"resolved_repo": "acme/widgets", "changed": changed}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, tc := range []struct {
		name     string
		first    func(client *outboxDispatch)
		after    func(client *outboxDispatch)
		statuses []string
	}{
		{
			name:  "the first todo did not reach Dispatch and a person edited the issue",
			first: func(client *outboxDispatch) { client.statusErr = lost },
			after: func(client *outboxDispatch) {
				client.issue.LastSeq = 3
				client.events = []json.RawMessage{event(3, "triage", "user", "a-person", "title")}
			},
			statuses: []string{"todo", "todo"},
		},
		{
			name:  "Dispatch took the first todo, its reply was lost, and a person moved the issue back to triage",
			first: func(client *outboxDispatch) { client.statusApplied, client.statusErr = true, lost },
			after: func(client *outboxDispatch) {
				client.issue.Status, client.issue.LastSeq = "triage", 4
				client.events = []json.RawMessage{event(3, "todo", "session", "the-daemon", "status"), event(4, "triage", "user", "a-person", "status")}
			},
			statuses: []string{"todo"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.PersonHandoverStatusWrite("todo", "triage"), time.Now()))
			client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "triage", Labels: []string{"legion"}, HandedOver: true, LastSeq: 2}}
			runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

			tc.first(client)
			if err := runner.execute(t.Context(), row); !errors.Is(err, lost) {
				t.Fatalf("the first attempt returned %v, want the lost reply", err)
			}
			client.statusApplied, client.statusErr = false, nil
			tc.after(client)
			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if !slices.Equal(client.statuses, tc.statuses) {
				t.Fatalf("status writes = %v, want %v", client.statuses, tc.statuses)
			}
		})
	}
}
