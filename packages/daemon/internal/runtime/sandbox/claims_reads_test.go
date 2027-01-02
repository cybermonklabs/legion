package sandbox

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func retiredElsewhere() []supervise.Claim {
	roles := []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}
	claims := make([]supervise.Claim, 0, 10000)
	for n := range 10000 {
		issue := fmt.Sprintf("LEGION-%d", 1000+n/5)
		claims = append(claims, supervise.Claim{
			Token: claim.Token(fmt.Sprintf("legion-legion-legion-%d-%s", 1000+n/5, roles[n%5])), Project: testProject,
			Tree: fmt.Sprintf("LEGION-%d", 1000+n/20*4), Issue: issue, Role: roles[n%5], State: supervise.StateQueued,
		})
	}
	return claims
}

func TestTheRunningRoleReadsOnlyItsToken(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	g.store.mu.Lock()
	g.store.claims = append(retiredElsewhere(), supervise.Claim{
		Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &loc,
	})
	g.store.mu.Unlock()
	conn := fake.NewConn()
	want := runtime.WorkspaceWork{Head: strings.Repeat("a", 40), Changed: true, Commits: []string{strings.Repeat("b", 40)}, Count: 1}
	conn.SetWorkspaceWork(want)
	g.conns.Register(workerToken, conn)
	g.store.claimsReads()
	got, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Head != want.Head || got.Count != want.Count {
		t.Errorf("WorkspaceWork = %+v, want the shim's reading %+v", got, want)
	}
	if reads := g.store.claimsReads(); !slices.Equal(reads, []string{"ReadClaim(" + string(workerToken) + ")"}) {
		t.Errorf("the workspace read made the claims reads %q, want one ReadClaim of %s", reads, workerToken)
	}
}

func TestTheGitHubRefreshReadsOnlyTheClaimsOfItsPodsIssues(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, retiredElsewhere()...)
	g.store.mu.Unlock()
	g.store.claimsReads()
	g.spawn(workerSpec(t))
	for _, read := range g.store.claimsReads() {
		if strings.HasPrefix(read, "IssuesClaims(") && read != "IssuesClaims("+testProject+", "+testTree+")" {
			t.Errorf("the build read %q, want the claims of its own issue %s alone", read, testTree)
		}
	}
	g.r.refreshGitHubCredentials(g.ctx)
	reads := g.store.claimsReads()
	if !slices.Equal(reads, []string{"IssuesClaims(" + testProject + ", " + testTree + ")"}) {
		t.Errorf("the refresh made the claims reads %q, want the claims of its one issue pod's issue %s alone", reads, testTree)
	}
}

func TestTheGitHubRefreshLetsARetiredClaimDecideItsSlotsApp(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
	}))
	name := g.spawn(rootSpec(t)).Sandbox.Name
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, retiredElsewhere()...)
	g.store.claims = append(g.store.claims, supervise.Claim{
		Token: implementerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester,
		State: supervise.StateQueued, Generation: 3,
	})
	g.store.mu.Unlock()
	editSecret(g, roleSecretName(name, claim.RoleImplementer), func(s *corev1.Secret) {
		s.Annotations[launchedRoleAnnotation] = launchedRecord(2, claim.RoleImplementer)
		s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale"))
	})
	g.r.refreshGitHubCredentials(g.ctx)
	if got, want := slotHostsToken(t, g, name, claim.RoleImplementer), "ghs_review_current"; got != want {
		t.Errorf("the implementer slot holds %q, want %q: its retired claim, a tester step at generation 3, is later "+
			"than the slot's launch record at 2 and decides its App, as on main", got, want)
	}
}

func provisionedFor(spec *corev1.PodSpec, issue string) {
	spec.InitContainers = []corev1.Container{{Name: initContainer, Command: []string{"legion", "workspace-init", "--issue", issue}}}
}

var longIssue = "LEGION-" + strings.Repeat("7", 70)

