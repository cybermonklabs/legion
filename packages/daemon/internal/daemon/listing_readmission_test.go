package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const (
	unprovenListingLine = "workflow: a listing re-admits no issue whose Dispatch event log proves no move back to todo"
	listingRoot         = "CAPTURE-890"
)

var (
	listingPerson     = map[string]string{"kind": "user", "id": "a-person"}
	listingController = map[string]string{"kind": "session", "id": "ses_controller"}
)

func rootMoveEvent(seq int64, actor map[string]string, status, changed, role string) json.RawMessage {
	payload := map[string]any{"key": listingRoot, "status": status, "title": listingRoot, "rank": "A", "labels": []string{dispatch.LegionLabel},
		"resolved_repo": "acme/widgets", "external_links": []any{}, "changed": []string{changed}}
	if role != "" {
		payload["status_role"] = role
	}
	raw, err := json.Marshal(map[string]any{"id": seq, "issue_key": listingRoot, "seq": seq, "type": "issue.updated", "actor": actor, "notify": true,
		"payload": payload})
	if err != nil {
		panic(err)
	}
	return raw
}

func rootNoteEvent(seq int64) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":%d,"type":"message.created","actor":{"kind":"user","id":"a-person"},"notify":true,"payload":{"body":"a note"}}`,
		seq, listingRoot, seq))
}

func doneListingRoot(status string, handed bool, seq int64) record.Issue {
	return record.Issue{Key: listingRoot, Tree: listingRoot, Project: "CAPTURE", Title: listingRoot, Phase: phase.Done, Generation: 1,
		Status: status, DispatchStatus: status, Rank: "A", HandedOver: handed, LastDispatchSeq: seq,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

type listingReadmission struct {
	key      string
	recorded record.Issue
	listed   dispatch.IssueSummary
	log      []json.RawMessage
}

func rootListing(recorded record.Issue, listedAt int64, log ...json.RawMessage) listingReadmission {
	return listingReadmission{key: listingRoot, recorded: recorded, log: log, listed: dispatch.IssueSummary{Key: listingRoot, ResolvedRepo: "acme/widgets",
		Title: listingRoot, Status: "todo", Rank: "A", HandedOver: true, LastSeq: listedAt}}
}

func (l listingReadmission) reconcile(t *testing.T) (*record.Issue, int, string) {
	t.Helper()
	got, reads, logs := l.reconcileEach(t, l.log)
	return &got[0], reads, logs
}

// reconcileEach lists the issue at the same sequence once per log, the log Dispatch serves for each listing.
func (l listingReadmission) reconcileEach(t *testing.T, eventLogs ...[]json.RawMessage) ([]record.Issue, int, string) {
	t.Helper()
	w, client, logs := writeBoard(t, "testing", 1, nil, nil)
	putOutboxIssue(t, w.pool, w.records, l.recorded)
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.ConfirmNeverMerged(ctx, tx, l.key)
	})
	if i := slices.IndexFunc(client.listed, func(summary dispatch.IssueSummary) bool { return summary.Key == l.key }); i >= 0 {
		client.listed[i] = l.listed
	} else {
		client.listed = append(client.listed, l.listed)
	}
	var got []record.Issue
	for _, eventLog := range eventLogs {
		client.logs[l.key] = eventLog
		if err := w.reconcile(context.Background()); err != nil {
			t.Fatalf("reconcile the listing of %s: %v", l.key, err)
		}
		issue := readIssue(t, w.pool, l.key)
		if issue == nil {
			t.Fatalf("%s has no record after the listing", l.key)
		}
		got = append(got, *issue)
	}
	return got, client.logReads[l.key], logs.String()
}

