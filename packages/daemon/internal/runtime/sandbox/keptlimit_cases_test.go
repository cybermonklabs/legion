package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The spec's literals: the refusal record, the told mark and the Event's reason.
const (
	kcRefused = "legion.dev/kept-volume-refused"
	kcTold    = "legion.dev/kept-volume-refusal-told"
	kcReason  = "KeptVolumeLimitReached"
)

// kcProject is a microVM project that keeps issue volumes under limit (nil: no limit). A non-nil
// logs takes the runtime's log as JSON lines.
func kcProject(limit *int, logs *testlog.Buffer) func(*Options) {
	return func(o *Options) {
		o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: keptMicroVM()}
		o.Sandbox.MicroVM.KeepVolumeLimit = limit
		kcLogTo(logs)(o)
	}
}

func kcLogTo(logs *testlog.Buffer) func(*Options) {
	return func(o *Options) {
		if logs != nil {
			o.Log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
		}
	}
}

// kcTells are the log lines that tell a refusal of the limit. A line that carries an error is a
// failed write beside a telling, not a telling.
func kcTells(t *testing.T, logs *testlog.Buffer) []logLine {
	t.Helper()
	return slices.DeleteFunc(allLines(t, logs), func(l logLine) bool { return l.str("reason") != kcReason || l.str("err") != "" })
}

func kcEvents(t *testing.T, g *rig) []corev1.Event {
	t.Helper()
	list, err := g.kube.CoreV1().Events(testNamespace).List(g.ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(list.Items, func(e corev1.Event) bool { return e.Reason != kcReason })
}

func kcAwaitEvents(t *testing.T, g *rig, n int) []corev1.Event {
	t.Helper()
	var events []corev1.Event
	g.eventually(fmt.Sprintf("%d Events of reason %s", n, kcReason), func() bool {
		events = kcEvents(t, g)
		return len(events) == n
	})
	return events
}

// kcLoseCreate makes the first create of the Sandbox name fail as a connection that closed before
// the API server answered. The object lands first when lands is set; lost runs before the answer.
func kcLoseCreate(g *rig, name string, lands bool, lost func()) {
	var once atomic.Bool
	create := k8stesting.ObjectReaction(g.dyn.Tracker())
	g.dyn.PrependReactor("create", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		object, err := metaOf(a.(k8stesting.CreateAction).GetObject())
		if err != nil || object.GetName() != name || !once.CompareAndSwap(false, true) {
			return false, nil, nil
		}
		if lands {
			g.record(a)
			if _, _, err := create(a); err != nil {
				return true, nil, err
			}
		}
		lost()
		return true, nil, errors.New("the connection closed before the API server answered the create")
	})
}

type kcWant struct {
	limit  int
	kept   bool
	record string
}

// kcEndTwoPods ends the issue's pod twice under g.r and checks each next pod: it runs in a new
// Sandbox, not was, made once, that keeps a volume as want says, and the limit told at most one
// refusal. It answers the new Sandbox.
func kcEndTwoPods(t *testing.T, g *rig, logs *testlog.Buffer, spec runtime.SpawnSpec, loc runtime.Locator, was *sandbox, want kcWant) *sandbox {
	t.Helper()
	tells := 0
	if !want.kept {
		tells = 1
	}
	var first *sandbox
	for end := 1; end <= 2; end++ {
		if err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &loc}, stillDue); err != nil {
			t.Fatalf("ReplacePod at pod end %d: %v", end, err)
		}
		loc = g.relaunchOnNewPod(loc, &spec)
		now := g.sandbox(loc.Sandbox.Name)
		disk := podDiskSource(t, g.pod(loc.Sandbox.Name).Spec)
		if ownsKeptVolume(now) != want.kept || (disk.PersistentVolumeClaim != nil) != want.kept || (disk.Ephemeral != nil) == want.kept {
			t.Errorf("after pod end %d the Sandbox owns a kept volume %t and its pod mounts %+v, want kept %t", end, ownsKeptVolume(now), disk, want.kept)
		}
		if now.UID == was.UID {
			t.Errorf("after pod end %d the issue still runs in Sandbox %s, which owns no kept claim and records no refusal: want it replaced at its next pod", end, was.UID)
		}
		if first == nil {
			first = now
		} else if now.UID != first.UID {
			t.Errorf("pod end %d replaced Sandbox %s with %s, want it kept", end, first.UID, now.UID)
		}
		if got := now.Annotations[kcRefused]; got != want.record {
			t.Errorf("after pod end %d the Sandbox records the refusal %q, want %q", end, got, want.record)
		}
		if got := kcTells(t, logs); len(got) != tells {
			t.Errorf("after pod end %d the limit told %d refusals %v, want %d", end, len(got), got, tells)
		}
	}
	return first
}

