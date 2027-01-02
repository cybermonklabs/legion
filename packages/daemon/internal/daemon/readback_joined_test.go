package daemon

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var joinedPerson = map[string]any{"kind": "user", "id": "step-records", "proven": true}

const joinedReturn = 3 * time.Second

func TestTheStoredEventDecidesEachNoticeAcrossOneIssuesStory(t *testing.T) {
	t.Parallel()
	began := time.Now()
	j := newJoinedRig(t)
	x, y := j.x, j.y
	phaseAt := func(name string) { t.Logf("%s at +%s", name, time.Since(began).Round(time.Millisecond)) }
	phaseAt("booted")
	recordOutboxWrites(t, j.st.Pool())
	if err := registerGateFact(t.Context(), j.apply, j.dispatch.base, j.dispatch.token, y, record.DesignStepSpec, j.specs[y], 1); err != nil {
		t.Fatal(err)
	}
	if status, body := j.registerPlan(j.document("plan.md", implementedThenReviewed(x)), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s = %d %s", x, status, body)
	}
	var xUpdate, yUpdate joinedEvent
	for _, event := range j.feed(x) {
		if event.typ() == "issue.updated" && xUpdate == nil {
			xUpdate = event
		}
	}
	for _, event := range j.feed(y) {
		if event.typ() == "issue.updated" && yUpdate == nil {
			yUpdate = event
		}
	}
	xPlan := j.last(x, "artifact.created")
	session := j.last(x, "workflow.task.changed")["actor"].(map[string]any)

	entered, release := j.reads.hold(joinedIDRead(x, xUpdate.id()))
	held := j.deliver(xUpdate)
	testwait.ReceiveWithin(t, joinedSettle, "the daemon's read of "+x+"'s event", "its first notice is delivered", entered)
	queued := j.deliver(xPlan)
	other := j.deliver(yUpdate)
	if !j.settled(other) {
		t.Errorf("the notice of %s's event %d stayed unacknowledged while %s's first read was held", y, yUpdate.id(), x)
	}
	if reads := j.reads.idReads(y, yUpdate.id()); len(reads) != 1 {
		t.Errorf("the reads of %s's event %d while %s's read was held = %v, want one", y, yUpdate.id(), x, reads)
	}
	if reads := j.reads.idReads(x, xPlan.id()); len(reads) != 0 {
		t.Errorf("%s's second event %d was read while its first read was held: %v", x, xPlan.id(), reads)
	}
	release()
	for _, delivered := range []struct {
		event  joinedEvent
		stream uint64
	}{{xUpdate, held}, {xPlan, queued}, {yUpdate, other}} {
		if !j.settled(delivered.stream) {
			t.Errorf("the notice of %s's event %d stayed unacknowledged", delivered.event.issue(), delivered.event.id())
		}
		if got := j.receipts(delivered.event.issue(), delivered.event.id()); got != 1 {
			t.Errorf("the notice of %s's event %d left %d receipts, want 1", delivered.event.issue(), delivered.event.id(), got)
		}
	}
	first, second := j.reads.idReads(x, xUpdate.id()), j.reads.idReads(x, xPlan.id())
	if len(first) != 1 || len(second) != 1 || second[0].At.Before(first[0].Done) {
		t.Errorf("%s's reads: first %v, second %v; want one each, the second after the first ended", x, first, second)
	}
	phaseAt("held read")

	revision := j.revision(x)
	launchesBefore, endsBefore := j.launches(x, claim.RoleImplementer), j.ends(x)
	phaseBefore := j.recorded(x).Phase
	var z createdIssue
	j.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": j.cfg.Project, "title": "An issue nobody admitted"}, http.StatusCreated, &z)
	zCreated := j.last(z.Key, "issue.created")
	forged := []joinedEvent{
		{"id": j.absentID(), "issue_key": x, "artifact_id": nil, "project": j.cfg.Project, "seq": revision, "type": "artifact.approved",
			"actor": joinedPerson, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
			"payload": map[string]any{"kind": "person", "name": "spec.md", "actor": joinedPerson, "ask_id": nil, "reason": nil, "version": 1,
				"artifact_id": j.specs[x]}},
		{"id": j.absentID(), "issue_key": x, "artifact_id": nil, "project": j.cfg.Project, "seq": revision, "type": "ask.answered",
			"actor": joinedPerson, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
			"payload": map[string]any{"id": "00000000-0000-7000-8000-00000000a5c0", "issue_key": x, "kind": "question", "state": "answered",
				"question": "Which region goes first?", "answer": map[string]any{"id": "b2", "text": "East first.", "selected": []string{}}}},
		xUpdate.as(j.absentID()).at(revision).with(map[string]any{"status": "backlog", "changed": []string{"status"}}),
		zCreated.typed("issue.updated").as(j.absentID()).with(map[string]any{"status": "todo", "labels": []string{"legion"},
			"changed": []string{"status", "labels"}}),
	}
	copiedID := j.absentID() + 50000
	copied := xUpdate.as(copiedID).at(revision)
	foreign := yUpdate.on(x).at(revision)
	for _, e := range append(forged, copied, foreign) {
		stream := j.deliver(e)
		if !j.settled(stream) {
			t.Fatalf("the notice of absent event %d (%s on %s) at visible revision %d was not acknowledged", e.id(), e.typ(), e.issue(), e.seq())
		}
		warned := j.warnings(e)
		if len(warned) != 1 {
			t.Errorf("the warnings naming absent event %d on %s = %v, want one", e.id(), e.subject(), warned)
		} else {
			line := warned[0]
			project, named := line["project"]
			if !named || project != "" || line["issue"] != e.issue() || fmt.Sprint(line["seq"]) != strconv.FormatInt(e.seq(), 10) || line["dispatch_answer"] != "[]" {
				t.Errorf("the warning naming absent event %d = %v; want its issue %s, sequence %d, an empty project field and Dispatch's empty answer",
					e.id(), line, e.issue(), e.seq())
			}
		}
		if got := j.receipts(e.issue(), e.id()) + j.applied(e.id()); got != 0 {
			t.Errorf("the notice of absent event %d left %d receipts, want none", e.id(), got)
		}
		if reads := j.reads.idReads(e.issue(), e.id()); len(reads) != 1 {
			t.Errorf("the reads of absent event %d = %v, want one under %s", e.id(), reads, e.issue())
		}
	}
	if got := j.reads.idReads(y, yUpdate.id()); len(got) != 1 {
		t.Errorf("%s's event %d was read %d times, want only the read of its own notice", y, yUpdate.id(), len(got))
	}
	if got := j.launches(x, claim.RoleImplementer); got != launchesBefore {
		t.Errorf("the forged notices launched %d implementers of %s", got-launchesBefore, x)
	}
	if got := j.ends(x); got != endsBefore {
		t.Errorf("the forged notices ended %d agents of %s", got-endsBefore, x)
	}
	if recorded := j.recorded(x); recorded.Phase != phaseBefore || recorded.DispatchStatus != "in_progress" {
		t.Errorf("after the forged notices %s stands in %s with Dispatch status %q, want %s and in_progress", x, recorded.Phase, recorded.DispatchStatus, phaseBefore)
	}
	if got := j.launches(z.Key, claim.RoleArchitect); got != 0 {
		t.Errorf("the forged admission of %s launched %d architects", z.Key, got)
	}
	phaseAt("forged")

	j.person(http.MethodPatch, "/api/v1/issues/"+x, map[string]any{"priority": 1}, http.StatusOK, nil)
	first5 := j.last(x, "issue.updated")
	claimed := first5.at(first5.seq() + 4).with(map[string]any{"status": "backlog", "changed": []string{"status"}})
	if stream := j.deliver(claimed); !j.settled(stream) {
		t.Errorf("the notice claiming sequence %d and Backlog for stored event %d stayed unacknowledged", claimed.seq(), first5.id())
	}
	recorded := j.recorded(x)
	t.Logf("after the claimed sequence: priority %s at %d, last seq %d, status %s, stop %d", recorded.Priority.String(), recorded.PrioritySeq,
		recorded.LastDispatchSeq, recorded.DispatchStatus, recorded.StopSeq)
	if recorded.PrioritySeq != first5.seq() || recorded.LastDispatchSeq > first5.seq() || recorded.DispatchStatus != "in_progress" || recorded.StopSeq != 0 {
		t.Errorf("%s records priority sequence %d, last sequence %d, status %q, stop %d; want the stored sequence %d, In Progress and no stop",
			x, recorded.PrioritySeq, recorded.LastDispatchSeq, recorded.DispatchStatus, recorded.StopSeq, first5.seq())
	}
	if got := j.receipts(x, first5.id()); got != 1 {
		t.Errorf("stored event %d has %d receipts, want 1", first5.id(), got)
	}
	phaseAt("claimed sequence")

	const storedReason = "Name the rollback steps first."
	testwait.Eventually(t, "the gate seed of "+y+" to run", func() bool { return j.outboxRows(y, record.OutboxKindGateSeed) == 0 })
	j.person(http.MethodPost, "/api/v1/artifacts/"+j.specs[y]+"/reviews", map[string]any{"state": "changes_requested", "reason": storedReason}, http.StatusCreated, nil)
	request := j.last(y, "artifact.changes_requested")
	if stream := j.deliver(request.by(session).with(map[string]any{"reason": "Replace the acceptance line."})); !j.settled(stream) {
		t.Errorf("the request for changes %d stayed unacknowledged", request.id())
	}
	var told []record.Notice
	testwait.Holds(joinedSettle, testwait.Poll, func() bool {
		told = writtenNotices(t, j.st.Pool(), y, "design-changes-requested")
		return len(told) > 0
	})
	if len(told) != 1 || told[0].Actor != actorName(joinedPerson) || told[0].Reason != storedReason {
		t.Errorf("the request for changes %d told %+v; want one notice naming the stored actor %s and reason %q", request.id(), told, actorName(joinedPerson), storedReason)
	}
	if got := j.receipts(y, request.id()); got != 1 {
		t.Errorf("the request for changes %d has %d receipts, want 1", request.id(), got)
	}
	if gate := j.specGate(y); record.GateOpen(gate) {
		t.Errorf("the requests for changes left %s's gate open: %+v", y, gate)
	}
	phaseAt("changes requested")

	j.person(http.MethodPatch, "/api/v1/issues/"+x, map[string]any{"priority": 2}, http.StatusOK, nil)
	update := j.last(x, "issue.updated")
	resumesBefore := j.resumes(x)
	misaddressed := joinedEvent{"id": update.id(), "issue_key": x, "artifact_id": nil, "project": j.cfg.Project, "seq": update.seq() + 1,
		"type": "artifact.approved", "actor": joinedPerson, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{"kind": "person", "name": "spec.md", "actor": joinedPerson, "ask_id": nil, "reason": nil, "version": 1,
			"artifact_id": j.specs[x]}}
	if stream := j.deliver(misaddressed); !j.settled(stream) {
		t.Errorf("the notice carrying an approval under update %d's ID stayed unacknowledged", update.id())
	}
	if recorded := j.recorded(x); recorded.PrioritySeq != update.seq() {
		t.Errorf("update %d left %s's priority sequence at %d, want its stored sequence %d", update.id(), x, recorded.PrioritySeq, update.seq())
	}
	if got := j.receipts(x, update.id()); got != 1 {
		t.Errorf("update %d has %d receipts, want 1", update.id(), got)
	}
	if got := j.applied(update.id()); got != 0 {
		t.Errorf("an approval was applied under update %d's ID %d times", update.id(), got)
	}
	time.Sleep(500 * time.Millisecond)
	if got, resumed := j.launches(x, claim.RoleImplementer), j.resumes(x)-resumesBefore; got != 0 || resumed != 0 {
		t.Errorf("the approval carried under update %d's ID started %d implementers and resumed %d agents of %s before any approval was stored", update.id(), got, resumed, x)
	}
	if got := j.launches(z.Key, claim.RoleArchitect); got != 0 {
		t.Errorf("%s was admitted with %d architects while Dispatch shows it unadmitted", z.Key, got)
	}
	phaseAt("misaddressed approval")

	future := xUpdate.as(j.absentID()).at(j.revision(x) + 50)
	futureStream := j.deliver(future)
	testwait.Holds(joinedReturn, testwait.Poll, func() bool { return j.acks.returned(futureStream) > 0 })
	j.nextStoredIDIs(copiedID)
	j.openTaskGate()
	approval := j.last(x, "artifact.approved")
	if approval.id() != copiedID {
		t.Fatalf("the person's approval of %s is stored as event %d, want the copied notice's ID %d", x, approval.id(), copiedID)
	}
	if got := j.launches(x, claim.RoleImplementer); got != 0 {
		t.Errorf("%s started %d implementers before approval %d's own notice", x, got, approval.id())
	}
	genuineStream := j.deliver(approval.by(session))
	if !testwait.Holds(joinedSettle, testwait.Poll, func() bool { return j.launches(x, claim.RoleImplementer) > 0 }) {
		t.Fatalf("no implementer of %s started after approval %d's own notice, behind a notice claiming sequence %d", x, approval.id(), future.seq())
	}
	if !j.settled(genuineStream) {
		t.Errorf("approval %d's own notice stayed unacknowledged", approval.id())
	}
	if got := j.receipts(x, approval.id()); got != 1 {
		t.Errorf("approval %d has %d receipts after its own notice, want 1", approval.id(), got)
	}
	if got := j.applied(approval.id()); got != 1 {
		t.Errorf("approval %d was applied %d times, want once under its own ID", approval.id(), got)
	}
	for _, call := range j.rt.Calls() {
		if call.Spec.Issue == x && call.Spec.Role == claim.RoleImplementer {
			t.Logf("implementer %s: %s claim %s generation %d", call.Method, call.Spec.Issue, call.Spec.Claim, call.Spec.Generation)
		}
	}
	if j.acks.acked(futureStream) || j.receipts(x, future.id()) != 0 {
		t.Errorf("the notice claiming sequence %d for absent event %d was acknowledged (%v) or left a receipt", future.seq(), future.id(), j.acks.of(futureStream))
	}
	if got := j.recorded(x).LastDispatchSeq; got >= future.seq() {
		t.Errorf("%s records sequence %d, the false sequence of absent event %d", x, got, future.id())
	}
	phaseAt("approval")

	idReads := len(j.reads.idReads(x, approval.id()))
	if stream := j.deliver(approval); !j.settled(stream) {
		t.Errorf("the duplicate of approval %d stayed unacknowledged", approval.id())
	}
	if got := len(j.reads.idReads(x, approval.id())); got != idReads {
		t.Errorf("the duplicate of approval %d was read %d more times", approval.id(), got-idReads)
	}
	time.Sleep(500 * time.Millisecond)
	if got := j.launches(x, claim.RoleImplementer); got != 1 {
		t.Errorf("%s has %d implementer launches after the duplicate, want 1", x, got)
	}
	phaseAt("duplicate")

	next := func(priority int) joinedEvent {
		j.person(http.MethodPatch, "/api/v1/issues/"+x, map[string]any{"priority": priority}, http.StatusOK, nil)
		return j.last(x, "issue.updated")
	}
	lookup := next(3)
	j.reads.fail(1, joinedIDRead(x, lookup.id()))
	lookupStream := j.deliver(lookup)
	if !j.settled(lookupStream) {
		t.Errorf("the notice of %d whose first lookup failed stayed unacknowledged", lookup.id())
	}
	t.Logf("failed lookup: answers %v, reads %d", j.acks.of(lookupStream), len(j.reads.idReads(x, lookup.id())))
	phaseAt("failed lookup")

	delayed := next(1)
	snapshotHeld, letSnapshot := j.reads.hold(joinedSnapshotRead(x))
	delayedStream := j.deliver(delayed)
	testwait.ReceiveWithin(t, joinedSettle, "the daemon's snapshot read of "+x, "its notice is delivered", snapshotHeld)
	time.Sleep(time.Second)
	if j.acks.acked(delayedStream) {
		t.Errorf("the notice of %d was acknowledged while its snapshot read was held", delayed.id())
	}
	letSnapshot()
	if !j.settled(delayedStream) {
		t.Errorf("the notice of %d stayed unacknowledged after its snapshot read was released", delayed.id())
	}
	phaseAt("delayed snapshot")

	lagging := next(2)
	lag := j.reads.rewrite(joinedSnapshotRead(x), joinedSnapshotAt(lagging.seq()-1))
	lagStream := j.deliver(lagging)
	testwait.Holds(joinedReturn, testwait.Poll, func() bool { return j.acks.returned(lagStream) > 0 })
	if j.acks.acked(lagStream) {
		t.Errorf("the notice of %d was acknowledged while the snapshot lagged", lagging.id())
	}
	j.reads.drop(lag)
	if !j.settled(lagStream) {
		t.Errorf("the notice of %d stayed unacknowledged after the snapshot caught up", lagging.id())
	}
	t.Logf("lagging snapshot: answers %v", j.acks.of(lagStream))
	phaseAt("lagging snapshot")

	both := next(3)
	hidden := j.reads.rewrite(joinedIDRead(x, both.id()), joinedWithoutEvent(both.id()))
	behind := j.reads.rewrite(joinedSnapshotRead(x), joinedSnapshotAt(both.seq()-1))
	bothStream := j.deliver(both)
	testwait.Holds(joinedReturn, testwait.Poll, func() bool { return j.acks.returned(bothStream) > 0 })
	if j.acks.acked(bothStream) {
		t.Errorf("the notice of %d was acknowledged while both its event read and the snapshot lagged", both.id())
	}
	if got := j.warnings(both); len(got) != 0 {
		t.Errorf("the notice of %d was warned about while both reads lagged: %v", both.id(), got)
	}
	if got := j.receipts(x, both.id()); got != 0 {
		t.Errorf("the notice of %d has %d receipts while both reads lagged", both.id(), got)
	}
	j.reads.drop(hidden)
	j.reads.drop(behind)
	if !j.settled(bothStream) {
		t.Errorf("the notice of %d stayed unacknowledged after its event became visible", both.id())
	}
	if got := j.receipts(x, both.id()); got != 1 {
		t.Errorf("the notice of %d has %d receipts after its event became visible, want 1", both.id(), got)
	}
	t.Logf("both lag: answers %v", j.acks.of(bothStream))
	phaseAt("both lag")

	agent := map[string]any{"kind": "session", "id": scratchSession}
	j.asDaemon(http.MethodPatch, "/api/v1/issues/"+y, map[string]any{"status": "backlog", "actor": agent}, http.StatusOK)
	parkedBySession := j.last(y, "issue.updated")
	if actor, _ := parkedBySession["actor"].(map[string]any); actorName(actor) != actorName(agent) {
		t.Fatalf("the move of %s to Backlog is stored as by %v, want the session %s", y, parkedBySession["actor"], actorName(agent))
	}
	historyBefore := len(j.reads.readsOn(joinedHistoryRead(y)))
	j.reads.fail(1, joinedHistoryRead(y))
	parkStream := j.deliver(parkedBySession.by(joinedPerson))
	if !j.settled(parkStream) {
		t.Errorf("the notice of %s's move to Backlog %d stayed unacknowledged after its first history read failed", y, parkedBySession.id())
	}
	if answers, reads := j.acks.of(parkStream), len(j.reads.readsOn(joinedHistoryRead(y)))-historyBefore; j.acks.returned(parkStream) != 1 || reads < 2 {
		t.Errorf("the notice of %s's move to Backlog %d whose first history read failed was answered %v after %d history reads; want one return, then an acknowledgement after a second read", y, parkedBySession.id(), answers, reads)
	}
	var stopper, stopActor string
	testwait.Holds(joinedSettle, testwait.Poll, func() bool {
		stopper, stopActor = j.stop(y)
		return stopper != ""
	})
	if want := record.StopActorOf("session", scratchSession, false); stopper != y || stopActor != want {
		t.Errorf("the move of %s to Backlog %d by a session, delivered as by the person, left the stop by %q with actor %q, want %s's own stop by %q", y, parkedBySession.id(), stopper, stopActor, y, want)
	}
	if got := j.receipts(y, parkedBySession.id()); got != 1 {
		t.Errorf("the move of %s to Backlog %d has %d receipts, want 1", y, parkedBySession.id(), got)
	}
	phaseAt("session to person, failed history")

	j.person(http.MethodPatch, "/api/v1/issues/"+z.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	admitted := j.last(z.Key, "issue.updated")
	if stream := j.deliver(admitted); !j.settled(stream) {
		t.Errorf("the genuine admission notice of %s stayed unacknowledged", z.Key)
	}
	if !testwait.Holds(joinedSettle, testwait.Poll, func() bool { return j.launches(z.Key, claim.RoleArchitect) > 0 }) {
		t.Errorf("the genuine admission of %s launched no architect", z.Key)
	}
	phaseAt("admission")
}
