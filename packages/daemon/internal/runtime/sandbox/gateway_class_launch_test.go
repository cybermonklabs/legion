package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// launchUID is the uid of the Sandbox a launch test seeds.
const launchUID = "uid-sandbox-launch"

// Each order of a launch and a change of the record, read from the pod the rig's controller
// stand-in creates, which takes the template's labels at its creation, and from the Sandbox's
// template, with the lines of the mark's writes: wherever the record's class changes around a
// launch that builds its pod, the pod is created with the class of the launch's last read of the
// record, or a newer one that the change's own row wrote, and the launch reads the record no more
// after its last pass. A read of the record that fails fails the try before the write that starts
// the pod, and leaves no pod.
func TestALaunchAndAPriorityChangeEndAtTheRecordsMark(t *testing.T) {
	t.Parallel()
	directions := []struct {
		name     string
		from, to runtime.GatewayClass
	}{
		{"a promotion", p1(1), p0(2)},
		{"a demotion", p0(1), p1(2)},
	}
	for _, d := range directions {
		t.Run(d.name+" before the launch's first read", func(t *testing.T) {
			t.Parallel()
			l := newMarkLaunch(t, rootSpec(t), issueSeed(t, classLabel(d.from), "1"))
			l.record(d.to)
			l.run(t)
			l.wantPod(t, d.to.High)
			l.wantTemplate(t, d.to.High, "2")
			l.wantLines(t, markWrittenLine, fmt.Sprintf(markUnneededLine, 2))
		})
		for _, byRow := range []bool{true, false} {
			writer := "step 2 writes it"
			if byRow {
				writer = "the change's row writes it"
			}
			t.Run(d.name+" between step 1's read and step 2's first read, "+writer, func(t *testing.T) {
				t.Parallel()
				l := newMarkLaunch(t, rootSpec(t), issueSeed(t, classLabel(d.from), "1"))
				l.record(d.from)
				l.afterTemplate.arm()
				l.start(t)
				l.afterTemplate.awaitReached(t)
				l.wantTemplate(t, d.from.High, "1")
				l.record(d.to)
				if byRow {
					if got := l.row(t); got.Outcome != runtime.GatewayClassWritten {
						t.Fatalf("the change's row answered %+v, want written", got)
					}
				}
				l.afterTemplate.letGo()
				l.finish(t)
				l.wantPod(t, d.to.High)
				l.wantTemplate(t, d.to.High, "2")
				l.wantLines(t, markWrittenLine, fmt.Sprintf(markUnneededLine, 2))
			})
		}
		t.Run(d.name+" after step 2's last read and before step 3", func(t *testing.T) {
			t.Parallel()
			l := newMarkLaunch(t, rootSpec(t), issueSeed(t, classLabel(d.from), "1"))
			l.record(d.from)
			l.beforeRunning.arm()
			l.start(t)
			l.beforeRunning.awaitReached(t)
			reads := l.store.launchReadCount()
			l.record(d.to)
			if got := l.row(t); got.Outcome != runtime.GatewayClassWritten {
				t.Fatalf("the change's row answered %+v, want written", got)
			}
			l.beforeRunning.letGo()
			l.finish(t)
			l.wantPod(t, d.to.High)
			l.wantTemplate(t, d.to.High, "2")
			l.wantNoReadAfter(t, reads)
			l.wantLines(t, fmt.Sprintf(markUnneededLine, 1), markWrittenLine)
		})
		for _, byRow := range []bool{true, false} {
			writer := "step 2's next pass writes it"
			if byRow {
				writer = "the change's row writes it"
			}
			t.Run(d.name+" between a pass of step 2 and its write, "+writer, func(t *testing.T) {
				t.Parallel()
				// The launch reads to at step 2's first pass and decides to write it; the change
				// back to from's class, at a newer counter, commits before that write.
				newer := d.from
				newer.Seq = 3
				l := newMarkLaunch(t, rootSpec(t), issueSeed(t, classLabel(d.from), "1"))
				l.record(d.from)
				l.afterTemplate.arm()
				held := l.g.holdMarkWrite(l.name, 2)
				l.start(t)
				l.afterTemplate.awaitReached(t)
				l.record(d.to)
				l.afterTemplate.letGo()
				held.awaitReached(t)
				l.record(newer)
				want := []string{markWrittenLine, markWrittenLine, fmt.Sprintf(markUnneededLine, 3)}
				if byRow {
					if got := l.row(t); got.Outcome != runtime.GatewayClassWritten {
						t.Fatalf("the change's row answered %+v, want written", got)
					}
					want = []string{markWrittenLine, markRefusedLine, fmt.Sprintf(markUnneededLine, 3)}
				}
				held.letGo()
				l.finish(t)
				l.wantPod(t, newer.High)
				l.wantTemplate(t, newer.High, "3")
				l.wantLines(t, want...)
			})
		}
		for _, timing := range []string{"before step 3", "after step 3, before the pod is created"} {
			t.Run(d.name+", a row that read the older record let go "+timing, func(t *testing.T) {
				t.Parallel()
				// The row reads the Sandbox at from's class and the older record at to's class,
				// counter 2, and is held before its patch; the superseding change back to from's
				// class, counter 3, commits before the launch reads.
				newer := d.from
				newer.Seq = 3
				l := newMarkLaunch(t, rootSpec(t), issueSeed(t, classLabel(d.from), "1"))
				l.record(d.to)
				held := l.g.holdMarkWrite(l.name, 1)
				stale := goWriteMark(l.g, l.target(launchUID))
				held.awaitReached(t)
				l.record(newer)
				l.beforeRunning.arm()
				l.start(t)
				l.beforeRunning.awaitReached(t)
				if timing != "before step 3" {
					l.g.setHold(true)
					l.beforeRunning.letGo()
					l.g.eventually("the launch's write that starts the pod", func() bool { return l.g.sandbox(l.name).mode() == modeRunning })
				}
				held.letGo()
				if got := stale.wait(t); got.Outcome != runtime.GatewayClassNothingToWrite {
					t.Errorf("the held row answered %+v, want nothing to write: its counter is older than the template's", got)
				}
				if timing == "before step 3" {
					l.beforeRunning.letGo()
				} else {
					l.g.setHold(false)
				}
				l.finish(t)
				l.wantPod(t, newer.High)
				l.wantTemplate(t, newer.High, "3")
			})
		}
		t.Run(d.name+" written by its row before step 1's write", func(t *testing.T) {
			t.Parallel()
			l := newMarkLaunch(t, rootSpec(t), issueSeed(t, classLabel(d.from), "1"))
			l.record(d.to)
			if got := l.row(t); got.Outcome != runtime.GatewayClassWritten {
				t.Fatalf("the newer change's row answered %+v, want written", got)
			}
			l.beforeRunning.arm()
			l.start(t)
			l.beforeRunning.awaitReached(t)
			reads := l.store.launchReadCount()
			if reads != 2 {
				t.Errorf("the launch read the record %d times by step 2's last pass, want 2: step 1 and step 2 each read it", reads)
			}
			l.beforeRunning.letGo()
			l.finish(t)
			l.wantPod(t, d.to.High)
			l.wantTemplate(t, d.to.High, "2")
			l.wantNoReadAfter(t, reads)
			// The row's line, then step 2's: step 1 kept the newer mark and logged none.
			l.wantLines(t, markWrittenLine, fmt.Sprintf(markUnneededLine, 2))
		})
		t.Run(d.name+" after step 3, while the launch waits for its pod", func(t *testing.T) {
			t.Parallel()
			l := newMarkLaunch(t, rootSpec(t), issueSeed(t, classLabel(d.from), "1"))
			l.record(d.from)
			l.g.setHold(true)
			l.start(t)
			l.g.eventually("the launch's write that starts the pod", func() bool { return l.g.sandbox(l.name).mode() == modeRunning })
			l.record(d.to)
			if got := l.row(t); got.Outcome != runtime.GatewayClassWritten {
				t.Fatalf("the change's row answered %+v, want written", got)
			}
			l.g.setHold(false)
			loc := l.finish(t)
			l.wantPod(t, d.to.High)
			if pod := l.g.pod(l.name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
				t.Errorf("the launch answered the pod %s, want the one its Sandbox runs", loc.Sandbox.PodUID)
			}
		})
	}

	t.Run("the Sandbox is Suspended at step 1 on every path that reaches it", func(t *testing.T) {
		t.Parallel()
		name := SandboxName(rootToken)
		for path, tc := range map[string]struct {
			objects []k8sruntime.Object
			// before runs a launch to its pod and makes that pod one the next launch replaces.
			before func(t *testing.T, l *markLaunch)
		}{
			"a Sandbox the launch creates": {},
			"a Suspended Sandbox":          {objects: issueSeed(t, "", "")},
			"a Running Sandbox whose pod ended": {before: func(t *testing.T, l *markLaunch) {
				l.run(t)
				l.g.update(l.g.pod(name), func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed })
				l.g.eventually("the pod store to see the pod ended", func() bool {
					pod := l.g.r.storedPod(name)
					return pod != nil && pod.Status.Phase == corev1.PodFailed
				})
			}},
			"a Running Sandbox whose live pod the launch replaces": {before: func(t *testing.T, l *markLaunch) {
				l.run(t)
				l.g.update(l.g.pod(name), toEarlierLayout)
				l.g.eventually("the pod store to see the earlier layout", func() bool {
					_, moved := movedLayout(l.g.r.storedPod(name))
					return moved
				})
			}},
			"a Sandbox of another disk shape, replaced": {objects: []k8sruntime.Object{
				withSupersededDisk(t, markSandbox(t, name, launchUID, modeSuspended, issueLabelsOf(testTree), "", "")),
			}},
			"a Running Sandbox of the issue's old tree, relabelled": {objects: []k8sruntime.Object{
				markSandbox(t, name, launchUID, modeRunning, map[string]string{labelProject: testProject, labelTree: "LEGION-1", labelIssue: testTree}, "", ""),
			}},
		} {
			t.Run(path, func(t *testing.T) {
				t.Parallel()
				l := newMarkLaunch(t, rootSpec(t), tc.objects)
				l.record(p0(1))
				if tc.before != nil {
					tc.before(t, l)
					l.spec = nextGeneration(l.spec, 2)
				}
				l.afterTemplate.arm()
				l.beforeRunning.arm()
				l.start(t)
				for _, hold := range []*launchHold{l.afterTemplate, l.beforeRunning} {
					hold.awaitReached(t)
					if s := l.g.sandbox(name); s == nil || s.mode() != modeSuspended {
						t.Errorf("the Sandbox at the launch's hold is %+v, want it Suspended", s)
					}
					if pod := l.g.pod(name); pod != nil {
						t.Errorf("the pod %s exists at the launch's hold, before the write that starts it", pod.UID)
					}
					hold.letGo()
				}
				l.finish(t)
				l.wantPod(t, true)
			})
		}
	})

	t.Run("a change while a launch keeps a live pod", func(t *testing.T) {
		t.Parallel()
		l := newMarkLaunch(t, rootSpec(t), nil)
		l.record(p1(1))
		l.run(t)
		pod := l.g.pod(l.name).UID
		l.record(p0(2))
		if got := l.row(t); got.Outcome != runtime.GatewayClassWritten {
			t.Fatalf("the change's row answered %+v, want written", got)
		}
		l.g.clearActions()
		l.g.spawn(workerSpec(t))
		if now := l.g.pod(l.name); now == nil || now.UID != pod {
			t.Errorf("the pod after the kept launch is %v, want the same pod %s", now, pod)
		}
		l.wantTemplate(t, true, "2")
		for _, w := range l.g.writes() {
			if w.resource == "sandboxes" && w.verb == "patch" && (templatePatched(w.patch) || markPatched(w.patch)) {
				t.Errorf("the launch into the kept pod wrote its template or mark: %s", w.patch)
			}
		}
	})

	for name, record := range map[string]runtime.GatewayClass{
		"a first P0 record below the template's counter": p0(1),
		"a P0 record at the template's counter":          p0(2),
	} {
		t.Run("a held removal let go after step 2's last pass, "+name, func(t *testing.T) {
			t.Parallel()
			l := newMarkLaunch(t, rootSpec(t), issueSeed(t, gatewayClassHigh, "2"))
			held := l.g.holdMarkWrite(l.name, 1)
			removal := goWriteMark(l.g, l.target(launchUID))
			held.awaitReached(t)
			l.record(record)
			l.beforeRunning.arm()
			l.start(t)
			l.beforeRunning.awaitReached(t)
			tested := patchTests(patchOps(t, l.g.markWrites(l.name)[0]))["/metadata/resourceVersion"]
			if now := l.g.sandbox(l.name).ResourceVersion; tested == nil || tested == now {
				t.Fatalf("the held removal tests the resourceVersion %v and the Sandbox holds %s, want the launch's template write to have moved it", tested, now)
			}
			held.letGo()
			if got := removal.wait(t); got.Outcome != runtime.GatewayClassNothingToWrite {
				t.Errorf("the held removal answered %+v, want nothing to write after its failed test: its next pass finds the record", got)
			}
			l.beforeRunning.letGo()
			l.finish(t)
			l.wantPod(t, true)
			if refused := linesWith(markLines(t, l.logs), markRefusedLine); len(refused) != 1 || refused[0].num("code") != 422 {
				t.Errorf("the lines of refusal are %v, want the removal's failed test alone", refused)
			}
		})
	}

	t.Run("a first P1 record under a template marked at counter 2", func(t *testing.T) {
		t.Parallel()
		l := newMarkLaunch(t, rootSpec(t), issueSeed(t, gatewayClassHigh, "2"))
		l.record(p1(1))
		l.run(t)
		l.wantPod(t, false)
		l.wantTemplate(t, false, "3")
		if raised := l.store.gatewayClassRaises(); len(raised) != 1 || raised[0].templateSeq != 2 || !raised[0].templateHigh {
			t.Errorf("the Store saw the raises %+v, want one past the template's counter 2 and its label", raised)
		}
		if record, _ := l.store.fakeStore.GatewayClass(context.Background(), testProject, testTree); record.Seq != 3 {
			t.Errorf("the record's counter after the launch is %d, want 3", record.Seq)
		}
	})

	t.Run("a key with no record under a template marked at counter 2", func(t *testing.T) {
		t.Parallel()
		for name, change := range map[string]string{"and no record after it": "", "and a first P0 record before step 2, step 2 writing it": "step 2", "and a first P0 record before step 2, its row writing it": "row"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				l := newMarkLaunch(t, rootSpec(t), issueSeed(t, gatewayClassHigh, "2"))
				l.afterTemplate.arm()
				l.start(t)
				l.afterTemplate.awaitReached(t)
				l.wantTemplate(t, false, "0")
				if record, _ := l.store.fakeStore.GatewayClass(context.Background(), testProject, testTree); record.Recorded {
					t.Errorf("the removal created a record %+v", record)
				}
				if change != "" {
					l.record(p0(1))
				}
				if change == "row" {
					if got := l.row(t); got.Outcome != runtime.GatewayClassWritten {
						t.Fatalf("the record's row answered %+v, want written", got)
					}
				}
				l.afterTemplate.letGo()
				l.finish(t)
				l.wantPod(t, change != "")
				if raised := l.store.gatewayClassRaises(); len(raised) != 0 {
					t.Errorf("the Store saw the raises %+v, want none: no record to raise", raised)
				}
			})
		}
	})

	t.Run("the controller's Suspended Sandbox lost its label at this boot's counter", func(t *testing.T) {
		t.Parallel()
		l := newMarkLaunch(t, controllerSpec(t), controllerSeed(t, "", fmt.Sprint(testGatewayClassBoot)))
		l.run(t)
		l.wantPod(t, true)
		l.wantTemplate(t, true, fmt.Sprint(testGatewayClassBoot))
		if written := linesWith(markLines(t, l.logs), markWrittenLine); len(written) != 1 || written[0].str("cause") != "controller" || written[0].str("controller") != "true" {
			t.Errorf("the launch's lines of a write are %v, want one, the controller's at its boot's id", written)
		}
	})

	// In the second form, a write that moves the Sandbox and changes no spec, as a controller's
	// status report does, lands between step 3's read and its write-back of the mark, so the
	// write-back fails its test; the launch tells the daemon of its target once, whose row is a fresh
	// write, reads the Sandbox again and writes the mark back once more (setLaunchRunning,
	// launchWriteBackTries), and the pod starts with it. In the third form the write that lands
	// there is another writer's newer mark (high at counter 5), which the launch sets Running on.
	for name, moved := range map[string]string{
		"a removal lands after a template write that changed nothing":                                               "",
		"a removal lands after a template write that changed nothing, and the Sandbox moves before the write-back":  "status",
		"a removal lands after a template write that changed nothing, and a newer mark lands before the write-back": "newer",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newMarkLaunch(t, rootSpec(t), nil)
			l.record(p0(1))
			l.run(t)
			// The Sandbox is suspended outside any launch, keeping the template the launch wrote.
			object, err := l.g.dyn.Tracker().Get(sandboxGVR, testNamespace, l.name)
			if err != nil {
				t.Fatal(err)
			}
			suspended := object.(*unstructured.Unstructured).DeepCopy()
			if err := unstructured.SetNestedField(suspended.Object, modeSuspended, "spec", "operatingMode"); err != nil {
				t.Fatal(err)
			}
			suspended.SetResourceVersion(nextRigVersion())
			if err := l.g.dyn.Tracker().Update(sandboxGVR, suspended, testNamespace); err != nil {
				t.Fatal(err)
			}
			l.g.eventually("the pod of the suspended Sandbox to go", func() bool { return l.g.pod(l.name) == nil })
			// The controller stand-in reports the Sandbox Suspended once for each generation, at a new
			// resourceVersion (reportSuspended), and a report landing between the launch's read and its
			// fenced write-back of the mark would refuse that write-back, ending the try before any pod
			// starts: the launch starts only once the report of this generation is in, and is let go
			// to set Running only once the report of the removal's generation is.
			l.awaitSuspendedReport(t)
			uid := string(l.g.sandbox(l.name).UID)
			// The boot's cleanup row reads no record of the key; the launch reads the P0 record.
			l.store.blindRows()
			template := len(l.g.markWrites(l.name)) + 1
			heldTemplate, heldRemoval := l.g.holdMarkWrite(l.name, template), l.g.holdMarkWrite(l.name, template+1)
			l.beforeRunning.arm()
			l.spec = nextGeneration(l.spec, 2)
			l.start(t)
			heldTemplate.awaitReached(t)
			removal := goWriteMark(l.g, l.target(uid))
			heldRemoval.awaitReached(t)
			heldTemplate.letGo()
			l.beforeRunning.awaitReached(t)
			reads := l.store.launchReadCount()
			tested := patchTests(patchOps(t, l.g.markWrites(l.name)[template]))["/metadata/resourceVersion"]
			if now := l.g.sandbox(l.name).ResourceVersion; tested != now {
				t.Fatalf("the held removal tests the resourceVersion %v and the Sandbox holds %s, want the launch's template write to have changed nothing", tested, now)
			}
			heldRemoval.letGo()
			if got := removal.wait(t); got.Outcome != runtime.GatewayClassWritten {
				t.Fatalf("the removal answered %+v, want written", got)
			}
			if m := markOf(l.g.sandbox(l.name)); m.labelled || m.counted {
				t.Fatalf("the template after the removal carries %+v, want neither the label nor the counter", m)
			}
			l.awaitSuspendedReport(t)
			var heldBack *markHold
			if moved != "" {
				heldBack = l.g.holdMarkWrite(l.name, template+3)
			}
			l.beforeRunning.letGo()
			switch moved {
			case "status":
				heldBack.awaitReached(t)
				object, err := l.g.dyn.Tracker().Get(sandboxGVR, testNamespace, l.name)
				if err != nil {
					t.Fatal(err)
				}
				status := object.(*unstructured.Unstructured).DeepCopy()
				annotations := status.GetAnnotations()
				if annotations == nil {
					annotations = map[string]string{}
				}
				annotations["test.legion.dev/status-report"] = "1"
				status.SetAnnotations(annotations)
				status.SetResourceVersion(nextRigVersion())
				if err := l.g.dyn.Tracker().Update(sandboxGVR, status, testNamespace); err != nil {
					t.Fatal(err)
				}
				heldBack.letGo()
			case "newer":
				heldBack.awaitReached(t)
				l.g.setTemplateMark(t, l.name, gatewayClassHigh, "5")
				heldBack.letGo()
			}
			l.finish(t)
			l.wantPod(t, true)
			counter := map[string]string{"": "1", "status": "1", "newer": "5"}[moved]
			l.wantTemplate(t, true, counter)
			l.wantNoReadAfter(t, reads)
			lines := markLines(t, l.logs)
			last := lines[len(lines)-1]
			switch {
			case moved == "newer" && last.msg() != markRefusedLine:
				t.Errorf("the last line is %v, want the refusal of the write-back the newer mark fenced, after which the launch writes nothing", last)
			case moved != "newer" && (last.msg() != markWrittenLine || last.str("value") != gatewayClassHigh || last.str("counter") != "1"):
				t.Errorf("the last line is %v, want the launch's write-back of its last pass's mark", last)
			}
			refused := 0
			for _, line := range lines {
				if line.msg() == markRefusedLine {
					refused++
				}
			}
			if want := map[bool]int{false: 0, true: 1}[moved != ""]; refused != want {
				t.Errorf("the launch logged %d refused writes of the mark, want %d: %v", refused, want, lines)
			}
			calls := l.refused.all()
			if want := l.target(uid); moved != "" && (len(calls) != 1 || calls[0] != want) {
				t.Errorf("the refused-mark callback was called with %+v, want once with %+v: the fresh write the refusal line promises", calls, want)
			} else if moved == "" && len(calls) != 0 {
				t.Errorf("the refused-mark callback was called with %+v, want no call", calls)
			}
		})
	}

	for name, nth := range map[string]int{"its first read of the record fails": 1, "its second read of the record fails": 2} {
		t.Run("a launch whose "+name, func(t *testing.T) {
			t.Parallel()
			l := newMarkLaunch(t, rootSpec(t), issueSeed(t, "", "1"))
			l.record(p0(1))
			unreachable := errors.New("the record is unreachable")
			l.store.failLaunchRead(nth, unreachable)
			l.start(t)
			if err := l.wait(t); !errors.Is(err, unreachable) {
				t.Fatalf("the launch = %v, want it to fail with the read's error", err)
			}
			l.wantNoPodStarted(t)
			if calls := l.refused.all(); len(calls) != 0 {
				t.Errorf("the launch called its refused-mark callback with %+v, want no call: nothing was refused", calls)
			}
		})
	}
}

