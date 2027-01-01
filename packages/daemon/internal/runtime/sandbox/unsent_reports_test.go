package sandbox

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcherconn"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func takesReports(o *Options) { o.AgentRuns = struct{ launcherconn.AgentRuns }{} }

// marksRoles has Kubernetes say that the pod's container runs, or that it has ended.
func marksRoles(g *rig, pod string, runs bool) {
	g.t.Helper()
	state := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
	if runs {
		state = corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	}
	g.editPod(pod, "the store to see the mark of the container", func(p *corev1.Pod) {
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: runtime.IssuePodContainer, State: state}}
	})
}

func TestAPodTellsOfTheReportsThatEndWithItsDisk(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(takesReports))
	pod := g.spawn(workerSpec(t)).Sandbox
	roles := templateRoles(g.sandbox(pod.Name))
	if !slices.Contains(roles, claim.RoleTester) || !slices.Contains(roles, claim.RoleImplementer) {
		t.Fatalf("the pod of the issue has the roles %v, want a tester and an implementer among them", roles)
	}
	runs := shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1}}
	for name, tc := range map[string]struct {
		told    map[claim.Role]shimwire.LauncherState
		gone    []claim.Role
		pod     string
		count   int
		unknown []claim.Role
	}{
		"no report waits": {told: map[claim.Role]shimwire.LauncherState{claim.RoleTester: runs}},
		"with a runner and without one": {told: map[claim.Role]shimwire.LauncherState{
			claim.RoleTester: {UnsentReports: 2}, claim.RoleImplementer: {Child: runs.Child, UnsentReports: 1}}, count: 3},
		"a launcher cannot list them": {told: map[claim.Role]shimwire.LauncherState{
			claim.RoleTester: {UnsentReports: 2}, claim.RoleImplementer: {UnsentReportsUnknown: true}}, count: 2, unknown: []claim.Role{claim.RoleImplementer}},
		"one launcher of the pod is not connected": {gone: []claim.Role{claim.RoleTester}, unknown: []claim.Role{claim.RoleTester}},
		"no launcher of the pod is connected":      {gone: roles, unknown: roles},
	} {
		t.Run(name, func(t *testing.T) {
			for _, role := range roles {
				token := mustToken(t, testProject, testTree, role)
				g.reportLauncher(token, tc.told[role])
				if slices.Contains(tc.gone, role) {
					dropLauncher(t, g, token)
				}
			}
			held := g.r.UnsentReports(testTree, pod.PodUID)
			if held.Count != tc.count || len(held.Unknown) != len(tc.unknown) {
				t.Fatalf("the pod holds %+v, want %d reports and a reason for each of %v", held, tc.count, tc.unknown)
			}
			for _, role := range tc.unknown {
				if !slices.ContainsFunc(held.Unknown, func(why string) bool { return strings.Contains(why, " "+string(role)+" ") }) {
					t.Errorf("nothing of %q names the %s", held.Unknown, role)
				}
			}
		})
	}
	if held := g.r.UnsentReports(testTree, "another-pod"); held.Count != 0 || len(held.Unknown) != 1 {
		t.Errorf("a pod that is not there holds %+v, want one reason why nobody knows", held)
	}

	for _, role := range roles {
		g.reportLauncher(mustToken(t, testProject, testTree, role), shimwire.LauncherState{})
	}
	g.reportLauncher(workerToken, shimwire.LauncherState{UnsentReports: 2})
	forgetPodContainers(t, g, g.r, pod.Name)
	if held := g.r.UnsentReports(testTree, pod.PodUID); held.Count != 2 || len(held.Unknown) != 0 {
		t.Errorf("a pod whose stored template lost its roles holds %+v, want the 2 reports of the tester, which the pod itself names", held)
	}
	stored := newRig(t, nil, withOptions(takesReports))
	other := stored.spawn(workerSpec(t)).Sandbox
	stored.reportLauncher(workerToken, shimwire.LauncherState{UnsentReports: 2})
	stored.update(stored.pod(other.Name), func(pod *corev1.Pod) { pod.Spec.Containers = withoutRoleFlags(pod.Spec.Containers) })
	stored.eventually("the store to see a pod that names no role", func() bool {
		seen := stored.r.storedPod(other.Name)
		return seen != nil && len(builtRoles(seen.Spec)) == 0
	})
	if held := stored.r.UnsentReports(testTree, other.PodUID); held.Count != 2 {
		t.Errorf("a pod that names no role holds %+v, want the 2 reports of the tester, which its stored template names", held)
	}
	forgetRoleFlags(t, g, g.r, pod.Name)
	if held := g.r.UnsentReports(testTree, pod.PodUID); held.Count != 0 || len(held.Unknown) != 1 {
		t.Errorf("neither the pod nor its stored template names a role, and the pod holds %+v, want one reason why nobody knows", held)
	}

	for name, tc := range map[string]struct {
		next  func(*Options)
		count int
	}{
		"the volume outlives the pod":  {next: keptVolumes(SandboxMicroVM)},
		"the next pod keeps no volume": {next: sandboxBlock(SandboxMicroVM), count: 1},
		"the next volume has another size": {next: func(o *Options) {
			keptVolumes(SandboxMicroVM)(o)
			o.IssueVolume = resource.MustParse("21Gi")
		}, count: 1},
	} {
		t.Run(name, func(t *testing.T) {
			kept := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
			old := kept.spawn(workerSpec(t))
			restartedOver(t, kept, old, func(o *Options) { takesReports(o); tc.next(o) })
			for _, role := range templateRoles(kept.sandbox(old.Sandbox.Name)) {
				kept.reportLauncher(mustToken(t, testProject, testTree, role), shimwire.LauncherState{})
			}
			kept.reportLauncher(workerToken, shimwire.LauncherState{UnsentReports: 1})
			if held := kept.r.UnsentReports(testTree, old.Sandbox.PodUID); held.Count != tc.count || len(held.Unknown) != 0 {
				t.Errorf("the pod holds %+v, want %d reports that end with it", held, tc.count)
			}
		})
	}
}

