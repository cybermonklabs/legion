package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// While the listing waits for the consumer, the child has no recorded parent. The same
// release records the parent first, then decides the child on its own latest todo writer.
func TestHeldChildTodoUsesLatestStatusSource(t *testing.T) {
	t.Parallel()
	const parent, child = architectTodo, grandchildTodo
	const person, unproven = "todo-writer", "ses_unproven"
	initial := shownUnder(child, "triage", parent, false)
	createdTodo := initial
	createdTodo.Status = "todo"
	edited := shownUnder(child, "todo", parent, false)
	edited.LastSeq, edited.Title = 2, "Renamed after creation"
	personTodo := shownUnder(child, "todo", parent, false)
	personTodo.LastSeq = 2
	commented := personTodo
	commented.LastSeq = 3
	triaged := initial
	triaged.LastSeq = 3
	agentTodo := personTodo
	agentTodo.LastSeq = 4
	agentEdited := agentTodo
	agentEdited.LastSeq, agentEdited.Title = 5, "Renamed after the second todo"

	for _, tc := range []struct {
		name      string
		listed    dispatch.Issue
		shown     dispatch.Issue
		history   []json.RawMessage
		sourceSeq int64
		person    string
		unproven  string
	}{
		{
			name: "CreatedTodoThenTitleEdit", listed: createdTodo, shown: edited,
			history: []json.RawMessage{
				heldTodoSourceIssueEvent(t, createdTodo, "issue.created", "user", "creator", ""),
				heldTodoSourceIssueEvent(t, edited, "issue.updated", "session", "ses_editor", "title"),
			},
		},
		{
			name: "PersonTodoWithLaterComment", listed: initial, shown: commented,
			history: []json.RawMessage{
				heldTodoSourceIssueEvent(t, initial, "issue.created", "user", "creator", ""),
				heldTodoSourceIssueEvent(t, personTodo, "issue.updated", "user", person, "status"),
				json.RawMessage(fmt.Sprintf(`{"id":3,"issue_key":%q,"seq":3,"type":"comment.created",`+
					`"actor":{"kind":"user","id":"commenter"},"notify":true,"payload":{"body":"A later comment"}}`, child)),
			},
			sourceSeq: 2, person: person,
		},
		{
			name: "UnprovenTodoAfterRoundTrip", listed: personTodo, shown: agentEdited,
			history: []json.RawMessage{
				heldTodoSourceIssueEvent(t, initial, "issue.created", "user", "creator", ""),
				childTodoLog(child, "ses_architect", true)[0],
				heldTodoSourceIssueEvent(t, triaged, "issue.updated", "user", "triager", "status"),
				heldTodoSourceIssueEvent(t, agentTodo, "issue.updated", "session", unproven, "status"),
				heldTodoSourceIssueEvent(t, agentEdited, "issue.updated", "user", "editor", "title"),
			},
			sourceSeq: 4, unproven: unproven,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			w, client, _ := writeBoard(t, noIdentity, "", "testing", 1, nil, nil)
			w.handlers = append([]intake.Handler{blockers.NewMirror(w.records, w.dispatchProject)}, w.handlers...)
			target := holdTodoSourceStream(t, w)
			listing := childTodoSummary(child, parent, tc.listed.Rank, false)
			listing.Status, listing.LastSeq = tc.listed.Status, tc.listed.LastSeq
			client.listed = append(client.listed[:2], childTodoSummary(parent, writeRoot, "D", false), listing)
			client.issues = map[string]dispatch.Issue{child: tc.listed}
			client.logs[parent] = childTodoLog(parent, "ses_architect", true)
			client.logs[child] = tc.history[:tc.listed.LastSeq]
			if err := w.reconcile(ctx); err != nil {
				t.Fatalf("boot listing: %v", err)
			}
			assertHeldTodoSourceListing(t, w, parent, child, target)
			initialReads := 0
			if tc.listed.Status == "todo" {
				initialReads = 1
			}
			if reads := client.logReads[child]; reads != initialReads {
				t.Fatalf("the boot listing read %s's log %d times, want %d", child, reads, initialReads)
			}

			client.issues[child], client.logs[child] = tc.shown, tc.history
			// Deliver the todo in the comment case; deliver the title edit in the other two.
			delivered := tc.history[len(tc.history)-1]
			if tc.person != "" {
				delivered = tc.history[1]
			}
			event := decodeHeldTodoSourceIssue(t, w.dispatchProject, child, delivered)
			prepared, err := w.prepareRepository(ctx, event)
			if err != nil || !prepared.Observed || prepared.Seq != tc.shown.LastSeq || prepared.Status != "todo" {
				t.Fatalf("prepared delivery at %d = %+v, %v; want the todo view at %d", event.Seq, prepared, err, tc.shown.LastSeq)
			}
			applyHeldTodoSourceFact(t, w, strconv.FormatInt(event.Seq, 10), prepared)
			assertHeldTodoSourceListing(t, w, parent, child, target)
			if got := appliedSeqIn(t, w.pool, child); got != tc.shown.LastSeq {
				t.Fatalf("applied view sequence = %d, want %d while the child is held", got, tc.shown.LastSeq)
			}

			releaseHeldTodoSourceListing(t, w, writeRoot, parent, child, target)
			if tc.unproven != "" {
				// Check the outcome before the read count. The old code actually records this
				// child by reusing the first todo's authorization, rather than refusing it.
				assertHeldTodoSourceUnrecorded(t, w, child)
				assertHeldTodoSourceRefusal(t, w, parent, child, tc.unproven, tc.sourceSeq)
			} else if got := readIssue(t, w.pool, child); got == nil || got.Tree != writeRoot ||
				intake.ParentKey(got.Parent) != parent || got.DispatchStatus != "todo" ||
				got.Title != tc.shown.Title || got.LastDispatchSeq != tc.shown.LastSeq {
				t.Fatalf("released child = %+v, want %s under %s in %s at todo, title %q, sequence %d",
					got, child, parent, writeRoot, tc.shown.Title, tc.shown.LastSeq)
			}
			if reads := client.logReads[child] - initialReads; reads != 1 || prepared.TodoSourceUnread ||
				prepared.StatusSourced != (tc.sourceSeq != 0) || prepared.StatusSourceSeq != tc.sourceSeq ||
				prepared.PersonActor != tc.person || prepared.ActorSession != tc.unproven || prepared.StatusRights {
				t.Fatalf("prepared todo after one delivery = %+v, history reads = %d; want one read, source sequence %d, person %q, session %q and no session authorization",
					prepared, reads, tc.sourceSeq, tc.person, tc.unproven)
			}
		})
	}

	t.Run("RecoveryHoldsBetweenPrepareAndApply", testRecoveryHoldsTodoAfterPreparation)
}