// A launch whose write of the mark Kubernetes refuses ends its try before any pod starts, reads
// the record no more, logs Kubernetes' answer, and calls its refused-mark callback with its target
// and the uid of the Sandbox it wrote, once for each refusal whose line says a fresh write follows:
// the refusal of step 1's template, of step 2's patch, of step 3's write-back after a removal took
// the last pass's mark off, and that write-back failing its test because another write landed
// first, each of its launchWriteBackTries write-backs, or once and then refused outright; and the
// same two first rows for the controller's launch, whose target is the controller.
func TestALaunchWhoseMarkWriteIsRefusedLeavesTheMarkDue(t *testing.T) {
	t.Parallel()
	// The refusal is read here once: the answers below are given on the launch's goroutine, where a
	// test cannot be failed with Fatal.
	forbiddenAnswer := capturedAnswer(t, "forbidden").statusError(t)
	forbidden := func(*testing.T, *rig, k8stesting.Action) (bool, error) {
		return true, forbiddenAnswer
	}
	for name, tc := range map[string]struct {
		controller bool
		// pick chooses the patch answer answers, the first answers of its kind (one where it is
		// 0); at is the hold before it, where move runs.
		pick    func(body string) bool
		answer  func(t *testing.T, g *rig, a k8stesting.Action) (bool, error)
		answers int
		at      string
		move    func(t *testing.T, l *markLaunch)
		reads   int
		code    float64
	}{
		"an issue's step 1": {pick: templatePatched, answer: forbidden, reads: 1, code: 403},
		"an issue's step 2": {pick: markPatched, answer: forbidden, at: "after the template", reads: 2, code: 403, move: func(t *testing.T, l *markLaunch) {
			l.record(p1(2))
		}},
		"an issue's write-back before Running": {pick: markPatched, answer: forbidden, at: "before Running", reads: 2, code: 403, move: func(t *testing.T, l *markLaunch) {
			l.g.setTemplateMark(t, l.name, "", "")
		}},
		"an issue's write-back, another write landing first": {pick: markPatched, answers: launchWriteBackTries, at: "before Running", reads: 2, code: 422,
			answer: func(t *testing.T, g *rig, _ k8stesting.Action) (bool, error) {
				// Another removal lands first, so each write-back fails its test and the
				// Sandbox reads moved after it: the launch writes the mark back again, until
				// its last write-back fails too.
				if err := g.writeTemplateMark(SandboxName(rootToken), "", ""); err != nil {
					t.Errorf("set the template's mark: %v", err)
				}
				return false, nil
			},
			move: func(t *testing.T, l *markLaunch) { l.g.setTemplateMark(t, l.name, "", "") }},
		"an issue's write-back, another write landing first, then refused": {pick: markPatched, answers: 2, at: "before Running", reads: 2, code: 422,
			answer: func() func(t *testing.T, g *rig, _ k8stesting.Action) (bool, error) {
				// The first write-back fails its test, since another removal lands first, and
				// the Sandbox reads moved after it, so the launch tells the daemon and writes the
				// mark back again; Kubernetes refuses that second write-back outright. A row the
				// first word queued may have finished by then, so the second refusal's line, which
				// also says a fresh write follows, tells the daemon again.
				var n atomic.Int32
				return func(t *testing.T, g *rig, a k8stesting.Action) (bool, error) {
					if n.Add(1) > 1 {
						return forbidden(t, g, a)
					}
					if err := g.writeTemplateMark(SandboxName(rootToken), "", ""); err != nil {
						t.Errorf("set the template's mark: %v", err)
					}
					return false, nil
				}
			}(),
			move: func(t *testing.T, l *markLaunch) { l.g.setTemplateMark(t, l.name, "", "") }},
		"the controller's step 1": {controller: true, pick: templatePatched, answer: forbidden, code: 403},
		"the controller's step 2": {controller: true, pick: markPatched, answer: forbidden, at: "after the template", code: 403, move: func(_ *testing.T, l *markLaunch) {
			l.g.r.gatewayClassBoot.Store(testGatewayClassBoot + 1)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spec, objects := rootSpec(t), issueSeed(t, "", "")
			if tc.controller {
				spec, objects = controllerSpec(t), controllerSeed(t, "", "")
			}
			l := newMarkLaunch(t, spec, objects)
			l.record(p0(1))
			l.answerPatches(tc.pick, func(nth int, a k8stesting.Action) (bool, error) {
				if nth > max(tc.answers, 1) {
					return false, nil
				}
				return tc.answer(t, l.g, a)
			})
			hold := map[string]*launchHold{"after the template": l.afterTemplate, "before Running": l.beforeRunning}[tc.at]
			if hold != nil {
				hold.arm()
			}
			l.start(t)
			if hold != nil {
				hold.awaitReached(t)
				tc.move(t, l)
				hold.letGo()
			}
			if err := l.wait(t); err == nil {
				t.Fatal("the launch succeeded, want its try to end at the refusal")
			}
			// Each refused write-back's line promises a fresh write, so each tells the daemon: a row
			// queued for the first may finish before the second is refused, and the drainer merges
			// the words still waiting for one target.
			if calls, want := l.refused.all(), l.target(launchUID); len(calls) != max(tc.answers, 1) || calls[0] != want || calls[len(calls)-1] != want {
				t.Errorf("the refused-mark callback was called with %+v, want %d times with %+v", calls, max(tc.answers, 1), want)
			}
			l.wantNoPodStarted(t)
			if got := l.store.launchReadCount(); got != tc.reads {
				t.Errorf("the launch read the record %d times, want %d: none after the write it was refused", got, tc.reads)
			}
			refused := linesWith(markLines(t, l.logs), markRefusedLine)
			if len(refused) != max(tc.answers, 1) || refused[0].num("code") != tc.code || refused[0].str("answer") == "" {
				t.Errorf("the lines of refusal are %v, want %d with Kubernetes' %v answer", refused, max(tc.answers, 1), tc.code)
			}
		})
	}
}

