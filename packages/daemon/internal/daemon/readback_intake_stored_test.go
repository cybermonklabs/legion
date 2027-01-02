package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReadbackTakesTheStoredSequenceAndStatusOverTheNotice(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	key := r.key(1)
	r.seedRoot(r.rootAt(key, phase.Admitted))
	r.boot()
	readbackFillHistory(r, key, 2, 4)
	stored := readbackPriorityUpdate(r, key, 5, 1)
	r.store(stored)
	r.board.feed(key, 5)
	notice := stored.with(map[string]any{"status": "backlog", "changed": []string{"status"}, "last_seq": 9, "priority": nil, "resolved_priority": nil})
	notice.Seq = 9
	seq := r.publish(notice)
	if !readbackSettled(t, r, seq) {
		t.Errorf("the notice claiming sequence 9 and Backlog for stored event %d at sequence 5 and In Progress stayed unacknowledged", stored.ID)
	}
	if reads := r.board.idReadsOf(stored.ID); len(reads) == 0 || reads[0].Issue != key {
		t.Errorf("the reads of event %d = %+v, want a read under %s", stored.ID, reads, key)
	}
	issue := r.recorded(key)
	if issue.PrioritySeq != 5 || issue.Priority.String() != "P1" {
		t.Errorf("%s records priority %s at sequence %d, want P1 at the stored sequence 5", key, issue.Priority.String(), issue.PrioritySeq)
	}
	if issue.StopSeq != 0 || issue.StoppedBy != "" || issue.Phase != phase.Admitted || issue.DispatchStatus != "in_progress" || issue.LastDispatchSeq > 5 {
		t.Errorf("%s = phase %s, Dispatch status %s, sequence %d, stop %d by %q; want admitted, in_progress, at most sequence 5 and no stop",
			key, issue.Phase, issue.DispatchStatus, issue.LastDispatchSeq, issue.StopSeq, issue.StoppedBy)
	}
	if warnings := r.notStoredLines(dispatchSubject(key, notice.Type), stored.ID); len(warnings) != 0 {
		t.Errorf("the stored event %d was warned about as absent: %+v", stored.ID, warnings)
	}
}

func TestReadbackAppliesTheStoredTypeOfTheNamedEventAndEachEventOnItsOwnNotice(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	r.gatedRoot(key, artifact, 1)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument(artifact)
	update := readbackPriorityUpdate(r, key, 2, 1)
	approval := r.approval(key, artifact, 1, 3, busPerson)
	r.store(update)
	r.store(approval)
	one := 1
	r.board.prioritize(key, liveDispatchPriority{own: &one, resolved: &one})
	r.board.feed(key, approval.Seq)
	misaddressed := approval
	misaddressed.ID = update.ID
	if !readbackSettled(t, r, r.publish(misaddressed)) {
		t.Fatalf("the notice carrying approval %d under update %d's id stayed unacknowledged", approval.ID, update.ID)
	}
	applied := r.recorded(key)
	if applied.Priority.String() != "P1" || applied.PrioritySeq < update.Seq {
		t.Errorf("update %d left %s at priority %s sequence %d, want P1 at sequence %d or later", update.ID, key, applied.Priority.String(), applied.PrioritySeq, update.Seq)
	}
	if gate := r.gate(key); record.GateOpen(gate) {
		t.Errorf("the notice naming update %d opened %s's gate: %s", update.ID, key, gateShown(gate))
	}
	readbackRequireReceipts(t, r, approval.ID, 0)
	if reads := r.board.idReadsOf(approval.ID); len(reads) != 0 {
		t.Errorf("approval %d was read before its own notice: %+v", approval.ID, reads)
	}
	if !readbackSettled(t, r, r.publish(approval)) {
		t.Fatalf("approval %d's own notice stayed unacknowledged", approval.ID)
	}
	if gate := r.gate(key); !record.GateOpen(gate) {
		t.Errorf("approval %d's own notice left %s's gate at %s, want it open", approval.ID, key, gateShown(gate))
	}
	readbackRequireReceipts(t, r, approval.ID, 1)
	if issue := r.recorded(key); issue.PrioritySeq != applied.PrioritySeq {
		t.Errorf("%s's priority sequence after approval %d = %d, want %d: update %d applies once", key, approval.ID, issue.PrioritySeq, applied.PrioritySeq, update.ID)
	}
}

