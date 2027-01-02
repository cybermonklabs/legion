package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func joinedJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestJoinedRankCuesAndStoredIssueChangesFollowDispatch(t *testing.T) {
	t.Parallel()
	began := time.Now()
	s := newJoinedRankScene(t)
	t.Logf("the daemon and its scene were ready after %s", time.Since(began).Round(time.Millisecond))
	if !t.Run("rank-cues", s.rankCues) {
		return
	}
	t.Logf("rank cues done after %s", time.Since(began).Round(time.Millisecond))
	if !t.Run("parent", s.parentChanges) {
		return
	}
	t.Logf("parent changes done after %s", time.Since(began).Round(time.Millisecond))
	t.Run("lifecycle", s.lifecycleChanges)
	t.Logf("lifecycle changes done after %s", time.Since(began).Round(time.Millisecond))
}

func (s *joinedRankScene) rankCues(t *testing.T) {
	project := s.cfg.Project
	state, ok := s.rankDecisionReading(15*time.Second, nil)
	if !ok {
		t.Fatalf("the daemon read no delivery rank decision that watches %s; its rank state is %s after the reads %v",
			s.watcher, joinedJSON(state), s.reads.readsOn(joinedRankRead(project)))
	}
	held := state.Decision
	entered, release := s.reads.hold(joinedRankRead(project))
	t.Logf("held decision read at %s: read set %s, revisions %s", held.ReadAt.Format(time.RFC3339Nano), joinedJSON(held.ReadSet), joinedJSON(held.Revisions))
	if held.Revisions == nil {
		t.Fatalf("the decision read at %s carries no revisions", held.ReadAt.Format(time.RFC3339Nano))
	}
	projectRevision, readProject := held.Revisions.Projects[project]
	watcherRevision, readWatcher := held.Revisions.Issues[s.watcher]
	if !readProject || !readWatcher {
		t.Fatalf("the decision read at %s has revisions %s, want %s and %s among them", held.ReadAt.Format(time.RFC3339Nano), joinedJSON(held.Revisions), project, s.watcher)
	}
	stillValid := func(what string) {
		t.Helper()
		if now := s.rankState(); !sameRankDecision(now.Decision, held) || now.Unread != nil {
			t.Errorf("after %s the rank state is %s, want the decision read at %s still valid", what, joinedJSON(now), held.ReadAt.Format(time.RFC3339Nano))
		}
	}
	noReceipt := func(what string, id int64) {
		t.Helper()
		if rank, applied := s.rankReceipts(id), s.applied(id); rank != 0 || applied != 0 {
			t.Errorf("%s under %d left rank receipts %d and applied receipts %d, want none", what, id, rank, applied)
		}
	}
	projectSubject := s.projectSubject("project.updated")
	settings := s.settingsUpdate()

	future := s.lastEventID() + 1000
	futureStream := s.deliverOn(projectSubject, settings.as(future).at(settings.seq()+40).with(map[string]any{"rank_revision": projectRevision + 40}))
	var given joinedGiveUp
	if !testwait.Holds(5*time.Second, testwait.Poll, func() bool {
		var found bool
		given, found = s.givenUp(futureStream)
		return found && s.answered(futureStream, "+TERM") != 0 || s.answered(futureStream, "+ACK") != 0
	}) {
		t.Errorf("the project update %d above the log was not given up and terminated: answers %v after %d log reads",
			future, s.acks.of(futureStream), len(s.reads.readsOn(joinedLogRead(future))))
	}
	retries, reads := s.answered(futureStream, "-NAK"), len(s.reads.readsOn(joinedLogRead(future)))
	if given.reason != string(record.GiveUpBound) || given.deliveries < 3 || retries < 2 || reads < given.deliveries ||
		!strings.Contains(given.lastError, dispatch.ErrEventBeyondHorizon.Error()) {
		t.Errorf("the project update %d above the log gave up as %+v after %d retries and %d log reads, want the bound after 3 or more deliveries, each reading past the horizon",
			future, given, retries, reads)
	}
	if warned := s.notStored(projectSubject, future); len(warned) != 0 {
		t.Errorf("the project update %d above the log was dropped as not stored: %v", future, warned)
	}
	noReceipt("the project update above the log", future)
	stillValid("the project update above the log was given up")

	skipped, _ := s.skipEventIDs(10)
	s.person(http.MethodPatch, "/api/v1/issues/"+s.elsewhere, map[string]any{"status": "todo"}, http.StatusOK, nil)
	gap := skipped + 4
	if _, stored := s.logEvent(gap); stored {
		t.Fatalf("Dispatch stores event %d among the skipped IDs", gap)
	}
	gapSeq := settings.seq() + 30
	gapStream := s.deliverOn(projectSubject, settings.as(gap).at(gapSeq).with(map[string]any{"rank_revision": projectRevision + 30}))
	if !s.settled(gapStream) {
		t.Fatalf("the project update %d in the gap stayed unacknowledged: %v", gap, s.acks.of(gapStream))
	}
	if answers := s.acks.of(gapStream); !slices.Equal(answers, []string{"+ACK"}) {
		t.Errorf("the project update %d in the gap was answered %v, want one acknowledgement", gap, answers)
	}
	gapWarnings := s.notStored(projectSubject, gap)
	if len(gapWarnings) != 1 || gapWarnings[0]["project"] != project || fmt.Sprint(gapWarnings[0]["seq"]) != fmt.Sprint(gapSeq) ||
		!strings.Contains(fmt.Sprint(gapWarnings[0]["dispatch_answer"]), fmt.Sprintf("higher than %d", gap)) {
		t.Errorf("the warnings of the project update %d in the gap = %v, want one naming project %s, sequence %d and a first stored id above it",
			gap, gapWarnings, project, gapSeq)
	}
	noReceipt("the project update in the gap", gap)
	stillValid("the project update in the gap")

	linked := s.last(s.watcher, "issue.updated")
	foreign := future + 1000
	forged := linked.as(foreign).at(linked.seq() + 30).with(map[string]any{"rank_revision": watcherRevision + 30})
	forgedSubject := joinedIssueSubject(forged)
	forgedStream := s.deliverOn(forgedSubject, forged)
	if !s.settled(forgedStream) {
		t.Fatalf("the forged update of %s under %d stayed unacknowledged: %v", s.watcher, foreign, s.acks.of(forgedStream))
	}
	if answers := s.acks.of(forgedStream); !slices.Equal(answers, []string{"+ACK"}) {
		t.Errorf("the forged update of %s under %d was answered %v, want one acknowledgement", s.watcher, foreign, answers)
	}
	forgedWarnings := s.notStored(forgedSubject, foreign)
	if len(forgedWarnings) != 1 || forgedWarnings[0]["issue"] != s.watcher || fmt.Sprint(forgedWarnings[0]["dispatch_answer"]) != "[]" {
		t.Errorf("the warnings of the forged update of %s under %d = %v, want one naming the issue and Dispatch's empty answer", s.watcher, foreign, forgedWarnings)
	} else if _, named := forgedWarnings[0]["project"]; !named {
		t.Errorf("the warning of the forged update of %s under %d = %v, want a project field", s.watcher, foreign, forgedWarnings[0])
	}
	if reads := s.reads.idReads(s.watcher, foreign); len(reads) == 0 {
		t.Errorf("the forged update of %s under %d made no read of its stored event", s.watcher, foreign)
	}
	if rank, applied := s.rankReceipts(foreign), s.applied(foreign); rank != 0 || applied != 0 {
		t.Fatalf("the forged update of %s under %d left rank receipts %d and applied receipts %d, want none", s.watcher, foreign, rank, applied)
	}
	stillValid("the forged update of " + s.watcher)

	s.nextStoredIDIs(future)
	s.person(http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"proven_sessions": true}, http.StatusOK, nil)
	genuine, stored := s.storedEvent(future)
	s.person(http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"proven_sessions": false}, http.StatusOK, nil)
	if !stored || genuine.typ() != "project.updated" || fmt.Sprint(genuine["project"]) != project {
		events := s.projectEvents(project)
		t.Fatalf("Dispatch's event %d is %v, want the project.updated of %s the settings write stored; its last project event is %v and the sequence stands at %d",
			future, genuine, project, events[len(events)-1], s.lastEventID())
	}
	if revision, found := genuine.payloadNumber("rank_revision"); !found || revision <= projectRevision {
		t.Fatalf("the settings write under %d carries rank revision %v, want it above the decision's %d", future, genuine.payload()["rank_revision"], projectRevision)
	}
	s.invalidatesOnce(t, "the stored project update", projectSubject, genuine, held, fmt.Sprintf("A Dispatch update changed the rank setting of %s.", project), entered)
	release()

	state, ok = s.rankDecisionReading(15*time.Second, held)
	if !ok {
		t.Fatalf("after the held read was let go the daemon read no new decision; its rank state is %s", joinedJSON(state))
	}
	second := state.Decision
	entered, release = s.reads.hold(joinedRankRead(project))
	defer release()
	s.nextStoredIDIs(foreign)
	s.person(http.MethodPatch, "/api/v1/issues/"+s.watcher, map[string]any{"priority": 1}, http.StatusOK, nil)
	genuineForeign := s.last(s.watcher, "issue.updated")
	if genuineForeign.id() != foreign {
		t.Fatalf("the priority write on %s was stored as event %d, want %d", s.watcher, genuineForeign.id(), foreign)
	}
	t.Logf("second decision read at %s: revisions %s; the stored update of %s carries %v", second.ReadAt.Format(time.RFC3339Nano),
		joinedJSON(second.Revisions), s.watcher, genuineForeign.payload()["rank_revision"])
	s.invalidatesOnce(t, "the stored update of "+s.watcher, joinedIssueSubject(genuineForeign), genuineForeign, second,
		fmt.Sprintf("A newer Dispatch rank input changed %s.", s.watcher), entered)
}