// sameBuiltTemplate holds the template the daemon writes equal to the form the API server stores
// it in (testdata/patch-answers: the golden root's manifest with the mark, as created, and as a GET
// of it read it back), whatever label and counter of the mark the stored form carries, and unequal
// to it with another image, other volumes or another annotation of the launch's own.
func TestABuiltTemplateEqualsItsStoredFormApartFromTheMark(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "patch-answers", "root-marked-sandbox.json"))
	if err != nil {
		t.Fatal(err)
	}
	built := templateOf(t, raw).Spec.PodTemplate
	stored := func(t *testing.T) podTemplate {
		return templateOf(t, capturedAnswer(t, "stored-template").Body).Spec.PodTemplate
	}
	if !sameBuiltTemplate(built, stored(t)) {
		t.Error("the built template and its stored form differ apart from the mark")
	}
	for name, tc := range map[string]struct {
		edit func(*podTemplate)
		same bool
	}{
		"another label and counter of the mark": {edit: func(p *podTemplate) {
			delete(p.Metadata.Labels, labelGatewayClass)
			p.Metadata.Annotations[gatewayClassSeqAnnotation] = "7"
		}, same: true},
		"no counter of the mark": {edit: func(p *podTemplate) { delete(p.Metadata.Annotations, gatewayClassSeqAnnotation) }, same: true},
		"another image":          {edit: func(p *podTemplate) { p.Spec.Containers[0].Image = "ghcr.io/cybermonklabs/legion-worker:other" }},
		"other volumes": {edit: func(p *podTemplate) {
			p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "other", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
		}},
		"another annotation of the launch's": {edit: func(p *podTemplate) { p.Metadata.Annotations[podShapeAnnotation] = "{}" }},
		"another label of the launch's":      {edit: func(p *podTemplate) { p.Metadata.Labels[labelTree] = "LEGION-1" }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			edited := stored(t)
			tc.edit(&edited)
			if got := sameBuiltTemplate(built, edited); got != tc.same {
				t.Errorf("sameBuiltTemplate with %s = %t, want %t", name, got, tc.same)
			}
		})
	}
}

