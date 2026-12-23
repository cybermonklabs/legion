package sandbox

import (
	"fmt"
	"net/netip"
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

// retiredElsewhere is 10,000 retired claims of other issues and trees of the rig's project: "the
// fixture" a read of the runtime's must not walk.
func retiredElsewhere() []supervise.Claim {
	roles := []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}
	claims := make([]supervise.Claim, 0, 10000)
	for n := range 10000 {
		issue := fmt.Sprintf("LEGION-%d", 1000+n/5)
		claims = append(claims, supervise.Claim{
			Token: claim.Token(fmt.Sprintf("legion-legion-legion-%d-%s", 1000+n/5, roles[n%5])), Project: testProject,
			Tree: fmt.Sprintf("LEGION-%d", 1000+n/20*4), Issue: issue, Role: roles[n%5], State: supervise.StateRetired,
		})
	}
	return claims
}

// A workspace read through the running pod's claim reads that one claim by the token the caller
// names (ReadClaim), and no other claims, among 10,000 retired claims of other issues, reaches the
// process through the claim's stored locator and answers the shim's reading, as on main.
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

// The minute refresh of the GitHub credentials reads the stored claims of the issues of the issue
// pods it refreshes alone, and no claim of the controller; a build reads its one issue's. Among
// 10,000 retired claims of other issues, the recorded reads name only those issues.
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

// The minute refresh of the GitHub credentials reads the claims of its pods' issues in every
// state, as on main: a retired claim still decides its slot's App. The implementer's agent ended
// on a tester step at generation 3, later than the launch record of the implementer slot's Secret
// (generation 2, the implementer), so among 10,000 retired claims of other issues the refresh
// gives the slot the review App's lease, where the record and the slot's own name would each give
// it the implement App's. The control is slotHolders skipping retired and failed claims, which
// gives the slot the implement App's lease and fails this test alone; skipping every claim whose
// state is not in supervise.LiveStates() fails it too.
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
		State: supervise.StateRetired, Generation: 3,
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

// provisionedFor gives a pod spec the init container a pod of issue runs (workspace-init with
// --issue <key>, manifest.go), the one place the issue's whole key stands when it is longer than
// a label holds.
func provisionedFor(spec *corev1.PodSpec, issue string) {
	spec.InitContainers = []corev1.Container{{Name: initContainer, Command: []string{"legion", "workspace-init", "--issue", issue}}}
}

// longIssue is an issue key longer than the 63 characters a label holds, so the issue label of its
// pod and its Sandbox is not its key (labelValue).
var longIssue = "LEGION-" + strings.Repeat("7", 70)

// The pod a caller runs in answers its issue by the key its workspace-init container names, the
// key its claims record, for a key longer than 63 characters too, whose issue label is not the key;
// the controller's pod answers the controller and no issue, and a pod of neither kind, a
// repository cache's, answers neither: the placement of a caller by its pod reads that issue's
// claims.
func TestPodAtAnswersThePodsIssue(t *testing.T) {
	t.Parallel()
	running := func(ip string) corev1.PodStatus { return corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip} }
	issuePod := func(name, uid, ip, issue string) *corev1.Pod {
		pod := podObject(name, uid, "", map[string]string{labelProject: testProject, labelIssue: labelValue(issue)}, running(ip))
		provisionedFor(&pod.Spec, issue)
		return pod
	}
	g := newRig(t, []k8sruntime.Object{
		issuePod("legion-legion-legion-208", "uid-208", "10.1.24.6", testTree),
		issuePod("legion-legion-long", "uid-long", "10.1.24.7", longIssue),
		podObject("legion-legion-controller", "uid-controller", "", map[string]string{labelProject: testProject,
			labelRole: string(claim.RoleController)}, running("10.1.24.8")),
		podObject("legion-cache-acme-widgets", "uid-cache", "", map[string]string{labelProject: testProject}, running("10.1.24.9")),
	})
	for _, tc := range []struct {
		addr string
		want runtime.CallerPod
	}{
		{addr: "10.1.24.6", want: runtime.CallerPod{UID: "uid-208", Issue: testTree}},
		{addr: "10.1.24.7", want: runtime.CallerPod{UID: "uid-long", Issue: longIssue}},
		{addr: "10.1.24.8", want: runtime.CallerPod{UID: "uid-controller", Controller: true}},
		{addr: "10.1.24.9", want: runtime.CallerPod{UID: "uid-cache"}},
	} {
		if got, ok := g.r.PodAt(netip.MustParseAddr(tc.addr)); !ok || got != tc.want {
			t.Errorf("PodAt(%s) = %+v, %v; want %+v", tc.addr, got, ok, tc.want)
		}
	}
}

// The reap guard of a Sandbox-owned volume reads the claims whose sessions can be on it and no
// other: for an issue Sandbox the claims of the exact key its pod template's workspace-init names,
// by that key (IssueClaims), a key longer than its label included; for the controller's, the
// controller's claim by its token (ReadClaim). Among 10,000 retired claims of other issues and
// trees, a retired claim with a file session still refuses its volume's reap, the long key's
// claim refuses its own where main, reading by the label, let it go, and a Sandbox whose issue has
// no claim is let go though a claim of another issue records a session.
func TestTheVolumeReapGuardReadsOnlyItsIssuesClaims(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	controller := claim.ControllerToken(testProject)
	g.store.mu.Lock()
	g.store.claims = append(retiredElsewhere(),
		supervise.Claim{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester,
			State: supervise.StateRetired, Session: "ses-tester"},
		supervise.Claim{Token: claim.Token("legion-legion-long-implementer"), Project: testProject, Tree: longIssue, Issue: longIssue,
			Role: claim.RoleImplementer, State: supervise.StateSuspended, Session: "ses-long"},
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
