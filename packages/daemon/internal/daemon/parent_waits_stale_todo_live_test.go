//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The change's actual marked todo remains in HTTP history while its change resolves and the
// checks close commits. A real controller read, not a pre-classified tick, must keep that close
// and the parent's work, and hold none of its next start. Later passes make no new reading,
// including after the marked delivery. Admission passes leave a running parent alone whatever its
// children, so after each reading the parent's worker completes its phase, alternating its
// implementer and its tester, and the next start must run.
func TestARealMirrorReadingOfAnEndedChangesMarkedTodoKeepsTheParentLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark, marked := closedAfterRealNextChange(t)
	// Writing todo when Dispatch already shows todo changes no status. The actual newest status
	// source remains the marked write, not this later person's event at observation sequence V.
	r.board.retainIssueUpdate(r.child, marked.seq+2, "todo", r.key, false)
	v := marked.seq + 2
	r.readControllerTurn()
	r.parentKeeps(before, mark, "the stale marked todo reading interrupted its parent's work")
	r.nextStartRuns("the parent's next start, testing, running after the stale marked todo reading")
	r.assertClosedTodoReading(v)
	if line := logLineWithFields(daemonLogged(t), staleMarkedTodoLine, "issue="+r.child,
		fmt.Sprintf("seq=%d", v), fmt.Sprintf("source_seq=%d", marked.seq)); line == "" {
		t.Fatalf("no exact marked-source decision was logged after the real reading at %d", v)
	}
	r.worker.endTurn()
	before, mark = r.workNextTask()
	r.publishRetained(marked)
	r.parentKeeps(before, mark, "the marked todo's native delivery interrupted its parent's work")
	r.nextStartRuns("the parent's next start, implementing, running after the marked todo's native delivery")
	r.assertClosedTodoReading(v)
	r.worker.endTurn()
	before, mark = r.workNextTask()

	// The actual status-repair ticks above retire the identity, whose row finished when its
	// request landed. A comment raises V, but it cannot make the consumed status source S fresh.
	var identities int
	if err := r.st.Pool().QueryRow(t.Context(), "select count(*) from status_write_ids where issue = $1", r.child).Scan(&identities); err != nil {
		t.Fatal(err)
	}
	if identities != 0 {
		t.Fatalf("the native tick did not retire the finished marked identity: %d remain", identities)
	}
	comment := r.board.retainCue(r.child, "comment.created", map[string]any{"id": "comment-after-sweep", "body": "The checks close still stands."})
	r.note("native identity sweep complete, then a non-status comment advanced V to %d; newest status source remains S=%d", comment.seq, marked.seq)
	r.readControllerTurn()
	r.note("the comment's real mirror-only reading committed; the next admission pass makes no new reading")
	r.parentKeeps(before, mark, "a comment after the native identity sweep interrupted its parent's work")
	r.nextStartRuns("the parent's next start, testing, running after the comment's reading")
	r.assertClosedTodoReading(comment.seq)
	r.worker.endTurn()
	r.workNextTask()

	// A person then moves away and back. The newest source is now fresh, even though the todo
	// endpoint equals the record's DispatchStatus. No same-status shortcut may hide that reopen.
	r.board.retainStatusChange(r.child, comment.seq+1, "in_progress", r.key, false)
	away := r.retainedStatus("in_progress", false)
	r.board.retainStatusChange(r.child, comment.seq+2, "todo", r.key, false)
	back := r.retainedStatus("todo", false)
	r.readControllerTurn()
	r.assertTodoHolds("the person's newer same-endpoint todo did not hold its parent before native apply", comment.seq, back.seq)
	r.publishRetained(away)
	r.publishRetained(back)
	r.assertAppliedTodoHolds(back.seq)
}