func TestAPodStillTellsOfItsReportsWhenNoRoleRunsAnAgentProgramAnyMore(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	pod := g.spawn(workerSpec(t)).Sandbox
	g.reportLauncher(workerToken, shimwire.LauncherState{UnsentReports: 2})
	if held := g.r.UnsentReports(testTree, pod.PodUID); held.Count != 2 || len(held.Unknown) != 0 {
		t.Errorf("the pod holds %+v, want the 2 reports of the tester and nothing that nobody knows", held)
	}
	dropLauncher(t, g, workerToken)
	if held := g.r.UnsentReports(testTree, pod.PodUID); held.Count != 0 || len(held.Unknown) != 0 {
		t.Errorf("the pod holds %+v, want nothing: a launcher that is away holds no pod without agent programs", held)
	}
}

func TestALaunchReplacesNoLivePodWhoseDiskHoldsReports(t *testing.T) {
	t.Parallel()
	unbound := func(t *testing.T) (*rig, runtime.Locator, runtime.SpawnSpec) {
		g := newRig(t, nil, withOptions(takesReports))
		old := g.spawn(workerSpec(t))
		editSecret(g, roleSecretName(old.Sandbox.Name, claim.RoleReviewer), func(s *corev1.Secret) {
			s.Annotations[launcherPodUIDAnnotation] = "uid-another-pod"
		})
		return g, old, testSpec(t, otherToken, claim.RoleReviewer, testTree)
	}
	moved := func(t *testing.T) (*rig, runtime.Locator, runtime.SpawnSpec) {
		g := newRig(t, nil, withOptions(takesReports))
		old := g.spawn(workerSpec(t))
		restartedOver(t, g, old, func(o *Options) { takesReports(o); moveStream(o) })
		return g, old, testSpec(t, otherToken, claim.RoleReviewer, testTree)
	}
	noVolume := func(t *testing.T) (*rig, runtime.Locator, runtime.SpawnSpec) {
		g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
		old := g.spawn(workerSpec(t))
		restartedOver(t, g, old, func(o *Options) { takesReports(o); sandboxBlock(SandboxMicroVM)(o); moveStream(o) })
		return g, old, testSpec(t, otherToken, claim.RoleReviewer, testTree)
	}
	warm := func(t *testing.T) (*rig, runtime.Locator, runtime.SpawnSpec) {
		g := newWarmRig(t, 1, withOptions(takesReports))
		guest := g.awaitReadyGuests(1)[0]
		old := g.spawn(workerSpec(t))
		if old.Sandbox.Name != guest.Name {
			t.Fatalf("the tester runs in %s, want the warm pod %s", old.Sandbox.Name, guest.Name)
		}
		g.r.pool.session(guest.Name, old.Sandbox.PodUID).close()
		return g, old, testSpec(t, otherToken, claim.RoleReviewer, testTree)
	}
	otherTree := func(t *testing.T) (*rig, runtime.Locator, runtime.SpawnSpec) {
		g := newRig(t, nil, withOptions(takesReports))
		old := g.spawn(workerSpec(t))
		spec := testSpec(t, otherToken, claim.RoleReviewer, testTree)
		spec.Tree = "LEGION-210"
		return g, old, spec
	}
	for name, tc := range map[string]struct {
		pod    func(*testing.T) (*rig, runtime.Locator, runtime.SpawnSpec)
		tester shimwire.LauncherState
		gone   bool
		says   string
		stays  bool
	}{
		"an unbound launcher, and a report waits":      {pod: unbound, tester: shimwire.LauncherState{UnsentReports: 1}, says: "1 unsent report", stays: true},
		"an address that moved, and a report waits":    {pod: moved, tester: shimwire.LauncherState{UnsentReports: 1}, says: "1 unsent report", stays: true},
		"a kept volume that goes, and a report waits":  {pod: noVolume, tester: shimwire.LauncherState{UnsentReports: 1}, says: "1 unsent report", stays: true},
		"another tree, and a report waits":             {pod: otherTree, tester: shimwire.LauncherState{UnsentReports: 1}, says: "1 unsent report", stays: true},
		"another tree, and a launcher is away":         {pod: otherTree, gone: true, says: "the launcher of the tester is not connected"},
		"an adopted warm pod, and a report waits":      {pod: warm, tester: shimwire.LauncherState{UnsentReports: 1}, says: "1 unsent report", stays: true},
		"an adopted warm pod, and a launcher is away":  {pod: warm, gone: true, says: "the launcher of the tester is not connected"},
		"an unbound launcher, and a launcher is away":  {pod: unbound, gone: true, says: "the launcher of the tester is not connected"},
		"an address that moved, and nobody lists them": {pod: moved, tester: shimwire.LauncherState{UnsentReportsUnknown: true}, says: "the launcher of the tester cannot list its reports"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, old, spec := tc.pod(t)
			marksRoles(g, old.Sandbox.Name, true)
			g.launcher(spec.Claim)
			roles := templateRoles(g.sandbox(old.Sandbox.Name))
			tell := func(tester shimwire.LauncherState) {
				for _, role := range roles {
					state := shimwire.LauncherState{}
					if role == claim.RoleTester {
						state = tester
					}
					g.reportLauncher(mustToken(t, testProject, testTree, role), state)
				}
			}
			tell(tc.tester)
			if tc.gone {
				dropLauncher(t, g, workerToken)
			}
			waits := func() {
				t.Helper()
				_, err := g.r.Spawn(g.ctx, spec)
				var held *runtime.AwaitingPodRound
				if !errors.As(err, &held) || !held.ForReports || !strings.Contains(held.Reason, old.Sandbox.PodUID) || !strings.Contains(held.Reason, tc.says) {
					t.Fatalf("the launch ended with %v, want it to wait for the pod %s because of %q", err, old.Sandbox.PodUID, tc.says)
				}
				if pod := g.pod(old.Sandbox.Name); pod == nil || string(pod.UID) != old.Sandbox.PodUID {
					t.Fatal("the launch waits, and its pod is gone")
				}
			}
			waits()
			g.advance(runtime.UnknownReportsBound - time.Second)
			waits()
			g.advance(time.Second)
			if tc.stays {
				waits()
				tell(shimwire.LauncherState{})
			}
			next, err := g.r.Spawn(g.ctx, spec)
			if err != nil || next.Sandbox.PodUID == old.Sandbox.PodUID {
				t.Fatalf("nothing holds the pod any more, and the launch ended with %+v, %v; want a new pod", next, err)
			}
		})
	}
}

