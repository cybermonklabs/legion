package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

// warmRepo is the repository of the tests' issues, whose warm pool the tests configure.
var warmRepo = ghrepo.MustParse("sjawhar/legion-smoke")

// withWarmPool is a microVM project whose virtual block names warmRepo, with a warm pool of size.
func withWarmPool(size int) rigOption {
	return withOptions(func(o *Options) {
		o.Sandbox = virtualSandbox(&Virtual{
			Repositories: []string{warmRepo.String()}, DiskSize: resource.MustParse("64Gi"), GitCache: testVirtualGitCache,
			WarmPool: map[string]int{warmRepo.String(): size}, MetadataDenialLabel: goldenMetadataDenialLabel,
		})
	})
}

// newWarmRig is a rig of a warm pool of size, whose cluster holds the git cache's CA.
func newWarmRig(t *testing.T, size int, options ...rigOption) *rig {
	t.Helper()
	ca := gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})
	return newRig(t, []k8sruntime.Object{ca}, append([]rigOption{withWarmPool(size)}, options...)...)
}

// awaitReadyGuests waits until at least n warm pods of warmRepo an issue may adopt (readyGuests)
// are there, none of uid not, and answers them.
func (g *rig) awaitReadyGuests(n int, not ...types.UID) []*sandbox {
	g.t.Helper()
	var ready []*sandbox
	g.eventually(fmt.Sprintf("%d ready warm pods beside %v", n, not), func() bool {
		ready = slices.DeleteFunc(g.r.readyGuests(warmRepo), func(s *sandbox) bool { return slices.Contains(not, s.UID) })
		return len(ready) >= n
	})
	return ready
}

func TestWarmPoolRefusesGuestsWithoutTheMetadataDenialLabel(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	pod := g.pod(guest.Name).DeepCopy()
	delete(pod.Labels, goldenMetadataDenialLabel)
	if err := g.r.pods.GetStore().Update(pod); err != nil {
		t.Fatal(err)
	}
	for _, ready := range g.r.readyGuests(warmRepo) {
		if ready.UID == guest.UID {
			t.Fatal("a warm guest without the metadata denial label is eligible for adoption")
		}
	}
}

func TestAnAdoptedPodsStartNamesTheOwnersItReceives(t *testing.T) {
	t.Parallel()
	installs := &slotOwnerInstallations{owners: map[appauth.AppRole][]string{
		appauth.Implement: {"sjawhar"}, appauth.Review: {"acme", "sjawhar"},
	}}
	g := newWarmRig(t, 1, slotOwnerRig(installs))
	warm := g.awaitReadyGuests(1)[0]
	spec := workerSpec(t)
	loc := g.spawn(spec)
	if loc.Sandbox.Name != warm.Name {
		t.Fatalf("started in %s, want adopted pod %s", loc.Sandbox.Name, warm.Name)
	}
	frames := g.adoptionsOf(warm.Name)
	if len(frames) == 0 || len(frames[len(frames)-1].Roles[string(spec.Role)].GH) == 0 {
		t.Fatal("the adopted pod received no GitHub files for its tester slot")
	}
	if got, want := startedGitHubOwners(t, g, spec.Claim, spec.Role, "acme", "sjawhar"), []string{"acme", "sjawhar"}; !slices.Equal(got, want) {
		t.Errorf("adopted pod start names %q, want %q", got, want)
	}
}