// kcCheckTold checks the counter, the log line and the Event of the refusal want names, or that
// there is none below the limit.
func kcCheckTold(t *testing.T, g *rig, logs *testlog.Buffer, issue string, made *sandbox, want kcWant) {
	t.Helper()
	kept, keeps := g.r.KeptVolumes()
	if !keeps {
		t.Fatal("KeptVolumes answers that no issue pod keeps a volume")
	}
	if want.kept {
		if kept.Refusals != 0 {
			t.Errorf("KeptVolumes = %+v, want no refusal below the limit", kept)
		}
		if events := kcEvents(t, g); len(events) != 0 {
			t.Errorf("below the limit the daemon wrote the Events %+v", events)
		}
		return
	}
	if kept.Refusals != 1 {
		t.Errorf("KeptVolumes = %+v, want 1 refusal", kept)
	}
	if lines := kcTells(t, logs); len(lines) == 1 {
		line := lines[0]
		if line.level() != "WARN" || line.str("issue") != issue || line.str("sandbox") != made.Name ||
			line.num("kept") != float64(want.limit) || line.num("limit") != float64(want.limit) {
			t.Errorf("the refusal's log line = %v, want a warning naming issue %s, Sandbox %s, kept %d and limit %d", line, issue, made.Name, want.limit, want.limit)
		}
	}
	event := kcAwaitEvents(t, g, 1)[0]
	message := fmt.Sprintf("project LEGION: issue %s gets a pod-owned disk, which ends with its pod: %d issue Sandboxes own a kept volume, at the limit of %d", issue, want.limit, want.limit)
	if event.Type != corev1.EventTypeWarning || event.InvolvedObject.Kind != "Sandbox" || event.InvolvedObject.UID != made.UID || event.Message != message {
		t.Errorf("the refusal's Event = %+v on %+v, want a Warning on Sandbox %s (%s) saying %q", event, event.InvolvedObject, made.Name, made.UID, message)
	}
}

// The reviewer's first case: an issue whose Sandbox was made while keep_volume was false, in a
// project that then turns keep_volume on together with keep_volume_limit. Its next pod gets a new
// Sandbox, and that replacement counts the project's other kept volume first.
func TestAnIssueMadeWhileKeepVolumeWasOffIsReplacedAndCountedAtItsNextPod(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]kcWant{
		"one other kept volume, limit 2": {limit: 2, kept: true},
		"one other kept volume, limit 1": {limit: 1, kept: false, record: "1/1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs testlog.Buffer
			g := newRig(t, nil, withOptions(sandboxBlock(SandboxMicroVM)))
			spec := workerSpec(t)
			loc := g.spawn(spec)
			was := g.sandbox(loc.Sandbox.Name)
			if ownsKeptVolume(was) || was.Annotations[kcRefused] != "" {
				t.Fatalf("the Sandbox made with keep_volume false owns a kept volume %t or records the refusal %q, so this case proves nothing", ownsKeptVolume(was), was.Annotations[kcRefused])
			}
			secondRuntime(t, g, kcProject(new(want.limit), &logs))()
			if other := g.sandbox(g.spawn(childSpec(t)).Sandbox.Name); !ownsKeptVolume(other) {
				t.Fatalf("another issue's new Sandbox, the first under the limit of %d, owns no kept volume, so the count holds nothing", want.limit)
			}
			made := kcEndTwoPods(t, g, &logs, spec, loc, was, want)
			kcCheckTold(t, g, &logs, spec.Issue, made, want)
		})
	}
}