func TestThePodStoreHoldsTheProjectsPodsEachWithItsWholeIssue(t *testing.T) {
	t.Parallel()
	running := corev1.PodStatus{Phase: corev1.PodRunning}
	issuePod := func(name, uid, issue string) *corev1.Pod {
		pod := podObject(name, uid, "", map[string]string{labelProject: testProject, labelIssue: labelValue(issue)}, running)
		provisionedFor(&pod.Spec, issue)
		return pod
	}
	g := newRig(t, []k8sruntime.Object{
		issuePod("legion-legion-legion-208", "uid-208", testTree),
		issuePod("legion-legion-long", "uid-long", longIssue),
		podObject("legion-legion-controller", "uid-controller", "", map[string]string{labelProject: testProject,
			labelRole: string(claim.RoleController)}, running),
		podObject("legion-cache-acme-widgets", "uid-cache", "", map[string]string{labelProject: testProject}, running),
		podObject("legion-other-other-1", "uid-other", "", map[string]string{labelProject: "other"}, running),
	})
	for _, tc := range []struct {
		name       string
		uid        string
		stored     bool
		issue      string
		controller bool
	}{
		{name: "legion-legion-legion-208", uid: "uid-208", stored: true, issue: testTree},
		{name: "legion-legion-long", uid: "uid-long", stored: true, issue: longIssue},
		{name: "legion-legion-controller", uid: "uid-controller", stored: true, controller: true},
		{name: "legion-cache-acme-widgets", uid: "uid-cache", stored: true},
		{name: "legion-other-other-1"},
	} {
		pod := g.r.storedPod(tc.name)
		if (pod != nil) != tc.stored {
			t.Errorf("the pod store holds %s: %v, want %v", tc.name, pod != nil, tc.stored)
			continue
		}
		if pod == nil {
			continue
		}
		if string(pod.UID) != tc.uid {
			t.Errorf("the pod store returned %s for %s, want %s", pod.UID, tc.name, tc.uid)
		}
		issue, provisioned := podIssue(pod)
		kind, _ := podKindOf(pod.Labels)
		_, controller := kind.(controllerPod)
		if issue != tc.issue || provisioned != (tc.issue != "") || controller != tc.controller {
			t.Errorf("%s serves the issue %q (%v) and the controller %v; want %q and %v", tc.name, issue, provisioned, controller,
				tc.issue, tc.controller)
		}
	}
}

func TestTheVolumeReapGuardReadsOnlyItsIssuesClaims(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	controller := claim.ControllerToken(testProject)
	g.store.mu.Lock()
	g.store.claims = append(retiredElsewhere(),
		supervise.Claim{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester,
			State: supervise.StateQueued, Session: "ses-tester"},
		supervise.Claim{Token: claim.Token("legion-legion-long-implementer"), Project: testProject, Tree: longIssue, Issue: longIssue,
			Role: claim.RoleImplementer, State: supervise.StateQueued, Session: "ses-long"},
		supervise.Claim{Token: controller, Project: testProject, Role: claim.RoleController, State: supervise.StateIdle, Session: "ses-controller"})
	g.store.mu.Unlock()
	volume := func(labels map[string]string, issue string) *sandbox {
		s := &sandbox{ObjectMeta: metav1.ObjectMeta{Name: "legion-legion-reaped", Namespace: testNamespace, Labels: labels},
			Spec: sandboxSpec{VolumeClaimTemplates: []volumeClaimTemplate{{Metadata: volumeClaimMetadata{Name: issueVolume}}}}}
		if issue != "" {
			provisionedFor(&s.Spec.PodTemplate.Spec, issue)
		}
		return s
	}
	issueLabels := func(issue string) map[string]string {
		return map[string]string{labelProject: testProject, labelIssue: labelValue(issue)}
	}
	for _, tc := range []struct {
		name   string
		s      *sandbox
		refuse string
		read   string
	}{
		{name: "a retired claim's file session", s: volume(issueLabels(testTree), testTree), refuse: "ses-tester",
			read: "IssueClaims(" + testProject + ", " + testTree + ")"},
		{name: "a key longer than its label", s: volume(issueLabels(longIssue), longIssue), refuse: "ses-long",
			read: "IssueClaims(" + testProject + ", " + longIssue + ")"},
		{name: "an issue with no claim", s: volume(issueLabels("LEGION-210"), "LEGION-210"),
			read: "IssueClaims(" + testProject + ", LEGION-210)"},
		{name: "the controller's volume", s: volume(map[string]string{labelProject: testProject, labelRole: string(claim.RoleController)}, ""),
			refuse: "ses-controller", read: "ReadClaim(" + string(controller) + ")"},
	} {
		g.store.claimsReads()
		err := g.r.guardSessionVolumeReap(g.ctx, tc.s)
		switch {
		case tc.refuse == "" && err != nil:
			t.Errorf("%s: the guard = %v, want the reap let go", tc.name, err)
		case tc.refuse != "" && (err == nil || !strings.Contains(err.Error(), tc.refuse)):
			t.Errorf("%s: the guard = %v, want a refusal naming the session %s", tc.name, err, tc.refuse)
		}
		if reads := g.store.claimsReads(); !slices.Equal(reads, []string{tc.read}) {
			t.Errorf("%s: the guard made the claims reads %q, want %q alone", tc.name, reads, tc.read)
		}
	}
}
