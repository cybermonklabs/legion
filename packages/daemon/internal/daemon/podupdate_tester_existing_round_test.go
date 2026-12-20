package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

type testerFailedActRead struct{ *fake.Runtime }

func (r *testerFailedActRead) ReadAct(context.Context, string, runtime.RecordedAct, func(context.Context, runtime.ActState) error) error {
	return errors.New("tester: API server refused the read of the earlier launch's act")
}

func TestTesterStandingLaunchReadFailureDoesNotHoldAnOpenRoundsBound(t *testing.T) {
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	if err := rig.s.recordLaunchTakes(rig.ctx, volumeResetTaken(rig, "earlier-launch-record", "")); err != nil {
		t.Fatal(err)
	}
	rig.s.runtime = &testerFailedActRead{rig.rt}
	rig.clock.advance(podUpdateGrace + time.Minute)
	for range 3 {
		rig.tick()
	}
	if calls := rig.replacements(); len(calls) == 0 {
		t.Fatalf("an already-open round was not replaced after its bound and three finished walks; only an earlier launch record's act reads failed; standing records=%d round=%q", rig.replacementRecords(), rig.claimOf(claim.RoleImplementer).UpdateRound)
	}
}