func TestAListingReadmissionRecordsTheSequenceOfTheMoveBackToTodo(t *testing.T) {
	t.Parallel()
	under := writeRoot
	for _, tc := range []struct {
		name       string
		listing    listingReadmission
		moved      int64
		generation uint64
	}{
		{name: "a person's todo of a done root", moved: 2, generation: 2,
			listing: rootListing(doneListingRoot(record.DoneStatus, true, 1), 4,
				rootMoveEvent(2, listingPerson, "todo", "status", ""), rootNoteEvent(3), rootNoteEvent(4))},
		{name: "the controller's session's todo of a done root", moved: 2, generation: 2,
			listing: rootListing(doneListingRoot(record.DoneStatus, true, 1), 5,
				rootMoveEvent(2, listingController, "todo", "status", "controller"), rootNoteEvent(3), rootNoteEvent(5))},
		{name: "a root whose todo the daemon applied before its label", moved: 2, generation: 2,
			listing: rootListing(doneListingRoot("todo", false, 3), 5,
				rootMoveEvent(2, listingPerson, "todo", "status", ""), rootNoteEvent(3), rootMoveEvent(4, listingPerson, "todo", "labels", ""),
				rootNoteEvent(5))},
		{name: "a person's todo of a closed child", moved: 2, generation: 3,
			listing: listingReadmission{key: writeChild, recorded: closedWriteChild(),
				log: []json.RawMessage{liveChildStatusEvent(2, "person", "todo", "status"), commentEvent(3), commentEvent(4)},
				listed: dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B", Parent: &under,
					LastSeq: 4}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, _, _ := tc.listing.reconcile(t)
			listedAt := tc.listing.listed.LastSeq
			if got.Generation != tc.generation || got.ReadmittedGeneration != tc.generation {
				t.Fatalf("%s after the listing = generation %d, re-admitted at generation %d; want the listing to open generation %d",
					tc.listing.key, got.Generation, got.ReadmittedGeneration, tc.generation)
			}
			if got.ReadmittedSeq != tc.moved || got.LastDispatchSeq != listedAt {
				t.Fatalf("%s after the listing = re-admitted at sequence %d, Dispatch's sequence %d; want the move back to todo at %d and the listing's %d",
					tc.listing.key, got.ReadmittedSeq, got.LastDispatchSeq, tc.moved, listedAt)
			}
		})
	}
}

func TestAListingThatProvesNoMoveBackToTodoReadmitsNothing(t *testing.T) {
	t.Parallel()
	under := writeRoot
	childListed := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B", Parent: &under, LastSeq: 3}
	for _, tc := range []struct {
		name       string
		listing    listingReadmission
		proven     []json.RawMessage
		generation uint64
	}{
		{name: "no status change up to the listing", generation: 2,
			listing: rootListing(doneListingRoot(record.DoneStatus, true, 1), 3, rootNoteEvent(2), rootNoteEvent(3)),
			proven:  []json.RawMessage{rootMoveEvent(2, listingPerson, "todo", "status", ""), rootNoteEvent(3)}},
		{name: "the newest status change is not the move to todo", generation: 2,
			listing: rootListing(doneListingRoot(record.DoneStatus, true, 1), 3, rootMoveEvent(2, listingPerson, "in_progress", "status", ""), rootNoteEvent(3)),
			proven:  []json.RawMessage{rootMoveEvent(2, listingPerson, "todo", "status", ""), rootNoteEvent(3)}},
		{name: "a closed child whose log shows no move to todo", generation: 3,
			listing: listingReadmission{key: writeChild, recorded: closedWriteChild(), log: []json.RawMessage{commentEvent(2), commentEvent(3)}, listed: childListed},
			proven:  []json.RawMessage{liveChildStatusEvent(2, "person", "todo", "status"), commentEvent(3)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := tc.listing.recorded
			got, _, logs := tc.listing.reconcileEach(t, tc.listing.log, tc.proven)
			first, second := got[0], got[1]
			if first.Generation != before.Generation || first.ReadmittedGeneration != before.ReadmittedGeneration || first.ReadmittedSeq != before.ReadmittedSeq ||
				first.Status != before.Status || first.DispatchStatus != before.DispatchStatus || first.LastDispatchSeq != before.LastDispatchSeq {
				t.Fatalf("%s after a listing at 3 whose log proves no move back to todo = generation %d re-admitted %d at %d, %s with Dispatch's %s at %d; "+
					"want it as it stood, generation %d re-admitted %d at %d, %s with Dispatch's %s at %d",
					tc.listing.key, first.Generation, first.ReadmittedGeneration, first.ReadmittedSeq, first.Status, first.DispatchStatus, first.LastDispatchSeq,
					before.Generation, before.ReadmittedGeneration, before.ReadmittedSeq, before.Status, before.DispatchStatus, before.LastDispatchSeq)
			}
			lines := loggedMessages(t, logs, unprovenListingLine)
			if len(lines) != 1 || lines[0]["issue"] != tc.listing.key || lines[0]["listed"] != float64(3) {
				t.Fatalf("the lines of the listing that re-admits nothing = %v, want one naming %s at the listing's 3:\n%s", lines, tc.listing.key, logs)
			}
			if second.Generation != tc.generation || second.ReadmittedGeneration != tc.generation || second.ReadmittedSeq != 2 || second.LastDispatchSeq != 3 {
				t.Fatalf("%s after the next listing at the same 3, whose log shows the move back to todo at 2 = generation %d, re-admitted at generation %d, "+
					"sequence %d, Dispatch's sequence %d; want generation %d re-admitted at 2 and the listing's 3",
					tc.listing.key, second.Generation, second.ReadmittedGeneration, second.ReadmittedSeq, second.LastDispatchSeq, tc.generation)
			}
		})
	}
}
