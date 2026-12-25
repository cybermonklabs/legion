//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const staleMarkedTodoLine = "workflow: a controller turn's todo of a closed member is its own next change's stale todo write; the record keeps its close"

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
	if work := r.parentWork(); work.phase != phase.AwaitingChildren || work.slot != -1 {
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
