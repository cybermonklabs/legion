package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	k8stesting "k8s.io/client-go/testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

const thirdIssue = "LEGION-210"

const thirdToken = claim.Token("legion-legion-legion-210-implementer")

const turnWaitLine = "sandbox runtime: waiting for the project's turn to count its kept volumes and create the issue's Sandbox"

func thirdSpec(t *testing.T) runtime.SpawnSpec {
	return testSpec(t, thirdToken, claim.RoleImplementer, thirdIssue)
}

func keptLimit(limit int) func(*Options) {
	return func(o *Options) {
		keptVolumes(SandboxMicroVM)(o)
		o.Sandbox.MicroVM.KeepVolumeLimit = new(limit)
	}
}

func jsonLog(logs *testlog.Buffer) func(*Options) {
	return func(o *Options) {
		o.Log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}
}

func limitEvents(t *testing.T, g *rig) []corev1.Event {
	t.Helper()
	list, err := g.kube.CoreV1().Events(testNamespace).List(g.ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(list.Items, func(e corev1.Event) bool { return e.Reason != "KeptVolumeLimitReached" })
}

func awaitLimitEvents(t *testing.T, g *rig, count int) []corev1.Event {
	t.Helper()
	var events []corev1.Event
	g.eventually(fmt.Sprintf("%d Events of the kept volume limit", count), func() bool {
		events = limitEvents(t, g)
		return len(events) == count
	})
	return events
}

func limitLines(t *testing.T, logs *testlog.Buffer) []logLine {
	t.Helper()
	return slices.DeleteFunc(allLines(t, logs), func(l logLine) bool { return l.str("reason") != "KeptVolumeLimitReached" || l.str("err") != "" })
}

func refusalRecord(s *sandbox) string { return s.Annotations["legion.dev/kept-volume-refused"] }

func refusalTold(s *sandbox) bool { return s.Annotations["legion.dev/kept-volume-refusal-told"] != "" }

func awaitTold(t *testing.T, g *rig, name string) {
	t.Helper()
	g.eventually(fmt.Sprintf("Sandbox %s to record that its refusal is told", name), func() bool {
		s := g.sandbox(name)
		return s != nil && refusalTold(s)
	})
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

func awaitsTheTurn(t *testing.T, logs *testlog.Buffer, issue string, create *markHold) bool {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the launch of %s to wait for the project's turn or to reach its create", issue), func() (bool, bool) {
		select {
		case <-create.reached:
			return false, true
		default:
		}
		return true, slices.ContainsFunc(allLines(t, logs), func(l logLine) bool { return l.msg() == turnWaitLine && l.str("issue") == issue })
	})
}

func withHeldEventWrites(write func(ctx context.Context) error) rigOption {
	return func(g *rig, _ *Options) { g.eventWrites = write }
}

type heldEventsKube struct {
	kubernetes.Interface
	write func(ctx context.Context) error
}

func (k heldEventsKube) CoreV1() corev1client.CoreV1Interface {
	return heldEventsCore{k.Interface.CoreV1(), k.write}
}

type heldEventsCore struct {
	corev1client.CoreV1Interface
	write func(ctx context.Context) error
}

func (c heldEventsCore) Events(namespace string) corev1client.EventInterface {
	return heldEventWrites{c.CoreV1Interface.Events(namespace), c.write}
}

type heldEventWrites struct {
	corev1client.EventInterface
	write func(ctx context.Context) error
}

func (e heldEventWrites) Create(ctx context.Context, event *corev1.Event, opts metav1.CreateOptions) (*corev1.Event, error) {
	if err := e.write(ctx); err != nil {
		return nil, err
	}
	return e.EventInterface.Create(ctx, event, opts)
}

var errLostAnswer = errors.New("the connection closed before the API server answered the create")