func TestAWarmPodThatRanNoRoleIsReplacedAtOnce(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1, withOptions(takesReports))
	guest := g.awaitReadyGuests(1)[0]
	pod := g.pod(guest.Name).UID
	g.poolRefuses.Store(true)
	if next := g.spawn(workerSpec(t)).Sandbox; next.Name != guest.Name || next.PodUID == string(pod) {
		t.Fatalf("the warm pod %s of %s refused its first role, and the role runs in %+v; want a new pod of the same Sandbox", pod, guest.Name, next)
	}
}

func TestAKnownReportEndsTheTimeInWhichNobodyKnew(t *testing.T) {
	t.Parallel()
	log := &logBuffer{}
	g := newRig(t, nil, withOptions(takesReports), withLog(log))
	pod := g.spawn(workerSpec(t)).Sandbox
	marksRoles(g, pod.Name, false)
	roles := templateRoles(g.sandbox(pod.Name))
	tell := func(tester shimwire.LauncherState) {
		for _, role := range roles {
			g.reportLauncher(mustToken(t, testProject, testTree, role), shimwire.LauncherState{})
		}
		g.reportLauncher(workerToken, tester)
	}
	keeps := func(after time.Duration, says string) {
		t.Helper()
		g.advance(after)
		if why := g.r.UnsentReports(testTree, pod.PodUID).Keeps(pod.PodUID); (says == "") != (why == "") || !strings.Contains(why, says) {
			t.Fatalf("the pod stays because of %q, want %q", why, says)
		}
	}
	const away = "the launcher of the tester is not connected"
	tell(shimwire.LauncherState{UnsentReports: 1})
	dropLauncher(t, g, workerToken)
	keeps(0, away)
	tell(shimwire.LauncherState{UnsentReports: 1})
	keeps(time.Minute, "1 unsent report")
	dropLauncher(t, g, workerToken)
	keeps(time.Hour, away)
	keeps(runtime.UnknownReportsBound-time.Second, away)
	const warning = "a pod may be replaced although it is not known"
	if strings.Contains(log.String(), warning) {
		t.Error("the pod stays, and the log says that it may go")
	}
	keeps(time.Second, "")
	if said := log.String(); !strings.Contains(said, "knownAtTheLastLook=1") {
		t.Errorf("the disk held a known report, and no line of the log says so:\n%s", said)
	}
	if said := log.String(); !strings.Contains(said, warning) || !strings.Contains(said, pod.PodUID) || !strings.Contains(said, away) {
		t.Errorf("the pod may go, and no line of the log names it and the launcher:\n%s", said)
	}
	keeps(time.Hour, away)

	tell(shimwire.LauncherState{})
	keeps(time.Minute, "")
	dropLauncher(t, g, workerToken)
	keeps(time.Minute, away)
}

