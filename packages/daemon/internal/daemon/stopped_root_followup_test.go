package daemon

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAPersonsTodoResumesTheRootAfterASessionsTodo(t *testing.T) {
	t.Parallel()
	t.Run("Backlog", func(t *testing.T) {
		testAPersonsTodoResumesTheRootAfterASessionsTodo(t, false)
	})
	t.Run("Todo removes the label and Backlog restores it", func(t *testing.T) {
		testAPersonsTodoResumesTheRootAfterASessionsTodo(t, true)
	})
}

func testAPersonsTodoResumesTheRootAfterASessionsTodo(t *testing.T, combinedWrites bool) {
	t.Helper()
	r := newPersonHandoverRig(t, 1)
	root := r.create(asSession, "Sort vouchers by settlement period", map[string]any{"labels": []string{dispatch.LegionLabel}})
	observer := observeHistoryReadmissionOfGeneration(r, 2, root.Key)
	r.admit(root.Key)
	architect := r.architectToken(root.Key)
	previousCalls := len(r.rt.Calls())
	board, err := pgx.Connect(t.Context(), r.scratch.database)
	if err != nil {
		t.Fatalf("open the scratch Dispatch database: %v", err)
	}
	defer board.Close(t.Context())
	requireLifecycle := func(wantSeq int64, wantStops bool) {
		t.Helper()
		var seq int64
		var stops bool
		err := board.QueryRow(t.Context(), `select seq, stops_work from workflow_task_issue_lifecycle
			where issue_key = $1 order by seq desc limit 1`, root.Key).Scan(&seq, &stops)
		if err != nil || seq != wantSeq || stops != wantStops {
			t.Fatalf("Dispatch lifecycle = sequence %d, stops work %t, err=%v, want %d and %t", seq, stops, err, wantSeq, wantStops)
		}
	}
	var park scratchEvent
	if combinedWrites {
		changeLabelAndStatus := func(status, label, change string) scratchEvent {
			t.Helper()
			issue := r.patch(root.Key, asPerson, map[string]any{"status": status, "labels": []string{label}})
			event := historyPersonStatusEvent(r, issue, "issue.updated")
			var payload struct {
				Changed     []string `json:"changed"`
				LabelChange string   `json:"legion_label_change"`
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil || event.status() != status ||
				payload.LabelChange != change || !slices.Contains(payload.Changed, "status") {
				t.Fatalf("one event must move to %s and record label change %q: %s (%v)", status, change, event.Payload, err)
			}
			return event
		}
		removed := changeLabelAndStatus("todo", "inventory", "removed")
		observer.handled(root.Key, removed)
		requireHeldRootBeforeSecondStart(t, r, root.Key, removed.Seq)
		requireLifecycle(removed.Seq, true)
		park = changeLabelAndStatus("backlog", dispatch.LegionLabel, "added")
		if park.Seq <= removed.Seq {
			t.Fatalf("the Backlog relabel must follow the removal: %d <= %d", park.Seq, removed.Seq)
		}
	} else {
		park = historyPersonStatusEvent(r, r.setStatus(root.Key, "backlog"), "issue.updated")
	}
	observer.handled(root.Key, park)
	requireHeldRootBeforeSecondStart(t, r, root.Key, park.Seq)
	requireLifecycle(park.Seq, true)
	if stopped := r.record(root.Key); stopped.StopSeq != park.Seq {
		t.Fatalf("the daemon is stopped at sequence %d, want Backlog sequence %d", stopped.StopSeq, park.Seq)
	}

	moved := r.patch(root.Key, asSession, map[string]any{"status": "todo"})
	sessionTodo := r.newestEvent(root.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == moved.LastSeq })
	if sessionTodo.Seq <= park.Seq || sessionTodo.status() != "todo" || sessionTodo.Actor != (scratchActor{Kind: "session", ID: scratchSession}) {
		t.Fatalf("premise: the session must move the issue to Todo after the person parked it: %+v", sessionTodo)
	}
	observer.handled(root.Key, sessionTodo)
	requireHeldRootBeforeSecondStart(t, r, root.Key, park.Seq)

	for _, fields := range []map[string]any{
		{"title": "Sort vouchers by the month they cleared"},
		{"labels": []string{dispatch.LegionLabel, "finance"}},
		{"title": "Sort vouchers by cleared month and vendor", "status": "todo"},
		{"labels": []string{dispatch.LegionLabel, "vouchers"}, "status": "todo"},
		{"priority": nil, "status": "todo"},
	} {
		edit := historyPersonStatusEvent(r, r.patch(root.Key, asPerson, fields), "issue.updated")
		observer.handled(root.Key, edit)
		requireHeldRootBeforeSecondStart(t, r, root.Key, park.Seq)
	}
	requireLifecycle(park.Seq, true)

	todo := historyPersonStatusEvent(r, r.setStatus(root.Key, "todo"), "issue.updated")
	if todo.Seq <= sessionTodo.Seq {
		t.Fatalf("the person's explicit Todo produced no new event after the session's Todo %s", sessionTodo.factID())
	}
	var payload struct {
		Changed       []string `json:"changed"`
		TodoAfterStop int64    `json:"todo_after_stop"`
	}
	if err := json.Unmarshal(todo.Payload, &payload); err != nil || payload.TodoAfterStop != park.Seq ||
		slices.Contains(payload.Changed, "status") {
		t.Fatalf("the person's Todo must name stop %d and keep the literal status diff, got %+v (%v)", park.Seq, payload, err)
	}
	move, fact, err := intake.ReadTaskIssueLifecycle(t.Context(), observer.client.IssueEvent, intake.IssueHint{
		Issue: root.Key, Revision: todo.Seq, Event: todo.ID, Kind: todo.Type, Lifecycle: true,
	})
	if err != nil || !move.Resumed || fact.DispatchUser() != "smoke" {
		t.Fatalf("the person's explicit Todo %s after the session must authorize a resume, got %+v, %+v, %v",
			todo.factID(), move, fact, err)
	}
	requireLifecycle(todo.Seq, false)
	observer.handled(root.Key, todo)
	observer.firstStartOfGeneration(t, root.Key, 2)
	testwait.Eventually(t, "the readmitted architect to start in the runtime", func() bool {
		return len(launchesSince(r.rt, architect, previousCalls)) > 0
	})
	subject := dispatchSubject(root.Key, todo.Type)
	original, _ := historyAdmissionNotification(t, observer.stream, subject, todo, 0)
	ctx := testwait.Context(t)
	event, err := observer.stream.GetMsg(ctx, original)
	if err != nil {
		t.Fatalf("read the person's original Todo for replay: %v", err)
	}
	ack, err := observer.js.Publish(ctx, subject, event.Data)
	if err != nil || ack.Duplicate || ack.Sequence <= original {
		t.Fatalf("replay must deliver a fresh envelope for the same person event: %+v (%v)", ack, err)
	}
	dispatchHandled(t, observer.js, r.cfg.Project, ack.Sequence)
	if got := r.record(root.Key); got.Generation != 2 || got.StoppedBy != "" || got.ReadmittedSeq != todo.Seq {
		t.Fatalf("the person's Todo at %d must readmit %s once, got %+v", todo.Seq, root.Key, got)
	}
	if starts := rootArchitectStartsIn(t, r, root.Key, 2); starts != 1 {
		t.Fatalf("generation 2 of %s has %d architect starts, want 1", root.Key, starts)
	}
	if launches := launchesSince(r.rt, architect, previousCalls); len(launches) != 1 {
		t.Fatalf("%s launched %d replacement architects, want 1", root.Key, len(launches))
	}
}