func TestReadbackOpensTheGateOnlyForTheStoredPersonsApproval(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	person, session := r.key(1), r.key(2)
	for _, key := range []string{person, session} {
		r.gatedRoot(key, "spec-"+key, 1)
	}
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, person, session)
	for _, key := range []string{person, session} {
		r.board.holdDocument("spec-" + key)
	}
	for _, row := range []struct {
		key               string
		stored, delivered map[string]any
		open              bool
	}{
		{person, busPerson, busSession, true},
		{session, busSession, busPerson, false},
	} {
		stored := r.approval(row.key, "spec-"+row.key, 1, 2, row.stored)
		r.store(stored)
		r.board.feed(row.key, stored.Seq)
		notice := stored.with(map[string]any{"actor": row.delivered})
		notice.Actor = row.delivered
		if !readbackSettled(t, r, r.publish(notice)) {
			t.Errorf("approval %d of %s stayed unacknowledged", stored.ID, row.key)
		}
		if gate := r.gate(row.key); record.GateOpen(gate) != row.open {
			t.Errorf("approval %d stored from %v and delivered as from %v left %s's gate %s, want open=%t",
				stored.ID, row.stored, row.delivered, row.key, gateShown(gate), row.open)
		}
		readbackRequireReceipts(t, r, stored.ID, 1)
	}
}

func TestReadbackRecordsTheStoredResponderOfAnAnswer(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	person, session := r.key(1), r.key(2)
	for _, key := range []string{person, session} {
		r.waitingOnAsk(key, "ask-"+key)
	}
	r.boot()
	for _, row := range []struct {
		key               string
		stored, delivered map[string]any
		closer            string
		personSeq         int64
	}{
		{person, busPerson, busSession, record.ClosedByPerson, 2},
		{session, busSession, busPerson, record.ClosedByOther, 0},
	} {
		ask := "ask-" + row.key
		stored := r.askAnswered(row.key, ask, 2, row.stored)
		r.store(stored)
		r.board.feed(row.key, stored.Seq)
		notice := stored
		notice.Actor = row.delivered
		if !readbackSettled(t, r, r.publish(notice)) {
			t.Errorf("answer %d of %s stayed unacknowledged", stored.ID, ask)
		}
		mirrored := r.rootAsk(row.key, ask)
		if mirrored.Open || mirrored.ClosedBy != row.closer || mirrored.ClosedSeq != stored.Seq || mirrored.PersonAnswerSeq != row.personSeq {
			t.Errorf("answer %d stored from %v and delivered as from %v left %+v; want closed by %s at %d with person answer sequence %d",
				stored.ID, row.stored, row.delivered, mirrored, row.closer, stored.Seq, row.personSeq)
		}
		if answered := len(r.answeredByAsk(row.key)) == 1; answered != (row.personSeq > 0) {
			t.Errorf("answer %d of %s logged a person's answer %t, want %t", stored.ID, ask, answered, row.personSeq > 0)
		}
		readbackRequireReceipts(t, r, stored.ID, 1)
	}
}

func TestReadbackTellsTheStoredActorAndReasonOfARequestForChanges(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	const storedReason = "Name the exact rollback procedure."
	r.gatedRoot(key, artifact, 1)
	recordOutboxWrites(t, r.st.Pool())
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument(artifact)
	payload := reviewPayload(artifact, 1, busPerson)
	payload["reason"] = storedReason
	stored := r.event(key, "artifact.changes_requested", 2, busPerson, payload)
	r.store(stored)
	r.board.feed(key, stored.Seq)
	notice := stored.with(map[string]any{"actor": busSession, "reason": "Replace the acceptance condition."})
	notice.Actor = busSession
	if !readbackSettled(t, r, r.publish(notice)) {
		t.Fatalf("the request for changes %d stayed unacknowledged", stored.ID)
	}
	var matched []record.Notice
	testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool {
		matched = nil
		for _, landed := range writtenNotices(t, r.st.Pool(), key, "design-changes-requested") {
			if landed.Artifact == artifact && landed.Review.Seq == stored.Seq {
				matched = append(matched, landed)
			}
		}
		return len(matched) > 0
	})
	if len(matched) != 1 || matched[0].Actor != actorName(busPerson) || matched[0].Reason != storedReason {
		t.Errorf("the request for changes %d wrote notices %+v; want one naming the stored actor %s and reason %q", stored.ID, matched, actorName(busPerson), storedReason)
	}
	readbackRequireReceipts(t, r, stored.ID, 1)
}