// A listing holds work outside Legion as well as children it can record. A failed history
// read of the former must not pin the Dispatch consumer's floor and delay the latter.
func TestBootHoldSkipsUnrelatedChildTodoHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w, client, _ := writeBoard(t, noIdentity, "", "testing", 1, nil, nil)
	w.handlers = append([]intake.Handler{blockers.NewMirror(w.records, w.dispatchProject)}, w.handlers...)

	triage := shownUnder(strayTodo, "triage", strayParent, false)
	todo := triage
	todo.Status, todo.LastSeq = "todo", 2
	commented := todo
	commented.LastSeq = 3
	delivered := heldTodoSourceIssueEvent(t, todo, "issue.updated", "user", "todo-writer", "status")
	client.listed = append(client.listed[:2],
		childTodoSummary(architectTodo, writeRoot, "A1", false),
		dispatch.IssueSummary{Key: strayParent, ResolvedRepo: "acme/widgets", Title: strayParent, Status: "backlog", Rank: "D", LastSeq: 1},
		dispatch.IssueSummary{Key: triage.Key, ResolvedRepo: triage.ResolvedRepo, Title: triage.Title, Status: triage.Status,
			Rank: triage.Rank, Parent: triage.Parent, LastSeq: triage.LastSeq},
	)
	client.issues = map[string]dispatch.Issue{strayTodo: triage, strayParent: shownUnder(strayParent, "backlog", "", false)}
	client.logs[architectTodo] = childTodoLog(architectTodo, "ses_architect", true)
	client.logs[strayTodo] = []json.RawMessage{
		heldTodoSourceIssueEvent(t, triage, "issue.created", "user", "creator", ""),
		delivered,
		json.RawMessage(fmt.Sprintf(`{"id":3,"issue_key":%q,"seq":3,"type":"comment.created",`+
			`"actor":{"kind":"user","id":"commenter"},"notify":true,"payload":{"body":"A later comment"}}`, strayTodo)),
	}
	client.logErrs[strayTodo] = &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "HTTP 500 from the unrelated child's event log"}

	// The notification's stored event still reads back successfully. Only the separate
	// request for the issue's history fails.
	var events shelvedEvents
	js := openHeldTodoSourceStream(t, w, intake.ConsumerSpec{
		Project: w.dispatchProject, Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: hangGuardAckWait(t), Logger: w.log, PrepareRepository: w.prepareRepository,
		ReadDispatchEvent: events.Read, ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "held unrelated todo"),
	})
	subject := dispatchSubject(strayTodo, "issue.updated")
	wire, err := json.Marshal(dispatchEnvelope(subject, todo.LastSeq, delivered))
	if err != nil {
		t.Fatalf("encode the pending Dispatch notification: %v", err)
	}
	ack, err := js.Publish(ctx, subject, events.shelve(t, wire))
	if err != nil {
		t.Fatalf("publish the pending Dispatch notification: %v", err)
	}
	target := int64(ack.Sequence)
	if err := w.reconcile(ctx); err != nil {
		t.Fatalf("boot listing: %v", err)
	}
	if eligible, unrelated := w.admission.HoldsIssue(architectTodo), w.admission.HoldsIssue(strayTodo); !eligible || !unrelated || w.admission.Target() != target {
		t.Fatalf("boot holds %s: %t, %s: %t, target: %d; want both held behind %d",
			architectTodo, eligible, strayTodo, unrelated, w.admission.Target(), target)
	}
	assertHeldTodoSourceUnrecorded(t, w, architectTodo)
	assertHeldTodoSourceUnrecorded(t, w, strayTodo)
	if reads := client.logReads[architectTodo]; reads != 1 {
		t.Fatalf("the boot listing read %s's eligible todo history %d times, want once", architectTodo, reads)
	}

	client.issues[strayTodo] = commented
	w.holdPollInterval = 20 * time.Millisecond
	run, cancel := context.WithCancel(ctx)
	consumed, polled := make(chan error, 1), make(chan struct{})
	go func() { consumed <- w.consumers.Run(run, w.handlers...) }()
	go func() { w.pollHoldRelease(run); close(polled) }()
	t.Cleanup(func() {
		cancel()
		<-polled
		if err := <-consumed; err != nil {
			t.Errorf("run consumers: %v", err)
		}
	})

	testwait.Eventually(t, "the unrelated todo applies and the boot hold releases", func() bool {
		var failure string
		if err := w.pool.QueryRow(ctx, `select coalesce((select last_error from intake_failures
			where project = $1 and subject = $2 and stream_seq = $3), '')`, w.dispatchProject, subject, target).Scan(&failure); err != nil {
			t.Fatalf("read the pending delivery's failure: %v", err)
		}
		if failure != "" {
			position, err := w.consumers.DispatchPosition(ctx)
			t.Fatalf("deliver %s's todo: %s; consumer position %+v (%v), target %d, listing held %t",
				strayTodo, failure, position, err, target, w.admission.Held())
		}
		return !w.admission.Held()
	})
	if position, err := w.consumers.DispatchPosition(ctx); err != nil || position.AckFloorStream < target {
		t.Fatalf("released at consumer position %+v, %v; want the ack floor at or past %d", position, err, target)
	}
	if seq := appliedSeqIn(t, w.pool, strayTodo); seq != 3 {
		t.Fatalf("applied view for %s at sequence %d, want todo with its later comment at 3", strayTodo, seq)
	}
	if got := readIssue(t, w.pool, architectTodo); got == nil || got.Tree != writeRoot ||
		intake.ParentKey(got.Parent) != writeRoot || got.DispatchStatus != "todo" || got.LastDispatchSeq != 2 {
		t.Fatalf("released eligible child = %+v; want %s in %s at todo sequence 2", got, architectTodo, writeRoot)
	}
	assertHeldTodoSourceUnrecorded(t, w, strayTodo)
	client.readMu.Lock()
	reads := client.logReads[strayTodo]
	client.readMu.Unlock()
	if reads != 0 {
		t.Fatalf("read %s's unrelated todo history %d times, want no requests", strayTodo, reads)
	}
}

