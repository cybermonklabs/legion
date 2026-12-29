package daemon

import (
	"context"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestASweepInsideALaunchsReplacementLeavesItsRecordStanding(t *testing.T) {
	t.Parallel()
	rig := podlessBreakingRound(t)

	var (
		mu        sync.Mutex
		midLaunch = -1
	)
	hook := rig.s.roundPodEndsAtLaunch
	rig.rt.RoundPodEnds = func(ctx context.Context, token claim.Token, pod string, repo ghrepo.Repository) (bool, error) {
		ends, err := hook(ctx, token, pod, repo)
		if !ends || err != nil {
			return ends, err
		}
		rig.s.forgetLaunchRound(podUpdateIssue, podUpdateRound)
		if claims, err := rig.sup.EveryClaimOfProject(rig.ctx); err == nil {
			if _, err := rig.s.finishReplacements(rig.ctx, claims); err == nil {
				var n int
				if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pod_replacements`).Scan(&n); err == nil {
					mu.Lock()
					midLaunch = n
					mu.Unlock()
				}
			}
		}
		return true, nil
	}

	token := rig.tokens[claim.RoleImplementer]
	rig.intoRoundPod(claim.RoleImplementer)
	rig.handle(claim.RoleImplementer, supervise.RequestSpawn{Claim: token, Exempt: true})
	mu.Lock()
	standing := midLaunch
	mu.Unlock()
	if standing != 1 {
		t.Fatalf("the sweep inside the launch's replacement left %d records of it, want the one record standing", standing)
	}
	if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 1 || replaced[0].PodUID != podUpdatePod {
		t.Fatalf("the launch replaced %+v, want the round's pod %s once", replaced, podUpdatePod)
	}
	pod := podOf(rig.claimOf(claim.RoleImplementer).Locator)
	if pod == "" || pod == podUpdatePod {
		t.Fatalf("the launch started the implementer in pod %q, want the pod in place of the round's %s", pod, podUpdatePod)
	}
	rig.registerInto(claim.RoleImplementer, pod)
	rig.awaitSwept(claim.RoleImplementer, "its round to end as the launch's replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.wantToldOnce("once the launch replaced the pod")
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records of the launch's replacement once its notice is queued, want none", records)
	}
}
