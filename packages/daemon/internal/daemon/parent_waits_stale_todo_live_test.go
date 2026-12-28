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

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestARealMirrorReadingOfAnEndedChangesMarkedTodoKeepsTheParentLive(t *testing.T) {
	r, before, mark, marked := closedAfterRealNextChange(t)
	r.board.retainIssueUpdate(r.child, marked.seq+2, "todo", r.key, false)
	v := marked.seq + 2
	r.readControllerTurn()
	r.parentKeeps(before, mark, "the stale marked todo reading interrupted its parent's work")
	r.assertClosedTodoReading(v)
	if line := logLineWithFields(daemonLogged(t), staleMarkedTodoLine, "issue="+r.child,
		fmt.Sprintf("seq=%d", v), fmt.Sprintf("source_seq=%d", marked.seq)); line == "" {
		t.Fatalf("no exact marked-source decision was logged after the real reading at %d", v)
	}
	r.publishRetained(marked)
	r.parentKeeps(before, mark, "the marked todo's native delivery interrupted its parent's work")
	r.assertClosedTodoReading(v)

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
	r.assertClosedTodoReading(comment.seq)

	r.board.retainStatusChange(r.child, comment.seq+1, "in_progress", r.key, false)
	away := r.retainedStatus("in_progress", false)
	r.board.retainStatusChange(r.child, comment.seq+2, "todo", r.key, false)
	back := r.retainedStatus("todo", false)
	r.readControllerTurn()
	r.assertDeliveredTodoKeeps("the person's newer same-endpoint todo of the delivered child interrupted its parent's work before native apply",
		before, mark, comment.seq, back.seq)
	r.publishRetained(away)
	r.publishRetained(back)
	r.assertAppliedChangeKeeps("the next change the person's todo started interrupted its parent's work", before, mark, back.seq)
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestANewerUnmarkedTodoReadingHoldsTheParentBeforeItsEventLive(t *testing.T) {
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

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestARerunChildsUnmarkedTodoReadingHoldsBeforeTheRouteAppliesLive(t *testing.T) {
	r, before, mark, marked := closedAfterRealNextChange(t)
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
	r.assertDeliveredTodoKeeps("the real rerun_child todo of the delivered child interrupted its parent's work before route apply",
		before, mark, done.seq, rerun.seq)
	release()
	answer := testwait.Receive(t, "rerun_child's response after its own status fact applies", answered)
	if answer.status != http.StatusOK {
		t.Fatalf("rerun_child = %d %s, want 200", answer.status, answer.body)
	}
	r.assertAppliedChangeKeeps("the next change rerun_child's todo started interrupted its parent's work", before, mark, rerun.seq)
}

const staleMarkedTodoLine = "workflow: a controller turn's todo of a closed member is its own next change's stale todo write; the record keeps its close"

func closedAfterRealNextChange(t *testing.T) (*parentWaitsCloseLive, parentWaitsWork, int64, liveDispatchEvent) {
	t.Helper()
	r := newParentWaitsCloseLive(t)
	r.mergedChildReturnsTheParent()
	kept := r.parentWork()
	if kept.phase != phase.Implementing || kept.slot < 0 || kept.entry == 0 || kept.confirmed == 0 ||
		kept.deliveryEntry != kept.entry || kept.claimState != supervise.StateWorking {
		t.Fatalf("the returned parent has no confirmed work for the child's next change to keep: %+v", kept)
	}
	var keptMark int64
	if err := r.st.Pool().QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox_written").Scan(&keptMark); err != nil {
		t.Fatal(err)
	}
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
	r.parentKeeps(kept, keptMark, "the child's open next change interrupted the parent (R22, the owner's ruling of 2026-12-27 19:24:56Z)")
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
	r.parentKeeps(kept, keptMark, "the end of the child's next change and its checks close interrupted the parent")
	child, _ := r.childAndMirror(r.child)
	if child.LastDispatchSeq >= marked.seq || child.DispatchStatus != "testing" || r.board.wrote(r.child, "done") {
		t.Fatalf("the marked todo was not still unapplied after the real change ended and closed: %+v; writes %+v", child, r.board.writes())
	}
	r.note("real resolving read ended generation 2, then checks closed it: done/done, NextChange=0, DispatchStatus=%s at L=%d; marked todo remains only in HTTP history at S=%d", child.DispatchStatus, child.LastDispatchSeq, marked.seq)
	var mark int64
	if err := r.st.Pool().QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox_written").Scan(&mark); err != nil {
		t.Fatal(err)
	}
	r.board.listing()
	return r, kept, mark, marked
}

func (r *parentWaitsCloseLive) showAfterMergeCheck(pass bool) {
	check := dispatch.CheckBlock{BlockID: "after-merge", ArtifactID: "verification-" + r.child, When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: parentWaitsBase, MergeCommit: parentWaitsChildMerge}},
		PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsYes}}
	if !pass {
		check.PassStands = dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonFail,
			Results: []string{"fail-after-merge"}, Commit: parentWaitsChildMerge}
	}
	r.board.approve(check.ArtifactID, 1, 1)
	r.board.showResults(dispatch.IssueResults{Issue: r.child, VerificationArtifactID: check.ArtifactID, Checks: []dispatch.CheckBlock{check}})
}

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

func (r *parentWaitsCloseLive) assertTodoHolds(what string, recorded, observed int64) {
	r.t.Helper()
	if work := r.parentWork(); work.phase != phase.AwaitingChildren || work.slot < 0 {
		r.t.Fatalf("%s, keeping the parent's slot (R58): %+v", what, work)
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

// assertDeliveredTodoKeeps reads a newer todo of the child whose merge StartNextChange acted on, before
// the record applies it. That reopening is the child's next change, which neither stops the parent's
// task nor retires its worker (R22; the owner's ruling of 2026-12-27 19:24:56Z), while the record
// keeps its close.
func (r *parentWaitsCloseLive) assertDeliveredTodoKeeps(what string, before parentWaitsWork, mark, recorded, observed int64) {
	r.t.Helper()
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.LastDispatchSeq != recorded ||
		child.NextChanges == 0 || mirror.Status != "todo" || mirror.Seq != observed {
		r.t.Fatalf("%s: the record of the delivered child moved, or its delivery is unproven: child %+v, mirror %+v", what, child, mirror)
	}
	r.parentKeeps(before, mark, what)
}

// assertAppliedChangeKeeps waits for the record to apply the todo as the child's next change, which
// neither stops the parent's task nor retires its worker (R22; the owner's ruling of 2026-12-27
// 19:24:56Z).
func (r *parentWaitsCloseLive) assertAppliedChangeKeeps(what string, before parentWaitsWork, mark, seq int64) {
	r.t.Helper()
	testwait.Eventually(r.t, "the native todo to start the child's next change", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq >= seq && child.Phase != phase.Done && record.InWorkflow(*child) && record.OnNextChange(*child)
	})
	r.parentKeeps(before, mark, what)
}