func TestHeldTodoHistoryFollowsTheObservedParentAndLabel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, listedParent, shownParent string
		listedLabel, readHistory        bool
	}{
		{name: "SameManagedParentAfterRefresh", listedParent: architectTodo, shownParent: architectTodo, listedLabel: true, readHistory: true},
		{name: "MovedToUnmanagedParent", listedParent: architectTodo, shownParent: strayParent},
		{name: "RemovedOwnLabel", listedParent: strayParent, shownParent: strayParent, listedLabel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			w, client, _ := writeBoard(t, noIdentity, "", "testing", 1, nil, nil)
			w.handlers = append([]intake.Handler{blockers.NewMirror(w.records, w.dispatchProject)}, w.handlers...)
			target := holdTodoSourceStream(t, w)
			triage := shownUnder(strayTodo, "triage", tc.listedParent, tc.listedLabel)
			listing := childTodoSummary(strayTodo, tc.listedParent, triage.Rank, tc.listedLabel)
			listing.Status, listing.LastSeq = triage.Status, triage.LastSeq
			humanParent := shownUnder(strayParent, "backlog", "", false)
			client.listed = append(client.listed[:2], childTodoSummary(architectTodo, writeRoot, "A1", false),
				dispatch.IssueSummary{Key: humanParent.Key, ResolvedRepo: humanParent.ResolvedRepo, Title: humanParent.Title,
					Status: humanParent.Status, Rank: humanParent.Rank, LastSeq: humanParent.LastSeq}, listing)
			client.issues = map[string]dispatch.Issue{strayParent: humanParent}
			client.logs[architectTodo] = childTodoLog(architectTodo, "ses_architect", true)
			if err := w.reconcile(ctx); err != nil {
				t.Fatalf("boot listing: %v", err)
			}
			assertHeldTodoSourceListing(t, w, architectTodo, strayTodo, target)

			edited := triage
			edited.Title, edited.LastSeq = "Edited in triage", 2
			edit := heldTodoSourceIssueEvent(t, edited, "issue.updated", "user", "editor", "title")
			applyHeldTodoSourceFact(t, w, "triage-edit", decodeHeldTodoSourceIssue(t, w.dispatchProject, strayTodo, edit))

			todo := edited
			todo.Status, todo.LastSeq = "todo", 3
			moved := heldTodoSourceIssueEvent(t, todo, "issue.updated", "user", "todo-writer", "status")
			view := shownUnder(strayTodo, "todo", tc.shownParent, false)
			view.Title, view.LastSeq = edited.Title, 4
			changed := "labels"
			if tc.shownParent != tc.listedParent {
				changed = "parent"
			}
			client.issues[strayTodo] = view
			client.logs[strayTodo] = []json.RawMessage{
				heldTodoSourceIssueEvent(t, triage, "issue.created", "user", "creator", ""), edit, moved,
				heldTodoSourceIssueEvent(t, view, "issue.updated", "user", "editor", changed),
			}
			wantReads := 1
			if !tc.readHistory {
				wantReads = 0
				client.logErrs[strayTodo] = &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "unrelated child history must not be read"}
			}
			event := decodeHeldTodoSourceIssue(t, w.dispatchProject, strayTodo, moved)
			prepared, err := w.prepareRepository(ctx, event)
			if err != nil || !prepared.Observed || prepared.HandedOver || prepared.Parent != tc.shownParent || prepared.Seq != 4 ||
				client.logReads[strayTodo] != wantReads || prepared.TodoSourceUnread != !tc.readHistory {
				t.Fatalf("prepare %s as last shown: %+v, %v; want %d history reads and unread %t, got %d reads",
					strayTodo, prepared, err, wantReads, !tc.readHistory, client.logReads[strayTodo])
			}
			if tc.readHistory && (!prepared.StatusSourced || prepared.StatusSourceSeq != 3 || prepared.PersonActor != "todo-writer") {
				t.Fatalf("status source after the held triage refresh: %+v; want the person's todo at 3", prepared)
			}
			applyHeldTodoSourceFact(t, w, "child-todo", prepared)
			assertHeldTodoSourceListing(t, w, architectTodo, strayTodo, target)

			if !tc.readHistory {
				// The new parent joins the live tree after the child's unread summary has
				// already refreshed. Release must not turn that summary into a known-empty history.
				parent := shownUnder(strayParent, "todo", writeRoot, false)
				parent.LastSeq = 2
				direct := heldTodoSourceIssueEvent(t, parent, "issue.updated", "user", "parent-writer", "status")
				applyHeldTodoSourceFact(t, w, "parent-joins", decodeHeldTodoSourceIssue(t, w.dispatchProject, strayParent, direct))
				if got := readIssue(t, w.pool, strayParent); got == nil || got.Tree != writeRoot {
					t.Fatalf("parent joining after the unread refresh = %+v, want %s in %s", got, strayParent, writeRoot)
				}
			}
			releaseHeldTodoSourceListing(t, w, writeRoot, architectTodo, strayTodo, target)
			if !tc.readHistory {
				assertHeldTodoSourceUnrecorded(t, w, strayTodo)
			} else if got := readIssue(t, w.pool, strayTodo); got == nil || got.Tree != writeRoot ||
				intake.ParentKey(got.Parent) != architectTodo || got.LastDispatchSeq != 4 {
				t.Fatalf("released child = %+v, want %s under %s in %s at sequence 4", got, strayTodo, architectTodo, writeRoot)
			}
		})
	}
}