// The Sandbox that an issue adopted is deleted before the end of its process was recorded. The issue's
// pod of today then has another name, and the pod's UID still tells whose process it was.
func TestAProcessInAnAdoptedPodThatIsGoneHasEnded(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	name := g.awaitReadyGuests(1)[0].Name
	loc := g.spawn(workerSpec(t))
	if loc.Sandbox.Name != name {
		t.Fatalf("started in %s, want the adopted pod %s", loc.Sandbox.Name, name)
	}
	if observed, err := g.r.Probe(g.ctx, loc); err != nil || observed.Kind != runtime.Alive {
		t.Fatalf("control: the process in the adopted pod is %s, %v, want alive", observed.Kind, err)
	}
	if err := errors.Join(g.dyn.Tracker().Delete(sandboxGVR, testNamespace, name), g.kube.Tracker().Delete(podsGVR, testNamespace, name)); err != nil {
		t.Fatal(err)
	}
	g.eventually("the issue to have a pod of another name", func() bool { return g.r.sandboxOf(loc.Claim) != name })
	if observed, err := g.r.Probe(g.ctx, loc); err != nil || observed.Kind != runtime.Gone {
		t.Errorf("the adopted pod is gone, and its process is %s, %v, want gone", observed.Kind, err)
	}
	if err := g.r.Stop(g.ctx, loc); err != nil {
		t.Errorf("the adopted pod is gone, and the stop of its process says %v", err)
	}
	// The connection of a pod's launcher ends with the pod.
	if session := launcherSessionOf(g, loc.Claim); session != nil && session.PodUID == loc.Sandbox.PodUID {
		session.Close()
	}
	if ended, err := g.r.TaskScopeEnd(g.ctx, loc, loc.Sandbox.Generation); err != nil || !ended {
		t.Errorf("the adopted pod is gone, and the end of its task scope is %t, %v, want ended", ended, err)
	}
	if err := g.r.StopTaskScope(g.ctx, loc, loc.Sandbox.Generation); err != nil {
		t.Errorf("the adopted pod is gone, and the stop of its task scope says %v", err)
	}
}

// A new issue of a repository with a warm pool takes a ready warm pod rather than making a pod of
// its own, and the pool makes another in its place at once, before its next timed pass. The
// adopted warm pod's Sandbox carries the issue's label and its tree, and keeps the pool's
// marker. The control: the issue's own Sandbox is never made.
func TestPoolRefillsAfterAdoption(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	first := g.awaitReadyGuests(1)[0]
	loc := g.spawn(rootSpec(t))
	if loc.Sandbox.Name != first.Name || loc.Sandbox.PodUID != string(g.pod(first.Name).UID) {
		t.Fatalf("the root's launch runs in %s pod %s, want the warm pod %s", loc.Sandbox.Name, loc.Sandbox.PodUID, first.Name)
	}
	if own := g.sandbox(SandboxName(rootToken)); own != nil {
		t.Errorf("control: the issue made its own Sandbox %s beside the warm pod it adopted", own.Name)
	}
	refill := g.awaitReadyGuests(1, first.UID)[0]
	if refill.Name == first.Name {
		t.Errorf("the refill %s took the adopted warm pod's name", refill.Name)
	}
	other := *loc.Sandbox
	other.Name, other.PodUID = refill.Name, string(g.pod(refill.Name).UID)
	wrong := loc
	wrong.Sandbox = &other
	wrong.Incarnation = runtime.SandboxIncarnation(other.PodUID, other.Generation)
	if err := wrong.Validate(); err != nil {
		t.Fatalf("invalid control locator: %v", err)
	}
	if err := g.r.checkLocator(wrong); err == nil {
		t.Fatal("accepted a locator for a different warm pod")
	}
	if err := g.r.checkLocator(loc); err != nil {
		t.Fatalf("refused the issue's adopted pod: %v", err)
	}
	adopted := g.sandbox(first.Name)
	if adopted.Labels[labelIssue] != testTree || adopted.Labels[labelTree] != testTree || adopted.Labels[labelPool] != poolGuest {
		t.Errorf("the adopted warm pod's labels are %v, want its issue, its tree and the pool's marker", adopted.Labels)
	}
	if got := adopted.Spec.PodTemplate.Metadata.Labels[labelIssue]; got != testTree {
		t.Errorf("the adopted warm pod's template carries issue %q, want %s", got, testTree)
	}
}

// A warm pod that a make which did not finish left Suspended (its pool Secret or its start failed
// after the create) is deleted by the next pass of the pool, which makes a ready one in its place,
// so one failure does not shrink the pool for good. The red run is the pass before this rule, which
// counted the Suspended pod as held and made none.
func TestPoolReplacesAWarmPodLeftSuspended(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	if _, err := g.r.mergePatch(g.ctx, guest, modeSuspended, map[string]*string{}, false); err != nil {
		t.Fatal(err)
	}
	g.eventually("the warm pod shown Suspended", func() bool {
		s, err := g.r.storedSandbox(guest.Name)
		return err == nil && s != nil && s.mode() == modeSuspended
	})
	g.r.pool.refill()
	g.awaitReadyGuests(1, guest.UID)
	g.eventually("the Suspended warm pod deleted", func() bool {
		s := g.sandbox(guest.Name)
		return s == nil || s.UID != guest.UID
	})
}