func TestAPersonsReviewIsKeptDuringALabelStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		removeLabel, carry    bool
		sessionAfterRestoring bool
		todoWithRemoval       bool
		newerChanges          bool
	}{
		{name: "Backlog control"},
		{name: "label removed", removeLabel: true},
		{name: "newer changes request during label stop", removeLabel: true, newerChanges: true},
		{name: "Todo removes the label", removeLabel: true, todoWithRemoval: true},
		{name: "session Todo after restoring label", removeLabel: true, sessionAfterRestoring: true},
		{name: "carried approval during label stop", removeLabel: true, carry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPersonHandoverRig(t, 1)
			const original = "Count the depot parcels."
			root := r.create(asSession, "Reconcile the depot inventory", map[string]any{
				"labels": []string{dispatch.LegionLabel}, "spec": "# Spec\n\n" + original + "\n",
			})
			observer := observeHistoryReadmissionOfGeneration(r, 2, root.Key)
			r.admit(root.Key)
			observer.noGate(root)
			var previous scratchReview
			if tc.carry {
				before := r.issue(root.Key)
				previous = r.approve(root.PrimaryArtifactID)
				r.applied(historyPersonReviewEvent(r, root, previous, before.LastSeq))
			}

			var stopped scratchIssue
			if tc.removeLabel {
				if tc.todoWithRemoval {
					stopped = r.patch(root.Key, asPerson, map[string]any{"status": "todo", "labels": []string{"inventory"}})
				} else {
					stopped = r.addLabel(root.Key, asPerson, "inventory")
				}
				if (stopped.Status == "todo") != tc.todoWithRemoval || slices.Contains(stopped.Labels, dispatch.LegionLabel) {
					t.Fatalf("premise: the label must be removed with the requested status, got %+v", stopped)
				}
			} else {
				stopped = r.setStatus(root.Key, "backlog")
			}
			stop := historyPersonStatusEvent(r, stopped, "issue.updated")
			r.applied(stop)
			requireHeldRootBeforeSecondStart(t, r, root.Key, stop.Seq)

			var review scratchReview
			if tc.carry {
				const revision = "Count the depot parcels and open packages."
				r.revise(root.PrimaryArtifactID, original, revision)
				r.revise(root.PrimaryArtifactID, revision, original)
				review = r.carriedReview(root.PrimaryArtifactID, previous.Version)
			} else {
				review = r.approve(root.PrimaryArtifactID)
			}
			approved := historyPersonReviewEvent(r, root, review, stop.Seq)
			r.applied(approved)
			observer.currentReview(root, review, approved)
			if (review.CarriesVersion != nil) != tc.carry {
				t.Fatalf("premise: review carry=%t, got %+v", tc.carry, review)
			}
			requireHeldRootBeforeSecondStart(t, r, root.Key, stop.Seq)
			if got := r.issue(root.Key); got.Status != stopped.Status {
				t.Fatalf("approval moved the stopped root to %s from %s", got.Status, stopped.Status)
			}

			var newer scratchReview
			var changed scratchEvent
			if tc.newerChanges {
				newer = r.requestChanges(root.PrimaryArtifactID, "List who will verify the parcel count.")
				if newer.Version != review.Version || newer.CarriesVersion != nil {
					t.Fatalf("premise: want a direct changes request on approved version %d, got %+v", review.Version, newer)
				}
				changed = historyPersonReviewEvent(r, root, newer, approved.Seq)
				r.applied(changed)
				observer.currentReview(root, newer, changed)
				observer.noGate(root)
				requireHeldRootBeforeSecondStart(t, r, root.Key, stop.Seq)
			}

			if tc.removeLabel {
				var restored scratchIssue
				if tc.todoWithRemoval {
					restored = r.patch(root.Key, asPerson, map[string]any{"status": "todo", "labels": []string{dispatch.LegionLabel}})
				} else {
					restored = r.addLabel(root.Key, asPerson, dispatch.LegionLabel)
				}
				if restored.Status != stopped.Status {
					t.Fatalf("label restoration moved %s to %s", root.Key, restored.Status)
				}
				event := historyPersonStatusEvent(r, restored, "issue.updated")
				observer.handled(root.Key, event)
				requireHeldRootBeforeSecondStart(t, r, root.Key, stop.Seq)
			}
			if tc.sessionAfterRestoring {
				moved := r.patch(root.Key, asSession, map[string]any{"status": "todo"})
				event := r.newestEvent(root.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == moved.LastSeq })
				if event.status() != "todo" || event.Actor != (scratchActor{Kind: "session", ID: scratchSession}) {
					t.Fatalf("premise: the session's Todo after the label restoration must reach Dispatch, got %+v", event)
				}
				observer.handled(root.Key, event)
				requireHeldRootBeforeSecondStart(t, r, root.Key, stop.Seq)
				return
			}

			var resumed scratchIssue
			if tc.removeLabel {
				resumed = r.setStatus(root.Key, "todo")
			} else {
				resumed = r.patch(root.Key, asPerson, map[string]any{"status": "todo", "title": "Reconcile the depot inventory after audit"})
			}
			todo := historyPersonStatusEvent(r, resumed, "issue.updated")
			start := observer.firstStartOfGeneration(t, root.Key, 2)
			if got := r.record(root.Key); got.Generation != 2 || got.ReadmittedSeq != todo.Seq || got.StoppedBy != "" {
				t.Fatalf("the person's Todo at %d must readmit %s once, got %+v", todo.Seq, root.Key, got)
			}
			if tc.carry {
				if start.Kept != nil {
					t.Fatalf("the carried approval at %d should leave no person review for the new architect, got %+v", approved.Seq, start.Kept)
				}
				return
			}
			if tc.newerChanges {
				if start.Kept == nil || start.Kept.Approved != 0 || len(start.Kept.Decisions) != 1 {
					t.Fatalf("the first architect of %s received %+v, want only the changes request %s", root.Key, start.Kept, changed.factID())
				}
				got := start.Kept.Decisions[0]
				if got.Issue != root.Key || got.Ref != dispatch.DocumentRef(root.Key, true, "") || got.Decision != record.DecisionDesignChangesRequested ||
					got.Actor != "user:smoke" || !got.At.Equal(newer.CreatedAt) || got.Artifact != root.PrimaryArtifactID ||
					got.Version != newer.Version || got.Seq != changed.Seq {
					t.Fatalf("the first architect of %s received %+v, want changes request %s at %d with approval %s absent",
						root.Key, got, changed.factID(), changed.Seq, approved.factID())
				}
				return
			}
			requireHistoryStartApproval(t, root.Key, start, root, review, approved)
			if ref := dispatch.DocumentRef(root.Key, true, ""); !strings.Contains(start.Task, ref) {
				t.Fatalf("the new architect's task omits the reviewed specification %s: %q", ref, start.Task)
			}
		})
	}
}

func requireHeldRootBeforeSecondStart(t *testing.T, r *personHandoverRig, key string, stopSeq int64) {
	t.Helper()
	if held := r.record(key); held.StoppedBy != key || held.Generation != 1 || held.StopSeq < stopSeq {
		t.Fatalf("%s must remain stopped in generation 1 at or after %d, got %+v", key, stopSeq, held)
	}
	if starts := rootArchitectStartsIn(t, r, key, 2); starts != 0 {
		t.Fatalf("%s has %d generation-2 architect starts while stopped, want none", key, starts)
	}
}

func rootArchitectStartsIn(t *testing.T, r *personHandoverRig, key string, generation int64) int {
	t.Helper()
	var starts int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox_written
		where issue = $1 and kind = $2 and payload->>'op' = 'start' and payload->>'role' = 'architect'
		  and (payload->>'generation')::bigint = $3`, key, string(record.OutboxKindSupervise), generation).Scan(&starts); err != nil {
		t.Fatalf("read generation %d architect starts for %s: %v", generation, key, err)
	}
	return starts
}