func (s *joinedRankScene) invalidatesOnce(t *testing.T, what, subject string, genuine joinedEvent, decision *record.RankDecision, reason string, asked <-chan struct{}) {
	t.Helper()
	id := genuine.id()
	stream := s.deliverOn(subject, genuine)
	if !s.settled(stream) {
		t.Fatalf("%s %d stayed unacknowledged: %v", what, id, s.acks.of(stream))
	}
	invalidated := s.rankState()
	if rank := s.rankReceipts(id); rank != 1 || !sameRankDecision(invalidated.Decision, decision) || invalidated.Unread == nil || invalidated.Unread.Reason != reason {
		t.Errorf("after %s %d the rank state is %s with %d rank receipts, want the decision read at %s unread for %q under one receipt",
			what, id, joinedJSON(invalidated), rank, decision.ReadAt.Format(time.RFC3339Nano), reason)
	}
	again := s.deliverOn(subject, genuine)
	if !s.settled(again) {
		t.Fatalf("%s %d delivered again stayed unacknowledged: %v", what, id, s.acks.of(again))
	}
	if now, rank := s.rankState(), s.rankReceipts(id); rank != 1 || joinedJSON(now) != joinedJSON(invalidated) {
		t.Errorf("%s %d delivered again left the rank state %s with %d rank receipts, want %s under one receipt", what, id, joinedJSON(now), rank, joinedJSON(invalidated))
	}
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Errorf("after %s %d the daemon asked Dispatch for no new decision", what, id)
	}
}