// The first launch into an adopted warm pod writes the gateway-class mark that the issue's record
// asks for onto the warm pod's template, which Agent Sandbox copies onto the running pod: a warm
// pod is built before any issue's record is read, at counter 0 and no label. The write is a patch
// of the template's metadata alone, which names no issue label. The control is the warm pod's
// template before the adoption, which carries counter 0 and no label, so what the test reads
// afterwards is the adoption's write.
func TestAdoptionWritesTheIssuesGatewayClassMark(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	before := g.sandbox(guest.Name).Spec.PodTemplate.Metadata
	if _, labelled := before.Labels[labelGatewayClass]; labelled || before.Annotations[gatewayClassSeqAnnotation] != "0" {
		t.Fatalf("control: the warm pod's template before adoption carries label %q and counter %q, want none and 0",
			before.Labels[labelGatewayClass], before.Annotations[gatewayClassSeqAnnotation])
	}
	g.store.setGatewayClass(testTree, p0(2))
	g.clearActions()
	g.spawn(rootSpec(t))
	after := g.sandbox(guest.Name).Spec.PodTemplate.Metadata
	if after.Labels[labelGatewayClass] != gatewayClassHigh || after.Annotations[gatewayClassSeqAnnotation] != "2" {
		t.Errorf("after the adoption the warm pod's template carries label %q and counter %q, want %q and 2",
			after.Labels[labelGatewayClass], after.Annotations[gatewayClassSeqAnnotation], gatewayClassHigh)
	}
	issueKey := labelPatchEscape.Replace(labelIssue)
	for _, a := range g.requests() {
		if a.verb == "patch" && a.resource == "sandboxes" && markPatched(a.patch) && strings.Contains(a.patch, issueKey) {
			t.Errorf("the mark's patch %s names the issue label", a.patch)
		}
	}
}

// The daemon labels the warm pod for its issue, its Sandbox (metadata and pod template) and then
// its pod, and only after the API server has accepted both does it send the pod's launcher the
// adoption with the issue's secrets. The order is read off the one sequence of requests the rig's
// fakes saw, into which the fake pool launcher writes each launcher_adopt it reads.
func TestAdoptionLabelsBeforeLauncherAdopt(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	g.clearActions()
	g.spawn(rootSpec(t))
	requests := g.requests()
	first := func(match func(action) bool) int { return slices.IndexFunc(requests, match) }
	issueKey := labelPatchEscape.Replace(labelIssue)
	sandboxLabel := first(func(a action) bool {
		return a.verb == "patch" && a.resource == "sandboxes" && a.name == guest.Name && strings.Contains(a.patch, issueKey)
	})
	podLabel := first(func(a action) bool {
		return a.verb == "patch" && a.resource == "pods" && a.name == guest.Name && strings.Contains(a.patch, issueKey)
	})
	adopt := first(func(a action) bool { return a.verb == "launcher_adopt" && a.name == guest.Name })
	if sandboxLabel < 0 || podLabel < 0 || adopt < 0 || sandboxLabel >= podLabel || podLabel >= adopt {
		t.Fatalf("the Sandbox's label patch is request %d, the pod's %d and the first launcher_adopt %d; want all three, in that order: %v",
			sandboxLabel, podLabel, adopt, requests)
	}
}