func (g *rig) loseFirstCreateAnswer(name string, lost func()) {
	var once atomic.Bool
	create := k8stesting.ObjectReaction(g.dyn.Tracker())
	g.dyn.PrependReactor("create", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		object, err := metaOf(a.(k8stesting.CreateAction).GetObject())
		if err != nil || object.GetName() != name || !once.CompareAndSwap(false, true) {
			return false, nil, nil
		}
		g.record(a)
		if _, _, err := create(a); err != nil {
			return true, nil, err
		}
		lost()
		return true, nil, errLostAnswer
	})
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
			if root := g.sandbox(SandboxName(rootToken)); !ownsKeptVolume(root) || !recordedKeep(t, root) || refusalRecord(root) != "" {
				t.Fatalf("the first Sandbox, below the limit, owns a kept volume %t, records it %t and records a refusal %q, want a kept volume and no refusal",
					ownsKeptVolume(root), recordedKeep(t, root), refusalRecord(root))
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
			kept := awaitKept(t, g, g.r, map[bool]int{true: 2, false: 1}[tc.kept])
			if kept.Limit == nil || *kept.Limit != tc.limit {
				t.Errorf("KeptVolumes limit = %v, want %d", kept.Limit, tc.limit)
			}
			lines := limitLines(t, &logs)
			if tc.kept {
				if events := limitEvents(t, g); len(events) != 0 || len(lines) != 0 || kept.Refusals != 0 || refusalRecord(child) != "" || refusalTold(child) {
					t.Errorf("a Sandbox below the limit made %d Events, %d log lines, %d refusals and the record %q, want none", len(events), len(lines), kept.Refusals, refusalRecord(child))
				}
				return
			}
			if got := refusalRecord(child); got != "1/1" {
				t.Errorf("the limited Sandbox records the refusal %q, want 1/1", got)
			}
			awaitTold(t, g, child.Name)
			if kept.Refusals != 1 {
				t.Errorf("KeptVolumes refusals = %d, want 1", kept.Refusals)
			}
			event := awaitLimitEvents(t, g, 1)[0]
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

func TestTwoLaunchesAtOneBelowTheLimitDoNotBothKeepAVolume(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	g := newRig(t, nil, withOptions(keptLimit(1)), withJSONLog(&logs))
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
	waited := awaitsTheTurn(t, &logs, specs[1-first].Issue, creates[1-first])
	for _, create := range creates {
		create.letGo()
	}
	launches.Wait()
	if !waited {
		t.Fatal("both launches reached their create before either made its Sandbox: the count and the create were not one step")
	}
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
		t.Fatalf("%d of two launches at one below the limit of 1 made a kept volume, want 1", kept)
	}
	awaitLimitEvents(t, g, 1)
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
	if s := g.sandbox(third.Sandbox.Name); ownsKeptVolume(s) || refusalRecord(s) != "2/0" {
		t.Errorf("a new Sandbox under the lowered limit owns a kept volume %t and records the refusal %q, want no kept volume and 2/0", ownsKeptVolume(s), refusalRecord(s))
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
	var logs testlog.Buffer
	name, child := SandboxName(workerToken), SandboxName(childToken)
	labels := claimLabels(claim.RoleTester)
	g := newRig(t, []k8sruntime.Object{
		withKeptTemplate(t, sandboxObject(t, name, "uid-sandbox-other", modeRunning, labels), true, func(spec *corev1.PersistentVolumeClaimSpec) {
			class := "example-other-rwo"
			spec.StorageClassName = &class
		}),
		podObject(name, "uid-pod-old", "uid-sandbox-other", labels, runningStatus()),
	}, withOptions(keptLimit(1)), withJSONLog(&logs))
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
	waited := awaitsTheTurn(t, &logs, newIssue.Issue, childCreate)
	create.letGo()
	childCreate.letGo()
	launches.Wait()
	if replaceErr != nil || newErr != nil {
		t.Fatalf("the replacement answered %v and the new issue's launch %v", replaceErr, newErr)
	}
	if !waited {
		t.Fatal("a new issue launched in the replacement's gap reached its create before the replacement made its Sandbox: the replacement did not hold the turn")
	}
	if replaced := g.sandbox(name); replaced == nil || replaced.UID == "uid-sandbox-other" || !ownsKeptVolume(replaced) {
		t.Fatalf("the replacement left %+v, want a new Sandbox that owns a kept volume", replaced)
	}
	if ownsKeptVolume(g.sandbox(child)) {
		t.Fatal("a new issue launched in the replacement's gap made a second kept volume at the limit of 1")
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
	var failed []logLine
	g.eventually("the warning that the limit's Event was refused", func() bool {
		failed = slices.DeleteFunc(allLines(t, &logs), func(l logLine) bool {
			return l.str("reason") != "KeptVolumeLimitReached" || !strings.Contains(l.str("err"), "no create on events")
		})
		return len(failed) > 0
	})
	if len(failed) != 1 || failed[0].level() != "WARN" {
		t.Errorf("the refused Event wrote %v, want one warning that carries the refusal", failed)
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
	if got := awaitKept(t, g, g.r, 0); got.Refusals != 1 {
		t.Errorf("KeptVolumes after a refused Event = %+v, want 1 refusal", got)
	}
	awaitTold(t, g, limited.Name)
}

func TestARefusalWhoseEventFailedOnlyForNowStaysUntoldUntilALaterDaemonTellsIt(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]error{
		"a 503":     apierrors.NewServiceUnavailable("the API server is not ready"),
		"a 429":     apierrors.NewTooManyRequests("the API server is busy", 1),
		"a 408":     apierrors.NewGenericServerResponse(http.StatusRequestTimeout, "create", corev1.Resource("events"), "", "", 0, true),
		"no answer": errLostAnswer,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs, later testlog.Buffer
			var failing atomic.Bool
			g := newRig(t, nil, withOptions(keptLimit(0)), withJSONLog(&logs), withHeldEventWrites(func(context.Context) error {
				if failing.Load() {
					return answer
				}
				return nil
			}))
			limited := g.spawn(rootSpec(t)).Sandbox.Name
			awaitTold(t, g, limited)
			for _, event := range awaitLimitEvents(t, g, 1) {
				if err := g.kube.CoreV1().Events(testNamespace).Delete(g.ctx, event.Name, metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, limited, types.MergePatchType,
				[]byte(`{"metadata":{"annotations":{"legion.dev/kept-volume-refusal-told":null}}}`), metav1.PatchOptions{}); err != nil {
				t.Fatal(err)
			}
			failing.Store(true)
			s := g.sandbox(limited)
			if s == nil || refusalTold(s) || s.Annotations["legion.dev/kept-volume-refused"] == "" {
				t.Fatalf("Sandbox %s is %+v, want one whose refusal is recorded and not told, so this case proves nothing", limited, s)
			}
			g.r.recordKeptRefusal(g.ctx, testTree, readKeptRefusal(s.Annotations["legion.dev/kept-volume-refused"]), s.Name, s.UID, g.r.clock.Now())
			if !slices.ContainsFunc(allLines(t, &logs), func(l logLine) bool {
				return l.str("reason") == "KeptVolumeLimitReached" && l.str("sandbox") == limited && strings.Contains(l.str("err"), answer.Error())
			}) {
				t.Fatalf("the Event that failed with %s left no warning that carries its error, so this case proves nothing", name)
			}
			if refusalTold(g.sandbox(limited)) {
				t.Fatalf("Sandbox %s records its refusal as told although its Event failed with %s, which is not for good", limited, name)
			}
			if events := limitEvents(t, g); len(events) != 0 {
				t.Fatalf("the failed Event left %d Events, so this case proves nothing", len(events))
			}
			failing.Store(false)
			secondRuntime(t, g, func(o *Options) {
				keptLimit(0)(o)
				jsonLog(&later)(o)
			})()
			g.spawn(workerSpec(t))
			if lines := limitLines(t, &later); len(lines) != 1 || lines[0].str("sandbox") != limited {
				t.Fatalf("the later daemon wrote the limit's log lines %v, want one naming %s, whose Event failed only for now", lines, limited)
			}
			awaitLimitEvents(t, g, 1)
			awaitTold(t, g, limited)
		})
	}
}

func TestAStalledLimitEventLeavesTheLaunchItsPod(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	var g *rig
	writing := make(chan struct{}, 1)
	g = newRig(t, nil, withOptions(keptLimit(0)), withJSONLog(&logs), withHeldEventWrites(func(context.Context) error {
		select {
		case writing <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-g.ctx.Done():
		}
		return nil
	}))
	spec := rootSpec(t)
	g.launcher(spec.Claim)
	launched := make(chan error, 1)
	go func() {
		_, err := g.r.Spawn(g.ctx, spec)
		launched <- err
	}()
	testwait.Receive(t, "the limit's Event write to begin", writing)
	if err := testwait.ReceiveWithin(t, 20*time.Second, "the launch at the limit while its Event write stalls", "the launch waited for the Event write", launched); err != nil {
		t.Fatalf("spawn %s: %v", spec.Claim, err)
	}
	limited := g.sandbox(SandboxName(spec.Claim))
	if limited == nil || ownsKeptVolume(limited) || refusalTold(limited) {
		t.Fatalf("the launch whose Event stalls left Sandbox %+v, want one with no kept volume whose refusal is not marked told before its Event is written", limited)
	}
	if lines := limitLines(t, &logs); len(lines) != 1 {
		t.Errorf("the limit wrote %d log lines while its Event stalled, want 1", len(lines))
	}
	if events := limitEvents(t, g); len(events) != 0 {
		t.Fatalf("the stalled Event is already written: %+v", events)
	}
	let()
	awaitLimitEvents(t, g, 1)
	awaitTold(t, g, limited.Name)
	if got := awaitKept(t, g, g.r, 0); got.Refusals != 1 {
		t.Errorf("KeptVolumes = %+v, want 1 refusal", got)
	}
}

func TestAKeptVolumeTurnedOnBelowTheLimitKeepsTheVolumeAtTheNextPod(t *testing.T) {
	t.Parallel()
	native := func(limit *int, logs *testlog.Buffer) func(*Options) {
		return func(o *Options) {
			o.Sandbox = SandboxConfig{CanaryIssues: []string{testTree}, MicroVM: testMicroVM()}
			o.Sandbox.MicroVM.KeepVolume = true
			o.Sandbox.MicroVM.KeepVolumeLimit = limit
			jsonLog(logs)(o)
		}
	}
	off := func(o *Options) { o.Sandbox = SandboxConfig{CanaryIssues: []string{testTree}, MicroVM: testMicroVM()} }
	for name, tc := range map[string]struct {
		limit   *int
		kept    bool
		record  string
		refused int
	}{
		"keep_volume turned on with no limit":       {nil, true, "", 0},
		"keep_volume turned on below a limit of 10": {new(10), true, "", 0},
		"keep_volume turned on at a limit of 0":     {new(0), false, "0/0", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs testlog.Buffer
			g := newRig(t, nil, withOptions(off))
			spec := rootSpec(t)
			root := g.spawn(spec)
			was := g.sandbox(root.Sandbox.Name)
			if ownsKeptVolume(was) {
				t.Fatal("the Sandbox built with keep_volume off owns a kept volume, so this case proves nothing")
			}
			secondRuntime(t, g, native(tc.limit, &logs))()
			var first types.UID
			for end := 1; end <= 2; end++ {
				if err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &root}, stillDue); err != nil {
					t.Fatalf("ReplacePod at pod end %d: %v", end, err)
				}
				root = g.relaunchOnNewPod(root, &spec)
				now := g.sandbox(root.Sandbox.Name)
				disk := podDiskSource(t, g.pod(root.Sandbox.Name).Spec)
				if ownsKeptVolume(now) != tc.kept || (disk.PersistentVolumeClaim != nil) != tc.kept || (disk.Ephemeral != nil) == tc.kept {
					t.Errorf("after pod end %d the Sandbox owns a kept volume %t and its pod mounts %+v, want kept %t", end, ownsKeptVolume(now), disk, tc.kept)
				}
				if now.UID == was.UID {
					t.Errorf("after pod end %d the issue still has the Sandbox %s made with keep_volume off, want it replaced at its next pod", end, was.UID)
				}
				if end == 1 {
					first = now.UID
				} else if now.UID != first {
					t.Errorf("pod end 2 replaced the Sandbox %s with %s, want it kept", first, now.UID)
				}
				if got := refusalRecord(now); got != tc.record {
					t.Errorf("after pod end %d the Sandbox records the refusal %q, want %q", end, got, tc.record)
				}
				if got := len(limitLines(t, &logs)); got != tc.refused {
					t.Errorf("after pod end %d the limit wrote %d log lines, want %d", end, got, tc.refused)
				}
			}
			awaitLimitEvents(t, g, tc.refused)
			if kept, keeps := g.r.KeptVolumes(); !keeps || kept.Refusals != int64(tc.refused) {
				t.Errorf("KeptVolumes = %+v, %t; want %d refusals", kept, keeps, tc.refused)
			}
		})
	}
}