// The reviewer's second case: an issue that ran virtual, in a project that keeps volumes under a
// limit, leaves the virtual block. Its next pod gets a new Sandbox, counted first.
func TestAVirtualIssueThatTurnsNativeIsReplacedAndCountedAtItsNextPod(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]kcWant{
		"one other kept volume, limit 2": {limit: 2, kept: true},
		"one other kept volume, limit 1": {limit: 1, kept: false, record: "1/1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs testlog.Buffer
			block := func(v *Virtual, logs *testlog.Buffer) func(*Options) {
				return func(o *Options) {
					o.Sandbox = SandboxConfig{CanaryIssues: []string{testTree, childIssue}, MicroVM: keptMicroVM(), Virtual: v}
					o.Sandbox.MicroVM.KeepVolumeLimit = new(want.limit)
					kcLogTo(logs)(o)
				}
			}
			ca := gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})
			g := newRig(t, []k8sruntime.Object{ca}, withOptions(block(testVirtual(), nil)))
			spec := workerSpec(t)
			loc := g.spawn(spec)
			was := g.sandbox(loc.Sandbox.Name)
			virtual, err := g.r.VirtualWorkspaceOf(loc)
			if err != nil || !virtual || ownsKeptVolume(was) || was.Annotations[kcRefused] != "" {
				t.Fatalf("the issue's first pod is virtual %t (%v), and its Sandbox owns a kept volume %t and records the refusal %q; want a virtual pod with neither, or this case proves nothing",
					virtual, err, ownsKeptVolume(was), was.Annotations[kcRefused])
			}
			if other := g.sandbox(g.spawn(childSpec(t)).Sandbox.Name); !ownsKeptVolume(other) {
				t.Fatalf("another issue's new Sandbox, the first under the limit of %d, owns no kept volume, so the count holds nothing", want.limit)
			}
			secondRuntime(t, g, block(nil, &logs))()
			made := kcEndTwoPods(t, g, &logs, spec, loc, was, want)
			kcCheckTold(t, g, &logs, spec.Issue, made, want)
		})
	}
}

// IssuePodDrift and PodDrift read the stored Sandbox's shape (storedShapeKey). A pod whose
// Sandbox records no refusal drifts when keep_volume turns on, under a limit as without one.
func TestKeepVolumeTurnedOnUnderALimitDriftsAPodWhoseSandboxRecordsNoRefusal(t *testing.T) {
	t.Parallel()
	kept := strings.Replace(testMicroVMSandboxShape, `"storage_class":"example-microvm-rwo"`, `"storage_class":"example-microvm-rwo","keep_volume":true`, 1)
	want := []string{"sandbox " + testMicroVMSandboxShape + ", now " + kept}
	for name, limit := range map[string]*int{"no limit": nil, "a limit of 10": new(10), "a limit of 0": new(0)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(sandboxBlock(SandboxGVisor, testTree)))
			loc := g.spawn(workerSpec(t))
			r2 := secondRuntime(t, g, func(o *Options) {
				sandboxBlock(SandboxGVisor, testTree)(o)
				o.Sandbox.MicroVM.KeepVolume = true
				o.Sandbox.MicroVM.KeepVolumeLimit = limit
			})()
			if got := driftOf(t, g, r2, loc); !slices.Equal(got, want) {
				t.Errorf("PodDrift of the pod built with keep_volume off = %q, want %q, as with no limit", got, want)
			}
		})
	}
}