func (s *joinedRankScene) parentChanges(t *testing.T) {
	for queued, ancestor := range map[string]string{s.queued: s.chain, s.queuedElsewhere: s.elsewhere} {
		if rec := s.recorded(queued); rec.Status != "todo" || !rec.HandedOver || rec.Tree != rec.Key || !slices.Contains(rec.Ancestry, ancestor) {
			t.Fatalf("%s is recorded with status %s, handed over %t, tree %s and ancestry %v; want a queued root under %s",
				queued, rec.Status, rec.HandedOver, rec.Tree, rec.Ancestry, ancestor)
		}
	}
	snapshotReads := func(issue string) int { return len(s.reads.readsOn(joinedSnapshotRead(issue))) }

	s.person(http.MethodPatch, "/api/v1/issues/"+s.chain, map[string]any{"title": "The chain, renamed"}, http.StatusOK, nil)
	titled := s.last(s.chain, "issue.updated")
	if changed, _ := titled.payload()["changed"].([]any); slices.Contains(changed, any("parent")) {
		t.Fatalf("the title write on %s stored %v", s.chain, titled.payload())
	}
	queuedReads, chainReads := snapshotReads(s.queued), snapshotReads(s.chain)
	claimed := s.deliver(titled.with(map[string]any{"parent": s.elsewhere, "ancestors": []string{s.elsewhere}, "changed": []string{"parent"}}))
	if !s.settled(claimed) {
		t.Fatalf("the notice of %s under %d stayed unacknowledged: %v", s.chain, titled.id(), s.acks.of(claimed))
	}
	if len(s.reads.idReads(s.chain, titled.id())) == 0 {
		t.Errorf("the notice of %s under %d made no read of its stored event", s.chain, titled.id())
	}
	if !testwait.Holds(5*time.Second, testwait.Poll, func() bool { return snapshotReads(s.chain) > chainReads }) {
		t.Errorf("the notice of %s under %d made no read of its workflow", s.chain, titled.id())
	}
	time.Sleep(700 * time.Millisecond)
	if roots, more := s.rootLines(s.chain), snapshotReads(s.queued)-queuedReads; len(roots) != 0 || more != 0 {
		t.Errorf("a parent change that only the notice of %s under %d names queued %v and read %s %d more times, want no root queued or read",
			s.chain, titled.id(), roots, s.queued, more)
	}

	s.person(http.MethodPatch, "/api/v1/issues/"+s.chain, map[string]any{"parent": s.elsewhere}, http.StatusOK, nil)
	moved := s.last(s.chain, "issue.updated")
	if changed, _ := moved.payload()["changed"].([]any); !slices.Contains(changed, any("parent")) {
		t.Fatalf("the parent write on %s stored %v", s.chain, moved.payload())
	}
	queuedReads = snapshotReads(s.queued)
	plain := s.deliver(moved.with(map[string]any{"parent": nil, "ancestors": []string{}, "changed": []string{"title"}}))
	if !s.settled(plain) {
		t.Fatalf("the notice of %s under %d stayed unacknowledged: %v", s.chain, moved.id(), s.acks.of(plain))
	}
	var roots []string
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		roots = s.rootLines(s.chain)
		return slices.Contains(roots, s.queued) && snapshotReads(s.queued) > queuedReads
	}) {
		t.Errorf("the parent change that Dispatch stores for %s under %d queued %v and read %s %d more times, want %s queued and read again",
			s.chain, moved.id(), roots, s.queued, snapshotReads(s.queued)-queuedReads, s.queued)
	}
	if slices.Contains(roots, s.queuedElsewhere) || len(s.rootLines(s.elsewhere)) != 0 {
		t.Errorf("the parent change of %s queued %v and %v under %s, want only %s", s.chain, roots, s.rootLines(s.elsewhere), s.elsewhere, s.queued)
	}
}