// A launch sets the Sandbox Running only once a read of it shows the whole template the launch
// built, not a matching mark alone: its template's first write is answered 504 without landing,
// and a row writes the label and counter the launch meant over the Sandbox's old template, which
// has another image and other volumes, before the launch reads again; the launch writes its whole
// template again, and the pod the rig creates has its image, its volumes and the mark.
func TestALaunchSetsRunningOnlyOnTheTemplateItBuilt(t *testing.T) {
	t.Parallel()
	seed := markSandbox(t, SandboxName(rootToken), launchUID, modeSuspended, issueLabelsOf(testTree), "", "")
	if err := unstructured.SetNestedSlice(seed.Object, []any{map[string]any{"name": "other", "image": "example.com/other:1"}}, "spec", "podTemplate", "spec", "containers"); err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedSlice(seed.Object, []any{map[string]any{"name": "other-volume", "emptyDir": map[string]any{}}}, "spec", "podTemplate", "spec", "volumes"); err != nil {
		t.Fatal(err)
	}
	l := newMarkLaunch(t, rootSpec(t), []k8sruntime.Object{seed})
	l.record(p0(1))
	l.answerPatches(templatePatched, func(nth int, _ k8stesting.Action) (bool, error) {
		if nth != 1 {
			return false, nil
		}
		if err := l.g.writeTemplateMark(l.name, gatewayClassHigh, "1"); err != nil {
			t.Errorf("set the template's mark: %v", err)
		}
		return true, apierrors.NewTimeoutError("the request did not complete in time", 0)
	})
	var mu sync.Mutex
	var runningOver []string
	l.answerPatches(func(body string) bool { return modePatchedBody(body, modeRunning) }, func(int, k8stesting.Action) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		runningOver = append(runningOver, l.g.sandbox(l.name).Spec.PodTemplate.Spec.Containers[0].Image)
		return false, nil
	})
	l.run(t)
	var templates int
	for _, body := range l.g.markWrites(l.name) {
		if templatePatched(body) {
			templates++
		}
	}
	if templates != 2 {
		t.Errorf("the launch sent %d whole templates, want 2: the 504's and the one after its read", templates)
	}
	mu.Lock()
	if len(runningOver) == 0 || slices.ContainsFunc(runningOver, func(image string) bool { return image != testImage }) {
		t.Errorf("the Running patches were sent over the images %v, want each over the launch's %s", runningOver, testImage)
	}
	mu.Unlock()
	pod := l.g.pod(l.name)
	if pod == nil {
		t.Fatal("no pod")
	}
	if pod.Spec.Containers[0].Image != testImage || slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == "other-volume" }) {
		t.Errorf("the pod runs %s with the volumes %v, want the launch's image and volumes", pod.Spec.Containers[0].Image, pod.Spec.Volumes)
	}
	l.wantPod(t, true)
	l.wantLines(t, markOverloadedLine, fmt.Sprintf(markUnneededLine, 1))
}