func TestAPodUpdateWaitsAsLongAsALauncherMayStillTell(t *testing.T) {
	t.Parallel()
	silentNode := func(p *corev1.Pod) {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse, Reason: "NodeNotReady"}}
	}
	for name, tc := range map[string]struct {
		edit  func(*corev1.Pod)
		stays bool
	}{
		"the launcher lost its connection": {stays: true},
		"the node is silent":               {edit: silentNode, stays: true},
		"the container has ended": {edit: func(p *corev1.Pod) {
			p.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
		}},
		"the pod has ended":         {edit: func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed }},
		"the pod is on its way out": {edit: func(p *corev1.Pod) { p.DeletionTimestamp = new(metav1.Now()) }},
	} {
		for report, told := range map[string]shimwire.LauncherState{"a report waits": {UnsentReports: 1}, "no report waits": {}} {
			t.Run(name+", and at the last look "+report, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil, withOptions(takesReports))
				pod := g.spawn(workerSpec(t)).Sandbox
				for _, role := range templateRoles(g.sandbox(pod.Name)) {
					g.reportLauncher(mustToken(t, testProject, testTree, role), shimwire.LauncherState{})
				}
				g.reportLauncher(workerToken, told)
				marksRoles(g, pod.Name, true)
				keeps := func() bool { return g.r.UnsentReports(testTree, pod.PodUID).Keeps(pod.PodUID) != "" }
				if keeps() != (told.UnsentReports > 0) {
					t.Fatalf("the launcher is there and tells of %d reports, and the pod stays: %t", told.UnsentReports, keeps())
				}

				dropLauncher(t, g, workerToken)
				if tc.edit != nil {
					g.editPod(pod.Name, "the store to see the pod as "+name, tc.edit)
				}
				for waited := time.Duration(0); waited < 10*time.Minute; waited += time.Minute {
					if want := tc.stays || waited < runtime.UnknownReportsBound; keeps() != want {
						t.Fatalf("nobody has known for %s if a report waits, and the pod stays: %t, want %t", waited, !want, want)
					}
					g.advance(time.Minute)
				}
			})
		}
	}
}