// ListIssues has already captured the old listing when the event prepares from the newer
// row. Recovery then gets that listing and can hold both issues before the event applies.
type heldTodoSourceRecoveryDispatch struct {
	*eventLogDispatch
	afterSnapshot func()
}

func (d *heldTodoSourceRecoveryDispatch) ListIssues(ctx context.Context, project string, statuses []string) ([]dispatch.IssueSummary, error) {
	listing, err := d.eventLogDispatch.ListIssues(ctx, project, statuses)
	d.afterSnapshot()
	return listing, err
}

func testRecoveryHoldsTodoAfterPreparation(t *testing.T) {
	t.Helper()
	const tree, parent, child = "LEGION-275", "LEGION-276", "LEGION-277"
	const session, eventID = "ses_unproven", "3"
	ctx := t.Context()
	line := newAncestryLine(t, tree)
	w := line.w
	w.dispatchProject, w.engine, w.admission = "LEGION", line.engine, line.admit
	w.handlers = []intake.Handler{blockers.NewMirror(line.records, w.dispatchProject), line.engine, line.admit}
	target := holdTodoSourceStream(t, w)

	triage := shownUnder(child, "triage", parent, false)
	shown := shownUnder(child, "todo", parent, false)
	shown.LastSeq, shown.Title = 3, "Renamed after an unproven todo"
	edit := heldTodoSourceIssueEvent(t, shown, "issue.updated", "user", "editor", "title")
	event := decodeHeldTodoSourceIssue(t, w.dispatchProject, child, edit)
	listing := childTodoSummary(child, parent, triage.Rank, false)
	listing.Status, listing.LastSeq = triage.Status, triage.LastSeq
	line.client.listed = []dispatch.IssueSummary{listing, childTodoSummary(parent, tree, "B", false)}
	parentRow := shownUnder(parent, "todo", tree, false)
	parentRow.LastSeq = 2
	line.client.issues[parent] = parentRow
	line.client.issues[child] = triage
	client := &heldTodoSourceRecoveryDispatch{eventLogDispatch: &eventLogDispatch{
		chainDispatch: *line.client,
		logs: map[string][]json.RawMessage{
			parent: childTodoLog(parent, "ses_architect", true),
			child:  {heldTodoSourceIssueEvent(t, triage, "issue.created", "user", "creator", "")},
		},
	}}
	w.dispatch = client
	var prepared intake.DispatchIssue
	client.afterSnapshot = func() {
		if w.admission.Held() || readIssue(t, w.pool, parent) != nil {
			t.Fatal("the recovery must not hold a listing or record the parent before the edit prepares")
		}
		client.issues[child] = shown
		client.logs[child] = append(client.logs[child], childTodoLog(child, session, false)[0], edit)
		var err error
		prepared, err = w.prepareRepository(ctx, event)
		if err != nil || !prepared.Observed || prepared.Seq != 3 || prepared.HandedOver ||
			!prepared.TodoSourceUnread || client.logReads[child] != 0 {
			t.Fatalf("prepare before recovery commits = %+v, %v; history reads = %d; want the observed edit, with provenance unread",
				prepared, err, client.logReads[child])
		}
	}

	// The repository has just answered again; recovery reads and reconciles its own listing.
	w.recovering = map[string]bool{"acme/widgets": true}
	w.recoverRepositories(ctx)
	assertHeldTodoSourceListing(t, w, parent, child, target)
	if reads := client.logReads[child]; reads != 0 {
		t.Fatalf("the recovery read a triage child's log %d times, want none", reads)
	}

	_, err := intake.ApplyFact(ctx, w.pool, "dispatch", eventID, prepared, w.handlers...)
	var later *intake.RetryLater
	applied := appliedSeqIn(t, w.pool, child)
	if !errors.As(err, &later) || !later.Waiting || applied != 0 {
		t.Fatalf("unread edit after recovery held the child: apply = %v, applied sequence = %d; want RetryLater with Waiting and sequence 0", err, applied)
	}
	assertHeldTodoSourceListing(t, w, parent, child, target)

	prepared, err = w.prepareRepository(ctx, event)
	if err != nil || prepared.TodoSourceUnread || !prepared.UnprovenChildTodo() || prepared.ActorSession != session ||
		prepared.StatusSourceSeq != 2 || client.logReads[child] != 1 {
		t.Fatalf("prepare the same event again = %+v, %v; history reads = %d; want one read and the unproven writer %s at 2",
			prepared, err, client.logReads[child], session)
	}
	applyHeldTodoSourceFact(t, w, eventID, prepared)
	if got := appliedSeqIn(t, w.pool, child); got != 3 {
		t.Fatalf("applied sequence after replay = %d, want 3", got)
	}
	assertHeldTodoSourceListing(t, w, parent, child, target)
	releaseHeldTodoSourceListing(t, w, tree, parent, child, target)
	// A retry that already advanced the held summary to 3 would leave the subsequent
	// same-sequence replay unable to replace it. Release must use the replay's writer.
	assertHeldTodoSourceUnrecorded(t, w, child)
	assertHeldTodoSourceRefusal(t, w, parent, child, session, 2)
}