// At both of the create's callers, ensureSandbox and replaceSupersededSandbox, a create whose
// answer was lost ends that attempt with its line, and the launch reads the Sandbox by its name and
// goes on with the uid it finds, its steps logging their own outcomes: a create the server applied
// and answered with a connection error; one answered 504 and then, to the fresh create, the captured
// 409 AlreadyExists. A create refused with the captured 403, and one whose answer was lost where the
// try ends before its read, end the try with the callback called with the target and no uid, and
// no other line of the launch. A lost create whose Sandbox the launch found, where a step before
// the pod template's write then fails, ends the try with the callback called once with the found
// Sandbox's uid: the fresh write the lost create's line promised. No line says whose write the
// template holds.
func TestACreateWhoseAnswerWasLostEndsWithItsLine(t *testing.T) {
	t.Parallel()
	lost := errors.New("read tcp 192.0.2.1:443: connection reset by peer")
	for caller, objects := range map[string]func(t *testing.T) []k8sruntime.Object{
		"ensureSandbox": func(*testing.T) []k8sruntime.Object { return nil },
		"replaceSupersededSandbox": func(t *testing.T) []k8sruntime.Object {
			return []k8sruntime.Object{withSupersededDisk(t, markSandbox(t, SandboxName(rootToken), "uid-sandbox-superseded", modeSuspended, issueLabelsOf(testTree), "", ""))}
		},
	} {
		for name, tc := range map[string]struct {
			answer func(t *testing.T, g *rig, nth int, a k8stesting.Action, cancel context.CancelFunc) (bool, error)
			ends   bool
			// provisionFails fails the launch's first write of its launcher Secrets, a step after
			// the found Sandbox and before the pod template's write.
			provisionFails bool
			// found is set where a read by the Sandbox's name finds the Sandbox of a create whose
			// answer was lost: the try must consume that find whatever becomes of it, so no later
			// try of the same name takes a debt that is not its own (relaunch, takeLostCreate).
			found bool
			lines []string
		}{
			"applied and answered a connection error": {
				answer: func(t *testing.T, g *rig, nth int, a k8stesting.Action, _ context.CancelFunc) (bool, error) {
					if nth != 1 {
						return false, nil
					}
					g.applyCreate(t, a)
					return true, lost
				},
				lines: []string{markLostLine, fmt.Sprintf(markUnneededLine, 1)},
			},
			"answered 504, then 409 to the fresh create": {
				answer: func(t *testing.T, g *rig, nth int, a k8stesting.Action, _ context.CancelFunc) (bool, error) {
					switch nth {
					case 1:
						return true, apierrors.NewTimeoutError("the request did not complete in time", 0)
					case 2:
						g.applyCreate(t, a)
						return true, capturedAnswer(t, "already-exists").statusError(t)
					}
					return false, nil
				},
				lines: []string{markOverloadedLine, markRefusedLine, fmt.Sprintf(markUnneededLine, 1)},
			},
			"applied and answered a connection error, then a step before the template fails": {
				answer: func(t *testing.T, g *rig, nth int, a k8stesting.Action, _ context.CancelFunc) (bool, error) {
					if nth != 1 {
						return false, nil
					}
					g.applyCreate(t, a)
					return true, lost
				},
				ends: true, provisionFails: true, found: true, lines: []string{markLostLine},
			},
			"refused with a 403": {
				answer: func(t *testing.T, _ *rig, _ int, _ k8stesting.Action, _ context.CancelFunc) (bool, error) {
					return true, capturedAnswer(t, "forbidden").statusError(t)
				},
				ends: true, lines: []string{markRefusedLine},
			},
			"applied and answered a connection error as the try ends": {
				answer: func(t *testing.T, g *rig, nth int, a k8stesting.Action, cancel context.CancelFunc) (bool, error) {
					if nth != 1 {
						return false, nil
					}
					g.applyCreate(t, a)
					cancel()
					return true, lost
				},
				ends: true, lines: []string{markLostLine},
			},
			"applied, and the Sandbox its name reads is another project's, so the find's own step fails": {
				answer: func(t *testing.T, g *rig, nth int, a k8stesting.Action, _ context.CancelFunc) (bool, error) {
					if nth != 1 {
						return false, nil
					}
					// The read by the name records the find, and the step that made it fails there,
					// on a Sandbox of another project: this try never reads the uid of the Sandbox
					// its create made, so the word it leaves carries none.
					g.applyCreate(t, a)
					g.relabelProject(t, SandboxName(rootToken), "another-project")
					return true, lost
				},
				ends: true, found: true, lines: []string{markLostLine},
			},
		} {
			t.Run(caller+", "+name, func(t *testing.T) {
				t.Parallel()
				l := newMarkLaunch(t, rootSpec(t), objects(t))
				l.record(p0(1))
				launching, cancel := context.WithCancel(testwait.Context(t))
				t.Cleanup(cancel)
				var created int
				l.g.dyn.PrependReactor("create", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if object, err := metaOf(a.(k8stesting.CreateAction).GetObject()); err != nil || object.GetName() != l.name {
						return false, nil, nil
					}
					created++
					handled, err := tc.answer(t, l.g, created, a, cancel)
					return handled, nil, err
				})
				l.g.launcher(l.spec.Claim)
				if tc.provisionFails {
					var failed atomic.Bool
					provisioning := secretName(l.name)
					l.g.kube.PrependReactor("create", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
						if a.(k8stesting.CreateAction).GetObject().(*corev1.Secret).Name == provisioning && failed.CompareAndSwap(false, true) {
							return true, nil, capturedAnswer(t, "forbidden").statusError(t)
						}
						return false, nil, nil
					})
				}
				err := failedLaunchOn(t, l.g, launching, l.spec)
				lines := markLines(t, l.logs)
				var msgs []string
				for _, line := range lines {
					msgs = append(msgs, line.msg())
				}
				if !slices.Equal(msgs, tc.lines) {
					t.Errorf("the launch logged %q, want %q", msgs, tc.lines)
				}
				for _, line := range allLines(t, l.logs) {
					if strings.Contains(line.msg(), "gateway-class") && !isMarkLine(line.msg()) {
						t.Errorf("the launch logged %q, a line of none of the mark's kinds", line.msg())
					}
				}
				if len(lines) > 0 && (lines[0].str("value") != gatewayClassHigh || lines[0].str("counter") != "1" || lines[0].str("issue") != testTree) {
					t.Errorf("the create's line is %v, want the mark it sent", lines[0])
				}
				if tc.ends {
					if err == nil {
						t.Fatal("the launch succeeded, want its try to end")
					}
					want := runtime.GatewayClassTarget{Issue: testTree}
					if tc.provisionFails {
						found := l.g.sandbox(l.name)
						if found == nil {
							t.Fatal("no Sandbox after the lost create")
						}
						want.SandboxUID = string(found.UID)
					}
					if calls := l.refused.all(); len(calls) != 1 || calls[0] != want {
						t.Errorf("the refused-mark callback was called with %+v, want once with %+v", calls, want)
					}
					// The try consumes the find whatever becomes of it, so no later try of the same
					// name takes a debt that is not its own.
					if tc.found && l.g.r.takeLostCreate(l.name) {
						t.Error("the runtime still holds the find of the lost create's Sandbox after the try ended, so a later try of the same name would take it")
					}
					return
				}
				if err != nil {
					t.Fatalf("the launch = %v, want it to go on with the Sandbox it read by its name", err)
				}
				if calls := l.refused.all(); len(calls) != 0 {
					t.Errorf("the refused-mark callback was called with %+v, want no call", calls)
				}
				l.wantPod(t, true)
			})
		}
	}
}

