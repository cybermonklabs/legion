package daemon

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABootFinishesTheRecordOfAStartsMadeActBeforeItLaunchesTheStartAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		sweep bool
	}{
		{name: "no round sweep ticks"},
		{name: "control: a round sweep runs at the same time", sweep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateLaunching, contract: api.DaemonAPIVersion()})
			holder := &launchRounds{}
			holder.bind(rig.s.roundPodEndsAtLaunch, rig.s.recordLaunchTakes, rig.s.tellLaunchTook)
			if err := holder.takes(rig.ctx, movedFacetTaken(rig, "launch-op-answer-lost", roundUnpushed, nil)); err != nil {
				t.Fatalf("the record of what the start's launch takes: %v", err)
			}
			if records := rig.replacementRecords(); records != 1 {
				t.Fatalf("the daemon holds %d records of the start's act before it stops, want 1", records)
			}

			booted := rig.restart()
			booted.rt.ScriptIssuePod(podUpdateIssue, "pod-after-the-act")
			var mu sync.Mutex
			var standing []int
			atLaunch := func(context.Context) error {
				n := booted.replacementRecords()
				mu.Lock()
				defer mu.Unlock()
				standing = append(standing, n)
				return nil
			}
			booted.rt.OnSpawn, booted.rt.OnResume = atLaunch, atLaunch
			swept := make(chan struct{})
			if tc.sweep {
				go func() {
					defer close(swept)
					booted.s.reconcilePodUpdates(pg.ForConcurrentWorker(booted.ctx), booted.snapshot())
				}()
			} else {
				close(swept)
			}
			booted.s.bootRelaunch([]claim.Token{booted.tokens[claim.RoleImplementer]}, nil, true)
			launches := func() []int {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(standing)
			}
			testwait.Eventually(t, "the boot's relaunch of the start", func() bool { return len(launches()) > 0 })
			testwait.Receive(t, "the round sweep to end", swept)
			testwait.Returns(t, "the relaunched machine's decisions in flight to end", booted.heldMachine(claim.RoleImplementer).Wait)

			if got := launches(); len(got) != 1 || got[0] != 0 {
				t.Fatalf("the relaunch launched %d times, over %v standing records of the start's act; want one launch over none: the boot finishes the record before it relaunches",
					len(got), got)
			}
			if told := booted.architectNotices(record.WorkspaceTakenNotice); len(told) != 1 {
				t.Fatalf("the architect was told %d workspace-taken notices of the act, want the one finish", len(told))
			}
			if records := booted.replacementRecords(); records != 0 {
				t.Fatalf("the daemon holds %d records of the start's act after the boot, want none", records)
			}
		})
	}
}