// adoptionSecretsHeld fails unless every secret of frame is what a Secret the Sandbox s owns
// holds: the store-token files its provisioning Secret's, and each role's launcher token and gh
// files that role's Secret's, each at the path the issue pod's projection would give it. It is the
// check that a warm pod is given only its own issue's secrets.
func adoptionSecretsHeld(g *rig, s *sandbox, frame shimwire.LauncherAdopt) error {
	owned := func(name string) (*corev1.Secret, error) {
		secret := g.secret(name)
		if secret == nil || !ownedBySandbox(secret.OwnerReferences, s.UID) {
			return nil, fmt.Errorf("no Secret %s owned by %s", name, s.Name)
		}
		return secret, nil
	}
	boot, err := owned(secretName(s.Name))
	if err != nil {
		return err
	}
	if frame.Provision[provisionTokenKey] != string(boot.Data[provisionTokenKey]) || frame.Provision[gitCacheCAKey] != string(boot.Data[gitCacheCASecretKey]) ||
		frame.Provision[gitCacheCASecretKey] != string(boot.Data[gitCacheCASecretKey]) {
		return fmt.Errorf("the store-token files are not what %s holds", boot.Name)
	}
	for role, files := range frame.Roles {
		secret, err := owned(roleSecretName(s.Name, claim.Role(role)))
		if err != nil {
			return err
		}
		if files.LauncherToken != string(secret.Data[LauncherTokenFile]) {
			return fmt.Errorf("role %s's launcher token is not %s's", role, secret.Name)
		}
		for path, body := range files.GH {
			var dirs []string
			for key := range secret.Data {
				if dir, ok := GitHubHostsDir(key); ok {
					dirs = append(dirs, dir)
				}
			}
			held := false
			for _, item := range ghItemsOf(dirs) {
				held = held || (item.Path == path && string(secret.Data[item.Key]) == body)
			}
			if !held {
				return fmt.Errorf("role %s's gh file %s is not what %s holds", role, path, secret.Name)
			}
		}
	}
	return nil
}

// Two issues of one repository each adopt a warm pod, and each pod's launcher is sent its own
// issue's secrets alone: every adoption a warm pod's launcher reads names its issue and holds what
// the Secrets of that warm pod's Sandbox hold, no launcher token of one reaches the other, and an
// adoption of one warm pod's Secrets cannot be sent to the other's pod, whose pool launcher is
// another connection. The control: the check refuses each warm pod's adoption measured against the
// other's Secrets.
func TestAdoptionWritesNoSecretToAnotherIssue(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 2)
	g.awaitReadyGuests(2)
	root := g.spawn(rootSpec(t))
	child := g.spawn(childSpec(t))
	if root.Sandbox.Name == child.Sandbox.Name || !strings.HasPrefix(root.Sandbox.Name, poolNamePrefix) || !strings.HasPrefix(child.Sandbox.Name, poolNamePrefix) {
		t.Fatalf("the two issues run in %s and %s, want two warm pods", root.Sandbox.Name, child.Sandbox.Name)
	}
	issues := map[string]string{root.Sandbox.Name: testTree, child.Sandbox.Name: "LEGION-209"}
	tokens := map[string][]string{}
	for name, issue := range issues {
		s := g.sandbox(name)
		frames := g.adoptionsOf(name)
		if len(frames) == 0 {
			t.Fatalf("warm pod %s's launcher was sent no adoption", name)
		}
		for _, frame := range frames {
			if frame.Issue != issue {
				t.Errorf("warm pod %s's launcher was sent an adoption of %s, want %s alone", name, frame.Issue, issue)
			}
			if err := adoptionSecretsHeld(g, s, frame); err != nil {
				t.Errorf("warm pod %s's adoption: %v", name, err)
			}
			for _, files := range frame.Roles {
				tokens[name] = append(tokens[name], files.LauncherToken)
			}
		}
	}
	for _, token := range tokens[root.Sandbox.Name] {
		if slices.Contains(tokens[child.Sandbox.Name], token) {
			t.Errorf("a launcher token of %s reached %s too", root.Sandbox.Name, child.Sandbox.Name)
		}
	}
	rootSandbox, childPod := g.sandbox(root.Sandbox.Name), g.pod(child.Sandbox.Name)
	if err := g.r.pushAdoption(g.ctx, rootSandbox, childPod); err == nil {
		t.Errorf("%s's adoption was sent to %s's pod", root.Sandbox.Name, child.Sandbox.Name)
	}
	if err := adoptionSecretsHeld(g, g.sandbox(child.Sandbox.Name), g.adoptionsOf(root.Sandbox.Name)[0]); err == nil {
		t.Error("control: the check took one warm pod's adoption for the other's Secrets")
	}
}

func TestAdoptedPodClosesAsAnIssuePod(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	first := g.awaitReadyGuests(1)[0]
	g.spawn(rootSpec(t))
	if name, held := g.r.IssueSandbox(testTree); !held || name != first.Name {
		t.Fatalf("control: the issue's Sandbox is %q (%t), want the warm pod %s it adopted", name, held, first.Name)
	}
	if err := g.r.SuspendIssue(g.ctx, testTree, testTree, authorized); err != nil {
		t.Fatalf("SuspendIssue = %v; want the adopted warm pod closed", err)
	}
	g.eventually("the adopted warm pod's Sandbox deleted", func() bool {
		s := g.sandbox(first.Name)
		return s == nil || s.UID != first.UID
	})
	g.awaitReadyGuests(1, first.UID)
	for _, guest := range g.r.storedGuests() {
		if guest.UID == first.UID {
			t.Errorf("the closed warm pod %s returned to the pool", guest.Name)
		}
	}
}

