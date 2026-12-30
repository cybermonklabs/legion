package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const thirdIssue = "LEGION-210"

const thirdToken = claim.Token("legion-legion-legion-210-implementer")

func thirdSpec(t *testing.T) runtime.SpawnSpec {
	return testSpec(t, thirdToken, claim.RoleImplementer, thirdIssue)
}

func keptLimit(limit int) func(*Options) {
	return func(o *Options) {
		keptVolumes(SandboxMicroVM)(o)
		o.Sandbox.MicroVM.KeepVolumeLimit = new(limit)
	}
}

func limitEvents(t *testing.T, g *rig) []corev1.Event {
	t.Helper()
	list, err := g.kube.CoreV1().Events(testNamespace).List(g.ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(list.Items, func(e corev1.Event) bool { return e.Reason != KeptVolumeLimitReason })
}

func limitLines(t *testing.T, logs *testlog.Buffer) []logLine {
	t.Helper()
	return slices.DeleteFunc(allLines(t, logs), func(l logLine) bool { return l.str("reason") != KeptVolumeLimitReason || l.str("err") != "" })
}

func recordedKeep(t *testing.T, s *sandbox) bool {
	t.Helper()
	var record podShapeRecord
	if err := json.Unmarshal([]byte(s.Spec.PodTemplate.Metadata.Annotations[podShapeAnnotation]), &record); err != nil {
		t.Fatalf("the pod shape record of %s: %v", s.Name, err)
	}
	if record.Sandbox == nil {
		t.Fatalf("the pod shape record of %s names no microVM sandbox: %+v", s.Name, record)
	}
	return record.Sandbox.KeepVolume
}

func awaitKept(t *testing.T, g *rig, r *Runtime, claims int) KeptVolumes {
	t.Helper()
	var kept KeptVolumes
	g.eventually(fmt.Sprintf("the Sandbox store to count %d kept claims", claims), func() bool {
		var keeps bool
		kept, keeps = r.KeptVolumes()
		return keeps && kept.Claims == claims
	})
	return kept
}

func TestAKeptVolumeLimitGivesANewSandboxAPodOwnedDiskAtTheLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		limit int
		kept  bool
	}{
		{limit: 1, kept: false},
		{limit: 2, kept: true},
	} {
		t.Run(fmt.Sprintf("limit %d over one kept Sandbox", tc.limit), func(t *testing.T) {
			t.Parallel()
			var logs testlog.Buffer
			g := newRig(t, nil, withOptions(keptLimit(tc.limit)), withJSONLog(&logs))
			g.spawn(rootSpec(t))
			if root := g.sandbox(SandboxName(rootToken)); !ownsKeptVolume(root) || !recordedKeep(t, root) {
				t.Fatalf("the first Sandbox, below the limit, owns a kept volume %t and records it %t, want both", ownsKeptVolume(root), recordedKeep(t, root))
			}
			loc := g.spawn(childSpec(t))
			child := g.sandbox(loc.Sandbox.Name)
			if got := ownsKeptVolume(child); got != tc.kept {
				t.Fatalf("the second Sandbox owns a kept volume = %t, want %t", got, tc.kept)
			}
			if got := recordedKeep(t, child); got != tc.kept {
				t.Errorf("the second Sandbox's pod shape records keep_volume %t, want %t", got, tc.kept)
			}
			disk := podDiskSource(t, g.pod(loc.Sandbox.Name).Spec)
			if tc.kept != (disk.PersistentVolumeClaim != nil) || tc.kept == (disk.Ephemeral != nil) {
				t.Errorf("the second pod's issue disk is %+v, want kept %t", disk, tc.kept)
			}
			since := child.CreationTimestamp.Add(time.Second)
			if got := g.r.IssueKeepsVolume(childIssue, since); got != tc.kept {
				t.Errorf("IssueKeepsVolume of the second issue = %t, want %t", got, tc.kept)
			}
			if got := driftOf(t, g, g.r, loc); len(got) != 0 {
				t.Errorf("the second Sandbox drifts: %v", got)
			}
			events, lines := limitEvents(t, g), limitLines(t, &logs)
			kept := awaitKept(t, g, g.r, map[bool]int{true: 2, false: 1}[tc.kept])
			if kept.Limit == nil || *kept.Limit != tc.limit {
				t.Errorf("KeptVolumes limit = %v, want %d", kept.Limit, tc.limit)
			}
			if tc.kept {
				if len(events) != 0 || len(lines) != 0 || kept.Refusals != 0 {
					t.Errorf("a Sandbox below the limit made %d Events, %d log lines and %d refusals, want none", len(events), len(lines), kept.Refusals)
				}
				return
			}
			if kept.Refusals != 1 {
				t.Errorf("KeptVolumes refusals = %d, want 1", kept.Refusals)
			}
			if len(events) != 1 {
				t.Fatalf("the limit recorded %d Events, want 1: %+v", len(events), events)
			}
			event := events[0]
			want := "project LEGION: issue LEGION-209 gets a pod-owned disk, which ends with its pod: 1 issue Sandboxes own a kept volume, at the limit of 1"
			if event.InvolvedObject.Kind != "Sandbox" || event.InvolvedObject.Name != child.Name || event.InvolvedObject.UID != child.UID ||
				event.Type != corev1.EventTypeWarning || event.Message != want {
				t.Errorf("the limit's Event = %+v on %+v, want a Warning on Sandbox %s (%s) saying %q", event, event.InvolvedObject, child.Name, child.UID, want)
			}
			if len(lines) != 1 {
				t.Fatalf("the limit wrote %d log lines, want 1", len(lines))
			}
			line := lines[0]
			if line.level() != "WARN" || line.str("project") != "LEGION" || line.str("issue") != childIssue || line.str("sandbox") != child.Name ||
				line.num("kept") != 1 || line.num("limit") != 1 {
				t.Errorf("the limit's log line = %v, want project LEGION, issue %s, sandbox %s, kept 1 and limit 1", line, childIssue, child.Name)
			}
		})
	}
}