func TestTheKeptVolumeCountIsTheProjectsOwn(t *testing.T) {
	t.Parallel()
	foreign := map[string]string{labelProject: "other-project", labelIssue: labelValue("OTHER-1"), labelTree: labelValue("OTHER-1")}
	g := newRig(t, []k8sruntime.Object{
		withKeptTemplate(t, sandboxObject(t, "other-project-sandbox", "uid-sandbox-other-project", modeSuspended, foreign), true),
	}, withOptions(keptLimit(1)))
	other, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Get(g.ctx, "other-project-sandbox", metav1.GetOptions{})
	if err != nil || !storedOwnsKeptVolume(other) {
		t.Fatalf("the other project's Sandbox is %v (%v), want one that owns a kept volume, or this case proves nothing", other, err)
	}
	root := g.spawn(rootSpec(t))
	if s := g.sandbox(root.Sandbox.Name); !ownsKeptVolume(s) || refusalRecord(s) != "" {
		t.Fatalf("the project's first issue Sandbox under a limit of 1 owns a kept volume %t and records the refusal %q: another project's kept volume counted against it",
			ownsKeptVolume(s), refusalRecord(s))
	}
}

func TestALostCreateAnswerHoldsAKeptPlaceUntilTheCreateSettles(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	g := newRig(t, nil, withOptions(keptLimit(1)), withJSONLog(&logs))
	spec := rootSpec(t)
	name := SandboxName(spec.Claim)
	launching, give := context.WithCancel(g.ctx)
	defer give()
	var saved k8stesting.Action
	var once atomic.Bool
	g.dyn.PrependReactor("create", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		object, err := metaOf(a.(k8stesting.CreateAction).GetObject())
		if err != nil || object.GetName() != name || !once.CompareAndSwap(false, true) {
			return false, nil, nil
		}
		saved = a.DeepCopy()
		give()
		return true, nil, errLostAnswer
	})
	g.launcher(spec.Claim)
	if _, err := g.r.Spawn(launching, spec); err == nil {
		t.Fatal("the launch whose create answer was lost answered no error, so this case proves nothing")
	}
	if g.sandbox(name) != nil || saved == nil {
		t.Fatalf("the lost create already landed (%t) or never reached the API (%t), so this case proves nothing", g.sandbox(name) != nil, saved == nil)
	}
	child := g.spawn(childSpec(t))
	limited := g.sandbox(child.Sandbox.Name)
	if ownsKeptVolume(limited) || refusalRecord(limited) != "1/1" {
		t.Fatalf("a launch after a lost create at one below the limit of 1 owns a kept volume %t and records the refusal %q, want the lost create counted and 1/1",
			ownsKeptVolume(limited), refusalRecord(limited))
	}
	g.record(saved)
	if _, _, err := k8stesting.ObjectReaction(g.dyn.Tracker())(saved); err != nil {
		t.Fatal(err)
	}
	if got := awaitKept(t, g, g.r, 1); got.Refusals != 1 {
		t.Errorf("KeptVolumes once the lost create lands = %+v, want 1 claim, the limit, and 1 refusal", got)
	}
}