// issueKeyShape is an issue key of the tests' project as the issue label's admission policy holds
// the label value to it: LEGION-<number>, the number in Dispatch's form.
var issueKeyShape = regexp.MustCompile(`^LEGION-[1-9][0-9]*$`)

// daemonPodWriteAdmitted is the namespace's admission policy of the issue label
// (legion-issue-label-pods) read for an update of a pod by its own project's daemon, from
// old to updated: the pod runs as the daemon's own project's pod or controller account, its spec,
// every other label, its annotations, finalizers and owner references are as they were, and the
// issue label it carries, if any, is an issue key of the project.
func daemonPodWriteAdmitted(old, updated *corev1.Pod, accounts []string) error {
	switch {
	case !slices.Contains(accounts, old.Spec.ServiceAccountName):
		return fmt.Errorf("the pod runs as %q, no account of the daemon's project", old.Spec.ServiceAccountName)
	case !reflect.DeepEqual(old.Spec, updated.Spec):
		return fmt.Errorf("the write changes the pod's spec")
	case !reflect.DeepEqual(old.Annotations, updated.Annotations) || !reflect.DeepEqual(old.Finalizers, updated.Finalizers) ||
		!reflect.DeepEqual(old.OwnerReferences, updated.OwnerReferences):
		return fmt.Errorf("the write changes the pod's annotations, finalizers or owner references")
	}
	for key, value := range updated.Labels {
		if key != labelIssue && old.Labels[key] != value {
			return fmt.Errorf("the write sets label %s", key)
		}
	}
	for key := range old.Labels {
		if _, kept := updated.Labels[key]; key != labelIssue && !kept {
			return fmt.Errorf("the write removes label %s", key)
		}
	}
	if issue, held := updated.Labels[labelIssue]; held && !issueKeyShape.MatchString(issue) {
		return fmt.Errorf("the pod's issue label %q is no issue key of the project", issue)
	}
	return nil
}

// sandboxIssueLabelAdmitted is the same policy's rule for a Sandbox a daemon writes
// (legion-issue-label-sandboxes): its issue label and its pod template's, where it holds one,
// are issue keys of the project whose account the template runs as.
func sandboxIssueLabelAdmitted(s *sandbox, accounts []string) error {
	if !slices.Contains(accounts, s.Spec.PodTemplate.Spec.ServiceAccountName) {
		return fmt.Errorf("the template runs as %q, no account of the daemon's project", s.Spec.PodTemplate.Spec.ServiceAccountName)
	}
	for _, labels := range []map[string]string{s.Labels, s.Spec.PodTemplate.Metadata.Labels} {
		if issue, held := labels[labelIssue]; held && !issueKeyShape.MatchString(issue) {
			return fmt.Errorf("the issue label %q is no issue key of the project", issue)
		}
	}
	return nil
}