func reachedWithin(h *markHold, bound time.Duration) bool {
	select {
	case <-h.reached:
		return true
	case <-time.After(bound):
		return false
	}
}

func TestTwoLaunchesAtOneBelowTheLimitDoNotBothKeepAVolume(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptLimit(1)))
	specs := []runtime.SpawnSpec{rootSpec(t), childSpec(t)}
	creates := make([]*markHold, len(specs))
	for i, spec := range specs {
		g.launcher(spec.Claim)
		creates[i] = g.holdMarkWrite(SandboxName(spec.Claim), 1)
	}
	errs := make([]error, len(specs))
	var launches sync.WaitGroup
	for i, spec := range specs {
		launches.Go(func() { _, errs[i] = g.r.Spawn(g.ctx, spec) })
	}
	first := 0
	select {
	case <-creates[0].reached:
	case <-creates[1].reached:
		first = 1
	case <-time.After(10 * time.Second):
		t.Fatal("neither launch reached the create of its Sandbox")
	}
	both := reachedWithin(creates[1-first], 2*time.Second)
	for _, create := range creates {
		create.letGo()
	}
	launches.Wait()
	kept := 0
	for i, spec := range specs {
		if errs[i] != nil {
			t.Fatalf("spawn %s: %v", spec.Claim, errs[i])
		}
		if ownsKeptVolume(g.sandbox(SandboxName(spec.Claim))) {
			kept++
		}
	}
	if kept != 1 {
		t.Fatalf("%d of two launches at one below the limit of 1 made a kept volume, want 1 (both reached their create before either made its Sandbox: %t): the count and the create were not one step", kept, both)
	}
	if events := limitEvents(t, g); len(events) != 1 {
		t.Errorf("the limit recorded %d Events, want 1", len(events))
	}
	if got := awaitKept(t, g, g.r, 1); got.Refusals != 1 {
		t.Errorf("KeptVolumes = %+v, want 1 refusal", got)
	}
}