// The create of a launch's Sandbox carries the mark of its read of the target just before it:
// high at the boot's id for the controller, high at the record's counter for a P0 record, no label
// at the record's counter for a P1 record, and no label at counter 0 for a key with no record. A
// create that carries the label logs one set line, and step 1, which keeps that mark, logs none. A
// change committed between the create's read and step 1 ends at the change's class before the pod
// is created.
func TestTheCreateOfASandboxCarriesTheMarkOfItsRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		controller bool
		record     runtime.GatewayClass
		high       bool
		counter    string
		cause      string
	}{
		"the controller":       {controller: true, high: true, counter: fmt.Sprint(testGatewayClassBoot), cause: "controller"},
		"a P0 record":          {record: p0(4), high: true, counter: "4", cause: "own P0"},
		"a P1 record":          {record: p1(4), counter: "4"},
		"a key with no record": {counter: "0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spec := rootSpec(t)
			if tc.controller {
				spec = controllerSpec(t)
			}
			l := newMarkLaunch(t, spec, nil)
			l.record(tc.record)
			l.run(t)
			var creates []*sandbox
			for _, a := range l.g.requests() {
				if a.verb == "create" && a.resource == "sandboxes" && a.name == l.name {
					creates = append(creates, mustDecode(t, a.object.(*unstructured.Unstructured)))
				}
			}
			if len(creates) != 1 {
				t.Fatalf("the launch created %d Sandboxes, want 1", len(creates))
			}
			if m := markOf(creates[0]); m.high() != tc.high || (!tc.high && m.labelled) || m.seqText != tc.counter {
				t.Errorf("the create carries %+v, want high %t at counter %s", m, tc.high, tc.counter)
			}
			written := linesWith(markLines(t, l.logs), markWrittenLine)
			switch {
			case !tc.high && len(written) != 0:
				t.Errorf("the launch logged the lines of a write %v, want none", written)
			case tc.high && (len(written) != 1 || written[0].str("uid") != string(l.g.sandbox(l.name).UID) ||
				written[0].str("value") != gatewayClassHigh || written[0].str("counter") != tc.counter || written[0].str("cause") != tc.cause):
				t.Errorf("the launch logged the lines of a write %v, want one, the create's, with its uid, value, counter and cause", written)
			}
			l.wantPod(t, tc.high)
		})
	}
	for _, d := range []struct {
		name     string
		from, to runtime.GatewayClass
	}{{"a promotion", p1(1), p0(2)}, {"a demotion", p0(1), p1(2)}} {
		t.Run(d.name+" between the create's read and step 1", func(t *testing.T) {
			t.Parallel()
			l := newMarkLaunch(t, rootSpec(t), nil)
			l.record(d.from)
			held := l.g.holdMarkWrite(l.name, 1)
			l.start(t)
			held.awaitReached(t)
			l.record(d.to)
			held.letGo()
			l.finish(t)
			l.wantPod(t, d.to.High)
			l.wantTemplate(t, d.to.High, "2")
		})
	}
}

