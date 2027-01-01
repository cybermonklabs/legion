package daemon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestColdBootKeepsTheOriginalLabelStopUntilThePersonConfirmsTodo(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 2)
	recordOutboxWrites(t, r.pool)
	root := r.create(asPerson, "Check filing deadlines", map[string]any{"labels": []string{dispatch.LegionLabel}})
	r.setStatus(root.Key, "todo")
	stopped := r.addLabel(root.Key, asPerson, "filing")
	r.setStatus(root.Key, "backlog")
	unlabelled := r.setStatus(root.Key, "todo")
	restored := r.addLabel(root.Key, asPerson, dispatch.LegionLabel)
	if unlabelled.LastSeq <= stopped.LastSeq || restored.LastSeq <= unlabelled.LastSeq || restored.Status != "todo" {
		t.Fatalf("before boot, want label removal, unlabelled Todo, then label restoration with Todo unchanged: %+v %+v %+v", stopped, unlabelled, restored)
	}
	control := r.create(asPerson, "Review the filing checklist", map[string]any{"labels": []string{dispatch.LegionLabel}})
	r.setStatus(control.Key, "todo")

	r.boot()
	r.admitted(control.Key)
	if starts := rootArchitectStartsIn(t, r, control.Key, 1); starts != 1 {
		t.Fatalf("cold boot queued %d architect starts for the eligible control, want 1", starts)
	}
	testwait.Eventually(t, "the first boot to read the exact outstanding stop", func() bool {
		for line := range strings.Lines(r.logs.String()) {
			var seen struct {
				Issue    string `json:"issue"`
				StopSeq  int64  `json:"stop_seq"`
				Revision int64  `json:"dispatch_seq"`
			}
			if json.Unmarshal([]byte(line), &seen) == nil && seen.Issue == root.Key &&
				seen.StopSeq == stopped.LastSeq && seen.Revision == restored.LastSeq {
				return true
			}
		}
		return false
	})
	if board := r.issue(root.Key); board.Status != "todo" || board.LastSeq != restored.LastSeq {
		t.Fatalf("cold boot moved the stopped issue at revision %d: %+v", restored.LastSeq, board)
	}
	if starts := rootArchitectStartsIn(t, r, root.Key, 1); starts != 0 {
		t.Fatalf("cold boot queued %d architect starts before an authorized Todo", starts)
	}
	confirmed := r.setStatus(root.Key, "todo")
	if confirmed.LastSeq <= restored.LastSeq {
		t.Fatalf("the person's standalone Todo did not record a new event: %+v", confirmed)
	}
	r.admitted(root.Key)
	if starts := rootArchitectStartsIn(t, r, root.Key, 1); starts != 1 {
		t.Fatalf("the person's confirmation queued %d architect starts, want 1", starts)
	}
}