// The boot census reads a Sandbox's disk through IssueDisks.templates: under a limit, the record
// says that a Sandbox keeps its pod-owned disk, and a Sandbox without it is replaced as on main.
func TestTheBootCensusReadsTheRefusalRecordNotTheMissingClaim(t *testing.T) {
	t.Parallel()
	under := func(limit *int) IssueDisks {
		o := testOptions()
		kcProject(limit, nil)(&o)
		return o.IssueDisks()
	}
	plain := func() *unstructured.Unstructured {
		return sandboxObject(t, "legion-legion-legion-208", "uid-sandbox-census", modeRunning, claimLabels(claim.RoleTester))
	}
	refused := func() *unstructured.Unstructured {
		u := plain()
		u.SetAnnotations(map[string]string{kcRefused: "3/3"})
		return u
	}
	const keeps = "the launch now keeps a volume"
	for name, tc := range map[string]struct {
		object *unstructured.Unstructured
		disks  IssueDisks
		want   string
	}{
		"no claim and no record, no limit":       {plain(), under(nil), keeps},
		"no claim and no record, a limit of 10":  {plain(), under(new(10)), keeps},
		"no claim and no record, a limit of 0":   {plain(), under(new(0)), keeps},
		"no claim and a record, a limit of 3":    {refused(), under(new(3)), ""},
		"no claim and a record, no limit now":    {refused(), under(nil), keeps},
		"a kept claim and no record, limit of 0": {withKeptTemplate(t, plain(), true), under(new(0)), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reason, replacement := treeVolumeLayout(*tc.object, issuePod{}, testProject, tc.disks)
			if reason != "" || string(replacement) != tc.want {
				t.Errorf("census of the Sandbox = refusal %q and replacement %q, want no refusal and replacement %q", reason, replacement, tc.want)
			}
		})
	}
}

// The told log line and Event carry the count and the limit of the record the create wrote, here
// two kept volumes over a lowered limit of 1.
func TestATellingCarriesTheCountAndTheLimitOfItsRecord(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	g := newRig(t, nil, withOptions(kcProject(nil, nil)))
	g.spawn(rootSpec(t))
	g.spawn(childSpec(t))
	secondRuntime(t, g, kcProject(new(1), &logs))()
	made := g.sandbox(g.spawn(thirdSpec(t)).Sandbox.Name)
	if ownsKeptVolume(made) {
		t.Fatal("a new Sandbox with 2 kept volumes over a limit of 1 owns a kept volume, so this case proves nothing")
	}
	lines := kcTells(t, &logs)
	if len(lines) != 1 || lines[0].num("kept") != 2 || lines[0].num("limit") != 1 || lines[0].str("issue") != thirdIssue {
		t.Fatalf("the limit told %v, want one line naming %s with kept 2 and limit 1", lines, thirdIssue)
	}
	want := "project LEGION: issue LEGION-210 gets a pod-owned disk, which ends with its pod: 2 issue Sandboxes own a kept volume, at the limit of 1"
	if event := kcAwaitEvents(t, g, 1)[0]; event.Message != want {
		t.Errorf("the refusal's Event says %q, want %q", event.Message, want)
	}
}

// A launch that gives up while its create can still land counts that name for one minute, and no
// longer.
func TestALostCreatesKeptPlaceLastsOneMinute(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(kcProject(new(1), nil)))
	var shift atomic.Int64
	wall := g.r.clock
	g.r.clock = clocktest.WithNow(wall, func() time.Time { return wall.Now().Add(time.Duration(shift.Load())) })
	spec := rootSpec(t)
	name := SandboxName(spec.Claim)
	launching, give := context.WithCancel(g.ctx)
	defer give()
	kcLoseCreate(g, name, false, give)
	g.launcher(spec.Claim)
	if _, err := g.r.Spawn(launching, spec); err == nil {
		t.Fatal("the launch whose create answer was lost answered no error, so this case proves nothing")
	}
	if g.sandbox(name) != nil {
		t.Fatal("the lost create landed, so this case proves nothing")
	}
	shift.Store(int64(59 * time.Second))
	early := g.sandbox(g.spawn(childSpec(t)).Sandbox.Name)
	if ownsKeptVolume(early) || early.Annotations[kcRefused] != "1/1" {
		t.Fatalf("59 s after a lost create, a new Sandbox at one below the limit of 1 owns a kept volume %t and records %q, want the lost create's place counted and 1/1",
			ownsKeptVolume(early), early.Annotations[kcRefused])
	}
	shift.Store(int64(61 * time.Second))
	late := g.sandbox(g.spawn(thirdSpec(t)).Sandbox.Name)
	if !ownsKeptVolume(late) || late.Annotations[kcRefused] != "" {
		t.Errorf("61 s after a lost create that never landed, a new Sandbox below the limit of 1 owns a kept volume %t and records %q, want a kept volume: the place lasts one minute",
			ownsKeptVolume(late), late.Annotations[kcRefused])
	}
}

