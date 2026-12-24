package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAReviewerWaitingAtA64DigitHeadOpensTheRoundOfAPodBelowTheSHA256ReviewHeadsEntry(t *testing.T) {
	t.Parallel()
	entry := api.DaemonAPISHA256ReviewHeads()
	for _, tc := range []struct {
		name   string
		made   sandbox.PodContract
		digits int
		waits  bool
	}{
		{name: "a 64-digit head and a pod made below the entry", made: madeAt(entry - 1), digits: 64, waits: true},
		{name: "a 64-digit head and a pod recording no maker", made: madeWithNoRecord, digits: 64, waits: true},
		{name: "a 40-digit head and a pod made below the entry", made: madeAt(entry - 1), digits: 40},
		{name: "a 64-digit head and a pod made at the entry", made: madeAt(entry), digits: 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			waiting := waitingOn(t, claim.RoleReviewer, podUpdatePod, "", true)
			waiting.ReviewLaunchHead, waiting.AwaitsPodSince = strings.Repeat("c", tc.digits), podUpdateStart
			base := fake.NewRuntime()
			base.ScriptPodDrift(waiting.Token)
			rt := podFacts{made: tc.made}.over(base)
			s := &supervision{runtime: rt, log: quietLogger()}
			group := []supervise.Claim{waiting}

			drift := s.groupDrift(context.Background(), podUpdateIssue, group, podUpdatePod, nil)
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

func TestABootReadingGivesAPodBelowTheSHA256ReviewHeadsEntryTheReviewersWait(t *testing.T) {
	t.Parallel()
	waiting := waitingOn(t, claim.RoleReviewer, podUpdatePod, podUpdateRound, true)
	waiting.ReviewLaunchHead = strings.Repeat("d", 64)
	base := fake.NewRuntime()
	base.ScriptIssuePodDrift(podUpdateIssue)
	rt := podFacts{made: madeAt(api.DaemonAPISHA256ReviewHeads() - 1)}.over(base)
	s := &supervision{runtime: rt, log: quietLogger()}
	reader := rt.(runtime.IssuePodDriftReader)
	reasons, err := s.bootIssuePodDrift(context.Background(), reader, podUpdateIssue, []supervise.Claim{waiting}, podUpdateRound, podUpdatePod, nil)
	reason := runtime.DriftReason{Kind: runtime.DriftRoles, Text: sha256ReviewHeadsFakeReason(podUpdatePod)}
	if err != nil || !slices.Contains(reasons, reason) {
		t.Fatalf("the boot reading = %+v, %v; want the reason %+v", reasons, err, reason)
	}
}