func heldTodoSourceIssueEvent(t *testing.T, row dispatch.Issue, typ, kind, actor, changed string) json.RawMessage {
	t.Helper()
	payload := map[string]any{"key": row.Key, "status": row.Status, "title": row.Title, "parent": row.Parent,
		"rank": row.Rank, "resolved_repo": row.ResolvedRepo, "labels": []string{}, "external_links": []any{}}
	if row.HandedOver {
		payload["labels"] = []string{dispatch.LegionLabel}
	}
	if changed != "" {
		payload["changed"] = []string{changed}
	}
	raw, err := json.Marshal(map[string]any{"id": row.LastSeq, "issue_key": row.Key, "seq": row.LastSeq, "type": typ,
		"actor": map[string]string{"kind": kind, "id": actor}, "notify": true, "payload": payload})
	if err != nil {
		t.Fatalf("encode Dispatch event: %v", err)
	}
	return raw
}

func decodeHeldTodoSourceIssue(t *testing.T, project, key string, raw json.RawMessage) intake.DispatchIssue {
	t.Helper()
	fact, _, err := intake.DecodeDispatchEvent(project, key, raw)
	issue, ok := fact.(intake.DispatchIssue)
	if err != nil || !ok {
		t.Fatalf("decode the live issue event of %s: %T, %v", key, fact, err)
	}
	return issue
}