// A lost create that landed is counted once: as the Sandbox it made, not again as a place.
func TestALostCreateThatLandedCountsOnce(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(kcProject(new(2), nil)))
	spec := rootSpec(t)
	name := SandboxName(spec.Claim)
	launching, give := context.WithCancel(g.ctx)
	defer give()
	kcLoseCreate(g, name, true, give)
	g.launcher(spec.Claim)
	if _, err := g.r.Spawn(launching, spec); err == nil {
		t.Fatal("the launch whose create answer was lost answered no error, so this case proves nothing")
	}
	if s := g.sandbox(name); s == nil || !ownsKeptVolume(s) {
		t.Fatalf("the create whose answer was lost left %v, want a Sandbox that owns a kept volume, or this case proves nothing", s)
	}
	child := g.sandbox(g.spawn(childSpec(t)).Sandbox.Name)
	if !ownsKeptVolume(child) || child.Annotations[kcRefused] != "" {
		t.Errorf("with one kept volume, whose create answer was lost but which landed, a new Sandbox under the limit of 2 owns a kept volume %t and records %q, want a kept volume: the landed create counted twice",
			ownsKeptVolume(child), child.Annotations[kcRefused])
	}
}

// A launch's own lost create does not count against its next try of the same name.
func TestALaunchsOwnLostCreateDoesNotCountAgainstItsNextTry(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(kcProject(new(1), nil)))
	spec := rootSpec(t)
	name := SandboxName(spec.Claim)
	launching, give := context.WithCancel(g.ctx)
	defer give()
	kcLoseCreate(g, name, false, give)
	g.launcher(spec.Claim)
	if _, err := g.r.Spawn(launching, spec); err == nil {
		t.Fatal("the launch whose create answer was lost answered no error, so this case proves nothing")
	}
	if g.sandbox(name) != nil {
		t.Fatal("the lost create landed, so this case proves nothing")
	}
	retried := g.sandbox(g.spawn(spec).Sandbox.Name)
	if !ownsKeptVolume(retried) || retried.Annotations[kcRefused] != "" {
		t.Errorf("the next try of a launch whose own create answer was lost, with no kept volume under the limit of 1, owns a kept volume %t and records %q, want a kept volume: it counted its own lost create",
			ownsKeptVolume(retried), retried.Annotations[kcRefused])
	}
}

// A create answered with an error after which the API server may still carry it out (a 504
// Timeout, a 500 InternalError) can land as a lost answer can. A launch that gives up then counts
// the name too.
func TestACreateAnsweredWithAnErrorThatMayStillLandHoldsAKeptPlaceWhenItsLaunchGivesUp(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]error{
		"504 Timeout":       apierrors.NewTimeoutError("request did not complete within the allotted timeout", 0),
		"500 InternalError": apierrors.NewInternalError(errors.New("etcdserver: request timed out")),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(kcProject(new(1), nil)))
			spec := rootSpec(t)
			made := SandboxName(spec.Claim)
			launching, give := context.WithCancel(g.ctx)
			defer give()
			var saved k8stesting.Action
			var once atomic.Bool
			g.dyn.PrependReactor("create", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				object, err := metaOf(a.(k8stesting.CreateAction).GetObject())
				if err != nil || object.GetName() != made || !once.CompareAndSwap(false, true) {
					return false, nil, nil
				}
				saved = a.DeepCopy()
				give()
				return true, nil, answer
			})
			g.launcher(spec.Claim)
			if _, err := g.r.Spawn(launching, spec); err == nil {
				t.Fatal("the launch whose create was answered with an error answered no error, so this case proves nothing")
			}
			if g.sandbox(made) != nil || saved == nil {
				t.Fatalf("the create already landed (%t) or never reached the API (%t), so this case proves nothing", g.sandbox(made) != nil, saved == nil)
			}
			child := g.sandbox(g.spawn(childSpec(t)).Sandbox.Name)
			g.record(saved)
			if _, _, err := k8stesting.ObjectReaction(g.dyn.Tracker())(saved); err != nil {
				t.Fatal(err)
			}
			if ownsKeptVolume(child) {
				t.Errorf("a create answered %s, which the API server may still carry out, held no kept place when its launch gave up: the next launch at one below the limit of 1 made a kept volume, and once the create lands the project has 2", name)
			}
		})
	}
}

