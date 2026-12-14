package daemon

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// An earlier release queued a retro-held notice with its facts in a sentence of its reason and no
// before (its retroHeldNotice: "<parent> passed its last step, and Legion holds it before its
// merge and its retro while ..."), and a row of it can still be queued when this release starts
// (dispatch://INFRA-3686's condition on that release's texts). This release publishes that row
// once, to the architect of the parent, as it was queued: its reason word for word and no before
// added, and the outbox run again after the publish publishes nothing more.
func TestARetroHeldNoticeAnEarlierReleaseQueuedIsPublishedOnceAsItWasQueued(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool := runnerIn(t, phase.Merging, "in_progress", publisher, quietLogger())
	if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleArchitect), Project: "legion",
		Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleArchitect, State: supervise.StateWorking, Session: "ses_live"}, ""); err != nil {
		t.Fatalf("create the architect claim of LEGION-208: %v", err)
	}
	queued := record.Notice{Kind: texts.RetroHeld, Role: claim.RoleImplementer, Phase: phase.Retro,
		Reason: "LEGION-208 passed its last step, and Legion holds it before its merge and its retro while these issues beneath it are still in the workflow: LEGION-209."}
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", queued, time.Now()))

	drainAt(t, runner, 0, "the earlier retro-held notice")
	drainAt(t, runner, 2*time.Minute, "after the earlier retro-held notice")

	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-208") || delivered[0].message != "retro-held on LEGION-208" ||
		!reflect.DeepEqual(delivered[0].payload, queued) {
		t.Fatalf("earlier retro-held deliveries = %+v, want the queued notice %+v once to the architect of LEGION-208, as it was queued", delivered, queued)
	}
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("outbox rows left = %d, want the notice's row finished by its one publish", left)
	}
}