func (s *joinedRankScene) lifecycleChanges(t *testing.T) {
	titles := 0
	retitle := func() map[string]any {
		titles++
		return map[string]any{"title": fmt.Sprintf("Renamed for the %d time", titles)}
	}
	change := func(name, issue string, write map[string]any, notice func(stored, prior joinedEvent) joinedEvent) (joinedEvent, int) {
		t.Helper()
		ends := s.ends(issue)
		prior := s.last(issue, "issue.updated")
		s.person(http.MethodPatch, "/api/v1/issues/"+issue, write, http.StatusOK, nil)
		stored := s.last(issue, "issue.updated")
		if stored.id() == prior.id() {
			t.Fatalf("%s: the write %v on %s stored no event", name, write, issue)
		}
		stream := s.deliver(notice(stored, prior))
		if !s.settled(stream) {
			t.Fatalf("%s: the notice of %s under %d stayed unacknowledged: %v", name, issue, stored.id(), s.acks.of(stream))
		}
		if len(s.reads.idReads(issue, stored.id())) == 0 {
			t.Errorf("%s: the notice of %s under %d made no read of its stored event", name, issue, stored.id())
		}
		return stored, ends
	}
	asTitleEdit := func(stored, prior joinedEvent) joinedEvent {
		notice := stored.without("legion_label_change")
		changed, _ := stored.payload()["changed"].([]any)
		for _, field := range changed {
			key := fmt.Sprint(field)
			if value, found := prior.payload()[key]; found {
				notice = notice.with(map[string]any{key: value})
			}
		}
		if label, found := prior.payload()["legion_label_change"]; found {
			notice = notice.with(map[string]any{"legion_label_change": label})
		}
		return notice.with(map[string]any{"changed": []string{"title"}})
	}
	claiming := func(fields map[string]any) func(stored, prior joinedEvent) joinedEvent {
		return func(stored, _ joinedEvent) joinedEvent { return stored.with(fields) }
	}
	staysInWork := func(name, issue string, ends int) {
		t.Helper()
		time.Sleep(500 * time.Millisecond)
		if rec := s.recorded(issue); !record.InWorkflow(rec) || rec.StopSeq != 0 || s.ends(issue) != ends {
			t.Errorf("%s: %s is at phase %s, status %s, stop %d, with %d agents ended (%d before); want it still at work",
				name, issue, rec.Phase, rec.Status, rec.StopSeq, s.ends(issue), ends)
		}
	}
	stops := func(name, issue string, stored joinedEvent, ends int) {
		t.Helper()
		var rec record.Issue
		if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
			rec = s.recorded(issue)
			return !record.InWorkflow(rec) && s.ends(issue) > ends
		}) {
			t.Errorf("%s: %s is at phase %s, status %s, stop %d, with %d agents ended (%d before); want it stopped by event %d at %d",
				name, issue, rec.Phase, rec.Status, rec.StopSeq, s.ends(issue), ends, stored.id(), stored.seq())
		}
		t.Logf("%s: %s stopped at phase %s, status %s, stop %d", name, issue, rec.Phase, rec.Status, rec.StopSeq)
	}

	name := "stored priority, notice of a title edit"
	stored, _ := change(name, s.x, map[string]any{"priority": 1}, asTitleEdit)
	if rec := s.recorded(s.x); rec.Priority.String() != "P1" || rec.PrioritySeq != stored.seq() {
		t.Errorf("%s: %s records priority %s at %d, want P1 at %d", name, s.x, rec.Priority.String(), rec.PrioritySeq, stored.seq())
	}
	prioritySeq := stored.seq()

	name = "stored title, notice of a priority change"
	change(name, s.x, retitle(), claiming(map[string]any{"priority": 3, "changed": []string{"priority"}}))
	if rec := s.recorded(s.x); rec.Priority.String() != "P1" || rec.PrioritySeq != prioritySeq {
		t.Errorf("%s: %s records priority %s at %d, want P1 at %d", name, s.x, rec.Priority.String(), rec.PrioritySeq, prioritySeq)
	}

	name = "stored title, notice removing the label"
	_, ends := change(name, s.x, retitle(), claiming(map[string]any{"labels": []string{}, "legion_label_change": "removed", "changed": []string{"labels"}}))
	staysInWork(name, s.x, ends)

	name = "stored title, notice of a Backlog move"
	_, ends = change(name, s.x, retitle(), claiming(map[string]any{"status": "backlog", "changed": []string{"status"}}))
	staysInWork(name, s.x, ends)

	name = "stored label removal, notice of a title edit"
	stored, ends = change(name, s.y, map[string]any{"labels": []string{}}, asTitleEdit)
	stops(name, s.y, stored, ends)

	name = "stored Backlog move, notice of a title edit"
	stored, ends = change(name, s.x, map[string]any{"status": "backlog"}, asTitleEdit)
	stops(name, s.x, stored, ends)
}