func holdTodoSourceStream(t *testing.T, w *workflowRuntime) int64 {
	t.Helper()
	js := openHeldTodoSourceStream(t, w, intake.ConsumerSpec{
		Project: w.dispatchProject, Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: time.Second, NakDelay: time.Millisecond, Logger: w.log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "held todo source"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "held todo source"),
	})
	// The durable is open but not consuming. One matching pending notification makes the
	// real listing reconcile hold rows; the test later delivers the consumer's position fact.
	ack, err := js.Publish(t.Context(), "notifications.dispatch.issue."+w.dispatchProject+"-999.issue.updated",
		[]byte(`{"seq":1,"type":"issue.updated","payload":{"status":"todo"}}`))
	if err != nil {
		t.Fatalf("publish the pending Dispatch notification: %v", err)
	}
	return int64(ack.Sequence)
}

func openHeldTodoSourceStream(t *testing.T, w *workflowRuntime, spec intake.ConsumerSpec) jetstream.JetStream {
	t.Helper()
	// writeBoard's consumers are on a pooled server whose publishing handle it does not
	// expose. Use a private stream rather than taking a second server from the pool.
	_, url := testnats.StartInProcess(t)
	js, err := jetstream.New(testnats.Connect(t, url))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	w.consumers, err = intake.OpenConsumers(t.Context(), js, w.pool, spec)
	if err != nil {
		t.Fatalf("open consumers: %v", err)
	}
	return js
}