// The turn holds from the count until the create is answered or the Sandbox is read back: a
// launch whose create answer was lost still holds it while it tries the create again, so a
// launch that waits for the turn makes no Sandbox in between.
func TestALaunchHoldsTheTurnWhileItsCreateAnswerIsLost(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	g := newRig(t, nil, withOptions(kcProject(new(1), &logs)))
	first, second := rootSpec(t), childSpec(t)
	name := SandboxName(first.Claim)
	kcLoseCreate(g, name, false, func() {})
	create, retry := g.holdMarkWrite(name, 1), g.holdMarkWrite(name, 2)
	g.launcher(first.Claim)
	g.launcher(second.Claim)
	var firstErr, secondErr error
	var launches sync.WaitGroup
	launches.Go(func() { _, firstErr = g.r.Spawn(g.ctx, first) })
	create.awaitReached(t)
	done := make(chan struct{})
	launches.Go(func() {
		defer close(done)
		_, secondErr = g.r.Spawn(g.ctx, second)
	})
	waited := testwait.Until(t, "the second launch to wait for the project's turn or to end", func() (bool, bool) {
		select {
		case <-done:
			return false, true
		default:
		}
		return true, slices.ContainsFunc(allLines(t, &logs), func(l logLine) bool {
			return strings.Contains(l.msg(), "waiting for the project's turn") && l.str("issue") == second.Issue
		})
	})
	create.letGo()
	retry.awaitReached(t)
	madeBetween := g.sandbox(SandboxName(second.Claim)) != nil
	retry.letGo()
	launches.Wait()
	if firstErr != nil || secondErr != nil {
		t.Fatalf("the launch whose create answer was lost answered %v and the second launch %v", firstErr, secondErr)
	}
	kept := 0
	for _, spec := range []runtime.SpawnSpec{first, second} {
		if ownsKeptVolume(g.sandbox(SandboxName(spec.Claim))) {
			kept++
		}
	}
	if !waited {
		t.Error("a second launch made its Sandbox while the first launch held the turn for its create: the turn was not held from the count")
	}
	if madeBetween {
		t.Error("a second launch made its Sandbox after the first launch's create answer was lost and before its create was tried again: the turn was given back before the create was answered or read back")
	}
	if kept != 1 {
		t.Errorf("%d of two launches at one below the limit of 1 own a kept volume, want 1", kept)
	}
}