// applyPodPatch is pod with the JSON patch body applied, as the API server applies a daemon's
// patch of it.
func applyPodPatch(t *testing.T, pod *corev1.Pod, body string) *corev1.Pod {
	t.Helper()
	patch, err := jsonpatch.DecodePatch([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := patch.Apply(encoded)
	if err != nil {
		t.Fatalf("apply %s: %v", body, err)
	}
	var updated corev1.Pod
	if err := json.Unmarshal(applied, &updated); err != nil {
		t.Fatal(err)
	}
	return &updated
}

// Every write the daemon makes to an adopted warm pod's pod and Sandbox during its adoption is one
// the namespace's issue-label admission policy admits from the project's daemon: the pod patch
// changes the issue label alone, to an issue key of the project, on a pod of the project's account; each
// Sandbox patch that names the issue label adds the issue's key on the Sandbox and its pod
// template and touches nothing else; and every other Sandbox patch, the tree label's and the
// gateway-class mark's, names no issue label and replaces no whole labels map, template metadata
// or template, which could drop the label, so the policy's match condition, a change of the issue
// label, does not select it. The issue's record asks for a mark, so the mark's patch is among
// them. The check reads each patch body the daemon sent. The controls: the same pod patch with the
// tree label added, and a Sandbox whose template carries another project's key, are each refused
// by the check.
func TestAdoptionPatchesChangeOnlyTheIssueLabel(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	before := g.pod(guest.Name).DeepCopy()
	g.store.setGatewayClass(testTree, p0(2))
	g.clearActions()
	g.spawn(rootSpec(t))
	accounts := []string{g.r.pod.ServiceAccount}
	issueKey, treeKey := labelPatchEscape.Replace(labelIssue), labelPatchEscape.Replace(labelTree)
	var podPatches, sandboxPatches []string
	for _, a := range g.requests() {
		switch {
		case a.verb == "patch" && a.resource == "pods" && a.name == guest.Name:
			podPatches = append(podPatches, a.patch)
		case a.verb == "patch" && a.resource == "sandboxes" && a.name == guest.Name && a.patch != "" && a.patch[0] == '[':
			sandboxPatches = append(sandboxPatches, a.patch)
		}
	}
	if len(podPatches) == 0 || len(sandboxPatches) == 0 {
		t.Fatalf("the adoption sent pod patches %v and Sandbox JSON patches %v, want both", podPatches, sandboxPatches)
	}
	pod := before
	for _, body := range podPatches {
		updated := applyPodPatch(t, pod, body)
		if err := daemonPodWriteAdmitted(pod, updated, accounts); err != nil {
			t.Errorf("pod patch %s: %v", body, err)
		}
		pod = updated
	}
	if pod.Labels[labelIssue] != testTree {
		t.Errorf("after the daemon's pod patches the pod's issue label is %q, want %s", pod.Labels[labelIssue], testTree)
	}
	var wroteTree, wroteMark bool
	for _, body := range sandboxPatches {
		var ops []jsonPatchOp
		if err := json.Unmarshal([]byte(body), &ops); err != nil {
			t.Fatal(err)
		}
		namesIssue := slices.ContainsFunc(ops, func(op jsonPatchOp) bool { return strings.HasSuffix(op.Path, "/"+issueKey) })
		for _, op := range ops {
			switch {
			case op.Op == "test":
			case strings.HasSuffix(op.Path, "/"+issueKey):
				if op.Op != "add" || op.Value != testTree ||
					(op.Path != "/metadata/labels/"+issueKey && op.Path != "/spec/podTemplate/metadata/labels/"+issueKey) {
					t.Errorf("Sandbox patch %s: %s %s = %v is no add of the issue's key on the Sandbox or its template", body, op.Op, op.Path, op.Value)
				}
			case op.Path == "/metadata/labels/"+treeKey && !namesIssue:
				wroteTree = true
			case (op.Path == markLabelPath || op.Path == markCounterPath) && !namesIssue:
				wroteMark = true
			default:
				whole := op.Path == "/spec/podTemplate" || op.Path == "/spec/podTemplate/metadata" || op.Path == "/metadata/labels" || op.Path == templateLabelsPath
				if namesIssue || whole {
					t.Errorf("Sandbox patch %s also writes %s %s", body, op.Op, op.Path)
				}
			}
		}
	}
	if !wroteTree || !wroteMark {
		t.Errorf("no Sandbox patch of its own wrote the tree label (%t) or the gateway-class mark (%t): %v", wroteTree, wroteMark, sandboxPatches)
	}
	if err := sandboxIssueLabelAdmitted(g.sandbox(guest.Name), accounts); err != nil {
		t.Errorf("the adopted Sandbox: %v", err)
	}
	withTree := `[{"op":"test","path":"/metadata/uid","value":"` + string(before.UID) + `"},` +
		`{"op":"add","path":"/metadata/labels/` + issueKey + `","value":"` + testTree + `"},` +
		`{"op":"add","path":"/metadata/labels/` + treeKey + `","value":"` + testTree + `"}]`
	if err := daemonPodWriteAdmitted(before, applyPodPatch(t, before, withTree), accounts); err == nil {
		t.Error("control: the check admitted a pod patch that also sets the tree label")
	}
	other := g.sandbox(guest.Name)
	other.Spec.PodTemplate.Metadata.Labels[labelIssue] = "OTHER-7"
	if err := sandboxIssueLabelAdmitted(other, accounts); err == nil {
		t.Error("control: the check admitted a template that carries another project's key")
	}
}

// storeTokenMountsOutsideVws are the mounts of the store-token volume in spec that neither the vws
// sidecar makes nor sit under the roles directory, which role-init covers in every role's
// namespace.
func storeTokenMountsOutsideVws(spec corev1.PodSpec) []string {
	var outside []string
	for _, c := range slices.Concat(spec.InitContainers, spec.Containers) {
		for _, m := range c.VolumeMounts {
			if m.Name != storeTokenVolume || c.Name == vwsContainer {
				continue
			}
			if !strings.HasPrefix(m.MountPath, RolesDir+"/") {
				outside = append(outside, c.Name+":"+m.MountPath)
			}
		}
	}
	return outside
}

// A warm pod's store-token volume, a small memory volume, is mounted read-only in the vws sidecar
// at the two directories its vwsd reads the git cache's token and CA from, and in the roles
// container under the roles directory alone, where the launcher writes them and role-init hides
// them from every role; the pod projects no issue's Secret at all, only its own pool token. The
// adoption the daemon sends the launcher carries the token and the CA, at the names the sidecar
// reads, from the issue's provisioning Secret. The control: the same pod with the volume mounted
// in the roles container at the provisioning directory, outside the roles directory, is refused
// by the check.
func TestAdoptionWritesTheStoreTokenForVwsOnly(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	spec := g.pod(guest.Name).Spec
	volume := slices.IndexFunc(spec.Volumes, func(v corev1.Volume) bool { return v.Name == storeTokenVolume })
	if volume < 0 || spec.Volumes[volume].EmptyDir == nil || spec.Volumes[volume].EmptyDir.Medium != corev1.StorageMediumMemory ||
		spec.Volumes[volume].EmptyDir.SizeLimit == nil {
		t.Fatalf("the warm pod's store-token volume is %+v, want a sized memory emptyDir", spec.Volumes)
	}
	for _, v := range spec.Volumes {
		if v.Secret != nil && v.Secret.SecretName != poolSecretName(guest.Name) && v.Secret.SecretName != ProvidersSecretName(testProject) {
			t.Errorf("the warm pod projects Secret %s, which no warm pod holds", v.Secret.SecretName)
		}
	}
	vws := spec.InitContainers[slices.IndexFunc(spec.InitContainers, func(c corev1.Container) bool { return c.Name == vwsContainer })]
	var vwsMounts []string
	for _, m := range vws.VolumeMounts {
		if m.Name == storeTokenVolume {
			if !m.ReadOnly {
				t.Errorf("the vws sidecar mounts the store-token volume at %s writable", m.MountPath)
			}
			vwsMounts = append(vwsMounts, m.MountPath)
		}
	}
	if !slices.Equal(vwsMounts, []string{ProvisionDir, vwsGitCacheCADir}) {
		t.Errorf("the vws sidecar mounts the store-token volume at %v, want %s and %s", vwsMounts, ProvisionDir, vwsGitCacheCADir)
	}
	if token, _ := flagValue(vws.Command, "--git-token-file"); token != ProvisionDir+"/"+provisionTokenKey {
		t.Errorf("vwsd reads its token from %s", token)
	}
	if outside := storeTokenMountsOutsideVws(spec); len(outside) != 0 {
		t.Errorf("the store-token volume is mounted outside the vws sidecar and the roles directory: %v", outside)
	}
	roles := spec.Containers[0]
	if !slices.ContainsFunc(roles.VolumeMounts, func(m corev1.VolumeMount) bool {
		return m.Name == storeTokenVolume && m.MountPath == RolesDir+"/"+launcher.StoreTokenDirName && !m.ReadOnly
	}) {
		t.Errorf("the roles container does not mount the store-token volume writable at %s/%s", RolesDir, launcher.StoreTokenDirName)
	}
	loc := g.spawn(rootSpec(t))
	boot := g.secret(secretName(loc.Sandbox.Name))
	for _, frame := range g.adoptionsOf(loc.Sandbox.Name) {
		if frame.Provision[provisionTokenKey] != string(boot.Data[provisionTokenKey]) || frame.Provision[gitCacheCAKey] != string(boot.Data[gitCacheCASecretKey]) {
			t.Errorf("the adoption's store-token files are %v, want the provisioning Secret's token and CA", frame.Provision)
		}
	}
	unmasked := *spec.DeepCopy()
	unmasked.Containers[0].VolumeMounts = append(unmasked.Containers[0].VolumeMounts, corev1.VolumeMount{Name: storeTokenVolume, MountPath: ProvisionDir})
	if outside := storeTokenMountsOutsideVws(unmasked); len(outside) == 0 {
		t.Error("control: the check passed the store-token volume mounted in the roles container outside the roles directory")
	}
}

// A warm pod's name is `pool-<project>-<owner>-<name>-<8 hex>-<index>`, at most a DNS label's 63
// characters: every project's daemon shares the namespace, and two repositories whose slugs
// coincide (acme/widgets-x and acme-widgets/x) still name two warm pods.
func TestWarmPodNames(t *testing.T) {
	t.Parallel()
	a, b := poolSandboxName("legion", ghrepo.MustParse("acme/widgets-x"), 0), poolSandboxName("legion", ghrepo.MustParse("acme-widgets/x"), 0)
	if a == b || !strings.HasPrefix(a, poolNamePrefix+"legion-acme-widgets-x-") || !strings.HasSuffix(a, "-0") {
		t.Errorf("names %q and %q, want two pool names that differ", a, b)
	}
	long := poolSandboxName("legion", ghrepo.MustParse("an-owner-with-a-long-name/a-repository-with-a-longer-name-still"), 12)
	if len(long) > maxNameLength || !strings.HasSuffix(long, "-12") {
		t.Errorf("long name %q (%d characters), want at most %d ending in its index", long, len(long), maxNameLength)
	}
}

// A pool launcher's hello, whose connection carries an issue's secrets at adoption, is accepted
// only with the warm pod's own pool token, from the pod the warm pod's Sandbox owns now, and only
// for a warm pod: a hello with another token, from another pod, or naming an issue's own Sandbox
// with that Sandbox's role token is refused. The control is the warm pod's own hello, which is
// accepted, so each refusal is the check's and not a resolver that refuses everything.
func TestPoolHelloNeedsTheWarmPodsOwnToken(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1)
	guest := g.awaitReadyGuests(1)[0]
	pod := g.pod(guest.Name)
	token := string(g.secret(poolSecretName(guest.Name)).Data[LauncherTokenFile])
	if token == "" {
		t.Fatalf("warm pod %s's pool Secret holds no token", guest.Name)
	}
	own := shimwire.LauncherHello{Token: token, Sandbox: guest.Name, PodUID: string(pod.UID), LauncherID: "pool-hello-test", Pool: true}
	wrongToken, wrongPod := own, own
	wrongToken.Token = "not-" + token
	wrongPod.PodUID = "uid-of-another-pod"

	plain := newRig(t, []k8sruntime.Object{gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})},
		withOptions(func(o *Options) {
			o.Sandbox = virtualSandbox(&Virtual{Repositories: []string{warmRepo.String()}, DiskSize: resource.MustParse("64Gi"), GitCache: testVirtualGitCache, MetadataDenialLabel: goldenMetadataDenialLabel})
		}))
	loc := plain.spawn(rootSpec(t))
	roleToken := string(plain.secret(roleSecretName(loc.Sandbox.Name, claim.RoleArchitect)).Data[LauncherTokenFile])
	issueOwn := shimwire.LauncherHello{Token: roleToken, Sandbox: loc.Sandbox.Name, PodUID: loc.Sandbox.PodUID, LauncherID: "pool-hello-test", Pool: true}

	for name, tc := range map[string]struct {
		r     *Runtime
		hello shimwire.LauncherHello
	}{
		"another token":          {g.r, wrongToken},
		"another pod":            {g.r, wrongPod},
		"an issue's own Sandbox": {plain.r, issueOwn},
	} {
		if handler, _, refused := tc.r.LauncherResolver()(tc.hello); handler != nil || refused == "" {
			t.Errorf("%s: the pool hello was accepted (refusal %q)", name, refused)
		}
	}
	if handler, _, refused := g.r.LauncherResolver()(own); handler == nil || refused != "" {
		t.Errorf("control: the warm pod's own pool hello was refused: %q", refused)
	}
}