func TestTheFiveMinutesOfAnUpdateBeginWhenNoLauncherCanTellAnyMore(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(takesReports))
	pod := g.spawn(workerSpec(t)).Sandbox
	marksRoles(g, pod.Name, true)
	holds := func(start bool) bool {
		return g.r.unsentReports(testTree, pod.PodUID, start).Keeps(pod.PodUID) != ""
	}
	for waited := time.Duration(0); waited < 10*time.Minute; waited += time.Minute {
		if !holds(false) {
			t.Fatalf("the launchers have been away for %s, they may still tell, and the update takes their pod", waited)
		}
		if want := waited < runtime.UnknownReportsBound; holds(true) != want {
			t.Fatalf("the launchers have been away for %s, and a start waits for them: %t, want %t", waited, !want, want)
		}
		g.advance(time.Minute)
	}
	holds(false)
	marksRoles(g, pod.Name, false)
	for waited := time.Duration(0); waited < 10*time.Minute; waited += time.Minute {
		if want := waited < runtime.UnknownReportsBound; holds(false) != want {
			t.Fatalf("the container ended %s ago, and the update waits: %t, want %t", waited, !want, want)
		}
		g.advance(time.Minute)
	}
}

func TestALauncherTellsIfAnEndedProcessLeftAReportWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	waits := shimwire.LauncherState{UnsentReports: 2, UnansweredReports: 1}
	for name, tc := range map[string]struct {
		told  *shimwire.LauncherState
		edit  func(*corev1.Pod)
		pod   string
		count int
		known bool
	}{
		"a report has no answer":                              {told: &waits, count: 1, known: true},
		"each report has an answer":                           {told: &shimwire.LauncherState{UnsentReports: 1}, known: true},
		"the launcher cannot list its reports":                {told: &shimwire.LauncherState{UnsentReportsUnknown: true}},
		"the launcher is away":                                {},
		"the launcher is away, and the pod has ended":         {edit: func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed }, known: true},
		"the launcher is away, and the pod is on its way out": {edit: func(p *corev1.Pod) { p.DeletionTimestamp = new(metav1.Now()) }, known: true},
		"the pod of the process is gone":                      {pod: "another-pod", known: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(takesReports))
			loc := g.spawn(workerSpec(t))
			g.reportLauncher(workerToken, waits)
			if tc.told != nil {
				g.reportLauncher(workerToken, *tc.told)
			} else {
				dropLauncher(t, g, workerToken)
			}
			if tc.edit != nil {
				g.editPod(loc.Sandbox.Name, "the store to see the pod: "+name, tc.edit)
			}
			if tc.pod != "" {
				loc.Sandbox.PodUID = tc.pod
			}
			if count, known := g.r.UnansweredReports(loc); count != tc.count || known != tc.known {
				t.Fatalf("the process left %d reports without an answer, known: %t; want %d, %t", count, known, tc.count, tc.known)
			}
		})
	}
}