// With no marked source at all, a newer todo holds before its own event and afterward. The close
// is the real checks close, not a seeded done state or a fact carrying a fabricated source flag.
func TestANewerUnmarkedTodoReadingHoldsTheParentBeforeItsEventLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r := newParentWaitsCloseLive(t)
	r.mergedChildReturnsTheParent()
	r.holdDone.Store(true)
	r.holdReads.Store(false)
	testwait.Eventually(t, "the real checks close with its done write unrun", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.Phase == phase.Done && child.Status == record.DoneStatus && child.ClosedOnChecksAt != nil
	})
	r.board.trackStatusWrites(r.child, r.seq)
	r.board.listing()
	r.board.retainStatusChange(r.child, r.seq+1, "todo", r.key, false)
	reopen := r.retainedStatus("todo", false)
	r.readControllerTurn()
	r.assertTodoHolds("the unmarked newer todo reading did not hold its parent before native apply", r.seq, reopen.seq)
	r.publishRetained(reopen)
	r.assertAppliedTodoHolds(reopen.seq)
}

// The architect's rerun is an actual route write, held after Dispatch records its unmarked todo
// and before the route can apply its answer. The issue still has its earlier change's identity,
// but neither that unrelated identity nor the route's daemon actor proves this new todo stale.
func TestARerunChildsUnmarkedTodoReadingHoldsBeforeTheRouteAppliesLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, _, _, marked := closedAfterRealNextChange(t)
	r.releaseClose()
	r.holdChangeWrites.Store(false)
	r.holdDone.Store(false)
	testwait.Eventually(t, "the real close's done status request to land", func() bool { return r.board.wrote(r.child, "done") })
	done := r.retainedStatus("done", false)
	r.publishRetained(done)
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.DispatchStatus != record.DoneStatus || child.LastDispatchSeq != done.seq {
		t.Fatalf("the real close echo did not establish the rerun's closed reading: %+v", child)
	}
	var kept bool
	if err := r.st.Pool().QueryRow(t.Context(), "select exists(select 1 from status_write_ids where issue = $1 and matched_seq is null)", r.child).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if !kept {
		t.Fatal("the rerun control has no kept unmatched identity of the actual earlier marked write")
	}
	written, release := r.board.holdStatusReply(r.child, "todo")
	grant := r.arch.grant()
	type response struct {
		status int
		body   []byte
	}
	answered := make(chan response, 1)
	go func() {
		status, body := r.d.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": grant, "issue": r.child}, false)
		answered <- response{status, body}
	}()
	rerun := testwait.Receive(t, "rerun_child's actual unmarked todo request to land before its response", written)
	source, err := intake.StatusChangeOf(rerun.raw)
	if err != nil || source.WriteID != "" || !source.DaemonActor || !source.Changed || rerun.seq <= marked.seq {
		t.Fatalf("the route did not make a genuine daemon-authored unmarked status change after the marked write: %+v, %v", source, err)
	}
	r.note("rerun_child's actual unmarked todo landed at %d after marked source %d; the HTTP answer, route apply and native event are withheld", rerun.seq, marked.seq)
	r.readControllerTurn()
	r.assertTodoHolds("the real rerun_child todo did not hold its parent before route apply", done.seq, rerun.seq)
	release()
	answer := testwait.Receive(t, "rerun_child's response after its own status fact applies", answered)
	if answer.status != http.StatusOK {
		t.Fatalf("rerun_child = %d %s, want 200", answer.status, answer.body)
	}
	r.assertAppliedTodoHolds(rerun.seq)
}

const staleMarkedTodoLine = "workflow: a controller turn's todo of a closed member is its own next change's stale todo write; the record keeps its close"