func TestALoweredLimitKeepsEveryExistingClaim(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
	root, child := g.spawn(rootSpec(t)), g.spawn(childSpec(t))
	before := map[string]*sandbox{root.Sandbox.Name: g.sandbox(root.Sandbox.Name), child.Sandbox.Name: g.sandbox(child.Sandbox.Name)}
	r2 := secondRuntime(t, g, keptLimit(0))()
	if got := awaitKept(t, g, r2, 2); got.Limit == nil || *got.Limit != 0 || got.Refusals != 0 {
		t.Fatalf("KeptVolumes under the lowered limit = %+v, want 2 claims, limit 0 and no refusal", got)
	}
	for _, loc := range []runtime.Locator{root, child} {
		if got := driftOf(t, g, r2, loc); len(got) != 0 {
			t.Errorf("%s drifts under the lowered limit: %v", loc.Sandbox.Name, got)
		}
		since := before[loc.Sandbox.Name].CreationTimestamp.Add(time.Second)
		if !r2.IssueKeepsVolume(before[loc.Sandbox.Name].Labels[labelIssue], since) {
			t.Errorf("IssueKeepsVolume of %s = false under the lowered limit, want true", loc.Sandbox.Name)
		}
	}
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewer.Sandbox.PodUID != root.Sandbox.PodUID {
		t.Fatalf("a launch into the kept Sandbox under the lowered limit replaced its pod %s with %s", root.Sandbox.PodUID, reviewer.Sandbox.PodUID)
	}
	for name, was := range before {
		now := g.sandbox(name)
		if now == nil || now.UID != was.UID || !slices.EqualFunc(now.Spec.VolumeClaimTemplates, was.Spec.VolumeClaimTemplates, sameClaimTemplate) {
			t.Errorf("the lowered limit changed Sandbox %s or its kept claim", name)
		}
	}
	third := g.spawn(thirdSpec(t))
	if ownsKeptVolume(g.sandbox(third.Sandbox.Name)) {
		t.Error("a new Sandbox under the lowered limit owns a kept volume")
	}
	if got := awaitKept(t, g, r2, 2); got.Refusals != 1 {
		t.Errorf("KeptVolumes after the new Sandbox = %+v, want 2 claims and 1 refusal", got)
	}
}

func TestALimitedSandboxKeepsItsPodAndItsDisk(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptLimit(0)))
	root := g.spawn(rootSpec(t))
	limited := g.sandbox(root.Sandbox.Name)
	if ownsKeptVolume(limited) || recordedKeep(t, limited) {
		t.Fatal("the Sandbox made at the limit of 0 owns or records a kept volume")
	}
	if got := driftOf(t, g, g.r, root); len(got) != 0 {
		t.Fatalf("the limited Sandbox drifts: %v", got)
	}
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewer.Sandbox.PodUID != root.Sandbox.PodUID {
		t.Fatalf("a second role's launch replaced the limited pod %s with %s", root.Sandbox.PodUID, reviewer.Sandbox.PodUID)
	}
	r2 := secondRuntime(t, g, keptLimit(5))()
	if got := driftOf(t, g, r2, root); len(got) != 0 {
		t.Errorf("the limited Sandbox drifts once the limit leaves room: %v", got)
	}
	worker := workerSpec(t)
	next := g.spawn(worker)
	if next.Sandbox.PodUID != root.Sandbox.PodUID {
		t.Errorf("a launch once the limit leaves room replaced the limited pod %s with %s", root.Sandbox.PodUID, next.Sandbox.PodUID)
	}
	if now := g.sandbox(root.Sandbox.Name); now.UID != limited.UID || ownsKeptVolume(now) {
		t.Errorf("the limited Sandbox was replaced or gained a kept volume before its issue's next new Sandbox")
	}
	child := g.spawn(childSpec(t))
	if !ownsKeptVolume(g.sandbox(child.Sandbox.Name)) {
		t.Error("a new Sandbox below the raised limit owns no kept volume")
	}
}