// markLaunch is one launch of the mark's launch tests: a rig whose runtime logs JSON lines to logs
// and reads its records through store, the hooks of the live proof set to holds a test arms, and
// the calls of the refused-mark callback.
type markLaunch struct {
	g     *rig
	logs  *testlog.Buffer
	store *markReadStore
	spec  runtime.SpawnSpec
	name  string

	afterTemplate, beforeRunning *launchHold
	refused                      *refusedMarks

	done chan struct{}
	loc  runtime.Locator
	err  error
}

// newMarkLaunch is a launch of spec over a rig holding objects.
func newMarkLaunch(t *testing.T, spec runtime.SpawnSpec, objects []k8sruntime.Object, options ...rigOption) *markLaunch {
	t.Helper()
	l := &markLaunch{
		logs: &testlog.Buffer{}, spec: spec, name: SandboxName(spec.Claim),
		afterTemplate: &launchHold{}, beforeRunning: &launchHold{}, refused: &refusedMarks{},
	}
	inner := newFakeStore()
	l.store = &markReadStore{fakeStore: inner}
	l.g = newRig(t, objects, append([]rigOption{withJSONLog(l.logs), withOptions(func(o *Options) {
		o.Store = l.store
		o.LaunchAfterTemplate = l.afterTemplate.hook
		o.LaunchBeforeRunning = l.beforeRunning.hook
		o.LaunchMarkRefused = l.refused.record
	})}, options...)...)
	l.g.store = inner
	return l
}

// issueSeed is the Suspended Sandbox of rootSpec's issue, of uid launchUID, whose template carries
// the gateway-class label (none where label is "") and counter (none where counter is "").
func issueSeed(t *testing.T, label, counter string) []k8sruntime.Object {
	t.Helper()
	return []k8sruntime.Object{markSandbox(t, SandboxName(rootToken), launchUID, modeSuspended, issueLabelsOf(testTree), label, counter)}
}

// controllerSeed is the project controller's Suspended Sandbox, of uid launchUID, as issueSeed.
func controllerSeed(t *testing.T, label, counter string) []k8sruntime.Object {
	t.Helper()
	return []k8sruntime.Object{markSandbox(t, SandboxName(controllerToken), launchUID, modeSuspended, controllerSandboxLabels(), label, counter)}
}

// classLabel is the gateway-class label a record's class asks for, "" for none.
func classLabel(gc runtime.GatewayClass) string {
	if gc.High {
		return gatewayClassHigh
	}
	return ""
}

// record sets the record of the launch's issue.
func (l *markLaunch) record(gc runtime.GatewayClass) { l.g.store.setGatewayClass(l.spec.Issue, gc) }

// target is the launch's target of the mark, naming uid: its issue, or the controller.
func (l *markLaunch) target(uid string) runtime.GatewayClassTarget {
	if l.spec.Issue == "" {
		return runtime.GatewayClassTarget{Controller: true, SandboxUID: uid}
	}
	return runtime.GatewayClassTarget{Issue: l.spec.Issue, SandboxUID: uid}
}

// row is a write of the launch's target as a gateway_class row makes it, pinned to the uid of the
// Sandbox the tracker holds now.
func (l *markLaunch) row(t *testing.T) runtime.GatewayClassWrite {
	t.Helper()
	return writeMarkOf(t, l.g, l.target(string(l.g.sandbox(l.name).UID)))
}

// start begins the launch on a goroutine of its own.
func (l *markLaunch) start(t *testing.T) {
	t.Helper()
	l.g.launcher(l.spec.Claim)
	l.done = make(chan struct{})
	go func() {
		defer close(l.done)
		l.loc, l.err = l.g.r.Spawn(l.g.ctx, l.spec)
	}()
}

// wait is the launch's error once it returns.
func (l *markLaunch) wait(t *testing.T) error {
	t.Helper()
	testwait.Receive(t, "the launch of "+string(l.spec.Claim)+" to return", l.done)
	return l.err
}

// finish is the launch's locator once it returns, failing t on its error.
func (l *markLaunch) finish(t *testing.T) runtime.Locator {
	t.Helper()
	if err := l.wait(t); err != nil {
		t.Fatalf("the launch of %s = %v", l.spec.Claim, err)
	}
	return l.loc
}

// run is the whole launch.
func (l *markLaunch) run(t *testing.T) runtime.Locator {
	t.Helper()
	l.start(t)
	return l.finish(t)
}

// wantPod fails t unless the launch's pod exists and carries the gateway-class label high where
// high is set, and none otherwise: the labels the controller stand-in gave it at its creation.
func (l *markLaunch) wantPod(t *testing.T, high bool) {
	t.Helper()
	pod := l.g.pod(l.name)
	if pod == nil {
		t.Fatalf("no pod %s", l.name)
	}
	if value, labelled := pod.Labels[labelGatewayClass]; labelled != high || (high && value != gatewayClassHigh) {
		t.Errorf("the pod %s was created with the labels %v, want the gateway class high %t", pod.UID, pod.Labels, high)
	}
}

// wantTemplate fails t unless the launch's Sandbox's template carries the label high where high is
// set and none otherwise, at counter.
func (l *markLaunch) wantTemplate(t *testing.T, high bool, counter string) {
	t.Helper()
	s := l.g.sandbox(l.name)
	if s == nil {
		t.Fatalf("no Sandbox %s", l.name)
	}
	if m := markOf(s); m.high() != high || (!high && m.labelled) || m.seqText != counter {
		t.Errorf("the template of %s carries %+v, want high %t at counter %s", l.name, m, high, counter)
	}
}

// wantLines fails t unless the mark's lines the launch's runtime logged are want, in order.
func (l *markLaunch) wantLines(t *testing.T, want ...string) {
	t.Helper()
	var msgs []string
	for _, line := range markLines(t, l.logs) {
		msgs = append(msgs, line.msg())
	}
	if !slices.Equal(msgs, want) {
		t.Errorf("the mark's lines are %q, want %q", msgs, want)
	}
}

// wantNoReadAfter fails t unless the launch read the record no more after it had read it reads
// times.
func (l *markLaunch) wantNoReadAfter(t *testing.T, reads int) {
	t.Helper()
	if got := l.store.launchReadCount(); got != reads {
		t.Errorf("the launch read the record %d times, want %d: none after its last pass", got, reads)
	}
}

