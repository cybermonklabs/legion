package sandbox

import (
	"context"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestEligibleLaunchEvictsTheJudgedWorkerAndKeepsItsScopedClaim(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(scopedCodexOptions))
	spec := workerSpec(t)
	spec.KeepIssueVolume = true
	old := g.spawn(spec)
	name, uid := old.Sandbox.Name, types.UID(old.Sandbox.PodUID)
	before := g.sandbox(name)
	if !ownsScopedVolume(before) || len(before.Spec.VolumeClaimTemplates) != 1 {
		t.Fatalf("fixture has no scoped disk: %+v", before.Spec.VolumeClaimTemplates)
	}
	claimName := IssueClaimName(old.Claim)
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: claimName, Namespace: testNamespace, UID: "original-scoped-pvc",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(before, sandboxGVR.GroupVersion().WithKind("Sandbox"))},
		},
		Spec: before.Spec.VolumeClaimTemplates[0].Spec,
	}
	if err := g.kube.Tracker().Add(pvc); err != nil {
		t.Fatal(err)
	}
	connectRoundRoles(g, name)
	reads := g.sendWorkspaceReadControls(old.Claim, string(uid))
	g.clearActions()
	var readDecisions, checks int
	g.r.roundPodEnds = func(_ context.Context, token claim.Token, pod string, repo ghrepo.Repository) (bool, error) {
		readDecisions++
		if token != old.Claim || pod != string(uid) || repo != spec.Repository {
			t.Errorf("decision read = %s %s %s, want %s %s %s", token, pod, repo, old.Claim, uid, spec.Repository)
		}
		return true, nil
	}
	g.r.checkWorkerEviction = func(_ context.Context, issue string, token claim.Token, pod string, repo ghrepo.Repository) error {
		checks++
		if issue != spec.Issue || token != old.Claim || pod != string(uid) || repo != spec.Repository {
			t.Errorf("authority read = %s %s %s %s, want %s %s %s %s", issue, token, pod, repo, spec.Issue, old.Claim, uid, spec.Repository)
		}
		return nil
	}
	loc := resumeTester(t, g, g.r, old)
	assertDuePreparation(t, g, name)
	if got := dueWorkerEvictions(g); !slices.Equal(got, []types.UID{uid}) || readDecisions != 1 || checks < 2 {
		t.Fatalf("evictions = %v, decision reads = %d and authority reads = %d, want one eviction of %s after fresh authority reads", got, readDecisions, checks, uid)
	}
	after := g.sandbox(name)
	pod := g.pod(name)
	kept, err := g.kube.CoreV1().PersistentVolumeClaims(testNamespace).Get(g.ctx, claimName, metav1.GetOptions{})
	if err != nil || kept.UID != "original-scoped-pvc" || !ownedBySandbox(kept.OwnerReferences, before.UID) || after.UID != before.UID ||
		!ownsScopedVolume(after) || !slices.EqualFunc(before.Spec.VolumeClaimTemplates, after.Spec.VolumeClaimTemplates, sameClaimTemplate) ||
		pod.UID == uid || string(pod.UID) != loc.Sandbox.PodUID || !slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool {
			return v.Name == issueVolume && v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claimName
		}) {
		t.Fatalf("replacement changed the scoped disk or its authority: PVC %+v (%v), Sandbox %s, Pod %s", kept, err, after.UID, pod.UID)
	}
	if after := len(g.workspaceReadsSent()); after != reads {
		t.Fatalf("replacement sent workspace reads: %d before, %d after", reads, after)
	}
}

func TestASuspensionStopsNoSuccessorMadeAfterItsJudgedRead(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.RoundPodEnds = func(context.Context, claim.Token, string, ghrepo.Repository) (bool, error) { return true, nil }
	}))
	old := g.spawn(workerSpec(t))
	name, uid := old.Sandbox.Name, types.UID(old.Sandbox.PodUID)
	connectRoundRoles(g, name)
	installRoundEviction(g, true)
	g.clearActions()
	loc := resumeTester(t, g, g.r, old)
	if got := dueWorkerEvictions(g); !slices.Equal(got, []types.UID{uid}) || loc.Sandbox.PodUID == string(uid) || g.pod(name).UID != types.UID(loc.Sandbox.PodUID) {
		t.Fatalf("launch evictions = %v, resumed worker = %s, standing = %s; want only a request for %s", got, loc.Sandbox.PodUID, g.pod(name).UID, uid)
	}
	assertDuePreparation(t, g, name)
}

func TestARoundsSuspensionStopsNoSuccessorMadeAfterItsJudgedRead(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	old := g.spawn(workerSpec(t))
	name, uid := old.Sandbox.Name, types.UID(old.Sandbox.PodUID)
	connectRoundRoles(g, name)
	installRoundEviction(g, true)
	g.clearActions()
	if err := g.r.ReplaceIssuePod(g.ctx, testTree, string(uid), stillDue); err != nil {
		t.Fatal(err)
	}
	if got := dueWorkerEvictions(g); len(got) != 0 || g.pod(name).UID != uid {
		t.Fatalf("recording the decision sent evictions %v or changed the original worker", got)
	}
	loc := resumeTester(t, g, g.r, old)
	if got := dueWorkerEvictions(g); !slices.Equal(got, []types.UID{uid}) || loc.Sandbox.PodUID == string(uid) || g.pod(name).UID != types.UID(loc.Sandbox.PodUID) {
		t.Fatalf("round evictions = %v, resumed worker = %s, standing = %s; want only a request for %s", got, loc.Sandbox.PodUID, g.pod(name).UID, uid)
	}
	assertDuePreparation(t, g, name)
}