// closedAfterRealNextChange drives the child's merge, failed after-merge read, actual marked
// request, resolving read, endChange and checks close. Only external phase/close status writes
// wait. No identity, change-end flag, generation or close is seeded for the proof. The parent's
// tester fails its round while the next change is open, so the change holds the parent's next
// start, implementing, which the change's end and close return it to.
func closedAfterRealNextChange(t *testing.T) (*parentWaitsCloseLive, parentWaitsWork, int64, liveDispatchEvent) {
	t.Helper()
	r := newParentWaitsCloseLive(t)
	r.mergedChildReturnsTheParent()
	r.board.trackStatusWrites(r.child, r.seq)
	priority := 1
	r.board.prioritize(r.child, liveDispatchPriority{own: &priority, resolved: &priority, from: r.child})
	r.showAfterMergeCheck(false)
	r.holdChangeWrites.Store(true)
	r.holdDone.Store(true)
	r.holdReads.Store(false)
	testwait.Eventually(t, "a failed after-merge check to start the child's real next change", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.Generation == 2 && child.NextChange == 2 && child.NextChanges == 1
	})
	testwait.Eventually(t, "the next change's actual marked todo request to land", func() bool { return r.board.wrote(r.child, "todo") })
	marked := r.retainedStatus("todo", true)
	source, err := intake.StatusChangeOf(marked.raw)
	if err != nil || source.WriteID == "" || !source.Changed || !source.DaemonActor {
		t.Fatalf("the actual next-change request retained no marked status change: %+v, %v", source, err)
	}
	var identity *record.StatusWriteID
	r.write("read the identity committed by the actual status request", func(tx pgx.Tx) error {
		var err error
		identity, err = r.records.StatusWriteByID(t.Context(), tx, source.WriteID)
		return err
	})
	if identity == nil || identity.Issue != r.child || identity.ReadSeq >= marked.seq || identity.MatchedSeq != 0 {
		t.Fatalf("the actual request has no coherent unmatched identity: %+v, source %+v", identity, source)
	}
	r.note("native next change started generation 2; actual marked request retained UUID %s at S=%d, read fence %d, unmatched", identity.WriteID, marked.seq, identity.ReadSeq)
	r.nextStartHeld(r.child, "the open next change holds the parent")
	r.worker.endTurn()
	r.showAfterMergeCheck(true)
	resolved := r.board.retainCue(r.child, "result.recorded", map[string]any{
		"result_id": "pass-after-change", "check_block_id": "after-merge", "verdict": "pass", "commit_sha": parentWaitsChildMerge,
	})
	r.publishRetained(resolved)
	testwait.Eventually(t, "the resolving HTTP read to end the change and the real checks close to commit", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.Phase == phase.Done && child.Status == record.DoneStatus && child.Generation == 2 &&
			child.NextChange == 0 && child.NextChanges == 1 && child.ClosedOnChecksAt != nil
	})
	r.waitForState("the parent returned after the actual change ended and closed", func(state api.State) bool {
		parent := state.Issues[r.key]
		return parent.Phase == phase.Implementing && parent.Slot != nil && parent.PhaseEntry == parent.GivenEntry
	})
	before, mark := r.workNextTask()
	child, _ := r.childAndMirror(r.child)
	if child.LastDispatchSeq >= marked.seq || child.DispatchStatus != "testing" || r.board.wrote(r.child, "done") {
		t.Fatalf("the marked todo was not still unapplied after the real change ended and closed: %+v; writes %+v", child, r.board.writes())
	}
	r.note("real resolving read ended generation 2, then checks closed it: done/done, NextChange=0, DispatchStatus=%s at L=%d; marked todo remains only in HTTP history at S=%d", child.DispatchStatus, child.LastDispatchSeq, marked.seq)
	r.board.listing()
	return r, before, mark, marked
}

func (r *parentWaitsCloseLive) showAfterMergeCheck(pass bool) {
	check := dispatch.CheckBlock{BlockID: "after-merge", ArtifactID: "verification-" + r.child, When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: parentWaitsBase, MergeCommit: parentWaitsChildMerge}},
		PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsYes}}
	if !pass {
		check.PassStands = dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonFail,
			Results: []string{"fail-after-merge"}, Commit: parentWaitsChildMerge}
	}
	// The close read reads the approval of the Verification document its results name.
	r.board.approve(check.ArtifactID, 1, 1)
	r.board.showResults(dispatch.IssueResults{Issue: r.child, VerificationArtifactID: check.ArtifactID, Checks: []dispatch.CheckBlock{check}})
}

// readControllerTurn uses the named real controller channel: applyControllerTick does the actual
// listing and event-log HTTP reads before applying the mirror, workflow and admission handlers.
func (r *parentWaitsCloseLive) readControllerTurn() {
	r.t.Helper()
	at := time.Now()
	select {
	case r.controllerTicks <- at:
	case <-testwait.Context(r.t).Done():
		r.t.Fatal("the real controller loop never received its tick")
	}
	id := fmt.Sprintf("controller-tick:%s:%%:%d", r.cfg.Project, at.UnixNano())
	testwait.Eventually(r.t, "the actual controller reading and deciding transaction to commit", func() bool {
		var applied bool
		if err := r.st.Pool().QueryRow(r.t.Context(), "select exists(select 1 from processed_events where source = 'controller' and event_id like $1)", id).Scan(&applied); err != nil {
			r.t.Fatal(err)
		}
		return applied
	})
	r.note("the actual controller tick and its HTTP source recovery committed at %s", at.Format(time.RFC3339Nano))
}