func applyHeldTodoSourceFact(t *testing.T, w *workflowRuntime, eventID string, fact intake.Fact) {
	t.Helper()
	result, err := intake.ApplyFact(t.Context(), w.pool, "dispatch", eventID, fact, w.handlers...)
	if err != nil || result.Duplicate || result.OutdatedBy != 0 {
		t.Fatalf("apply %T %s: result %+v, %v; want a fresh application", fact, eventID, result, err)
	}
}

func assertHeldTodoSourceListing(t *testing.T, w *workflowRuntime, parent, child string, target int64) {
	t.Helper()
	if !w.admission.HoldsIssue(parent) || !w.admission.HoldsIssue(child) || w.admission.Target() != target {
		t.Fatalf("want both %s and %s held at stream position %d; got parent held %t, child held %t, target %d",
			parent, child, target, w.admission.HoldsIssue(parent), w.admission.HoldsIssue(child), w.admission.Target())
	}
	if got := readIssue(t, w.pool, parent); got != nil {
		t.Fatalf("parent %s is recorded before release: %+v", parent, got)
	}
	assertHeldTodoSourceUnrecorded(t, w, child)
}

func releaseHeldTodoSourceListing(t *testing.T, w *workflowRuntime, tree, parent, child string, target int64) {
	t.Helper()
	applyHeldTodoSourceFact(t, w, "held-child-position", intake.DispatchConsumerPosition{AckFloorStream: target})
	if w.admission.HoldsIssue(parent) || w.admission.HoldsIssue(child) {
		t.Fatalf("the consumer reached %d without releasing both %s and %s", target, parent, child)
	}
	if got := readIssue(t, w.pool, parent); got == nil || got.Tree != tree || got.LastDispatchSeq != 2 {
		t.Fatalf("released parent = %+v, want %s in %s at sequence 2", got, parent, tree)
	}
}

func assertHeldTodoSourceUnrecorded(t *testing.T, w *workflowRuntime, child string) {
	t.Helper()
	var starts int
	err := w.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, child).Scan(&starts)
	if err != nil {
		t.Fatalf("read queued starts for %s: %v", child, err)
	}
	if got := readIssue(t, w.pool, child); got != nil || starts != 0 {
		t.Fatalf("%s: record = %+v, queued starts = %d; want neither a record nor a start", child, got, starts)
	}
}

func assertHeldTodoSourceRefusal(t *testing.T, w *workflowRuntime, parent, child, session string, seq int64) {
	t.Helper()
	var count int
	var reason string
	err := w.pool.QueryRow(t.Context(), `select count(*), coalesce(max(payload->>'reason'), '') from outbox
		where issue = $1 and kind = $2 and payload->>'kind' = $3`, parent, string(record.OutboxKindNotice), string(record.ChildReleaseStalledNotice)).Scan(&count, &reason)
	if err != nil || count != 1 || !strings.Contains(reason, child) || !strings.Contains(reason, session) ||
		!strings.Contains(reason, fmt.Sprintf("sequence %d", seq)) {
		t.Fatalf("%s's child release notices = %d (%q), %v; want one naming %s and the unproven writer %s at %d",
			parent, count, reason, err, child, session, seq)
	}
}
