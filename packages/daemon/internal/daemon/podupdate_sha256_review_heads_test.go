package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAReviewerWaitingAtA64DigitHeadOpensTheRoundOfAPodBelowTheSHA256ReviewHeadsEntry(t *testing.T) {
	t.Parallel()
	entry := api.DaemonAPISHA256ReviewHeads()
	for _, tc := range []struct {
		name  string
		made  sandbox.PodContract
		head  string
		waits bool
	}{
		{name: "a 64-digit head and a pod made below the entry", made: madeAt(entry - 1), head: strings.Repeat("c", 64), waits: true},
		{name: "a 64-digit head and a pod recording no maker", made: madeWithNoRecord, head: strings.Repeat("c", 64), waits: true},
		{name: "a 40-digit head and a pod made below the entry", made: madeAt(entry - 1), head: strings.Repeat("c", 40)},
		{name: "a 64-digit head and a pod made at the entry", made: madeAt(entry), head: strings.Repeat("c", 64)},
		{name: "an empty head and a pod made below the entry", made: madeAt(entry - 1)},
		{name: "a 63-digit head and a pod made below the entry", made: madeAt(entry - 1), head: strings.Repeat("c", 63)},
		{name: "a 65-digit head and a pod made below the entry", made: madeAt(entry - 1), head: strings.Repeat("c", 65)},
		{name: "an uppercase 64-digit head and a pod made below the entry", made: madeAt(entry - 1), head: strings.Repeat("C", 64)},
		{name: "a nonhex 64-character head and a pod made below the entry", made: madeAt(entry - 1), head: strings.Repeat("g", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: tc.made}})
			waiting := waitingOn(t, claim.RoleReviewer, podUpdatePod, "", true)
			waiting.ReviewLaunchHead, waiting.AwaitsPodSince = tc.head, podUpdateStart
			rig.rt.ScriptPodDrift(waiting.Token)
			s, rt := rig.s, rig.s.runtime
			group := []supervise.Claim{waiting}

			drift := s.groupDrift(rig.ctx, podUpdateIssue, group, podUpdatePod, nil)
			waiters := s.waitingRoles(podUpdateIssue, podUpdatePod, group, nil, podPlanRoles{}, nil)
			since := waitBegan(rt, podUpdateIssue, podUpdatePod, group, nil, podPlanRoles{}, nil)

			if drift.reading != podRead {
				t.Fatalf("groupDrift reads the pod as %d, want podRead", drift.reading)
			}
			reason := runtime.DriftReason{Kind: runtime.DriftRoles, Text: sha256ReviewHeadsFakeReason(podUpdatePod)}
			if !tc.waits {
				if slices.Contains(drift.reasons, reason) || len(waiters) != 0 || !since.IsZero() {
					t.Fatalf("groupDrift = %+v, waitingRoles = %+v, waitBegan = %s; want no wait over a pod that can prepare the review",
						drift.reasons, waiters, since)
				}
				return
			}
			if !slices.Contains(drift.reasons, reason) || !drift.reasons.OpensRound() {
				t.Fatalf("groupDrift = %+v, want the reason %+v, which opens the pod's round", drift.reasons, reason)
			}
			want := []podWaiter{{role: claim.RoleReviewer, slot: waiting.Slot(), reviewCommits: true}}
			if !slices.Equal(waiters, want) {
				t.Fatalf("waitingRoles = %+v, want %+v", waiters, want)
			}
			if !since.Equal(podUpdateStart) {
				t.Fatalf("waitBegan = %s, want the reviewer's wait since %s", since, podUpdateStart)
			}
		})
	}
}

func TestAReviewerRefusedAtA64DigitHeadGetsTheRoundOfItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		digits int
		opens  bool
	}{
		{name: "a 64-digit head", digits: 64, opens: true},
		{name: "a 40-digit head", digits: 40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: madeAt(api.DaemonAPISHA256ReviewHeads() - 1)}},
				readyWorker(claim.RoleImplementer), readyWorker(claim.RoleReviewer))
			rig.goneRefused(rig.refuseLaunches(), claim.RoleReviewer, podUpdatePod, false)
			claims, err := snapshotClaims(rig.ctx, rig.st, rig.sup.project)
			if err != nil {
				t.Fatalf("read the claims for the sweep: %v", err)
			}
			reviewer := slices.IndexFunc(claims, func(c supervise.Claim) bool { return c.Role == claim.RoleReviewer })
			claims[reviewer].ReviewLaunchHead = strings.Repeat("c", tc.digits)

			rig.s.reconcilePodUpdates(rig.ctx, claims)

			if !tc.opens {
				rig.sweepsSettled(1)
				rig.wantNoRound("a sweep while the reviewer waits at " + tc.name)
				return
			}
			c := rig.awaitRound(claim.RoleImplementer, podUpdateRound)
			if want := sha256ReviewHeadsFakeReason(podUpdatePod); c.UpdateReasons != want {
				t.Errorf("the round records the reasons %q, want %q", c.UpdateReasons, want)
			}
		})
	}
}

func TestABootReadingGivesAPodBelowTheSHA256ReviewHeadsEntryTheReviewersWait(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: madeAt(api.DaemonAPISHA256ReviewHeads() - 1)}})
	waiting := waitingOn(t, claim.RoleReviewer, podUpdatePod, podUpdateRound, true)
	waiting.ReviewLaunchHead = strings.Repeat("d", 64)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.rt.ScriptIssuePodDrift(podUpdateIssue)
	reader := rig.s.runtime.(runtime.IssuePodDriftReader)
	reasons, err := rig.s.bootIssuePodDrift(rig.ctx, reader, podUpdateIssue, []supervise.Claim{waiting}, podUpdateRound, podUpdatePod, nil)
	reason := runtime.DriftReason{Kind: runtime.DriftRoles, Text: sha256ReviewHeadsFakeReason(podUpdatePod)}
	if err != nil || !slices.Contains(reasons, reason) {
		t.Fatalf("the boot reading = %+v, %v; want the reason %+v", reasons, err, reason)
	}
}