// A codex_issues launch at the limit is told once per wait: two tries of one wait tell once, and
// a wait that begins after an earlier wait found room is told again.
func TestAScopedIssueThatWaitsAgainAfterItsWaitEndedIsToldAgain(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	g := newRig(t, nil, withOptions(kcProject(new(1), &logs)))
	sandboxes := g.dyn.Resource(sandboxGVR).Namespace(testNamespace)
	remove := func(name string) {
		t.Helper()
		if err := sandboxes.Delete(g.ctx, name, metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	holder := g.spawn(childSpec(t))
	scoped := rootSpec(t)
	scoped.KeepIssueVolume = true
	g.launcher(scoped.Claim)
	waits := func(try string) {
		t.Helper()
		if _, err := g.r.Spawn(g.ctx, scoped); !errors.Is(err, supervise.ErrLaunchWaits) {
			t.Fatalf("%s: the scoped launch at the limit of 1 answered %v, want a launch wait", try, err)
		}
	}
	waits("the first wait's first try")
	waits("the first wait's second try")
	if got := len(kcTells(t, &logs)); got != 1 {
		t.Fatalf("one wait of two tries told %d times, want once", got)
	}
	remove(holder.Sandbox.Name)
	if _, err := g.r.Spawn(g.ctx, scoped); err != nil {
		t.Fatalf("the scoped launch once the other kept Sandbox is gone: %v", err)
	}
	remove(SandboxName(scoped.Claim))
	g.spawn(thirdSpec(t))
	waits("the second wait")
	if got := len(kcTells(t, &logs)); got != 2 {
		t.Errorf("two waits told %d times, want twice: once per wait", got)
	}
	if kept, _ := g.r.KeptVolumes(); kept.Refusals != 2 {
		t.Errorf("KeptVolumes = %+v, want 2 refusals", kept)
	}
}

// When the API refuses the told mark, this daemon still tells the refusal once: later launches
// into the Sandbox do not tell it again.
func TestARefusalWhoseToldMarkIsRefusedIsToldOnceByThisDaemon(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	g := newRig(t, nil, withOptions(kcProject(new(0), &logs)))
	var refused atomic.Int64
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		patch := a.(k8stesting.PatchAction)
		if !strings.Contains(string(patch.GetPatch()), kcTold) {
			return false, nil, nil
		}
		refused.Add(1)
		return true, nil, apierrors.NewForbidden(sandboxGVR.GroupResource(), patch.GetName(), errors.New("the test refuses the told mark"))
	})
	root := g.spawn(rootSpec(t))
	g.spawn(workerSpec(t))
	g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	g.eventually("a patch of the told mark to reach the API", func() bool { return refused.Load() > 0 })
	if s := g.sandbox(root.Sandbox.Name); s.Annotations[kcRefused] != "0/0" || s.Annotations[kcTold] != "" {
		t.Fatalf("the limited Sandbox records the refusal %q and the told mark %q, want 0/0 and no mark", s.Annotations[kcRefused], s.Annotations[kcTold])
	}
	if lines := kcTells(t, &logs); len(lines) != 1 {
		t.Errorf("three launches into a limited Sandbox whose told mark the API refused told %d times %v, want once", len(lines), lines)
	}
	if kept, _ := g.r.KeptVolumes(); kept.Refusals != 1 {
		t.Errorf("KeptVolumes = %+v, want 1 refusal", kept)
	}
}

// relaunch reads a live pod's shape with the refusal record. A second role's launch into a live
// pod whose Sandbox was made while keep_volume was off keeps that pod, under a limit as without
// one: its update round, not the launch, replaces it.
func TestASecondRoleKeepsALivePodMadeWhileKeepVolumeWasOffUnderALimit(t *testing.T) {
	t.Parallel()
	for name, limit := range map[string]*int{"no limit": nil, "a limit of 10": new(10), "a limit of 0": new(0)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(sandboxBlock(SandboxMicroVM)))
			root := g.spawn(rootSpec(t))
			was := g.sandbox(root.Sandbox.Name)
			if ownsKeptVolume(was) {
				t.Fatal("the Sandbox made with keep_volume false owns a kept volume, so this case proves nothing")
			}
			secondRuntime(t, g, kcProject(limit, nil))()
			reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
			if reviewer.Sandbox.PodUID != root.Sandbox.PodUID {
				t.Errorf("a second role's launch replaced the live pod %s, made while keep_volume was off, with %s; want the pod kept until its update round, as with no limit",
					root.Sandbox.PodUID, reviewer.Sandbox.PodUID)
			}
			if now := g.sandbox(root.Sandbox.Name); now == nil || now.UID != was.UID {
				t.Errorf("a second role's launch replaced the live pod's Sandbox %s", was.UID)
			}
		})
	}
}