func TestALimitedCreateWhoseAnswerIsLostIsToldByTheNextLaunch(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	g := newRig(t, nil, withOptions(keptLimit(0)), withJSONLog(&logs))
	spec := rootSpec(t)
	name := SandboxName(spec.Claim)
	launching, give := context.WithCancel(g.ctx)
	defer give()
	g.loseFirstCreateAnswer(name, give)
	g.launcher(spec.Claim)
	if _, err := g.r.Spawn(launching, spec); err == nil {
		t.Fatal("the launch whose create answer was lost answered no error, so this case proves nothing")
	}
	made := g.sandbox(name)
	if made == nil || refusalRecord(made) != "0/0" || refusalTold(made) {
		t.Fatalf("the create whose answer was lost left %+v, want a Sandbox that records the refusal 0/0 and not that it is told", made)
	}
	if lines := limitLines(t, &logs); len(lines) != 0 {
		t.Fatalf("the launch that lost its create answer told the refusal %v, so this case proves nothing", lines)
	}
	g.spawn(workerSpec(t))
	g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	lines := limitLines(t, &logs)
	if len(lines) != 1 || lines[0].str("sandbox") != name || lines[0].num("kept") != 0 || lines[0].num("limit") != 0 {
		t.Fatalf("the launches after the lost answer wrote the limit's log lines %v, want one naming %s with kept 0 and limit 0", lines, name)
	}
	if s := g.sandbox(name); s.UID != made.UID {
		t.Errorf("the Sandbox is %s, want %s", s.UID, made.UID)
	}
	awaitTold(t, g, name)
	awaitLimitEvents(t, g, 1)
	if got := awaitKept(t, g, g.r, 0); got.Refusals != 1 {
		t.Errorf("KeptVolumes = %+v, want 1 refusal", got)
	}
}