// wantNoPodStarted fails t unless no write set the launch's Sandbox Running, which stays
// Suspended, and no pod of it exists.
func (l *markLaunch) wantNoPodStarted(t *testing.T) {
	t.Helper()
	if s := l.g.sandbox(l.name); s != nil && s.mode() != modeSuspended {
		t.Errorf("the Sandbox is %s, want it Suspended", s.mode())
	}
	if pod := l.g.pod(l.name); pod != nil {
		t.Errorf("the pod %s exists, want none", pod.UID)
	}
}

// launchHold is one of the live proof's hooks of a launch (Options.LaunchAfterTemplate,
// LaunchBeforeRunning): once armed, the next call holds the launch until the test lets it go.
type launchHold struct {
	mu               sync.Mutex
	armed            bool
	reached, release chan struct{}
}

// arm has the next call of the hook hold the launch.
func (h *launchHold) arm() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.armed, h.reached, h.release = true, make(chan struct{}), make(chan struct{})
}

func (h *launchHold) hook(ctx context.Context, _ runtime.GatewayClassTarget) {
	h.mu.Lock()
	armed, reached, release := h.armed, h.reached, h.release
	h.armed = false
	h.mu.Unlock()
	if !armed {
		return
	}
	close(reached)
	select {
	case <-release:
	case <-ctx.Done():
	}
}

// awaitReached waits until the armed hold holds the launch.
func (h *launchHold) awaitReached(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the launch to reach its hold", h.reached)
}

// letGo lets the held launch go on.
func (h *launchHold) letGo() { close(h.release) }

// refusedMarks records each call of the refused-mark callback (Options.LaunchMarkRefused).
type refusedMarks struct {
	mu    sync.Mutex
	calls []runtime.GatewayClassTarget
}

func (r *refusedMarks) record(_ context.Context, target runtime.GatewayClassTarget) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, target)
}

func (r *refusedMarks) all() []runtime.GatewayClassTarget {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// markReadStore is the fake Store of the launch tests: it counts the launch's reads of a record (a
// read on a launch's context, isLaunch), fails its nth where failLaunchRead says, and, once
// blindRows is called, answers every other read, a row's, with no record.
type markReadStore struct {
	*fakeStore
	mu          sync.Mutex
	launchReads int
	failAt      int
	failure     error
	blind       bool
	// seq, where set, records each of the launch's reads as "read".
	seq *markSequence
}

func (s *markReadStore) GatewayClass(ctx context.Context, project, issue string) (runtime.GatewayClass, error) {
	launch := isLaunch(ctx)
	s.mu.Lock()
	if launch {
		s.launchReads++
	}
	n, failAt, failure, blind, seq := s.launchReads, s.failAt, s.failure, s.blind, s.seq
	s.mu.Unlock()
	if launch && seq != nil {
		seq.add("read")
	}
	switch {
	case launch && n == failAt:
		return runtime.GatewayClass{}, failure
	case !launch && blind:
		return runtime.GatewayClass{}, nil
	}
	return s.fakeStore.GatewayClass(ctx, project, issue)
}

// launchReadCount is how many times the launch read a record.
func (s *markReadStore) launchReadCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.launchReads
}

// failLaunchRead has the launch's nth read of a record fail with err.
func (s *markReadStore) failLaunchRead(nth int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failAt, s.failure = nth, err
}

// blindRows has every read of a record that no launch makes answer no record.
func (s *markReadStore) blindRows() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blind = true
}

// answerPatches has answer answer each patch of the launch's own Sandbox, not its repository
// cache's, whose body pick chooses, by its order among them (from 1), or let it through with
// false. pick reads a body that may be a merge patch.
func (l *markLaunch) answerPatches(pick func(body string) bool, answer func(nth int, a k8stesting.Action) (bool, error)) {
	var n int
	l.g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		patch := a.(k8stesting.PatchAction)
		if patch.GetName() != l.name || !pick(string(patch.GetPatch())) {
			return false, nil, nil
		}
		n++
		handled, err := answer(n, a)
		return handled, nil, err
	})
}

// applyCreate applies the create a, as the API server would, from a reactor that answers it: the
// rig's record gives its object a uid and a resourceVersion first, as it does for every create.
func (g *rig) applyCreate(t *testing.T, a k8stesting.Action) {
	g.record(a)
	if _, _, err := k8stesting.ObjectReaction(g.dyn.Tracker())(a); err != nil {
		t.Errorf("apply the create: %v", err)
	}
}

// relabelProject gives the Sandbox name another project's label, as a name a Sandbox of another
// project holds reads: a launch that reads it fails on the step that read it.
func (g *rig) relabelProject(t *testing.T, name, project string) {
	t.Helper()
	object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
	if err != nil {
		t.Fatalf("read the Sandbox %s to relabel its project: %v", name, err)
	}
	relabelled := object.(*unstructured.Unstructured).DeepCopy()
	labels := relabelled.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[labelProject] = project
	relabelled.SetLabels(labels)
	relabelled.SetResourceVersion(nextRigVersion())
	if err := g.dyn.Tracker().Update(sandboxGVR, relabelled, testNamespace); err != nil {
		t.Fatalf("relabel the project of the Sandbox %s: %v", name, err)
	}
}

// jsonPatchOf is body's operations where body is a JSON patch, and false where it is none, such as
// a merge patch.
func jsonPatchOf(body string) ([]jsonPatchOp, bool) {
	var ops []jsonPatchOp
	if isMergePatch(body) || json.Unmarshal([]byte(body), &ops) != nil {
		return nil, false
	}
	return ops, true
}

// templatePatched is whether body writes the whole pod template (writeLaunchTemplate).
func templatePatched(body string) bool {
	ops, ok := jsonPatchOf(body)
	return ok && slices.Contains(patchAdds(ops), "/spec/podTemplate")
}

// markPatched is whether body writes the mark alone: it adds or removes under the template's
// metadata and writes nothing else.
func markPatched(body string) bool {
	ops, ok := jsonPatchOf(body)
	if !ok {
		return false
	}
	touched := false
	for _, op := range ops {
		switch {
		case op.Op == "test":
		case strings.HasPrefix(op.Path, "/spec/podTemplate/metadata/"):
			touched = true
		default:
			return false
		}
	}
	return touched
}

// modePatchedBody is modePatched outside a test's goroutine: whether body sets the operatingMode
// mode, false for a body it cannot read.
func modePatchedBody(body, mode string) bool {
	if isMergePatch(body) {
		var patch struct {
			Spec struct {
				OperatingMode string `json:"operatingMode"`
			} `json:"spec"`
		}
		return json.Unmarshal([]byte(body), &patch) == nil && patch.Spec.OperatingMode == mode
	}
	ops, _ := jsonPatchOf(body)
	return slices.ContainsFunc(ops, func(op jsonPatchOp) bool { return op.Path == "/spec/operatingMode" && op.Value == mode })
}

// templateOf is the Sandbox raw holds as JSON.
func templateOf(t *testing.T, raw []byte) *sandbox {
	t.Helper()
	var u unstructured.Unstructured
	if err := u.UnmarshalJSON(raw); err != nil {
		t.Fatal(err)
	}
	return mustDecode(t, &u)
}
