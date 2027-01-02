package daemon

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestColdBootDoesNotAdmitAnUnrecordedRootAfterASessionTodo(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 3)
	recordOutboxWrites(t, r.pool)
	root := r.create(asPerson, "Check filing deadlines", map[string]any{"labels": []string{dispatch.LegionLabel}})
	r.setStatus(root.Key, "todo")
	park := r.setStatus(root.Key, "backlog")
	moved := r.patch(root.Key, asSession, map[string]any{"status": "todo"})
	lifecycle := r.basisWorkflow(root.Key).Lifecycle
	if lifecycle == nil || lifecycle.Holding == nil || lifecycle.HoldSeq != park.LastSeq || moved.Status != "todo" {
		t.Fatalf("premise: want Todo while the stop at %d still holds, got issue %+v lifecycle %+v", park.LastSeq, moved, lifecycle)
	}
	unlabelledRoot := r.create(asPerson, "Check the archive retention policy", map[string]any{"labels": []string{dispatch.LegionLabel}})
	r.setStatus(unlabelledRoot.Key, "todo")
	removed := r.addLabel(unlabelledRoot.Key, asPerson, "filing")
	r.setStatus(unlabelledRoot.Key, "backlog")
	unlabelledTodo := r.patch(unlabelledRoot.Key, asSession, map[string]any{"status": "todo"})
	relabelled := r.addLabel(unlabelledRoot.Key, asPerson, dispatch.LegionLabel)
	if !(removed.LastSeq < unlabelledTodo.LastSeq && unlabelledTodo.LastSeq < relabelled.LastSeq && relabelled.Status == "todo") {
		t.Fatalf("premise: want label removal, unlabelled Todo, then label restoration at unchanged Todo: %+v %+v %+v", removed, unlabelledTodo, relabelled)
	}
	labelLifecycle := r.basisWorkflow(unlabelledRoot.Key).Lifecycle
	if labelLifecycle == nil || labelLifecycle.Holding == nil || labelLifecycle.Holding.Cause != "label_removed" {
		t.Fatalf("premise: the snapshot must still hold the label stop: %+v", labelLifecycle)
	}
	control := r.create(asPerson, "Review the filing checklist", map[string]any{"labels": []string{dispatch.LegionLabel}})
	r.setStatus(control.Key, "todo")
	r.boot()
	r.admitted(control.Key)
	if got := coldBootRootStarts(t, r, control.Key); len(got) != 1 {
		t.Fatalf("cold boot queued %d architect starts for the eligible control, want 1", len(got))
	}
	if got := coldBootRootStarts(t, r, root.Key); len(got) != 0 {
		t.Errorf("cold boot queued %d architect starts for the history-stopped root %s at Todo %d without a person's resume", len(got), root.Key, moved.LastSeq)
	}
	if local := readIssue(t, r.pool, root.Key); local != nil && local.StoppedBy == "" {
		t.Errorf("the history-stopped root acquired an unstopped local record: %+v", local)
	}
	if got := coldBootRootStarts(t, r, unlabelledRoot.Key); len(got) != 0 {
		t.Fatalf("cold boot queued %d starts despite the label stop shown by Dispatch", len(got))
	}
	if local := readIssue(t, r.pool, unlabelledRoot.Key); local != nil && local.StoppedBy == "" {
		t.Fatalf("the relabelled root acquired an unstopped local record: %+v", local)
	}
}

func TestColdBootFirstArchitectStartKeepsTheOriginalStandingReview(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 1)
	recordOutboxWrites(t, r.pool)
	root := r.create(asPerson, "Review the filing schedule", map[string]any{"labels": []string{dispatch.LegionLabel}})
	r.setStatus(root.Key, "todo")
	park := r.setStatus(root.Key, "backlog")
	review := r.approve(root.PrimaryArtifactID)
	approved := r.newestEvent(root.Key, "artifact.approved", nil)
	resumed := r.setStatus(root.Key, "todo")
	lifecycle := r.basisWorkflow(root.Key).Lifecycle
	if lifecycle == nil || lifecycle.Holding != nil || lifecycle.Resumed == nil || lifecycle.Resumed.ClearsSeq != park.LastSeq || lifecycle.Resumed.Seq != resumed.LastSeq {
		t.Fatalf("premise: the person's Todo at %d must clear stop %d: %+v", resumed.LastSeq, park.LastSeq, lifecycle)
	}
	r.boot()
	r.admitted(root.Key)
	starts := coldBootRootStarts(t, r, root.Key)
	if len(starts) != 1 || starts[0].Kept == nil || len(starts[0].Kept.Decisions) != 1 {
		t.Fatalf("the one queued architect start must carry the original approval %s, got %+v", approved.factID(), starts)
	}
	got := starts[0].Kept.Decisions[0]
	if got.Issue != root.Key || got.Ref != dispatch.DocumentRef(root.Key, true, "") || got.Decision != record.DecisionDesignApproved ||
		got.Actor != "user:smoke" || !got.At.Equal(review.CreatedAt) || got.Artifact != root.PrimaryArtifactID ||
		got.Version != review.Version || got.Seq != approved.Seq {
		t.Fatalf("the first architect got approval %+v, want %s version %d at %s by user:smoke, event %s sequence %d",
			got, root.PrimaryArtifactID, review.Version, review.CreatedAt, approved.factID(), approved.Seq)
	}
}

func coldBootRootStarts(t *testing.T, r *personHandoverRig, key string) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, raw := range textRows(t, r.pool, `select payload::text from outbox_written where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect' order by id`, key) {
		var payload record.SuperviseRequest
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatalf("decode the queued start of %s: %v", key, err)
		}
		starts = append(starts, payload)
	}
	return starts
}
