package workflow

import (
	"bytes"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestReviewerOneFailureAfterCountedPartialRead(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	answer := readTermsAnswer()
	answer.Results.Checks = append(answer.Results.Checks, noResult("c-not-yet-placed", headOne))
	rig.read(waitRoot, answer)
	counted := rig.stored(waitRoot)
	if counted.Unread == nil || len(counted.Checks) != 1 || len(counted.OpenChildren) != 1 || counted.Unapproved == nil {
		t.Fatalf("expected counted partial read with an unread basis and all other terms: %+v", counted)
	}
	before := rig.issue(waitRoot).CloseWait
	rig.ranOut(waitRoot, "close_wait_publish")
	rig.failRead()
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
		t.Errorf("one failed read queued %d close_wait_publish rows, want zero", got)
	}
	failed := rig.stored(waitRoot)
	t.Logf("counted unread=%+v checks=%d children=%d unapproved=%t", counted.Unread, len(counted.Checks), len(counted.OpenChildren), counted.Unapproved != nil)
	t.Logf("failed unread=%+v checks=%d children=%d unapproved=%t", failed.Unread, len(failed.Checks), len(failed.OpenChildren), failed.Unapproved != nil)
	rig.ranOut(waitRoot, "close_wait_publish")
	rig.read(waitRoot, answer)
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
		t.Errorf("recovery queued %d close_wait_publish rows, want zero", got)
	}
	if after := rig.issue(waitRoot).CloseWait; !bytes.Equal(after, before) {
		t.Errorf("recovered stored wait differs\nbefore: %s\nafter:  %s", before, after)
	}
}