func (r *parentWaitsCloseLive) retainedStatus(status string, marked bool) liveDispatchEvent {
	r.t.Helper()
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	for _, event := range slices.Backward(r.board.retained[r.child]) {
		var envelope struct {
			Payload struct {
				Status  string `json:"status"`
				WriteID string `json:"write_id"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(event.raw, &envelope); err != nil {
			r.t.Fatal(err)
		}
		if envelope.Payload.Status == status && (envelope.Payload.WriteID != "") == marked {
			return event
		}
	}
	r.t.Fatalf("the board retained no %s event of %s (marked %t)", status, r.child, marked)
	return liveDispatchEvent{}
}

// publishRetained publishes event, one the board retained of the child, as Dispatch's publisher
// does: stored under the board's next event id first (publishDispatch), so the intake's read-back
// of it by that id finds the event it delivers.
func (r *parentWaitsCloseLive) publishRetained(event liveDispatchEvent) {
	r.t.Helper()
	var stored map[string]any
	if err := json.Unmarshal(event.raw, &stored); err != nil {
		r.t.Fatal(err)
	}
	kind, _ := stored["type"].(string)
	id := r.publishDispatch("notifications.dispatch.issue."+r.child+"."+kind, stored)
	testwait.Eventually(r.t, "the native retained Dispatch event to apply", func() bool {
		var applied bool
		if err := r.st.Pool().QueryRow(context.Background(), "select exists(select 1 from processed_events where source = 'dispatch' and event_id = $1)", id).Scan(&applied); err != nil {
			r.t.Fatal(err)
		}
		return applied
	})
	r.note("native event applied: %s at %d", kind, event.seq)
}

func (r *parentWaitsCloseLive) assertClosedTodoReading(seq int64) {
	r.t.Helper()
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 2 || child.NextChange != 0 ||
		child.ClosedOnChecksAt == nil || child.LastDispatchSeq != seq || child.DispatchStatus != "todo" || mirror.Status != "todo" || mirror.Seq != seq ||
		child.Title != r.child || child.Rank != "U" || child.Parent == nil || *child.Parent != r.key || child.Priority != record.P1 ||
		!child.Resolved.Known || child.Resolved.Priority != record.P1 || child.Resolved.From != r.child {
		r.t.Fatalf("the proven todo reading lost the checks close or actual observation metadata: child %+v, mirror %+v", child, mirror)
	}
}

// assertTodoHolds has the parent's worker complete its phase (finishPhase) while the child's newer
// todo, at observed, is in the mirror alone and the child's record is still closed at recorded, and
// requires that todo to hold the parent's next start. The route applies the completion before it
// answers, so the parent's phase is read at once; admission gives the slot back in a pass of its
// own after that commit, which heldOn waits for.
func (r *parentWaitsCloseLive) assertTodoHolds(what string, recorded, observed int64) {
	r.t.Helper()
	r.finishPhase()
	if work := r.parentWork(); work.phase != phase.AwaitingChildren {
		r.t.Fatalf("%s: %+v", what, work)
	}
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.LastDispatchSeq != recorded ||
		mirror.Status != "todo" || mirror.Seq != observed {
		r.t.Fatalf("a mirror status gained movement or readmission authority: child %+v, mirror %+v", child, mirror)
	}
	r.heldOn(r.child, what)
}

func (r *parentWaitsCloseLive) assertAppliedTodoHolds(seq int64) {
	r.t.Helper()
	testwait.Eventually(r.t, "the native todo to reopen the child", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq >= seq && child.Phase != phase.Done && record.InWorkflow(*child)
	})
	for range 3 {
		r.tick()
		r.heldOn(r.child, "the applied todo still holds its parent")
	}
}