func TestReadbackTakesTheStoredLifecycleLabelsAndPriority(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	type row struct {
		name              string
		key               string
		stored, delivered busEvent
		shown             string
		labeled           bool
		stops             bool
		priority          bool
	}
	var rows []row
	add := func(name string, build func(key string) (stored, delivered busEvent, shown string, labeled, stops, priority bool)) {
		key := r.key(len(rows) + 1)
		root := r.rootAt(key, phase.Implementing)
		r.seedRoot(root)
		stored, delivered, shown, labeled, stops, priority := build(key)
		rows = append(rows, row{name: name, key: key, stored: stored, delivered: delivered, shown: shown, labeled: labeled, stops: stops, priority: priority})
	}
	title := func(key string) busEvent {
		return r.issueUpdated(key, "in_progress", 2).with(map[string]any{"changed": []string{"title"}})
	}
	backlog := func(key string) busEvent {
		return r.issueUpdated(key, "backlog", 2)
	}
	unlabel := func(key string) busEvent {
		return r.issueUpdated(key, "in_progress", 2).with(map[string]any{"changed": []string{"labels"}, "labels": []string{}, "legion_label_change": "removed"})
	}
	add("a stored Backlog move under a notice of a title edit", func(key string) (busEvent, busEvent, string, bool, bool, bool) {
		stored := backlog(key)
		delivered := title(key)
		delivered.ID = stored.ID
		return stored, delivered, "backlog", true, true, false
	})
	add("a stored title edit under a notice of a Backlog move", func(key string) (busEvent, busEvent, string, bool, bool, bool) {
		stored := title(key)
		delivered := backlog(key)
		delivered.ID = stored.ID
		return stored, delivered, "in_progress", true, false, false
	})
	add("a stored removal of the legion label under a notice of a title edit", func(key string) (busEvent, busEvent, string, bool, bool, bool) {
		stored := unlabel(key)
		delivered := title(key)
		delivered.ID = stored.ID
		return stored, delivered, "in_progress", false, true, false
	})
	add("a stored title edit under a notice that removes the legion label", func(key string) (busEvent, busEvent, string, bool, bool, bool) {
		stored := title(key)
		delivered := unlabel(key)
		delivered.ID = stored.ID
		return stored, delivered, "in_progress", true, false, false
	})
	add("a stored priority change under a notice of a title edit", func(key string) (busEvent, busEvent, string, bool, bool, bool) {
		stored := readbackPriorityUpdate(r, key, 2, 1)
		delivered := title(key)
		delivered.ID = stored.ID
		return stored, delivered, "in_progress", true, false, true
	})
	add("a stored title edit under a notice of a priority change", func(key string) (busEvent, busEvent, string, bool, bool, bool) {
		stored := title(key)
		delivered := readbackPriorityUpdate(r, key, 2, 1)
		delivered.ID = stored.ID
		return stored, delivered, "in_progress", true, false, false
	})
	r.boot()
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			r.board.place(c.key, c.shown, "", c.labeled)
			r.store(c.stored)
			r.board.feed(c.key, 2)
			if !readbackSettled(t, r, r.publish(c.delivered)) {
				t.Fatalf("the notice of event %d stayed unacknowledged", c.stored.ID)
			}
			if reads := r.board.idReadsOf(c.stored.ID); len(reads) == 0 || reads[0].Issue != c.key {
				t.Errorf("the reads of event %d = %+v, want a read under %s", c.stored.ID, reads, c.key)
			}
			issue := r.recorded(c.key)
			if stopped := !record.InWorkflow(issue); stopped != c.stops {
				t.Errorf("%s = phase %s, status %s, stopped by %q at %d; want stopped=%t as the stored event says",
					c.key, issue.Phase, issue.Status, issue.StoppedBy, issue.StopSeq, c.stops)
			}
			if got := issue.Priority.String() == "P1" && issue.PrioritySeq == 2; got != c.priority {
				t.Errorf("%s records priority %s at %d; want the stored priority change=%t", c.key, issue.Priority.String(), issue.PrioritySeq, c.priority)
			}
		})
	}
}