func TestARestartedDaemonTellsAnUntoldRefusalOnce(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptLimit(0)))
	g.spawn(rootSpec(t))
	g.spawn(childSpec(t))
	untold, told := SandboxName(rootToken), SandboxName(childToken)
	for _, name := range []string{untold, told} {
		awaitTold(t, g, name)
		if s := g.sandbox(name); refusalRecord(s) == "" {
			t.Fatalf("Sandbox %s records no refusal, so this case proves nothing", name)
		}
	}
	if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, untold, types.MergePatchType,
		[]byte(`{"metadata":{"annotations":{"legion.dev/kept-volume-refusal-told":null}}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	awaitLimitEvents(t, g, 2)
	var logs testlog.Buffer
	r2 := secondRuntime(t, g, func(o *Options) {
		keptLimit(0)(o)
		jsonLog(&logs)(o)
	})()
	g.spawn(workerSpec(t))
	g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	g.spawn(testSpec(t, claim.Token("legion-legion-legion-209-reviewer"), claim.RoleReviewer, childIssue))
	lines := limitLines(t, &logs)
	if len(lines) != 1 || lines[0].str("sandbox") != untold {
		t.Fatalf("the restarted daemon wrote the limit's log lines %v, want one naming %s, whose refusal no daemon had marked told", lines, untold)
	}
	awaitTold(t, g, untold)
	if events := limitEvents(t, g); len(events) != 2 {
		t.Errorf("the restarted daemon left %d Events of the limit, want 2: the refusal it told again already had its Event", len(events))
	}
	if got := awaitKept(t, g, r2, 0); got.Refusals != 1 {
		t.Errorf("KeptVolumes of the restarted daemon = %+v, want 1 refusal", got)
	}
}

func TestAPinnedLaunchAcceptsTheToldMarkAloneAsAChangeToTheSandboxItJudged(t *testing.T) {
	t.Parallel()
	for title, relabel := range map[string]bool{
		"the told mark alone keeps the judged Sandbox":    false,
		"the told mark with a new label holds the launch": true,
	} {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			var waitFor atomic.Pointer[string]
			var relabeled atomic.Bool
			var g *rig
			g = newRig(t, nil, withOptions(keptLimit(0)), withPodReads(func(_ context.Context, name string) error {
				if want := waitFor.Load(); want == nil || *want != name || !waitFor.CompareAndSwap(want, nil) {
					return nil
				}
				awaitTold(t, g, name)
				if !relabel {
					return nil
				}
				if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, name, types.MergePatchType,
					[]byte(`{"metadata":{"labels":{"legion.dev/fence-probe":"changed"}}}`), metav1.PatchOptions{}); err != nil {
					t.Errorf("relabel Sandbox %s: %v", name, err)
					return nil
				}
				relabeled.Store(true)
				return nil
			}))
			root := g.spawn(rootSpec(t))
			name := root.Sandbox.Name
			awaitTold(t, g, name)
			if refusalRecord(g.sandbox(name)) == "" {
				t.Fatalf("Sandbox %s records no refusal, so this case proves nothing", name)
			}
			if err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: rootToken, Locator: &root}, stillDue); err != nil {
				t.Fatalf("ReplacePod: %v", err)
			}
			if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, name, types.MergePatchType,
				[]byte(`{"metadata":{"annotations":{"legion.dev/kept-volume-refusal-told":null}}}`), metav1.PatchOptions{}); err != nil {
				t.Fatal(err)
			}
			g.eventually(fmt.Sprintf("the status of Sandbox %s to observe its generation", name), func() bool {
				s := g.sandbox(name)
				return s != nil && len(s.Status.Conditions) > 0 && !slices.ContainsFunc(s.Status.Conditions, func(c metav1.Condition) bool {
					return c.ObservedGeneration != s.Generation
				})
			})
			awaitLimitEvents(t, g, 1)
			secondRuntime(t, g, keptLimit(0))()
			spec := workerSpec(t)
			spec.ReviewHead = strings.Repeat("b", 40)
			spec.WaitForPodRound = true
			g.launcher(spec.Claim)
			waitFor.Store(&name)
			loc, err := g.r.Spawn(g.ctx, spec)
			if waitFor.Load() != nil {
				t.Fatalf("the pinned launch read no pod of Sandbox %s (locator %+v, error %v), so this case proves nothing", name, loc, err)
			}
			if relabel {
				if !relabeled.Load() {
					t.Fatalf("Sandbox %s got no new label while the pinned launch read its pod, so this case proves nothing", name)
				}
				if err == nil || !errors.Is(err, runtime.ErrTaskPodHeld) || !strings.Contains(err.Error(), "keep the judged issue pod and sandbox") {
					t.Fatalf("the pinned launch whose Sandbox got the told mark and a new label while it read its pod answered %v (locator %+v), want it held at its fence: only the told mark may change the Sandbox it judged", err, loc)
				}
				return
			}
			if err != nil {
				t.Fatalf("the pinned launch whose own told mark landed while it read its pod answered %v, want it to keep the Sandbox it judged: the mark changes nothing the launch judged", err)
			}
			if loc.Sandbox == nil || loc.Sandbox.Name != name {
				t.Fatalf("the pinned launch ran in %+v, want Sandbox %s", loc.Sandbox, name)
			}
			if events := limitEvents(t, g); len(events) != 1 {
				t.Errorf("the restarted daemon left %d Events of the limit, want 1", len(events))
			}
		})
	}
}

func TestAScopedCodexIssueAtTheLimitWaitsForAKeptVolume(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	g := newRig(t, nil, withOptions(keptLimit(1)), withJSONLog(&logs))
	held := childSpec(t)
	held.KeepIssueVolume = true
	heldLoc := g.spawn(held)
	before := g.sandbox(heldLoc.Sandbox.Name)
	if !ownsScopedVolume(before) {
		t.Fatalf("the first scoped issue below the limit owns %+v, want a scoped kept volume", before.Spec.VolumeClaimTemplates)
	}
	waiting := rootSpec(t)
	waiting.KeepIssueVolume = true
	g.launcher(waiting.Claim)
	for try := 1; try <= 2; try++ {
		_, err := g.r.Spawn(g.ctx, waiting)
		if !errors.Is(err, supervise.ErrLaunchWaits) {
			t.Fatalf("try %d of a scoped launch at the limit of 1 answered %v, want a launch wait", try, err)
		}
		if made := g.sandbox(SandboxName(waiting.Claim)); made != nil {
			t.Fatalf("try %d of a scoped launch at the limit made Sandbox %s, want none", try, made.Name)
		}
	}
	lines := limitLines(t, &logs)
	if len(lines) != 1 || lines[0].level() != "WARN" || lines[0].str("issue") != testTree || lines[0].num("kept") != 1 || lines[0].num("limit") != 1 {
		t.Fatalf("two waits of the scoped launch wrote the limit's log lines %v, want one warning naming %s with kept 1 and limit 1", lines, testTree)
	}
	if got := awaitKept(t, g, g.r, 1); got.Refusals != 1 {
		t.Errorf("KeptVolumes = %+v, want 1 claim and 1 refusal", got)
	}
	if events := limitEvents(t, g); len(events) != 0 {
		t.Errorf("a scoped launch that made no Sandbox recorded the Events %+v", events)
	}
	if now := g.sandbox(heldLoc.Sandbox.Name); now.UID != before.UID || !slices.EqualFunc(now.Spec.VolumeClaimTemplates, before.Spec.VolumeClaimTemplates, sameClaimTemplate) {
		t.Error("a scoped launch at the limit changed the existing scoped Sandbox or its claim")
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

const settleWaitLine = "sandbox runtime: the daemon started less than a minute ago, and a kept Sandbox create that an earlier daemon sent can still land, so the launch waits for that minute to end before it counts the project's kept volumes again"

func keptLaunch(g *rig, spec runtime.SpawnSpec) launch {
	return launch{kind: issuePod{}, spec: spec, name: SandboxName(spec.Claim), microVM: g.r.sandboxConfig.MicroVM}
}

type keptTurnAnswer struct {
	release func()
	err     error
}

func TestAnEarlierDaemonsCreateThatLandsInTheFirstMinuteKeepsTheCountWithinTheLimit(t *testing.T) {
	t.Parallel()
	t.Run("below the limit, the count waits for the minute", func(t *testing.T) {
		t.Parallel()
		var logs testlog.Buffer
		g := newRig(t, nil, withOptions(keptLimit(1)), withJSONLog(&logs))
		fc := clocktest.New(rigNow)
		g.r.clock = fc
		g.r.keptSettledAfter = rigNow.Add(time.Minute)
		l := keptLaunch(g, rootSpec(t))
		decided := make(chan keptTurnAnswer, 1)
		go func() {
			release, err := g.r.keptCreateTurn(g.ctx, &l, nil)
			decided <- keptTurnAnswer{release, err}
		}()
		waited := testwait.Until(t, "the restarted daemon's launch to wait for its first minute or to decide", func() (bool, bool) {
			if len(decided) > 0 {
				return false, true
			}
			return true, slices.ContainsFunc(allLines(t, &logs), func(line logLine) bool {
				return line.msg() == settleWaitLine && line.str("issue") == l.spec.Issue
			})
		})
		if !waited {
			answer := <-decided
			t.Fatalf("a launch in the restarted daemon's first minute decided at once (limited %t, %v): a kept Sandbox create an earlier daemon sent could still land and put the project over its limit",
				l.keptLimited, answer.err)
		}
		earlier := withKeptTemplate(t, sandboxObject(t, SandboxName(childToken), "uid-sandbox-of-the-earlier-daemon", modeSuspended, claimLabels(claim.RoleTester)), true)
		if err := g.dyn.Tracker().Create(sandboxGVR, earlier, testNamespace); err != nil {
			t.Fatal(err)
		}
		var answer keptTurnAnswer
		g.eventually("the launch to count again once the first minute ends", func() bool {
			fc.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				if len(armed) == 0 {
					return now, false
				}
				return armed[0], true
			})
			select {
			case answer = <-decided:
				return true
			default:
				return false
			}
		})
		if answer.err != nil {
			t.Fatalf("the launch after the first minute: %v", answer.err)
		}
		answer.release()
		if !l.keptLimited || l.keptRefusal == nil || l.keptRefusal.record() != "1/1" {
			t.Fatalf("the launch after the earlier daemon's create landed is limited %t with the refusal %+v, want it limited at 1/1, so the project keeps one kept volume",
				l.keptLimited, l.keptRefusal)
		}
	})
	t.Run("at the limit, the count refuses at once", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, []k8sruntime.Object{
			withKeptTemplate(t, sandboxObject(t, SandboxName(childToken), "uid-sandbox-kept", modeSuspended, claimLabels(claim.RoleTester)), true),
		}, withOptions(keptLimit(1)))
		g.r.clock = clocktest.New(rigNow)
		g.r.keptSettledAfter = rigNow.Add(time.Minute)
		l := keptLaunch(g, rootSpec(t))
		decided := make(chan keptTurnAnswer, 1)
		go func() {
			release, err := g.r.keptCreateTurn(g.ctx, &l, nil)
			decided <- keptTurnAnswer{release, err}
		}()
		answer := testwait.Receive(t, "the decision at the limit in the restarted daemon's first minute", decided)
		if answer.err != nil {
			t.Fatal(answer.err)
		}
		answer.release()
		if !l.keptLimited || l.keptRefusal == nil || l.keptRefusal.record() != "1/1" {
			t.Fatalf("the launch at the limit is limited %t with the refusal %+v, want 1/1", l.keptLimited, l.keptRefusal)
		}
	})
	t.Run("a launch that finds its Sandbox does not wait", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withOptions(keptLimit(1)))
		root := g.spawn(rootSpec(t))
		g.r.keptSettledAfter = time.Now().Add(time.Hour)
		if next := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree)); next.Sandbox.Name != root.Sandbox.Name {
			t.Fatalf("the second role of the issue launched in Sandbox %s, want %s", next.Sandbox.Name, root.Sandbox.Name)
		}
	})
	t.Run("the daemon's start holds a count below the limit for its first minute", func(t *testing.T) {
		t.Parallel()
		var logs testlog.Buffer
		fc := clocktest.New(rigNow)
		g := newRig(t, nil, withOptions(keptLimit(1)), withJSONLog(&logs), withStartClock(fc))
		l := keptLaunch(g, rootSpec(t))
		decided := make(chan keptTurnAnswer, 1)
		go func() {
			release, err := g.r.keptCreateTurn(g.ctx, &l, nil)
			decided <- keptTurnAnswer{release, err}
		}()
		waited := testwait.Until(t, "the started daemon's launch to wait for its first minute or to decide", func() (bool, bool) {
			if len(decided) > 0 {
				return false, true
			}
			return true, slices.ContainsFunc(allLines(t, &logs), func(line logLine) bool {
				return line.msg() == settleWaitLine && line.str("issue") == l.spec.Issue
			})
		})
		if !waited {
			answer := <-decided
			t.Fatalf("a launch below the limit in the daemon's first minute decided at once (%v): its start did not hold the count for the minute in which an earlier daemon's create can still land", answer.err)
		}
		var answer keptTurnAnswer
		g.eventually("the launch to count again once the first minute ends", func() bool {
			fc.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				if len(armed) == 0 {
					return now, false
				}
				return armed[0], true
			})
			select {
			case answer = <-decided:
				return true
			default:
				return false
			}
		})
		if answer.err != nil {
			t.Fatalf("the launch after the first minute: %v", answer.err)
		}
		answer.release()
		if l.keptLimited {
			t.Fatalf("the launch in a project with no kept volume is limited with the refusal %+v, want a kept volume", l.keptRefusal)
		}
	})
	t.Run("a count whose list ends after the minute counts again at once", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withOptions(keptLimit(1)))
		fc := clocktest.New(rigNow)
		g.r.clock = fc
		g.r.keptSettledAfter = rigNow.Add(time.Minute)
		fc.Advance(55 * time.Second)
		var slow atomic.Bool
		slow.Store(true)
		g.dyn.PrependReactor("list", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
			if slow.CompareAndSwap(true, false) {
				fc.Advance(10 * time.Second)
			}
			return false, nil, nil
		})
		l := keptLaunch(g, rootSpec(t))
		decided := make(chan keptTurnAnswer, 1)
		go func() {
			release, err := g.r.keptCreateTurn(g.ctx, &l, nil)
			decided <- keptTurnAnswer{release, err}
		}()
		slept := testwait.Until(t, "the launch whose count's list ended after the first minute to decide or to sleep", func() (bool, bool) {
			if len(decided) > 0 {
				return false, true
			}
			armed := 0
			fc.AdvanceWhen(func(now time.Time, at []time.Time) (time.Time, bool) {
				armed = len(at)
				return now, false
			})
			return true, armed > 0
		})
		if slept {
			t.Fatal("a launch whose count's list began in the daemon's first minute and ended after it slept on past that minute before it counted again")
		}
		answer := <-decided
		if answer.err != nil {
			t.Fatalf("the launch whose list ended after the first minute: %v", answer.err)
		}
		answer.release()
		if slow.Load() {
			t.Fatal("the launch counted without a list of the project's Sandboxes")
		}
		if l.keptLimited {
			t.Fatalf("the launch in a project with no kept volume is limited with the refusal %+v, want a kept volume", l.keptRefusal)
		}
	})
}

func TestALostCreatesPlaceHoldsAgainstAListThatStartedBeforeItsMinuteEnded(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptLimit(1)))
	fc := clocktest.New(rigNow)
	g.r.clock = fc
	g.r.reserveKept(keptLaunch(g, rootSpec(t)))
	fc.Advance(59 * time.Second)
	var slow atomic.Bool
	slow.Store(true)
	g.dyn.PrependReactor("list", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		if slow.CompareAndSwap(true, false) {
			fc.Advance(2 * time.Second)
		}
		return false, nil, nil
	})
	count, err := g.r.countKeptVolumes(g.ctx, SandboxName(childToken), fc.Now())
	if err != nil {
		t.Fatal(err)
	}
	if slow.Load() {
		t.Fatal("the count's List never reached the API, so this case proves nothing")
	}
	if count != 1 {
		t.Fatalf("a count whose List started 59 s after a lost create and was answered after its minute counts %d kept volumes, want the lost create's 1", count)
	}
}

func TestADeletingSandboxWhoseCreateMayStillLandCountsOnce(t *testing.T) {
	t.Parallel()
	name := SandboxName(rootToken)
	deleting := withKeptTemplate(t, sandboxObject(t, name, "uid-sandbox-deleting", modeSuspended, claimLabels(claim.RoleArchitect)), true)
	deleting.SetDeletionTimestamp(&metav1.Time{Time: rigNow})
	deleting.SetFinalizers([]string{"legion.dev/test-holds-the-delete"})
	g := newRig(t, []k8sruntime.Object{deleting}, withOptions(keptLimit(2)), withoutController())
	g.r.clock = clocktest.New(rigNow)
	g.r.reserveKept(keptLaunch(g, rootSpec(t)))
	count, err := g.r.countKeptVolumes(g.ctx, SandboxName(childToken), rigNow)
	if err != nil {
		t.Fatal(err)
	}
	if listed, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Get(g.ctx, name, metav1.GetOptions{}); err != nil || listed.GetDeletionTimestamp() == nil {
		t.Fatalf("the Sandbox %s is %v (%v), want one that is still deleting, or this case proves nothing", name, listed, err)
	}
	if count != 1 {
		t.Fatalf("a deleting kept Sandbox and a create that may still land under its name count %d kept volumes, want 1: one name holds one claim at most", count)
	}
}

func TestACreateAnswerThatCanStillLandHoldsAKeptPlace(t *testing.T) {
	t.Parallel()
	sandboxes := schema.GroupResource{Group: "agents.x-k8s.io", Resource: "sandboxes"}
	for name, tc := range map[string]struct {
		err   error
		lands bool
	}{
		"no answer":                           {errLostAnswer, true},
		"a 504 from the API server's timeout": {apierrors.NewTimeoutError("the request did not finish in time", 0), true},
		"a 500 server timeout":                {apierrors.NewServerTimeout(sandboxes, "create", 0), true},
		"a 500 internal error":                {apierrors.NewInternalError(errors.New("the store failed")), true},
		"a 503":                               {apierrors.NewServiceUnavailable("the API server is not ready"), true},
		"a name that exists":                  {apierrors.NewAlreadyExists(sandboxes, "legion-legion-legion-208"), true},
		"a 429":                               {apierrors.NewTooManyRequests("the API server is busy", 1), false},
		"a 403":                               {apierrors.NewForbidden(sandboxes, "legion-legion-legion-208", errors.New("no create")), false},
		"a 400":                               {apierrors.NewBadRequest("the body does not decode"), false},
	} {
		if got := createMayLand(&createAnswer{err: tc.err}); got != tc.lands {
			t.Errorf("%s: the create can still land = %t, want %t", name, got, tc.lands)
		}
	}
	if createMayLand(errLostAnswer) {
		t.Error("an error before any create can land, want it read as no create")
	}
}

func TestAKeptCountThatPanicsGivesTheProjectsTurnBack(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptLimit(1)))
	var panics atomic.Bool
	panics.Store(true)
	g.dyn.PrependReactor("list", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		if panics.CompareAndSwap(true, false) {
			panic("the count of kept volumes panics")
		}
		return false, nil, nil
	})
	l := keptLaunch(g, rootSpec(t))
	recovered := func() (caught any) {
		defer func() { caught = recover() }()
		if release, err := g.r.keptCreateTurn(g.ctx, &l, nil); err == nil {
			release()
		}
		return nil
	}()
	if panics.Load() || recovered == nil {
		t.Fatalf("the count reached a List %t and panicked %v, so this case proves nothing", !panics.Load(), recovered)
	}
	turned := make(chan error, 1)
	go func() {
		release, err := g.r.takeKeptTurn(g.ctx, l.spec.Issue)
		if err == nil {
			release()
		}
		turned <- err
	}()
	if err := testwait.Receive(t, "the project's turn after a count that panicked", turned); err != nil {
		t.Fatal(err)
	}
}

func TestTheKeptVolumeCountShowsAScopedIssuesClaimWhereTheProjectKeepsNoVolume(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(scopedCodexOptions))
	if kept, keeps := g.r.KeptVolumes(); keeps {
		t.Fatalf("KeptVolumes of a project that keeps no volume and has no kept claim = %+v, want no reading", kept)
	}
	architect := rootSpec(t)
	architect.KeepIssueVolume = true
	if loc := g.spawn(architect); !ownsKeptVolume(g.sandbox(loc.Sandbox.Name)) {
		t.Fatal("the scoped issue's Sandbox owns no kept volume, so this case proves nothing")
	}
	if got := awaitKept(t, g, g.r, 1); got.Limit != nil || got.Refusals != 0 {
		t.Errorf("KeptVolumes with one scoped claim = %+v, want 1 claim, no limit and no refusal", got)
	}
}

func TestTheIssuesDiskEndsWithItsPodOnlyWhereItsSandboxOwnsNoKeptClaim(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptLimit(1)))
	kept, limited := g.spawn(rootSpec(t)), g.spawn(childSpec(t))
	if !ownsKeptVolume(g.sandbox(kept.Sandbox.Name)) || ownsKeptVolume(g.sandbox(limited.Sandbox.Name)) {
		t.Fatal("the launches did not make one kept Sandbox and one limited Sandbox, so this case proves nothing")
	}
	awaitKept(t, g, g.r, 1)
	g.eventually("the limited issue's disk to read as one that ends with its pod", func() bool { return g.r.IssueDiskEndsWithPod(childIssue) })
	if g.r.IssueDiskEndsWithPod(testTree) {
		t.Error("the issue whose Sandbox owns a kept claim reads as one whose disk ends with its pod")
	}
	if g.r.IssueDiskEndsWithPod(thirdIssue) {
		t.Error("an issue with no Sandbox reads as one whose disk ends with its pod, want no reading")
	}
}

func TestTheIssuesDiskHasNoReadingWhereItsSandboxsClaimTemplatesCannotBeRead(t *testing.T) {
	t.Parallel()
	for name, templates := range map[string]string{
		"an entry that is not an object":      `["an entry"]`,
		"an entry whose spec does not decode": `[{"metadata":{"name":"issue"},"spec":{"accessModes":"ReadWriteOnce"}}]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(keptLimit(0)))
			limited := g.spawn(rootSpec(t)).Sandbox.Name
			awaitTold(t, g, limited)
			g.eventually("the limited issue's disk to read as one that ends with its pod", func() bool { return g.r.IssueDiskEndsWithPod(testTree) })
			if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, limited, types.MergePatchType,
				[]byte(`{"spec":{"volumeClaimTemplates":`+templates+`}}`), metav1.PatchOptions{}); err != nil {
				t.Fatal(err)
			}
			g.eventually("the Sandbox store to hold claim templates it cannot read", func() bool {
				u, err := g.r.storedObject(limited)
				if err != nil || u == nil {
					return false
				}
				_, readable := storedClaimTemplates(u)
				return !readable
			})
			if g.r.IssueDiskEndsWithPod(testTree) {
				t.Errorf("the issue whose Sandbox holds claim templates with %s reads as one whose disk ends with its pod, want no reading", name)
			}
		})
	}
}