func TestAKeptReplacementHoldsTheTurnFromItsDeleteToItsCreate(t *testing.T) {
	t.Parallel()
	name, child := SandboxName(workerToken), SandboxName(childToken)
	labels := claimLabels(claim.RoleTester)
	g := newRig(t, []k8sruntime.Object{
		withKeptTemplate(t, sandboxObject(t, name, "uid-sandbox-other", modeRunning, labels), true, func(spec *corev1.PersistentVolumeClaimSpec) {
			class := "example-other-rwo"
			spec.StorageClassName = &class
		}),
		podObject(name, "uid-pod-old", "uid-sandbox-other", labels, runningStatus()),
	}, withOptions(keptLimit(1)))
	g.suspendDelay.Store(int64(50 * time.Millisecond))
	was := g.r.clock
	g.r.clock = clocktest.New(rigNow)
	err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: new(sandboxLocator(workerToken, "uid-pod-old"))}, stillDue)
	g.r.clock = was
	if err != nil {
		t.Fatalf("ReplacePod: %v", err)
	}
	writes := len(g.markWrites(name))
	holds := make([]*markHold, 4)
	for i := range holds {
		holds[i] = g.holdMarkWrite(name, writes+1+i)
	}
	held := make(chan *markHold, 1)
	go func() {
		for i, h := range holds {
			select {
			case <-h.reached:
			case <-g.ctx.Done():
				return
			}
			var body map[string]any
			if json.Unmarshal([]byte(g.markWrites(name)[h.nth-1]), &body) != nil || body["kind"] != "Sandbox" {
				h.letGo()
				continue
			}
			for _, later := range holds[i+1:] {
				later.letGo()
			}
			held <- h
			return
		}
	}()
	childCreate := g.holdMarkWrite(child, 1)
	replacing, newIssue := workerSpec(t), childSpec(t)
	g.launcher(replacing.Claim)
	g.launcher(newIssue.Claim)
	var replaceErr, newErr error
	var launches sync.WaitGroup
	launches.Go(func() { _, replaceErr = g.r.Spawn(g.ctx, replacing) })
	create := testwait.Receive(t, "the replacement to delete the kept Sandbox and reach its create", held)
	launches.Go(func() { _, newErr = g.r.Spawn(g.ctx, newIssue) })
	inGap := reachedWithin(childCreate, 2*time.Second)
	create.letGo()
	childCreate.letGo()
	launches.Wait()
	if replaceErr != nil || newErr != nil {
		t.Fatalf("the replacement answered %v and the new issue's launch %v", replaceErr, newErr)
	}
	if replaced := g.sandbox(name); replaced == nil || replaced.UID == "uid-sandbox-other" || !ownsKeptVolume(replaced) {
		t.Fatalf("the replacement left %+v, want a new Sandbox that owns a kept volume", replaced)
	}
	if ownsKeptVolume(g.sandbox(child)) {
		t.Fatalf("a new issue launched in the replacement's gap made a second kept volume at the limit of 1 (it reached its create in the gap: %t): the replacement did not hold the turn", inGap)
	}
	if got := awaitKept(t, g, g.r, 1); got.Refusals != 1 {
		t.Errorf("KeptVolumes = %+v, want 1 claim and 1 refusal", got)
	}
}

func TestARefusedLimitEventLeavesTheLaunchItsLogLineAndItsCount(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	g := newRig(t, nil, withOptions(keptLimit(0)), withJSONLog(&logs))
	var tries atomic.Int64
	g.kube.PrependReactor("create", "events", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		tries.Add(1)
		return true, nil, apierrors.NewForbidden(corev1.Resource("events"), "", errors.New("the Role grants no create on events"))
	})
	root := g.spawn(rootSpec(t))
	limited := g.sandbox(root.Sandbox.Name)
	if limited == nil || ownsKeptVolume(limited) {
		t.Fatalf("the launch at the limit of 0 made Sandbox %v, want one without a kept volume", limited)
	}
	if disk := podDiskSource(t, g.pod(root.Sandbox.Name).Spec); disk.Ephemeral == nil {
		t.Errorf("the limited pod's issue disk is %+v, want the pod-owned disk", disk)
	}
	if tries.Load() != 1 {
		t.Fatalf("the daemon tried to write the limit's Event %d times, want 1", tries.Load())
	}
	if events := limitEvents(t, g); len(events) != 0 {
		t.Errorf("a refused create left %d Events", len(events))
	}
	if lines := limitLines(t, &logs); len(lines) != 1 || lines[0].str("sandbox") != limited.Name {
		t.Errorf("the limit wrote log lines %v, want one naming %s", lines, limited.Name)
	}
	failed := slices.DeleteFunc(allLines(t, &logs), func(l logLine) bool {
		return l.str("reason") != KeptVolumeLimitReason || !strings.Contains(l.str("err"), "no create on events")
	})
	if len(failed) != 1 || failed[0].level() != "WARN" {
		t.Errorf("the refused Event wrote %v, want one warning that carries the refusal", failed)
	}
	if got := awaitKept(t, g, g.r, 0); got.Refusals != 1 {
		t.Errorf("KeptVolumes after a refused Event = %+v, want 1 refusal", got)
	}
}

func TestTheKeptVolumeLimitRefusesANegativeOrUselessLimit(t *testing.T) {
	t.Parallel()
	for name, block := range map[string]*MicroVM{
		"negative":            func() *MicroVM { m := keptMicroVM(); m.KeepVolumeLimit = new(-1); return m }(),
		"without keep_volume": func() *MicroVM { m := testMicroVM(); m.KeepVolumeLimit = new(1); return m }(),
	} {
		opts := goldenOptions()
		opts.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: block}
		if _, err := configure(opts); err == nil || !strings.Contains(err.Error(), "kept volume limit") {
			t.Errorf("%s: configure = %v, want the kept volume limit refused", name, err)
		}
	}
}
