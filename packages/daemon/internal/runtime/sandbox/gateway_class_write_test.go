package sandbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// decideMark's rule, for a row's write (WriteGatewayClass), over one Sandbox each: rule (a) for an
// issue with a record, a set (P0) and a removal (P1), over a template counter absent, lower, equal
// and higher than the record's, each patch testing the uid and the counter it read, or the
// resourceVersion where the template carried none; rule (b) for a key with no record, the label and
// the counter taken off together with the uid, counter and resourceVersion tests and no record
// created; rule (c) for the controller, high at the boot's id wherever its template lacks the label,
// whatever its counter. A raise that answers a stored counter above the template's writes that
// counter without raising it again, and a test that fails because another write landed between
// the read and the patch is followed by a read of the Sandbox and the record that writes only a
// still-newer counter. The launch's template (writeLaunchTemplate) and its step 2 decide by rule
// (a) as a row does: a counter above the record's, or an equal one with another label, raises the
// record and writes at the raised counter, and an equal one with the label agreeing raises
// nothing. A want of no rule, the zero value each error path of a want's read answers, is refused
// with an error, deciding no write and raising nothing.
func TestTheGatewayClassWriteRuleWritesOnlyANewerCounter(t *testing.T) {
	t.Parallel()
	const uid = "uid-sandbox-rule"
	type row struct {
		// target is "issue" (LEGION-300, with record), "spawn" (OTHER-7, an operator's spawn of a key
		// with no record of the project) or "controller".
		target         string
		record         runtime.GatewayClass
		boot           int64
		label, counter string
		// writes is whether the write sends a patch; high and after are the template's label and
		// counter after it ("" for none); raised are the raises the Store saw; recordAfter is the
		// record's counter after it.
		writes      bool
		high        bool
		after       string
		raised      []gatewayClassRaise
		recordAfter int64
	}
	raise := func(seq int64, high bool) []gatewayClassRaise {
		return []gatewayClassRaise{{project: testProject, issue: "LEGION-300", templateSeq: seq, templateHigh: high}}
	}
	rows := map[string]row{
		"(a) a set over a template with no counter":           {target: "issue", record: p0(3), writes: true, high: true, after: "3", recordAfter: 3},
		"(a) a set over a lower counter":                      {target: "issue", record: p0(3), counter: "2", writes: true, high: true, after: "3", recordAfter: 3},
		"(a) a set over an equal counter, the label agreeing": {target: "issue", record: p0(3), label: gatewayClassHigh, counter: "3", high: true, after: "3", recordAfter: 3},
		"(a) a set over an equal counter with no label":       {target: "issue", record: p0(3), counter: "3", writes: true, high: true, after: "4", raised: raise(3, false), recordAfter: 4},
		"(a) a set over a higher counter":                     {target: "issue", record: p0(3), counter: "5", writes: true, high: true, after: "6", raised: raise(5, false), recordAfter: 6},
		"(a) a removal over a template with no counter":       {target: "issue", record: p1(3), label: gatewayClassHigh, writes: true, after: "3", recordAfter: 3},
		"(a) a removal over a lower counter":                  {target: "issue", record: p1(3), label: gatewayClassHigh, counter: "2", writes: true, after: "3", recordAfter: 3},
		"(a) a removal over an equal counter, agreeing":       {target: "issue", record: p1(3), counter: "3", after: "3", recordAfter: 3},
		"(a) a removal over an equal counter with the label":  {target: "issue", record: p1(3), label: gatewayClassHigh, counter: "3", writes: true, after: "4", raised: raise(3, true), recordAfter: 4},
		"(a) a removal over a higher counter":                 {target: "issue", record: p1(3), label: gatewayClassHigh, counter: "5", writes: true, after: "6", raised: raise(5, true), recordAfter: 6},
		"(b) the label with no counter":                       {target: "spawn", label: gatewayClassHigh, writes: true},
		"(b) the label at counter 0":                          {target: "spawn", label: gatewayClassHigh, counter: "0", writes: true},
		"(b) the label at counter 2":                          {target: "spawn", label: gatewayClassHigh, counter: "2", writes: true},
		"(b) no label":                                        {target: "spawn", counter: "0", after: "0"},
		"(c) no label and no counter":                         {target: "controller", boot: 5, writes: true, high: true, after: "5"},
		"(c) no label at a lower counter":                     {target: "controller", boot: 5, counter: "4", writes: true, high: true, after: "5"},
		"(c) no label at the boot's counter":                  {target: "controller", boot: 5, counter: "5", writes: true, high: true, after: "5"},
		"(c) no label at a higher counter":                    {target: "controller", boot: 5, counter: "6", writes: true, high: true, after: "5"},
		"(c) the label at the boot's counter":                 {target: "controller", boot: 5, label: gatewayClassHigh, counter: "5", high: true, after: "5"},
		"(c) the label at a higher counter":                   {target: "controller", boot: 5, label: gatewayClassHigh, counter: "6", high: true, after: "6"},
	}
	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			key, sandboxName, labels := markTargetOf(t, tc.target)
			target := runtime.GatewayClassTarget{Issue: key, Controller: tc.target == "controller", SandboxUID: uid}
			g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, tc.label, tc.counter)}, withoutController())
			if tc.record.Recorded {
				g.store.setGatewayClass(key, tc.record)
			}
			if tc.boot != 0 {
				g.r.gatewayClassBoot.Store(tc.boot)
			}
			got := writeMarkOf(t, g, target)
			writes := g.markWrites(sandboxName)
			want := runtime.GatewayClassWrite{Outcome: runtime.GatewayClassNothingToWrite, SandboxUID: uid}
			if tc.writes {
				want.Outcome = runtime.GatewayClassWritten
			}
			if got != want || len(writes) != map[bool]int{true: 1}[tc.writes] {
				t.Fatalf("the write answered %+v after %d patches %v, want %+v after %d", got, len(writes), writes, want, map[bool]int{true: 1}[tc.writes])
			}
			if tc.writes {
				tests := patchTests(patchOps(t, writes[0]))
				fence := map[string]any{"/metadata/uid": uid}
				if tc.counter != "" {
					fence[markCounterPath] = tc.counter
				}
				if tc.counter == "" || tc.target == "spawn" {
					fence["/metadata/resourceVersion"] = "1"
				}
				if !maps.Equal(tests, fence) {
					t.Errorf("the patch %s tests %v, want %v", writes[0], tests, fence)
				}
			}
			wantTemplateMark(t, g, sandboxName, tc.high, tc.after)
			if raised := g.store.gatewayClassRaises(); !slices.Equal(raised, tc.raised) {
				t.Errorf("the Store saw the raises %+v, want %+v", raised, tc.raised)
			}
			if record, _ := g.store.GatewayClass(g.ctx, testProject, key); record.Seq != tc.recordAfter || record.Recorded != tc.record.Recorded {
				t.Errorf("the record of %q after the write is %+v, want counter %d (recorded %t)", key, record, tc.recordAfter, tc.record.Recorded)
			}
		})
	}

	t.Run("a want of no rule, the zero value, is refused and decides no write", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withoutController())
		for name, m := range map[string]templateMark{
			"a template with no counter":  {seq: -1},
			"the label at a counter of 2": {label: gatewayClassHigh, labelled: true, seq: 2, seqText: "2", counted: true},
		} {
			if decision, _, err := g.r.markDecision(g.ctx, m, markWant{}); err == nil || decision != (markWrite{}) {
				t.Errorf("over %s the decision is %+v (error %v), want an error and no write", name, decision, err)
			}
		}
		if raised := g.store.gatewayClassRaises(); len(raised) != 0 {
			t.Errorf("the Store saw the raises %+v, want none", raised)
		}
	})

	t.Run("(a) a raise that answers a stored counter above the template's writes that counter without raising", func(t *testing.T) {
		t.Parallel()
		key, sandboxName, labels := markTargetOf(t, "issue")
		inner := newFakeStore()
		inner.setGatewayClass(key, p0(8))
		store := &staleStore{fakeStore: inner, stale: p0(3)}
		g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, "", "5")},
			withoutController(), withOptions(func(o *Options) { o.Store = store }))
		if got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key, SandboxUID: uid}); got.Outcome != runtime.GatewayClassWritten {
			t.Fatalf("the write answered %+v, want written", got)
		}
		wantTemplateMark(t, g, sandboxName, true, "8")
		if record, _ := inner.GatewayClass(g.ctx, testProject, key); record.Seq != 8 {
			t.Errorf("the record's counter after the write is %d, want 8: the raise found the newer counter and raised nothing", record.Seq)
		}
		if raised := inner.gatewayClassRaises(); len(raised) != 1 || raised[0].templateSeq != 5 {
			t.Errorf("the Store saw the raises %+v, want one past the template's counter 5", raised)
		}
	})

	t.Run("(a) a test that fails because another write landed is followed by a fresh read", func(t *testing.T) {
		t.Parallel()
		for name, newer := range map[string]int64{"which finds that write's counter the record's": 5, "which writes a still-newer counter": 6} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var logs testlog.Buffer
				key, sandboxName, labels := markTargetOf(t, "issue")
				g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, "", "1")}, withoutController(), withJSONLog(&logs))
				g.store.setGatewayClass(key, p0(2))
				target := runtime.GatewayClassTarget{Issue: key, SandboxUID: uid}
				held := g.holdMarkWrite(sandboxName, 1)
				first := goWriteMark(g, target)
				held.awaitReached(t)
				g.store.setGatewayClass(key, p0(5))
				if got := writeMarkOf(t, g, target); got.Outcome != runtime.GatewayClassWritten {
					t.Fatalf("the other write answered %+v, want written", got)
				}
				g.store.setGatewayClass(key, p0(newer))
				held.letGo()
				got := first.wait(t)
				writes := g.markWrites(sandboxName)
				wantOutcome, wantWrites := runtime.GatewayClassNothingToWrite, 2
				if newer > 5 {
					wantOutcome, wantWrites = runtime.GatewayClassWritten, 3
				}
				if got.Outcome != wantOutcome || len(writes) != wantWrites {
					t.Fatalf("the first write answered %+v after the patches %v, want %s after %d", got, writes, wantOutcome, wantWrites)
				}
				if tests := patchTests(patchOps(t, writes[0])); tests[markCounterPath] != "1" {
					t.Errorf("the held patch tests %v, want the counter 1 it read", tests)
				}
				if newer > 5 {
					if tests := patchTests(patchOps(t, writes[2])); tests[markCounterPath] != "5" {
						t.Errorf("the fresh write's patch tests %v, want the counter 5 the other write left", tests)
					}
				}
				wantTemplateMark(t, g, sandboxName, true, fmt.Sprint(newer))
				if failed := linesWith(markLines(t, &logs), markRefusedLine); len(failed) != 1 || failed[0].num("code") != 422 {
					t.Errorf("the lines of refusal are %v, want one, of the failed test's 422", failed)
				}
			})
		}
	})

	for name, tc := range map[string]struct {
		record         runtime.GatewayClass
		label, counter string
		high           bool
		after          int64
		raised         []gatewayClassRaise
	}{
		"(a) a set over a higher counter":                    {record: p0(3), counter: "5", high: true, after: 6, raised: []gatewayClassRaise{{templateSeq: 5}}},
		"(a) a set over an equal counter with no label":      {record: p0(3), counter: "3", high: true, after: 4, raised: []gatewayClassRaise{{templateSeq: 3}}},
		"(a) a removal over a higher counter":                {record: p1(3), label: gatewayClassHigh, counter: "5", after: 6, raised: []gatewayClassRaise{{templateSeq: 5, templateHigh: true}}},
		"(a) a removal over an equal counter with the label": {record: p1(3), label: gatewayClassHigh, counter: "3", after: 4, raised: []gatewayClassRaise{{templateSeq: 3, templateHigh: true}}},
		"(a) an equal counter with the label agreeing":       {record: p0(3), label: gatewayClassHigh, counter: "3", high: true, after: 3},
	} {
		raised := slices.Clone(tc.raised)
		for i := range raised {
			raised[i].project, raised[i].issue = testProject, testTree
		}
		for _, step := range []string{"step 1", "step 2"} {
			t.Run("the launch's "+step+", "+name, func(t *testing.T) {
				t.Parallel()
				var l *markLaunch
				if step == "step 1" {
					l = newMarkLaunch(t, rootSpec(t), issueSeed(t, tc.label, tc.counter))
					l.record(tc.record)
					l.run(t)
				} else {
					l = newMarkLaunch(t, rootSpec(t), issueSeed(t, "", "1"))
					l.record(p1(1))
					l.afterTemplate.arm()
					l.start(t)
					l.afterTemplate.awaitReached(t)
					l.g.setTemplateMark(t, l.name, tc.label, tc.counter)
					l.record(tc.record)
					l.afterTemplate.letGo()
					l.finish(t)
				}
				l.wantTemplate(t, tc.high, fmt.Sprint(tc.after))
				l.wantPod(t, tc.high)
				if got := l.store.gatewayClassRaises(); !slices.Equal(got, raised) {
					t.Errorf("the Store saw the raises %+v, want %+v", got, raised)
				}
				if record, _ := l.store.fakeStore.GatewayClass(context.Background(), testProject, testTree); record.Seq != tc.after {
					t.Errorf("the record's counter after the launch is %d, want %d", record.Seq, tc.after)
				}
				// The write over the row's template is the launch's first (step 1) or second (step
				// 2) write of its Sandbox, testing the counter it read.
				writes := l.g.markWrites(l.name)
				nth := map[string]int{"step 1": 0, "step 2": 1}[step]
				if step == "step 2" && tc.raised == nil {
					return
				}
				if len(writes) <= nth {
					t.Fatalf("the launch sent %v, want a write over the template it read", writes)
				}
				if tests := patchTests(patchOps(t, writes[nth])); tests[markCounterPath] != tc.counter {
					t.Errorf("the write %s tests %v, want the counter %s it read", writes[nth], tests, tc.counter)
				}
			})
		}
	}
}

// A row's write changes the gateway-class label and its counter on its Sandbox's template and
// nothing else, for each kind of target: an issue with a record, an issue with no record of the
// project, the controller at the boot's id, a Sandbox named by its name, and a marked repository
// cache's and image probe's Sandbox. It logs one line per attempt and leaves every other label and
// annotation of the template, the Sandbox's own labels and its operatingMode as they were, and
// starts no pod. It also holds a write over a Suspended Sandbox, a refusal, a Sandbox gone at the
// patch or made again under its name after a refusal, and a removal racing a first record of its
// key.
func TestTheGatewayClassWriteChangesOnlyItsLabel(t *testing.T) {
	t.Parallel()
	const uid = "uid-sandbox-label"

	written := func(t *testing.T, target string, record runtime.GatewayClass, label, counter string, wantHigh bool, wantCounter, value, cause string) {
		t.Helper()
		var logs testlog.Buffer
		key, sandboxName, labels := markTargetOf(t, target)
		g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, label, counter)}, withoutController(), withJSONLog(&logs))
		if record.Recorded {
			g.store.setGatewayClass(key, record)
		}
		g.r.gatewayClassBoot.Store(7)
		before := g.sandbox(sandboxName)
		got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key, Controller: target == "controller", SandboxUID: uid})
		if got != (runtime.GatewayClassWrite{Outcome: runtime.GatewayClassWritten, SandboxUID: uid}) {
			t.Fatalf("the write answered %+v, want written", got)
		}
		wantOnlyTheMarkMoved(t, before, g.sandbox(sandboxName))
		wantTemplateMark(t, g, sandboxName, wantHigh, wantCounter)
		logged := cmp.Or(wantCounter, "removed")
		lines := markLines(t, &logs)
		if len(lines) != 1 || lines[0].msg() != markWrittenLine || lines[0].str("sandbox") != sandboxName || lines[0].str("value") != value ||
			lines[0].str("counter") != logged || lines[0].str("cause") != cause {
			t.Errorf("the write logged %v, want one line that it wrote %s at counter %s for the cause %q", lines, value, logged, cause)
		}
	}

	t.Run("an issue with a record, set", func(t *testing.T) {
		t.Parallel()
		written(t, "issue", p0(3), "", "1", true, "3", gatewayClassHigh, "own P0")
	})
	t.Run("an issue with a record, removed", func(t *testing.T) {
		t.Parallel()
		written(t, "issue", p1(3), gatewayClassHigh, "1", false, "3", "removed", "own P1")
	})
	t.Run("an issue with no record of the project", func(t *testing.T) {
		t.Parallel()
		written(t, "spawn", runtime.GatewayClass{}, gatewayClassHigh, "2", false, "", "removed", "no record")
	})
	t.Run("the controller at the boot's id", func(t *testing.T) {
		t.Parallel()
		written(t, "controller", runtime.GatewayClass{}, "", "3", true, "7", gatewayClassHigh, "controller")
	})

	byName := func(t *testing.T, sandboxName string, labels map[string]string, record func(*fakeStore), wantHigh bool, wantCounter string) {
		t.Helper()
		var logs testlog.Buffer
		g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, gatewayClassHigh, "2")}, withoutController(), withJSONLog(&logs))
		if record != nil {
			record(g.store)
		}
		before := g.sandbox(sandboxName)
		if got := writeMarkOf(t, g, runtime.GatewayClassTarget{Sandbox: sandboxName, SandboxUID: uid}); got.Outcome != runtime.GatewayClassWritten {
			t.Fatalf("the write of %s answered %+v, want written", sandboxName, got)
		}
		wantOnlyTheMarkMoved(t, before, g.sandbox(sandboxName))
		wantTemplateMark(t, g, sandboxName, wantHigh, wantCounter)
		if lines := markLines(t, &logs); len(linesWith(lines, markWrittenLine)) == 0 {
			t.Errorf("the write logged %v, want its line", lines)
		}
	}
	long := longKey("UNMAPPED", 304)
	t.Run("a Sandbox named by its name that maps to no key", func(t *testing.T) {
		t.Parallel()
		byName(t, issueName(t, long), issueLabelsOf(long), nil, false, "")
	})
	t.Run("a Sandbox named by its name whose key got a record since", func(t *testing.T) {
		t.Parallel()
		byName(t, issueName(t, long), issueLabelsOf(long), func(s *fakeStore) { s.setGatewayClass(long, p0(4)) }, true, "4")
	})
	t.Run("a marked repository cache's Sandbox", func(t *testing.T) {
		t.Parallel()
		byName(t, "legion-legion-cache-acme-widgets-0a1b2c3d", map[string]string{labelProject: testProject, labelCache: cacheMarker}, nil, false, "")
	})
	t.Run("a marked image probe's Sandbox", func(t *testing.T) {
		t.Parallel()
		byName(t, probeSandboxName, map[string]string{labelProject: testProject, labelProbe: "image"}, nil, false, "")
	})

	gone := func(t *testing.T, objects []k8sruntime.Object, found string) {
		t.Helper()
		var logs testlog.Buffer
		key, sandboxName, _ := markTargetOf(t, "issue")
		g := newRig(t, objects, withoutController(), withJSONLog(&logs))
		g.store.setGatewayClass(key, p0(3))
		if got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key, SandboxUID: uid}); got != (runtime.GatewayClassWrite{Outcome: runtime.GatewayClassGone, SandboxUID: uid}) {
			t.Fatalf("the write answered %+v, want gone", got)
		}
		lines := markLines(t, &logs)
		if len(lines) != 1 || lines[0].msg() != markGoneLine || lines[0].str("sandbox") != sandboxName || !strings.Contains(lines[0].str("found"), found) {
			t.Errorf("the write logged %v, want one line naming %s gone (%s)", lines, sandboxName, found)
		}
		if writes := g.markWrites(sandboxName); len(writes) != 0 {
			t.Errorf("the write sent %v, want nothing", writes)
		}
	}
	t.Run("no Sandbox", func(t *testing.T) {
		t.Parallel()
		gone(t, nil, "no Sandbox")
	})
	t.Run("a Sandbox being deleted", func(t *testing.T) {
		t.Parallel()
		_, sandboxName, labels := markTargetOf(t, "issue")
		deleting := markSandbox(t, sandboxName, uid, modeSuspended, labels, "", "1")
		deleting.SetDeletionTimestamp(&metav1.Time{Time: rigNow})
		deleting.SetFinalizers([]string{"agents.x-k8s.io/sandbox"})
		gone(t, []k8sruntime.Object{deleting}, "being deleted")
	})

	unneeded := func(t *testing.T, target string, record runtime.GatewayClass, label, counter string, wantCounter int64) {
		t.Helper()
		var logs testlog.Buffer
		key, sandboxName, labels := markTargetOf(t, target)
		g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, label, counter)}, withoutController(), withJSONLog(&logs))
		if record.Recorded {
			g.store.setGatewayClass(key, record)
		}
		g.r.gatewayClassBoot.Store(7)
		if got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key, Controller: target == "controller", SandboxUID: uid}); got.Outcome != runtime.GatewayClassNothingToWrite {
			t.Fatalf("the write answered %+v, want nothing to write", got)
		}
		if writes := g.markWrites(sandboxName); len(writes) != 0 {
			t.Errorf("the write sent %v, want no request", writes)
		}
		lines := markLines(t, &logs)
		if len(lines) != 1 || lines[0].msg() != fmt.Sprintf(markUnneededLine, wantCounter) || lines[0].str("sandbox") != sandboxName ||
			lines[0].num("recordCounter") != float64(wantCounter) || lines[0].str("class") == "" {
			t.Errorf("the write logged %v, want one line that the template already carries the mark the record needs (counter %d), and no set or removal line", lines, wantCounter)
		}
	}
	t.Run("a mark already as wanted", func(t *testing.T) {
		t.Parallel()
		unneeded(t, "issue", p0(3), gatewayClassHigh, "3", 3)
	})
	t.Run("the controller's mark at a newer counter", func(t *testing.T) {
		t.Parallel()
		unneeded(t, "controller", runtime.GatewayClass{}, gatewayClassHigh, "9", 7)
	})
	t.Run("a target with no record and no label", func(t *testing.T) {
		t.Parallel()
		unneeded(t, "spawn", runtime.GatewayClass{}, "", "2", 0)
	})

	t.Run("a target that names no uid", func(t *testing.T) {
		t.Parallel()
		var logs testlog.Buffer
		key, sandboxName, labels := markTargetOf(t, "issue")
		g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, "", "1")}, withoutController(), withJSONLog(&logs))
		g.store.setGatewayClass(key, p0(2))
		if got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key}); got != (runtime.GatewayClassWrite{Outcome: runtime.GatewayClassUnpinned, SandboxUID: uid}) {
			t.Fatalf("the write answered %+v, want unpinned with the uid it read", got)
		}
		if writes := g.markWrites(sandboxName); len(writes) != 0 {
			t.Errorf("the write sent %v, want no patch before a write names the uid", writes)
		}
		wantTemplateMark(t, g, sandboxName, false, "1")
	})

	t.Run("a Suspended Sandbox stays Suspended with no pod", func(t *testing.T) {
		t.Parallel()
		key, sandboxName, labels := markTargetOf(t, "issue")
		g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, "", "1")})
		g.store.setGatewayClass(key, p0(2))
		if got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key, SandboxUID: uid}); got.Outcome != runtime.GatewayClassWritten {
			t.Fatalf("the write answered %+v, want written", got)
		}
		passed := g.passed.Load()
		g.eventually("two passes of the controller stand-in after the write", func() bool { return g.passed.Load() >= passed+2 })
		if s := g.sandbox(sandboxName); s.mode() != modeSuspended || g.pod(sandboxName) != nil {
			t.Fatalf("after the write the Sandbox is %s with pod %v, want it Suspended with none", s.mode(), g.pod(sandboxName))
		}
		wantTemplateMark(t, g, sandboxName, true, "2")
	})

	for name, answer := range map[string]string{"a 403": "forbidden", "a 422 of an admission policy": "admission-denied"} {
		t.Run("a refusal, "+name+", leaves the template as it was", func(t *testing.T) {
			t.Parallel()
			var logs testlog.Buffer
			key, sandboxName, labels := markTargetOf(t, "issue")
			g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, "", "1")}, withoutController(), withJSONLog(&logs))
			g.store.setGatewayClass(key, p0(2))
			refusal := capturedAnswer(t, answer)
			g.dyn.PrependReactor("patch", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
				return true, nil, refusal.statusError(t)
			})
			if got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key, SandboxUID: uid}); got != (runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: uid}) {
				t.Fatalf("the write answered %+v, want refused with the uid read", got)
			}
			lines := markLines(t, &logs)
			if len(lines) != 1 || lines[0].msg() != markRefusedLine || lines[0].level() != "WARN" || lines[0].num("code") != float64(refusal.Code) ||
				!strings.Contains(lines[0].str("answer"), refusal.statusError(t).Error()) {
				t.Errorf("the write logged %v, want one Warn line with Kubernetes' %d answer", lines, refusal.Code)
			}
			wantTemplateMark(t, g, sandboxName, false, "1")
		})
	}

	t.Run("a Sandbox gone at the patch", func(t *testing.T) {
		t.Parallel()
		var logs testlog.Buffer
		key, sandboxName, labels := markTargetOf(t, "issue")
		g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, "", "1")}, withoutController(), withJSONLog(&logs))
		g.store.setGatewayClass(key, p0(2))
		held := g.holdMarkWrite(sandboxName, 1)
		write := goWriteMark(g, runtime.GatewayClassTarget{Issue: key, SandboxUID: uid})
		held.awaitReached(t)
		if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, sandboxName); err != nil {
			t.Fatal(err)
		}
		held.letGo()
		if got := write.wait(t); got != (runtime.GatewayClassWrite{Outcome: runtime.GatewayClassGone, SandboxUID: uid}) {
			t.Fatalf("the write answered %+v, want gone", got)
		}
		if lines := markLines(t, &logs); len(lines) != 1 || lines[0].msg() != markGoneLine {
			t.Errorf("the write logged %v, want the one line that its Sandbox is gone", lines)
		}
	})

	t.Run("a refusal, then the Sandbox made again under its name, sends the new Sandbox nothing", func(t *testing.T) {
		t.Parallel()
		var logs testlog.Buffer
		key, sandboxName, labels := markTargetOf(t, "issue")
		g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, "", "1")}, withoutController(), withJSONLog(&logs))
		g.store.setGatewayClass(key, p0(2))
		refused := false
		g.dyn.PrependReactor("patch", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
			if refused {
				return false, nil, nil
			}
			refused = true
			return true, nil, capturedAnswer(t, "forbidden").statusError(t)
		})
		got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key, SandboxUID: uid})
		if got != (runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: uid}) {
			t.Fatalf("the first try answered %+v, want refused naming %s", got, uid)
		}
		if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, sandboxName); err != nil {
			t.Fatal(err)
		}
		if err := g.dyn.Tracker().Create(sandboxGVR, markSandbox(t, sandboxName, "uid-sandbox-made-again", modeSuspended, labels, "", "2"), testNamespace); err != nil {
			t.Fatal(err)
		}
		if again := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key, SandboxUID: got.SandboxUID}); again != (runtime.GatewayClassWrite{Outcome: runtime.GatewayClassGone, SandboxUID: uid}) {
			t.Fatalf("the follow-up answered %+v, want the Sandbox it was for gone", again)
		}
		if writes := g.markWrites(sandboxName); len(writes) != 1 {
			t.Errorf("the writes sent %v, want the refused one alone: none to the Sandbox made again", writes)
		}
		wantTemplateMark(t, g, sandboxName, false, "2")
		if lines := markLines(t, &logs); len(lines) != 2 || lines[0].msg() != markRefusedLine || lines[1].msg() != markGoneLine ||
			!strings.Contains(lines[1].str("found"), "uid-sandbox-made-again") {
			t.Errorf("the tries logged %v, want the refusal, then the Sandbox it was for gone under another uid", lines)
		}
	})

	t.Run("a removal and a first high record on one Sandbox", func(t *testing.T) {
		t.Parallel()
		for _, counter := range []string{"", "0", "2"} {
			t.Run("at counter "+cmp.Or(counter, "-1"), func(t *testing.T) {
				t.Parallel()
				removalAndFirstHighRecord(t, counter)
			})
		}
	})

	t.Run("a marked template whose key got a first P1 record before the run", func(t *testing.T) {
		t.Parallel()
		key, sandboxName, labels := markTargetOf(t, "spawn")
		g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, gatewayClassHigh, "2")}, withoutController())
		g.store.setGatewayClass(key, p1(1))
		if got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key, SandboxUID: uid}); got.Outcome != runtime.GatewayClassWritten {
			t.Fatalf("the run answered %+v, want written", got)
		}
		wantTemplateMark(t, g, sandboxName, false, "3")
		if record, _ := g.store.GatewayClass(g.ctx, testProject, key); record.Seq != 3 || record.High {
			t.Errorf("the record after the run is %+v, want P1 raised to 3", record)
		}
	})

	t.Run("a second call after a landed removal, a first P0 record between", func(t *testing.T) {
		t.Parallel()
		key, sandboxName, labels := markTargetOf(t, "spawn")
		g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, gatewayClassHigh, "2")}, withoutController())
		target := runtime.GatewayClassTarget{Issue: key, SandboxUID: uid}
		if got := writeMarkOf(t, g, target); got.Outcome != runtime.GatewayClassWritten {
			t.Fatalf("the removal answered %+v, want written", got)
		}
		wantTemplateMark(t, g, sandboxName, false, "")
		g.store.setGatewayClass(key, p0(1))
		if got := writeMarkOf(t, g, target); got.Outcome != runtime.GatewayClassWritten {
			t.Fatalf("the second call answered %+v, want written", got)
		}
		wantTemplateMark(t, g, sandboxName, true, "1")
	})
}

// removalAndFirstHighRecord holds a removal and a first high record on one Sandbox whose template
// carries the label at counter ("" for none): a target with no record takes the label and the
// counter off in one patch that tests the uid, the counter read and the resourceVersion read; a
// first high record's row at counter 1, run before the removal, after it, and between the
// removal's read and its patch, and the record's row held between its read and its patch while the
// removal lands, each end at the record's class with the template's counter never older than the
// record's; and a template rewrite with the same counter between the removal's read and its patch
// fails the removal, which then reads the record and writes nothing.
func removalAndFirstHighRecord(t *testing.T, counter string) {
	const uid = "uid-sandbox-removal"
	key, sandboxName, labels := markTargetOf(t, "spawn")
	target := runtime.GatewayClassTarget{Issue: key, SandboxUID: uid}
	marked := func(t *testing.T) (*rig, *testlog.Buffer) {
		logs := &testlog.Buffer{}
		return newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, gatewayClassHigh, counter)}, withoutController(), withJSONLog(logs)), logs
	}
	// recordEnd fails t unless the template carries the record's class, high, at a counter no
	// older than the record's.
	recordEnd := func(t *testing.T, g *rig) {
		t.Helper()
		record, _ := g.store.GatewayClass(g.ctx, testProject, key)
		m := markOf(g.sandbox(sandboxName))
		if !m.high() || m.seq < record.Seq {
			t.Errorf("the template carries %+v over the record %+v, want high at a counter no older than the record's", m, record)
		}
	}
	t.Run("the removal", func(t *testing.T) {
		t.Parallel()
		g, _ := marked(t)
		if got := writeMarkOf(t, g, target); got.Outcome != runtime.GatewayClassWritten {
			t.Fatalf("the removal answered %+v, want written", got)
		}
		writes := g.markWrites(sandboxName)
		if len(writes) != 1 {
			t.Fatalf("the removal sent %v, want one patch", writes)
		}
		ops := patchOps(t, writes[0])
		fence := map[string]any{"/metadata/uid": uid, "/metadata/resourceVersion": "1"}
		removes := []string{markLabelPath}
		if counter != "" {
			fence[markCounterPath] = counter
			removes = append(removes, markCounterPath)
		}
		if tests := patchTests(ops); !maps.Equal(tests, fence) || !slices.Equal(patchRemoves(ops), removes) || len(ops) != len(fence)+len(removes) {
			t.Errorf("the removal's patch is %s, want the tests %v and the removals %v alone", writes[0], fence, removes)
		}
		wantTemplateMark(t, g, sandboxName, false, "")
		if raised := g.store.gatewayClassRaises(); len(raised) != 0 {
			t.Errorf("the removal raised %+v, want no record created", raised)
		}
	})
	t.Run("the record's row before the removal", func(t *testing.T) {
		t.Parallel()
		g, _ := marked(t)
		g.store.setGatewayClass(key, p0(1))
		writeMarkOf(t, g, target)
		writeMarkOf(t, g, target)
		recordEnd(t, g)
	})
	t.Run("the record's row after the removal", func(t *testing.T) {
		t.Parallel()
		g, _ := marked(t)
		writeMarkOf(t, g, target)
		g.store.setGatewayClass(key, p0(1))
		writeMarkOf(t, g, target)
		recordEnd(t, g)
		wantTemplateMark(t, g, sandboxName, true, "1")
	})
	t.Run("the record's row between the removal's read and its patch", func(t *testing.T) {
		t.Parallel()
		g, logs := marked(t)
		held := g.holdMarkWrite(sandboxName, 1)
		removal := goWriteMark(g, target)
		held.awaitReached(t)
		g.store.setGatewayClass(key, p0(1))
		writeMarkOf(t, g, target)
		held.letGo()
		if got := removal.wait(t); got.Outcome != runtime.GatewayClassNothingToWrite {
			t.Errorf("the removal answered %+v, want nothing to write once its test failed and its fresh read found the record's mark", got)
		}
		recordEnd(t, g)
		if failed := linesWith(markLines(t, logs), markRefusedLine); len(failed) != 1 {
			t.Errorf("the refusals logged are %v, want the removal's failed test", failed)
		}
	})
	t.Run("the record's row held between its read and its patch while the removal lands", func(t *testing.T) {
		t.Parallel()
		g, logs := marked(t)
		heldRemoval, heldRecord := g.holdMarkWrite(sandboxName, 1), g.holdMarkWrite(sandboxName, 2)
		removal := goWriteMark(g, target)
		heldRemoval.awaitReached(t)
		g.store.setGatewayClass(key, p0(1))
		record := goWriteMark(g, target)
		heldRecord.awaitReached(t)
		heldRemoval.letGo()
		if got := removal.wait(t); got.Outcome != runtime.GatewayClassWritten {
			t.Errorf("the removal answered %+v, want written: its patch landed, and its read of the record after it found one to write", got)
		}
		heldRecord.letGo()
		if got := record.wait(t); got.Outcome != runtime.GatewayClassNothingToWrite {
			t.Errorf("the record's row answered %+v, want nothing to write once its test failed and its fresh read found the removal's own write", got)
		}
		recordEnd(t, g)
		lines := markLines(t, logs)
		if written := linesWith(lines, markWrittenLine); len(written) != 2 || written[0].str("value") != "removed" || written[1].str("value") != gatewayClassHigh {
			t.Errorf("the writes logged %v, want the removal, then the record's mark it wrote after it", lines)
		}
	})
	t.Run("a template rewrite with the same counter between the removal's read and its patch", func(t *testing.T) {
		t.Parallel()
		g, logs := marked(t)
		held := g.holdMarkWrite(sandboxName, 1)
		removal := goWriteMark(g, target)
		held.awaitReached(t)
		rewrite := []jsonPatchOp{{Op: "remove", Path: markLabelPath}, {Op: "add", Path: templateAnnotationsPath + "/" + labelPatchEscape.Replace(podShapeAnnotation), Value: "shape-rewritten"}}
		body, err := json.Marshal(rewrite)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, sandboxName, types.JSONPatchType, body, metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		held.letGo()
		if got := removal.wait(t); got.Outcome != runtime.GatewayClassNothingToWrite {
			t.Errorf("the removal answered %+v, want nothing to write: its test failed and its fresh read found no label", got)
		}
		if m := markOf(g.sandbox(sandboxName)); m.labelled || m.seqText != counter {
			t.Errorf("the template carries %+v, want the rewrite's: no label, counter %q", m, counter)
		}
		lines := markLines(t, logs)
		if len(lines) != 2 || lines[0].msg() != markRefusedLine || lines[1].msg() != fmt.Sprintf(markUnneededLine, 0) {
			t.Errorf("the removal logged %v, want its failed test and then that nothing was to write", lines)
		}
	})
}

// Through the runtime's real client-go REST client (markClient), against an httptest server
// standing for the API server: a mark patch answered with the API server's captured 429 (its
// code, its Retry-After and its text body), and the next answered 504 with a Retry-After, reach the
// server once each, and the writer logs a Warn line for each answer. Between two patches the
// server sees a GET of the Sandbox and the Store a read of the record, so the second patch carries
// the demotion committed after the first. The third lands.
func TestAMarkWriteIsSentOnceThroughTheRealClient(t *testing.T) {
	t.Parallel()
	const uid = "uid-sandbox-real-client"
	var logs testlog.Buffer
	key, sandboxName, labels := markTargetOf(t, "issue")
	stored := markSandbox(t, sandboxName, uid, modeSuspended, labels, "", "")
	seq := &markSequence{}
	inner := newFakeStore()
	inner.setGatewayClass(key, p0(2))
	tooMany := capturedAnswer(t, "too-many-requests")
	var mu sync.Mutex
	var patches []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasSuffix(req.URL.Path, "/namespaces/"+testNamespace+"/sandboxes/"+sandboxName) {
			http.Error(w, "unexpected "+req.URL.Path, http.StatusNotFound)
			return
		}
		switch req.Method {
		case http.MethodGet:
			seq.add("get")
			raw, _ := stored.MarshalJSON()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(raw)
		case http.MethodPatch:
			seq.add("patch")
			body := requestBody(t, req)
			patches = append(patches, body)
			switch len(patches) {
			case 1:
				// The demotion commits while the patch is out.
				inner.setGatewayClass(key, p1(3))
				maps.Copy(w.Header(), tooMany.header())
				w.WriteHeader(tooMany.Code)
				_, _ = w.Write(tooMany.payload())
			case 2:
				status := apierrors.NewTimeoutError("the request did not complete in time", 1).Status()
				status.Kind, status.APIVersion = "Status", "v1"
				raw, _ := json.Marshal(status)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusGatewayTimeout)
				_, _ = w.Write(raw)
			default:
				if err := applyMarkOps(stored, body); err != nil {
					t.Errorf("apply the third patch: %v", err)
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				raw, _ := stored.MarshalJSON()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(raw)
			}
		default:
			http.Error(w, "unexpected "+req.Method, http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)
	client, err := markClient(requestConfig(&rest.Config{Host: server.URL}))
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t, nil, withoutController(), withJSONLog(&logs), withOptions(func(o *Options) {
		o.MarkClient = client
		o.Store = sequencedStore{fakeStore: inner, seq: seq}
	}))
	got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key, SandboxUID: uid})
	if got.Outcome != runtime.GatewayClassWritten {
		t.Fatalf("the write answered %+v, want written on the third patch", got)
	}
	want := []string{"get", "read", "patch", "get", "read", "patch", "get", "read", "patch"}
	if events := seq.all(); !slices.Equal(events, want) {
		t.Fatalf("the server and the Store saw %v, want %v: one request per attempt, each fresh write reading the Sandbox and the record first", events, want)
	}
	if first := patchOps(t, patches[0]); !slices.Contains(patchAdds(first), templateLabelsPath) && !slices.Contains(patchAdds(first), markLabelPath) {
		t.Errorf("the first patch %s adds no label, want the P0 record's mark", patches[0])
	}
	for _, body := range patches[1:] {
		ops := patchOps(t, body)
		if adds := patchAdds(ops); slices.Contains(adds, markLabelPath) || slices.Contains(adds, templateLabelsPath) || !strings.Contains(body, `"3"`) {
			t.Errorf("a patch after the demotion is %s, want no label and the demotion's counter 3", body)
		}
	}
	lines := markLines(t, &logs)
	if len(lines) != 3 || lines[0].msg() != markOverloadedLine || lines[0].level() != "WARN" || lines[0].num("code") != 429 ||
		lines[1].msg() != markOverloadedLine || lines[1].level() != "WARN" || lines[1].num("code") != 504 ||
		lines[2].msg() != markWrittenLine || lines[2].str("value") != "removed" || lines[2].str("counter") != "3" {
		t.Errorf("the write logged %v, want a Warn line for the 429 and the 504, then the line of the demotion it wrote", lines)
	}
	if m := markOf(mustDecode(t, stored)); m.labelled || m.seqText != "3" {
		t.Errorf("the server holds the template mark %+v, want no label at counter 3", m)
	}
}

// A row's write is bounded (Runtime.markRowBound), through the runtime's real client-go REST
// client against an httptest server standing for the API server: a read of the Sandbox that hangs
// answers refused once the bound ends, with the one Warn line of the failed read and no patch; and
// a target whose every patch is answered 504 answers refused within the bound too, its first line
// the overloaded answer's, so it holds the queue its row shares with the controller's no longer
// than that; its last line is the overloaded answer's or, where the bound ends in the backoff's
// next read or patch, the failed read's or the lost answer's, each saying a fresh write follows.
// The runtime's boot timeout is a minute, so neither write can end within the bound on it. The next
// write of each lands.
func TestARowWriteEndsWithinItsBound(t *testing.T) {
	t.Parallel()
	const uid = "uid-sandbox-bounded"
	const bound = 300 * time.Millisecond
	for name, tc := range map[string]struct {
		hang, overload bool
		first          string
		last           []string
	}{
		"a read of the Sandbox that hangs": {hang: true, first: markReadFailedLine, last: []string{markReadFailedLine}},
		"every patch answered overloaded": {overload: true, first: markOverloadedLine,
			last: []string{markOverloadedLine, markReadFailedLine, markLostLine}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs testlog.Buffer
			key, sandboxName, labels := markTargetOf(t, "issue")
			stored := markSandbox(t, sandboxName, uid, modeSuspended, labels, "", "")
			inner := newFakeStore()
			inner.setGatewayClass(key, p0(2))
			var failing atomic.Bool
			failing.Store(true)
			var mu sync.Mutex
			patches := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if !strings.HasSuffix(req.URL.Path, "/namespaces/"+testNamespace+"/sandboxes/"+sandboxName) {
					http.Error(w, "unexpected "+req.URL.Path, http.StatusNotFound)
					return
				}
				switch req.Method {
				case http.MethodGet:
					if tc.hang && failing.Load() {
						<-req.Context().Done()
						return
					}
					mu.Lock()
					raw, _ := stored.MarshalJSON()
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(raw)
				case http.MethodPatch:
					body := requestBody(t, req)
					mu.Lock()
					defer mu.Unlock()
					patches++
					if tc.overload && failing.Load() {
						status := apierrors.NewTimeoutError("the request did not complete in time", 1).Status()
						status.Kind, status.APIVersion = "Status", "v1"
						raw, _ := json.Marshal(status)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusGatewayTimeout)
						_, _ = w.Write(raw)
						return
					}
					if err := applyMarkOps(stored, body); err != nil {
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
					raw, _ := stored.MarshalJSON()
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(raw)
				default:
					http.Error(w, "unexpected "+req.Method, http.StatusMethodNotAllowed)
				}
			}))
			t.Cleanup(server.Close)
			client, err := markClient(requestConfig(&rest.Config{Host: server.URL}))
			if err != nil {
				t.Fatal(err)
			}
			g := newRig(t, nil, withoutController(), withJSONLog(&logs), withOptions(func(o *Options) {
				o.MarkClient = client
				o.Store = inner
				o.BootTimeout = time.Minute
			}))
			g.r.markRowBound = bound
			target := runtime.GatewayClassTarget{Issue: key, SandboxUID: uid}
			started := time.Now()
			got := writeMarkOf(t, g, target)
			took := time.Since(started)
			if got != (runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: uid}) || took > bound+2*time.Second {
				t.Fatalf("the write answered %+v after %s, want refused for %s within its bound of %s", got, took, uid, bound)
			}
			lines := markLines(t, &logs)
			if len(lines) == 0 || lines[0].msg() != tc.first || !slices.Contains(tc.last, lines[len(lines)-1].msg()) || lines[len(lines)-1].level() != "WARN" {
				t.Fatalf("the write logged %v, want its first line %q and its last one of %q at WARN", lines, tc.first, tc.last)
			}
			mu.Lock()
			sent := patches
			mu.Unlock()
			if tc.hang && sent != 0 {
				t.Errorf("the write sent %d patches after a read that hung, want none", sent)
			}
			failing.Store(false)
			if again := writeMarkOf(t, g, target); again.Outcome != runtime.GatewayClassWritten {
				t.Fatalf("the next write answered %+v, want written", again)
			}
		})
	}
}

// heldMarkStore holds the record's read (GatewayClass) or the raise of its counter
// (RaiseGatewayClass) until the call's context ends, while hold names that call, and otherwise
// answers as the fake store it wraps.
type heldMarkStore struct {
	*fakeStore
	hold atomic.Value // string: "read", "raise" or ""
}

func (s *heldMarkStore) held(ctx context.Context, call string) error {
	if held, _ := s.hold.Load().(string); held != call {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

func (s *heldMarkStore) GatewayClass(ctx context.Context, project, issue string) (runtime.GatewayClass, error) {
	if err := s.held(ctx, "read"); err != nil {
		return runtime.GatewayClass{}, err
	}
	return s.fakeStore.GatewayClass(ctx, project, issue)
}

func (s *heldMarkStore) RaiseGatewayClass(ctx context.Context, project, issue string, templateSeq int64, templateHigh bool) (runtime.GatewayClass, error) {
	if err := s.held(ctx, "raise"); err != nil {
		return runtime.GatewayClass{}, err
	}
	return s.fakeStore.RaiseGatewayClass(ctx, project, issue, templateSeq, templateHigh)
}

// A row's bound that ends inside a store call, the read of the record or the raise of its counter
// (markWantOf, writeMark), answers refused for the uid the write read, after one Warn line naming
// the target and the error (markRowEndedLine), so the outbox's follow-up comes at its fixed pace
// and not at a row error's backoff; and the next write lands. The template's counter (5) is above
// the record's (2) in the raise case, so the write raises the record before it writes.
func TestARowWriteWhoseBoundEndsInAStoreCallAnswersRefused(t *testing.T) {
	t.Parallel()
	const uid = "uid-sandbox-store-bound"
	const bound = 300 * time.Millisecond
	for name, counter := range map[string]string{"read": "1", "raise": "5"} {
		t.Run("the "+name, func(t *testing.T) {
			t.Parallel()
			var logs testlog.Buffer
			key, sandboxName, labels := markTargetOf(t, "issue")
			inner := newFakeStore()
			inner.setGatewayClass(key, p0(2))
			held := &heldMarkStore{fakeStore: inner}
			held.hold.Store(name)
			g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, "", counter)},
				withoutController(), withJSONLog(&logs), withOptions(func(o *Options) { o.Store = held }))
			g.r.markRowBound = bound
			target := runtime.GatewayClassTarget{Issue: key, SandboxUID: uid}
			started := time.Now()
			got := writeMarkOf(t, g, target)
			took := time.Since(started)
			if got != (runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: uid}) || took > bound+2*time.Second {
				t.Fatalf("the write answered %+v after %s, want refused for %s within its bound of %s", got, took, uid, bound)
			}
			lines := markLines(t, &logs)
			if len(lines) == 0 {
				t.Fatal("the write logged no line of its own")
			}
			last := lines[len(lines)-1]
			if last.msg() != markRowEndedLine || last.level() != "WARN" || last.str("issue") != key || last.str("sandbox") != sandboxName ||
				last.str("uid") != uid || last.str("error") == "" {
				t.Fatalf("the write's last line is %v, want the Warn line of its bound naming %s, %s, %s and the error", last, key, sandboxName, uid)
			}
			held.hold.Store("")
			if again := writeMarkOf(t, g, target); again.Outcome != runtime.GatewayClassWritten {
				t.Fatalf("the next write answered %+v, want written", again)
			}
		})
	}
}

// Every attempt of a row's write ends in one line of its own, read from testlog.Buffer: each send
// is one attempt with the mark's fields, each fresh write reads the Sandbox and the record before
// it sends, so no send repeats an earlier request, and no generic resend line is logged; a write
// that lands logs the Sandbox, its uid, the issue, the value, the counter and the cause; an
// overloaded answer, and a failed test, each log a Warn line saying that a fresh write follows; a
// refusal logs one and leaves the write due; a Sandbox gone before the fresh write logs that line.
// No line says whose write a template holds: every line is one of the mark's six. The create of a
// launch's Sandbox (createSandbox) and the launch's steps 1 to 3 log theirs the same way: a create
// answered 503, then created afresh after a read by its name; a template write answered 504, then
// written again; a pass of step 2 answered 504, 504 and then a failed test, then its own outcome;
// and step 3's write-back of its last pass's mark, which reads the Sandbox alone.
func TestEachMarkWriteAttemptLogsItsOutcome(t *testing.T) {
	t.Parallel()
	const uid = "uid-sandbox-attempts"
	timedOut := func() error { return apierrors.NewTimeoutError("the request did not complete in time", 0) }
	// attempts is a rig over the issue's Sandbox with its log, the order of its requests, and the
	// issue's key and the Sandbox's name.
	type attempts struct {
		g    *rig
		logs *testlog.Buffer
		seq  *markSequence
		key  string
		name string
	}
	// newAttempts is an attempts over the issue's Sandbox, unmarked with no counter, whose record is
	// P0 at 2; answer answers its nth patch (from 1), or lets it through with false.
	newAttempts := func(t *testing.T, answer func(g *rig, nth int, a k8stesting.Action) (bool, error)) attempts {
		t.Helper()
		key, sandboxName, labels := markTargetOf(t, "issue")
		a := attempts{logs: &testlog.Buffer{}, seq: &markSequence{}, key: key, name: sandboxName}
		inner := newFakeStore()
		inner.setGatewayClass(key, p0(2))
		a.g = newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, "", "")}, withoutController(), withJSONLog(a.logs),
			withOptions(func(o *Options) { o.Store = sequencedStore{fakeStore: inner, seq: a.seq} }))
		a.g.store = inner
		var patched int
		a.g.dyn.PrependReactor("patch", "sandboxes", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
			patched++
			handled, err := answer(a.g, patched, action)
			return handled, nil, err
		})
		a.g.dyn.PrependReactor("*", "sandboxes", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
			if verb := action.GetVerb(); verb == "get" || verb == "patch" {
				a.seq.add(verb)
			}
			return false, nil, nil
		})
		return a
	}
	// check fails t unless the write's lines are want, one per attempt, every attempt a send that a
	// read of the Sandbox and the record came before, and no line is resend's or of another kind.
	check := func(t *testing.T, a attempts, want ...string) []logLine {
		t.Helper()
		lines := markLines(t, a.logs)
		var msgs []string
		for _, line := range lines {
			msgs = append(msgs, line.msg())
		}
		if !slices.Equal(msgs, want) {
			t.Errorf("the write logged %q, want %q", msgs, want)
		}
		if strings.Contains(a.logs.String(), "sending it again after a backoff") {
			t.Errorf("the write logged resend's line: %s", a.logs.String())
		}
		for _, line := range allLines(t, a.logs) {
			if strings.Contains(line.msg(), "gateway-class") && !isMarkLine(line.msg()) {
				t.Errorf("the write logged %q, a line of none of the mark's kinds", line.msg())
			}
		}
		events := a.seq.all()
		sends := 0
		for i, event := range events {
			if event != "patch" {
				continue
			}
			sends++
			if i < 2 || events[i-2] != "get" || events[i-1] != "read" {
				t.Errorf("send %d came after %v, want a read of the Sandbox and then of the record before it", sends, events[:i])
			}
		}
		attemptsLogged := len(linesWith(lines, markWrittenLine)) + len(linesWith(lines, markRefusedLine)) + len(linesWith(lines, markOverloadedLine)) + len(linesWith(lines, markLostLine))
		if attemptsLogged != sends || sends != len(a.g.markWrites(a.name)) {
			t.Errorf("the write sent %d patches (%d at the transport) and logged %d attempts, want one line per send", sends, len(a.g.markWrites(a.name)), attemptsLogged)
		}
		for _, line := range lines {
			if line.msg() == markWrittenLine || line.msg() == markRefusedLine || line.msg() == markOverloadedLine {
				for _, field := range []string{"sandbox", "uid", "issue", "value", "counter", "cause"} {
					if _, ok := line[field]; !ok {
						t.Errorf("the line %v names no %s", line, field)
					}
				}
			}
			if warns := line.msg() == markRefusedLine || line.msg() == markOverloadedLine || line.msg() == markLostLine; warns && line.level() != "WARN" {
				t.Errorf("the line %q is logged at %s, want WARN", line.msg(), line.level())
			}
		}
		return lines
	}
	target := runtime.GatewayClassTarget{Issue: "LEGION-300", SandboxUID: uid}

	t.Run("504, 504, then a failed test, then its own outcome", func(t *testing.T) {
		t.Parallel()
		a := newAttempts(t, func(g *rig, nth int, _ k8stesting.Action) (bool, error) {
			switch nth {
			case 1, 2:
				return true, timedOut()
			case 3:
				g.store.setGatewayClass("LEGION-300", p0(4))
				g.setTemplateMark(t, issueName(t, "LEGION-300"), gatewayClassHigh, "3")
				return true, capturedAnswer(t, "test-failed-seq").statusError(t)
			}
			return false, nil
		})
		if got := writeMarkOf(t, a.g, target); got.Outcome != runtime.GatewayClassWritten {
			t.Fatalf("the write answered %+v, want written by its last fresh write", got)
		}
		lines := check(t, a, markOverloadedLine, markOverloadedLine, markRefusedLine, markWrittenLine)
		if len(lines) == 4 && (lines[0].num("code") != 504 || lines[1].num("code") != 504 || lines[2].num("code") != 422 || lines[3].str("counter") != "4") {
			t.Errorf("the lines are %v, want 504, 504, the failed test's 422, then the write at counter 4", lines)
		}
	})
	t.Run("a demotion committed during the backoff", func(t *testing.T) {
		t.Parallel()
		a := newAttempts(t, func(g *rig, nth int, _ k8stesting.Action) (bool, error) {
			if nth == 1 {
				g.store.setGatewayClass("LEGION-300", p1(3))
				return true, timedOut()
			}
			return false, nil
		})
		writeMarkOf(t, a.g, target)
		check(t, a, markOverloadedLine, markWrittenLine)
		writes := a.g.markWrites(a.name)
		if adds := patchAdds(patchOps(t, writes[1])); slices.Contains(adds, markLabelPath) || slices.Contains(adds, templateLabelsPath) {
			t.Errorf("the send after the demotion is %s, want the demoted mark, no label", writes[1])
		}
		wantTemplateMark(t, a.g, a.name, false, "3")
	})
	t.Run("a write that lands", func(t *testing.T) {
		t.Parallel()
		a := newAttempts(t, func(*rig, int, k8stesting.Action) (bool, error) { return false, nil })
		writeMarkOf(t, a.g, target)
		lines := check(t, a, markWrittenLine)
		if len(lines) == 1 && (lines[0].str("sandbox") != a.name || lines[0].str("uid") != uid || lines[0].str("issue") != a.key ||
			lines[0].str("value") != gatewayClassHigh || lines[0].str("counter") != "2" || lines[0].str("cause") != "own P0") {
			t.Errorf("the line is %v, want the Sandbox, its uid, the issue, the value, the counter and the cause", lines[0])
		}
	})
	t.Run("a patch applied and answered 504", func(t *testing.T) {
		t.Parallel()
		a := newAttempts(t, func(g *rig, nth int, action k8stesting.Action) (bool, error) {
			if nth == 1 {
				if _, _, err := applySandboxPatches(generationTracker{g.dyn.Tracker()})(action); err != nil {
					t.Errorf("apply the patch: %v", err)
				}
				return true, timedOut()
			}
			return false, nil
		})
		if got := writeMarkOf(t, a.g, target); got.Outcome != runtime.GatewayClassNothingToWrite {
			t.Fatalf("the write answered %+v, want nothing to write once it read its own landed mark", got)
		}
		check(t, a, markOverloadedLine, fmt.Sprintf(markUnneededLine, 2))
	})
	t.Run("a patch applied and answered 504, replaced at a newer counter before the fresh read", func(t *testing.T) {
		t.Parallel()
		a := newAttempts(t, func(g *rig, nth int, action k8stesting.Action) (bool, error) {
			if nth == 1 {
				if _, _, err := applySandboxPatches(generationTracker{g.dyn.Tracker()})(action); err != nil {
					t.Errorf("apply the patch: %v", err)
				}
				g.store.setGatewayClass("LEGION-300", p0(4))
				g.setTemplateMark(t, issueName(t, "LEGION-300"), gatewayClassHigh, "4")
				return true, timedOut()
			}
			return false, nil
		})
		writeMarkOf(t, a.g, target)
		check(t, a, markOverloadedLine, fmt.Sprintf(markUnneededLine, 4))
	})
	t.Run("another write between the fresh read and its patch", func(t *testing.T) {
		t.Parallel()
		a := newAttempts(t, func(g *rig, nth int, _ k8stesting.Action) (bool, error) {
			if nth == 1 {
				return true, timedOut()
			}
			return false, nil
		})
		held := a.g.holdMarkWrite(a.name, 2)
		first := goWriteMark(a.g, target)
		held.awaitReached(t)
		a.g.store.setGatewayClass(a.key, p0(5))
		if got := writeMarkOf(t, a.g, target); got.Outcome != runtime.GatewayClassWritten {
			t.Fatalf("the other write answered %+v, want written", got)
		}
		held.letGo()
		if got := first.wait(t); got.Outcome != runtime.GatewayClassNothingToWrite {
			t.Fatalf("the first write answered %+v, want nothing to write after its failed test", got)
		}
		lines := markLines(t, a.logs)
		if written, failed, unneeded := linesWith(lines, markWrittenLine), linesWith(lines, markRefusedLine), linesWith(lines, fmt.Sprintf(markUnneededLine, 5)); len(written) != 1 ||
			written[0].str("counter") != "5" || len(failed) != 1 || failed[0].num("code") != 422 || len(unneeded) != 1 {
			t.Errorf("the writes logged %v, want the other's line at 5, the first's failed test with Kubernetes' 422, and its line that nothing was to write", lines)
		}
	})
	t.Run("a 403", func(t *testing.T) {
		t.Parallel()
		a := newAttempts(t, func(*rig, int, k8stesting.Action) (bool, error) {
			return true, capturedAnswer(t, "forbidden").statusError(t)
		})
		if got := writeMarkOf(t, a.g, target); got != (runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: uid}) {
			t.Fatalf("the write answered %+v, want refused, the write still due", got)
		}
		lines := check(t, a, markRefusedLine)
		if len(lines) == 1 && !strings.Contains(lines[0].str("answer"), "cannot patch resource") {
			t.Errorf("the line is %v, want Kubernetes' answer", lines[0])
		}
	})
	t.Run("a Sandbox gone before the fresh write", func(t *testing.T) {
		t.Parallel()
		a := newAttempts(t, func(g *rig, nth int, _ k8stesting.Action) (bool, error) {
			if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, issueName(t, "LEGION-300")); err != nil {
				t.Errorf("delete the Sandbox: %v", err)
			}
			return true, timedOut()
		})
		if got := writeMarkOf(t, a.g, target); got.Outcome != runtime.GatewayClassGone {
			t.Fatalf("the write answered %+v, want gone", got)
		}
		check(t, a, markOverloadedLine, markGoneLine)
	})

	// launchCheck fails t unless the launch's lines are want, every attempt's line carrying the
	// mark's fields and saying that a fresh write follows where one does, no line resend's or of
	// another kind, and each create and write of the mark sent after a read of the Sandbox and then
	// of the record, the write-back after the Running patch after a read of the Sandbox alone.
	launchCheck := func(t *testing.T, l *markLaunch, seq *markSequence, want ...string) {
		t.Helper()
		l.wantLines(t, want...)
		if strings.Contains(l.logs.String(), "sending it again after a backoff") {
			t.Errorf("the launch logged resend's line: %s", l.logs.String())
		}
		for _, line := range allLines(t, l.logs) {
			if strings.Contains(line.msg(), "gateway-class") && !isMarkLine(line.msg()) {
				t.Errorf("the launch logged %q, a line of none of the mark's kinds", line.msg())
			}
		}
		for _, line := range markLines(t, l.logs) {
			if line.msg() == markWrittenLine || line.msg() == markRefusedLine || line.msg() == markOverloadedLine {
				for _, field := range []string{"sandbox", "uid", "issue", "value", "counter", "cause"} {
					if _, ok := line[field]; !ok {
						t.Errorf("the line %v names no %s", line, field)
					}
				}
			}
			if warns := line.msg() == markRefusedLine || line.msg() == markOverloadedLine || line.msg() == markLostLine; warns && line.level() != "WARN" {
				t.Errorf("the line %q is logged at %s, want WARN", line.msg(), line.level())
			}
		}
		events := seq.all()
		running := false
		for i, event := range events {
			switch {
			case event == "running":
				running = true
			case event == "mark" && running:
				if i < 1 || events[i-1] != "get" || (i > 1 && events[i-2] == "read") {
					t.Errorf("the write-back came after %v, want a read of the Sandbox alone after the Running patch", events[:i])
				}
			case event == "create" || event == "template" || event == "mark":
				if i < 2 || events[i-2] != "get" || events[i-1] != "read" {
					t.Errorf("the %s came after %v, want a read of the Sandbox and then of the record before it", event, events[:i])
				}
			}
		}
	}
	// launchAttempts is a launch of the issue of rootSpec over objects, whose record is P0 at 2,
	// each of whose requests of its own Sandbox (not its repository cache's) is recorded in seq as
	// its kind (a get, a create, a template, a mark, running, or another patch) and answered by
	// answer, by its order among its kind (from 1), or let through with false.
	launchAttempts := func(t *testing.T, objects []k8sruntime.Object, answer func(l *markLaunch, kind string, nth int) (bool, error)) (*markLaunch, *markSequence) {
		t.Helper()
		l := newMarkLaunch(t, rootSpec(t), objects)
		seq := &markSequence{}
		l.store.seq = seq
		l.record(p0(2))
		sent := map[string]int{}
		l.g.dyn.PrependReactor("*", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			kind, name := a.GetVerb(), ""
			switch typed := a.(type) {
			case k8stesting.CreateAction:
				if object, err := metaOf(typed.GetObject()); err == nil {
					name = object.GetName()
				}
			case k8stesting.PatchAction:
				name = typed.GetName()
				switch body := string(typed.GetPatch()); {
				case templatePatched(body):
					kind = "template"
				case markPatched(body):
					kind = "mark"
				case modePatchedBody(body, modeRunning):
					kind = "running"
				}
			case k8stesting.GetAction:
				name = typed.GetName()
			}
			if name != l.name {
				return false, nil, nil
			}
			seq.add(kind)
			sent[kind]++
			handled, err := answer(l, kind, sent[kind])
			return handled, nil, err
		})
		return l, seq
	}
	t.Run("the create answered 503, then a fresh create", func(t *testing.T) {
		t.Parallel()
		l, seq := launchAttempts(t, nil, func(_ *markLaunch, kind string, nth int) (bool, error) {
			if kind == "create" && nth == 1 {
				return true, apierrors.NewServiceUnavailable("the API server is shutting down")
			}
			return false, nil
		})
		l.run(t)
		launchCheck(t, l, seq, markOverloadedLine, markWrittenLine, fmt.Sprintf(markUnneededLine, 2))
		l.wantPod(t, true)
	})
	t.Run("the launch's template answered 504, then written again", func(t *testing.T) {
		t.Parallel()
		l, seq := launchAttempts(t, issueSeed(t, "", ""), func(_ *markLaunch, kind string, nth int) (bool, error) {
			if kind == "template" && nth == 1 {
				return true, timedOut()
			}
			return false, nil
		})
		l.run(t)
		launchCheck(t, l, seq, markOverloadedLine, markWrittenLine, fmt.Sprintf(markUnneededLine, 2))
		l.wantPod(t, true)
	})
	t.Run("the launch's step 2 answered 504, 504, then a failed test, then its own outcome", func(t *testing.T) {
		t.Parallel()
		failedTest := capturedAnswer(t, "test-failed-seq").statusError(t)
		l, seq := launchAttempts(t, issueSeed(t, "", ""), func(l *markLaunch, kind string, nth int) (bool, error) {
			if kind != "mark" {
				return false, nil
			}
			switch nth {
			case 1, 2:
				return true, timedOut()
			case 3:
				l.record(p0(4))
				if err := l.g.writeTemplateMark(l.name, gatewayClassHigh, "3"); err != nil {
					t.Errorf("set the template's mark: %v", err)
				}
				return true, failedTest
			}
			return false, nil
		})
		l.afterTemplate.arm()
		l.start(t)
		l.afterTemplate.awaitReached(t)
		l.awaitSuspendedReport(t)
		l.record(p0(3))
		l.afterTemplate.letGo()
		l.finish(t)
		launchCheck(t, l, seq, markWrittenLine, markOverloadedLine, markOverloadedLine, markRefusedLine, markWrittenLine, fmt.Sprintf(markUnneededLine, 4))
		l.wantTemplate(t, true, "4")
	})
	t.Run("the launch's write-back of its last pass's mark", func(t *testing.T) {
		t.Parallel()
		l, seq := launchAttempts(t, issueSeed(t, "", ""), func(*markLaunch, string, int) (bool, error) { return false, nil })
		l.beforeRunning.arm()
		l.start(t)
		l.beforeRunning.awaitReached(t)
		// The write-back is fenced to the resourceVersion of its read (markFence), since the template
		// the test leaves carries no counter, so the test waits for the controller stand-in's report
		// of the current generation (awaitSuspendedReport) before it takes the mark off;
		// setTemplateMark writes the tracker directly and leaves the generation as it is, so no report
		// follows it.
		l.awaitSuspendedReport(t)
		l.g.setTemplateMark(t, l.name, "", "")
		l.beforeRunning.letGo()
		l.finish(t)
		launchCheck(t, l, seq, markWrittenLine, fmt.Sprintf(markUnneededLine, 2), markWrittenLine)
		l.wantPod(t, true)
	})
}

// Each answer Kubernetes gave a mark patch on kind (testdata/patch-answers), returned by the rig's
// reactor as the error client-go makes of it, is read rightly by a row's write: a failed test after
// which the Sandbox read again has moved (another counter, another resourceVersion over a template
// with no counter, another uid) logs one Warn line with the mark's fields and the 422 answer and
// decides again at once, with no follow-up, its write then landing with its own line, or the
// Sandbox of another uid gone; a failed test over a Sandbox unchanged on that read, the admission
// policy's denial and the RBAC refusal each log one Warn line carrying Kubernetes' message and
// answer refused; a missing Sandbox ends as gone. The launch's steps 1 and 2 read each answer so
// too, a refusal ending the try with the refused-mark callback; and each answer to step 3's
// write-back, the failed test included, ends the try before any pod starts, with the callback and
// no read of the record after the launch's last pass.
func TestTheGatewayClassWriteReadsKubernetesAnswers(t *testing.T) {
	t.Parallel()
	const uid = "uid-sandbox-answers"
	for name, tc := range map[string]struct {
		answer  string
		counter string
		// move is what lands while the patch is out, before Kubernetes' answer.
		move    func(t *testing.T, g *rig, sandboxName string)
		outcome runtime.GatewayClassOutcome
		lines   []string
	}{
		"test-failed-seq, another counter": {answer: "test-failed-seq", counter: "1", move: func(t *testing.T, g *rig, name string) {
			g.store.setGatewayClass("LEGION-300", p0(3))
			g.setTemplateMark(t, name, "", "2")
		}, outcome: runtime.GatewayClassWritten, lines: []string{markRefusedLine, markWrittenLine}},
		"test-failed-resourceversion, another resourceVersion of a template with no counter": {answer: "test-failed-resourceversion", move: func(t *testing.T, g *rig, name string) {
			setResourceVersion(g, name, "rv-moved")
		}, outcome: runtime.GatewayClassWritten, lines: []string{markRefusedLine, markWrittenLine}},
		"test-failed-uid, another uid": {answer: "test-failed-uid", counter: "1", move: func(t *testing.T, g *rig, name string) {
			if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, name); err != nil {
				t.Error(err)
			}
			if err := g.dyn.Tracker().Create(sandboxGVR, markSandbox(t, name, "uid-sandbox-another", modeSuspended, issueLabelsOf("LEGION-300"), "", "1"), testNamespace); err != nil {
				t.Error(err)
			}
		}, outcome: runtime.GatewayClassGone, lines: []string{markRefusedLine, markGoneLine}},
		"test-failed-seq over a Sandbox unchanged": {answer: "test-failed-seq", counter: "1", outcome: runtime.GatewayClassRefused, lines: []string{markRefusedLine}},
		"admission-denied":                         {answer: "admission-denied", counter: "1", outcome: runtime.GatewayClassRefused, lines: []string{markRefusedLine}},
		"forbidden":                                {answer: "forbidden", counter: "1", outcome: runtime.GatewayClassRefused, lines: []string{markRefusedLine}},
		"not-found":                                {answer: "not-found", counter: "1", outcome: runtime.GatewayClassGone, lines: []string{markGoneLine}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs testlog.Buffer
			key, sandboxName, labels := markTargetOf(t, "issue")
			g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, "", tc.counter)}, withoutController(), withJSONLog(&logs))
			g.store.setGatewayClass(key, p0(2))
			answer := capturedAnswer(t, tc.answer)
			answered := false
			g.dyn.PrependReactor("patch", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
				if answered {
					return false, nil, nil
				}
				answered = true
				if tc.move != nil {
					tc.move(t, g, sandboxName)
				}
				return true, nil, answer.statusError(t)
			})
			got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key, SandboxUID: uid})
			if got.Outcome != tc.outcome {
				t.Fatalf("the write answered %+v, want %s", got, tc.outcome)
			}
			lines := markLines(t, &logs)
			var msgs []string
			for _, line := range lines {
				msgs = append(msgs, line.msg())
			}
			if !slices.Equal(msgs, tc.lines) {
				t.Fatalf("the write logged %v, want %q", lines, tc.lines)
			}
			if first := lines[0].msg(); first == markRefusedLine || tc.answer == "not-found" {
				var status metav1.Status
				if err := json.Unmarshal(answer.Body, &status); err != nil {
					t.Fatal(err)
				}
				level := "WARN"
				if first == markGoneLine {
					level = "INFO"
				}
				if lines[0].level() != level || lines[0].num("code") != float64(answer.Code) || !strings.Contains(lines[0].str("answer"), status.Message) ||
					lines[0].str("value") != gatewayClassHigh || lines[0].str("issue") != key || lines[0].str("sandbox") != sandboxName {
					t.Errorf("the %s line is %v, want the mark's fields and Kubernetes' %d answer %q", level, lines[0], answer.Code, status.Message)
				}
			}
			if tc.outcome == runtime.GatewayClassRefused && got.SandboxUID != uid {
				t.Errorf("the refusal names the uid %q, want the uid read, %s", got.SandboxUID, uid)
			}
		})
	}

	// A row's read of its Sandbox that Kubernetes refused, overloaded or not, or whose answer was
	// lost, answers refused for the uid the row names, so the outbox's follow-up comes at its fixed
	// pace, after one Warn line naming the target and the answer or error, and no patch is sent.
	for name, read := range map[string]func(t *testing.T) error{
		// The captured 429 is the API server's plain-text body, no Status, so the overloaded read is
		// client-go's error for a 429 with a Retry-After of one second.
		"too-many-requests": func(*testing.T) error {
			return apierrors.NewTooManyRequests("the server has received too many requests and has asked us to try again later", 1)
		},
		"forbidden": func(t *testing.T) error { return capturedAnswer(t, "forbidden").statusError(t) },
		"lost":      func(*testing.T) error { return errors.New("read tcp 10.0.0.1:443: connection reset by peer") },
	} {
		t.Run("the row's read of its Sandbox, "+name, func(t *testing.T) {
			t.Parallel()
			var logs testlog.Buffer
			key, sandboxName, labels := markTargetOf(t, "issue")
			g := newRig(t, []k8sruntime.Object{markSandbox(t, sandboxName, uid, modeSuspended, labels, "", "1")}, withoutController(), withJSONLog(&logs))
			g.store.setGatewayClass(key, p0(2))
			answer := read(t)
			g.dyn.PrependReactor("get", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
				return true, nil, answer
			})
			got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: key, SandboxUID: uid})
			if got != (runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: uid}) {
				t.Fatalf("the write answered %+v, want refused for %s", got, uid)
			}
			lines := markLines(t, &logs)
			if len(lines) != 1 || lines[0].msg() != markReadFailedLine || lines[0].level() != "WARN" || lines[0].str("sandbox") != sandboxName ||
				lines[0].str("uid") != uid || lines[0].str("issue") != key || !strings.Contains(lines[0].str("answer")+lines[0].str("error"), answer.Error()) {
				t.Errorf("the write logged %v, want one Warn line of the failed read naming %s, %s, %s and %q", lines, sandboxName, uid, key, answer.Error())
			}
			if writes := g.markWrites(sandboxName); len(writes) != 0 {
				t.Errorf("the write sent %d patches after a failed read, want none", len(writes))
			}
		})
	}

	type launchRow struct {
		answer string
		// counter is the template's counter where the row's patch is sent; move is what lands
		// while that patch is out, before Kubernetes' answer.
		counter string
		move    func(t *testing.T, l *markLaunch)
		// lands is whether the launch goes on to its pod; due is whether its try ends with the
		// refused-mark callback.
		lands, due bool
		lines      []string
	}
	anotherUID := func(t *testing.T, l *markLaunch) {
		if err := l.g.dyn.Tracker().Delete(sandboxGVR, testNamespace, l.name); err != nil {
			t.Error(err)
		}
		if err := l.g.dyn.Tracker().Create(sandboxGVR, markSandbox(t, l.name, "uid-sandbox-another", modeSuspended, issueLabelsOf(testTree), "", "1"), testNamespace); err != nil {
			t.Error(err)
		}
	}
	movedRV := func(_ *testing.T, l *markLaunch) { setResourceVersion(l.g, l.name, "rv-moved") }
	refusal := func(answer string) launchRow {
		return launchRow{answer: answer, counter: "1", due: true, lines: []string{markRefusedLine}}
	}
	steps := map[string]map[string]launchRow{
		"step 1": {
			"test-failed-seq, another counter": {answer: "test-failed-seq", counter: "1", lands: true, move: func(t *testing.T, l *markLaunch) {
				l.record(p0(3))
				if err := l.g.writeTemplateMark(l.name, "", "2"); err != nil {
					t.Errorf("set the template's mark: %v", err)
				}
			}, lines: []string{markRefusedLine, markWrittenLine, fmt.Sprintf(markUnneededLine, 3)}},
			"test-failed-resourceversion, another resourceVersion of a template with no counter": {answer: "test-failed-resourceversion", lands: true, move: movedRV,
				lines: []string{markRefusedLine, markWrittenLine, fmt.Sprintf(markUnneededLine, 2)}},
			"test-failed-uid, another uid":             {answer: "test-failed-uid", counter: "1", move: anotherUID, lines: []string{markRefusedLine, markGoneLine}},
			"test-failed-seq over a Sandbox unchanged": refusal("test-failed-seq"),
			"admission-denied":                         refusal("admission-denied"),
			"forbidden":                                refusal("forbidden"),
			"not-found":                                {answer: "not-found", counter: "1", lines: []string{markGoneLine}},
		},
		"step 2": {
			"test-failed-seq, another counter": {answer: "test-failed-seq", counter: "1", lands: true, move: func(t *testing.T, l *markLaunch) {
				l.record(p0(3))
				if err := l.g.writeTemplateMark(l.name, gatewayClassHigh, "2"); err != nil {
					t.Errorf("set the template's mark: %v", err)
				}
			}, lines: []string{markWrittenLine, markRefusedLine, markWrittenLine, fmt.Sprintf(markUnneededLine, 3)}},
			"test-failed-resourceversion, another resourceVersion of a template with no counter": {answer: "test-failed-resourceversion", lands: true, move: movedRV,
				lines: []string{markWrittenLine, markRefusedLine, markWrittenLine, fmt.Sprintf(markUnneededLine, 2)}},
			"test-failed-uid, another uid":             {answer: "test-failed-uid", counter: "1", move: anotherUID, lines: []string{markWrittenLine, markRefusedLine, markGoneLine}},
			"test-failed-seq over a Sandbox unchanged": {answer: "test-failed-seq", counter: "1", due: true, lines: []string{markWrittenLine, markRefusedLine}},
			"admission-denied":                         {answer: "admission-denied", counter: "1", due: true, lines: []string{markWrittenLine, markRefusedLine}},
			"forbidden":                                {answer: "forbidden", counter: "1", due: true, lines: []string{markWrittenLine, markRefusedLine}},
			"not-found":                                {answer: "not-found", counter: "1", lines: []string{markWrittenLine, markGoneLine}},
		},
		"step 3's write-back": {},
	}
	for _, answer := range []string{"test-failed-seq", "test-failed-resourceversion", "test-failed-uid", "admission-denied", "forbidden"} {
		steps["step 3's write-back"][answer] = launchRow{answer: answer, due: true, lines: []string{markWrittenLine, fmt.Sprintf(markUnneededLine, 1), markRefusedLine}}
	}
	steps["step 3's write-back"]["not-found"] = launchRow{answer: "not-found", lines: []string{markWrittenLine, fmt.Sprintf(markUnneededLine, 1), markGoneLine}}
	for step, rows := range steps {
		for name, tc := range rows {
			t.Run("the launch's "+step+", "+name, func(t *testing.T) {
				t.Parallel()
				// Step 1 writes the P0 record's mark at 2 over the template's counter; for step 2 and
				// the write-back it writes 1 over a template with none, step 2 then writes 2 over
				// step 1's 1, and the write-back writes 1 again over a removal of it.
				counter := tc.counter
				if step != "step 1" {
					counter = ""
				}
				l := newMarkLaunch(t, rootSpec(t), issueSeed(t, "", counter))
				l.record(p0(map[bool]int64{true: 2, false: 1}[step == "step 1"]))
				pick := templatePatched
				if step != "step 1" {
					pick = markPatched
				}
				answer := capturedAnswer(t, tc.answer)
				answered := answer.statusError(t)
				l.answerPatches(pick, func(nth int, _ k8stesting.Action) (bool, error) {
					if nth != 1 {
						return false, nil
					}
					if tc.move != nil {
						tc.move(t, l)
					}
					return true, answered
				})
				hold := map[string]*launchHold{"step 2": l.afterTemplate, "step 3's write-back": l.beforeRunning}[step]
				if hold != nil {
					hold.arm()
				}
				l.awaitSuspendedReport(t)
				l.start(t)
				if hold != nil {
					hold.awaitReached(t)
					l.awaitSuspendedReport(t)
					switch {
					case step == "step 3's write-back":
						l.g.setTemplateMark(t, l.name, "", "")
					case tc.counter == "":
						l.record(p0(2))
						l.g.setTemplateMark(t, l.name, gatewayClassHigh, "")
					default:
						l.record(p0(2))
					}
					hold.letGo()
				}
				err := l.wait(t)
				l.wantLines(t, tc.lines...)
				lines := markLines(t, l.logs)
				if refused := linesWith(lines, markRefusedLine); len(refused) > 0 {
					var status metav1.Status
					if err := json.Unmarshal(answer.Body, &status); err != nil {
						t.Fatal(err)
					}
					if refused[0].level() != "WARN" || refused[0].num("code") != float64(answer.Code) || !strings.Contains(refused[0].str("answer"), status.Message) ||
						refused[0].str("value") != gatewayClassHigh || refused[0].str("issue") != testTree {
						t.Errorf("the Warn line is %v, want the mark's fields and Kubernetes' %d answer %q", refused[0], answer.Code, status.Message)
					}
				}
				if tc.lands {
					if err != nil {
						t.Fatalf("the launch = %v, want its fresh write to land and the pod to start", err)
					}
					l.wantPod(t, true)
				} else {
					if err == nil {
						t.Fatal("the launch succeeded, want its try to end")
					}
					l.wantNoPodStarted(t)
				}
				calls := l.refused.all()
				if want := l.target(launchUID); tc.due && (len(calls) != 1 || calls[0] != want) {
					t.Errorf("the refused-mark callback was called with %+v, want once with %+v", calls, want)
				} else if !tc.due && len(calls) != 0 {
					t.Errorf("the refused-mark callback was called with %+v, want no call", calls)
				}
				if step == "step 3's write-back" {
					l.wantNoReadAfter(t, 2)
				}
			})
		}
	}
}

// The boot's scan (GatewayClassDifferences) lists the project's Sandboxes and pods through the API
// server and answers exactly the Sandboxes whose template's mark differs from what their target
// wants, each by its exact key where it has one (the label's, the record's, the stored claim's, the
// Secret's) and else by its name, each with the uid read, and the controller's at the boot's id. It
// logs the pod whose own label differs from its template's and writes nothing for it, finds a
// Sandbox the informer's cache does not hold yet, and leaves every record's counter as it was; the
// rows of the Sandboxes whose label or counter no write of their record put there raise their
// records past their templates when they run.
func TestTheBootFindsEveryGatewayClassDifferenceOfTheProject(t *testing.T) {
	t.Parallel()
	const boot int64 = 9
	var logs testlog.Buffer
	longRecord, longSpawn, longSecret := longKey("RECORDED", 302), longKey("ELSEWHERE", 303), longKey("SECRETED", 304)
	unmapped := longKey("NOWHERE", 305)
	type planted struct {
		name, uid      string
		labels         map[string]string
		mode           string
		label, counter string
	}
	issue := func(key, uid, label, counter string) planted {
		return planted{name: issueName(t, key), uid: uid, labels: issueLabelsOf(key), mode: modeSuspended, label: label, counter: counter}
	}
	cache := func(name, uid, label string) planted {
		return planted{name: name, uid: uid, labels: map[string]string{labelProject: testProject, labelCache: cacheMarker}, mode: modeRunning, label: label, counter: ""}
	}
	probe := func(name, uid, label string) planted {
		return planted{name: name, uid: uid, labels: map[string]string{labelProject: testProject, labelProbe: "image"}, mode: modeRunning, label: label}
	}
	sandboxes := []planted{
		issue("LEGION-301", "uid-301", "", ""),                // 1: P0 without the mark
		issue(longRecord, "uid-302", gatewayClassHigh, "1"),   // 2: P1 with it, a long key its record names
		issue(longSpawn, "uid-303", gatewayClassHigh, "0"),    // 3: an operator's spawn of another project's key, a claim and no record
		issue(longSecret, "uid-304", "", "2"),                 // 4: P0 without the mark, a long key its Secrets name
		issue(unmapped, "uid-305", gatewayClassHigh, ""),      // 5: nothing maps it to a key
		issue("LEGION-306", "uid-306", "", "2"),               // 6: P0, its label taken off, its counter the record's
		issue("LEGION-307", "uid-307", gatewayClassHigh, "2"), // 7: P1, a label put on, its counter the record's
		issue("LEGION-308", "uid-308", "", "5"),               // 8: P1 agreeing, its counter above the record's
		issue("LEGION-310", "uid-310", "", ""),                // an earlier release's P1, no mark and no counter
		issue("OTHER-311", "uid-311", gatewayClassHigh, "2"),  // a key with no record, marked at counter 2
		issue("LEGION-314", "uid-314", "", "1"),               // P1 agreeing, whose pod carries its own high
		cache("legion-legion-cache-acme-widgets-0a1b2c3d", "uid-cache-marked", gatewayClassHigh),
		cache("legion-legion-cache-acme-gadgets-4e5f6a7b", "uid-cache-unmarked", ""),
		probe(probeSandboxName, "uid-probe-marked", gatewayClassHigh),
		probe(probeSandboxName+"-0a1b2c3d", "uid-probe-unmarked", ""),
		{name: SandboxName(controllerToken), uid: "uid-controller", labels: controllerSandboxLabels(), mode: modeRunning, counter: "3"},
		{name: "legion-widgets-widgets-9", uid: "uid-widgets", labels: map[string]string{labelProject: "widgets", labelIssue: "WIDGETS-9"}, mode: modeRunning, label: gatewayClassHigh, counter: "1"},
	}
	objects := []k8sruntime.Object{
		podObject(issueName(t, "LEGION-314"), "uid-pod-314", "uid-314", map[string]string{
			labelProject: testProject, labelIssue: "LEGION-314", labelGatewayClass: gatewayClassHigh,
		}, runningStatus()),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: secretName(issueName(t, longSecret)), Namespace: testNamespace, Labels: issueLabelsOf(longSecret),
			Annotations:     map[string]string{annotationIssue: longSecret},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox", Name: issueName(t, longSecret), UID: "uid-304"}},
		}},
	}
	for _, p := range sandboxes {
		objects = append(objects, markSandbox(t, p.name, p.uid, p.mode, p.labels, p.label, p.counter))
	}
	late := issueName(t, "LEGION-315")
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	g := newRig(t, objects, withoutController(), withJSONLog(&logs), withHeldSandboxEvents(release, func(event watch.Event) bool {
		u, ok := event.Object.(*unstructured.Unstructured)
		return ok && u.GetName() == late
	}))
	if err := g.dyn.Tracker().Create(sandboxGVR, markSandbox(t, late, "uid-315", modeSuspended, issueLabelsOf("LEGION-315"), "", "1"), testNamespace); err != nil {
		t.Fatal(err)
	}
	records := map[string]runtime.GatewayClass{
		"LEGION-301": p0(1), longRecord: p1(1), longSecret: p0(2), "LEGION-306": p0(2), "LEGION-307": p1(2), "LEGION-308": p1(2),
		"LEGION-310": p1(1), "LEGION-314": p1(1), "LEGION-315": p0(1),
	}
	for key, record := range records {
		g.store.setGatewayClass(key, record)
	}
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{{Token: claim.Token("legion-legion-elsewhere-303-implementer"), Project: testProject, Issue: longSpawn}}
	g.store.mu.Unlock()
	if stored, err := g.r.storedSandbox(late); err != nil || stored != nil {
		t.Fatalf("the informer's cache holds %v (%v) before the scan, want no Sandbox %s yet", stored, err, late)
	}

	if err := g.r.SetGatewayClassBoot(boot); err != nil {
		t.Fatal(err)
	}
	got, err := g.r.GatewayClassDifferences(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []runtime.GatewayClassTarget{
		{Issue: "LEGION-301", SandboxUID: "uid-301"},
		{Issue: longRecord, SandboxUID: "uid-302"},
		{Issue: longSpawn, SandboxUID: "uid-303"},
		{Issue: longSecret, SandboxUID: "uid-304"},
		{Sandbox: issueName(t, unmapped), SandboxUID: "uid-305"},
		{Issue: "LEGION-306", SandboxUID: "uid-306"},
		{Issue: "LEGION-307", SandboxUID: "uid-307"},
		{Issue: "LEGION-308", SandboxUID: "uid-308"},
		{Issue: "OTHER-311", SandboxUID: "uid-311"},
		{Issue: "LEGION-315", SandboxUID: "uid-315"},
		{Sandbox: "legion-legion-cache-acme-widgets-0a1b2c3d", SandboxUID: "uid-cache-marked"},
		{Sandbox: probeSandboxName, SandboxUID: "uid-probe-marked"},
		{Controller: true, SandboxUID: "uid-controller"},
	}
	byString := func(a, b runtime.GatewayClassTarget) int {
		return strings.Compare(fmt.Sprintf("%+v", a), fmt.Sprintf("%+v", b))
	}
	slices.SortFunc(got, byString)
	slices.SortFunc(want, byString)
	if !slices.Equal(got, want) {
		t.Fatalf("the scan found\n%+v\nwant\n%+v", got, want)
	}
	if set := g.r.gatewayClassBoot.Load(); set != boot {
		t.Errorf("the scan set the boot id %d, want %d", set, boot)
	}
	for key, record := range records {
		if after, _ := g.store.GatewayClass(g.ctx, testProject, key); after != record {
			t.Errorf("the record of %s after the scan is %+v, want %+v as it was", key, after, record)
		}
	}
	if raised := g.store.gatewayClassRaises(); len(raised) != 0 {
		t.Errorf("the scan raised %+v, want no counter raised", raised)
	}
	for _, p := range sandboxes {
		if writes := g.markWrites(p.name); len(writes) != 0 {
			t.Errorf("the scan wrote %s: %v, want nothing", p.name, writes)
		}
	}
	for _, w := range g.writes() {
		if w.resource == "pods" {
			t.Errorf("the scan wrote %s", w)
		}
	}
	pods := linesWith(allLines(t, &logs), markPodLine)
	if len(pods) != 1 || pods[0].level() != "WARN" || pods[0].str("pod") != issueName(t, "LEGION-314") || pods[0].str("sandbox") != issueName(t, "LEGION-314") ||
		pods[0].str("podLabel") != `"high"` || pods[0].str("templateLabel") != "none" {
		t.Errorf("the scan logged %v of the pods, want one Warn line naming the pod, its Sandbox and both labels", pods)
	}

	for _, row := range []struct {
		key             string
		uid             string
		high            bool
		counter, record int64
	}{{"LEGION-306", "uid-306", true, 3, 3}, {"LEGION-307", "uid-307", false, 3, 3}, {"LEGION-308", "uid-308", false, 6, 6}} {
		if got := writeMarkOf(t, g, runtime.GatewayClassTarget{Issue: row.key, SandboxUID: row.uid}); got.Outcome != runtime.GatewayClassWritten {
			t.Fatalf("the row of %s answered %+v, want written", row.key, got)
		}
		if record, _ := g.store.GatewayClass(g.ctx, testProject, row.key); record.Seq != row.record {
			t.Errorf("the record of %s after its row is at %d, want raised past its template to %d", row.key, record.Seq, row.record)
		}
		wantTemplateMark(t, g, issueName(t, row.key), row.high, fmt.Sprint(row.counter))
	}
	if got := writeMarkOf(t, g, runtime.GatewayClassTarget{Controller: true, SandboxUID: "uid-controller"}); got.Outcome != runtime.GatewayClassWritten {
		t.Fatalf("the controller's row answered %+v, want written", got)
	}
	wantTemplateMark(t, g, SandboxName(controllerToken), true, fmt.Sprint(boot))

	t.Run("a long key no record and no claim holds is read from the Secret its Sandbox owns", func(t *testing.T) {
		t.Parallel()
		key := longKey("SPAWNED", 316)
		name := issueName(t, key)
		g := newRig(t, []k8sruntime.Object{
			markSandbox(t, name, "uid-316", modeSuspended, issueLabelsOf(key), gatewayClassHigh, "2"),
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
				Name: roleSecretName(name, claim.RoleArchitect), Namespace: testNamespace, Labels: issueLabelsOf(key),
				Annotations:     map[string]string{annotationIssue: key},
				OwnerReferences: []metav1.OwnerReference{{APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox", Name: name, UID: "uid-316"}},
			}},
		}, withoutController())
		if err := g.r.SetGatewayClassBoot(boot); err != nil {
			t.Fatal(err)
		}
		got, err := g.r.GatewayClassDifferences(g.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if want := []runtime.GatewayClassTarget{{Issue: key, SandboxUID: "uid-316"}}; !slices.Equal(got, want) {
			t.Fatalf("the scan found %+v, want %+v: the exact key the Secret carries", got, want)
		}
	})
}

// A hashed legion.dev/issue label maps to its exact long key through the project's shown claims
// alone (LongClaimIssues, dispatch://INFRA-8885 R1): a live claim's, and an over claim's (queued,
// its issue out of the workflow for good, the store's claims.over) while its tree lingers. An over
// claim of a tree whose linger ended is no shown claim, so its Sandbox maps through the key its own
// Secret carries, and one with no such Secret maps to no key. None of the four keys has a record,
// so no record maps them first.
func TestAHashedIssueLabelMapsThroughTheShownClaimsAndElseItsSecret(t *testing.T) {
	t.Parallel()
	const boot int64 = 9
	live, lingering, ended, unmapped := longKey("LIVE", 321), longKey("LINGERING", 322), longKey("ENDED", 323), longKey("ENDEDBARE", 324)
	sandboxes := map[string]string{live: "uid-321", lingering: "uid-322", ended: "uid-323", unmapped: "uid-324"}
	var objects []k8sruntime.Object
	for key, uid := range sandboxes {
		objects = append(objects, markSandbox(t, issueName(t, key), uid, modeSuspended, issueLabelsOf(key), gatewayClassHigh, "2"))
	}
	objects = append(objects, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: secretName(issueName(t, ended)), Namespace: testNamespace, Labels: issueLabelsOf(ended),
		Annotations:     map[string]string{annotationIssue: ended},
		OwnerReferences: []metav1.OwnerReference{{APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox", Name: issueName(t, ended), UID: "uid-323"}},
	}})
	g := newRig(t, objects, withoutController())
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{
		{Token: claim.Token("legion-live-321-implementer"), Project: testProject, Tree: live, Issue: live, State: supervise.StateIdle},
		{Token: claim.Token("legion-lingering-322-tester"), Project: testProject, Tree: lingering, Issue: lingering, State: supervise.StateQueued, Generation: 1},
		{Token: claim.Token("legion-ended-323-tester"), Project: testProject, Tree: ended, Issue: ended, State: supervise.StateQueued, Generation: 1},
		{Token: claim.Token("legion-endedbare-324-tester"), Project: testProject, Tree: unmapped, Issue: unmapped, State: supervise.StateQueued, Generation: 1},
	}
	g.store.over = map[claim.Token]bool{"legion-lingering-322-tester": true, "legion-ended-323-tester": true, "legion-endedbare-324-tester": true}
	g.store.shownTrees = map[string]bool{lingering: true}
	g.store.mu.Unlock()
	if err := g.r.SetGatewayClassBoot(boot); err != nil {
		t.Fatal(err)
	}
	got, err := g.r.GatewayClassDifferences(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []runtime.GatewayClassTarget{
		{Issue: live, SandboxUID: "uid-321"},
		{Issue: lingering, SandboxUID: "uid-322"},
		{Issue: ended, SandboxUID: "uid-323"},
		{Sandbox: issueName(t, unmapped), SandboxUID: "uid-324"},
	}
	byString := func(a, b runtime.GatewayClassTarget) int {
		return strings.Compare(fmt.Sprintf("%+v", a), fmt.Sprintf("%+v", b))
	}
	slices.SortFunc(got, byString)
	slices.SortFunc(want, byString)
	if !slices.Equal(got, want) {
		t.Fatalf("the scan found\n%+v\nwant\n%+v: the live and the lingering claim's keys from the shown claims, the ended tree's key from its Secret, and no key for the ended tree with none", got, want)
	}
	g.store.mu.Lock()
	reads := slices.Clone(g.store.read)
	g.store.mu.Unlock()
	reads = slices.DeleteFunc(reads, func(read string) bool { return !strings.HasPrefix(read, "LongClaimIssues(") })
	wantRead := fmt.Sprintf("LongClaimIssues(%s, %s, %s, %d)", testProject, testDispatchProject, rigNow.UTC().Format(time.RFC3339Nano), maxNameLength)
	if !slices.Equal(reads, []string{wantRead}) {
		t.Errorf("the scan read the shown claims' long keys as %v, want exactly [%s]", reads, wantRead)
	}
}

// markTargetOf is the key, the Sandbox's name and its labels of a target of the mark tests: "issue"
// (LEGION-300), "spawn" (OTHER-7, an operator's spawn of another project's key) or "controller".
func markTargetOf(t *testing.T, target string) (key, name string, labels map[string]string) {
	t.Helper()
	switch target {
	case "controller":
		return "", SandboxName(controllerToken), controllerSandboxLabels()
	case "spawn":
		key = "OTHER-7"
	default:
		key = "LEGION-300"
	}
	return key, issueName(t, key), issueLabelsOf(key)
}

// issueName is the Sandbox of key's claims in the test project (issueSandboxName).
func issueName(t *testing.T, key string) string {
	t.Helper()
	name, err := issueSandboxName(testProject, key)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

// issueLabelsOf are the labels an issue Sandbox of key in its own tree carries.
func issueLabelsOf(key string) map[string]string {
	return map[string]string{labelProject: testProject, labelTree: labelValue(key), labelIssue: labelValue(key)}
}

// controllerSandboxLabels are the labels the project controller's Sandbox carries.
func controllerSandboxLabels() map[string]string {
	return map[string]string{labelProject: testProject, labelRole: string(claim.RoleController)}
}

// longKey is an issue key of project past a label value's 63 characters, which its Sandbox's
// legion.dev/issue label holds hashed (labelValue).
func longKey(project string, number int) string {
	return fmt.Sprintf("%s%s-%d", project, strings.Repeat("LONG", 16), number)
}

// p0 and p1 are records of an own P0 and an own P1 at counter seq.
func p0(seq int64) runtime.GatewayClass {
	return runtime.GatewayClass{Recorded: true, High: true, Seq: seq, OwnPriority: "P0"}
}

func p1(seq int64) runtime.GatewayClass {
	return runtime.GatewayClass{Recorded: true, Seq: seq, OwnPriority: "P1"}
}

// The template label and annotations of a launch's own that every mark test's Sandbox carries
// beside the mark, which no write of the mark touches.
const (
	keptTemplateLabel = "example.com/kept"
	keptTemplateValue = "kept-label"
	keptTemplateShape = "shape-kept"
)

// markSandbox is a Sandbox name of uid in mode, labelled labels, whose pod template carries those
// labels and a label and a pod shape of a launch's own, and the gateway-class label (none where
// label is "") and counter annotation (none where counter is ""), at resourceVersion 1.
func markSandbox(t *testing.T, name, uid, mode string, labels map[string]string, label, counter string) *unstructured.Unstructured {
	t.Helper()
	u := sandboxObject(t, name, uid, mode, maps.Clone(labels))
	set := func(value string, path ...string) {
		if err := unstructured.SetNestedField(u.Object, value, append([]string{"spec", "podTemplate", "metadata"}, path...)...); err != nil {
			t.Fatal(err)
		}
	}
	set(keptTemplateValue, "labels", keptTemplateLabel)
	set(keptTemplateShape, "annotations", podShapeAnnotation)
	if label != "" {
		set(label, "labels", labelGatewayClass)
	}
	if counter != "" {
		set(counter, "annotations", gatewayClassSeqAnnotation)
	}
	return u
}

// setTemplateMark writes the gateway-class label (none where label is "") and counter (none where
// counter is "") on the template of the tracker's Sandbox name, under a new resourceVersion, as
// another writer's patch leaves it, failing t on its error: for the test's own goroutine.
func (g *rig) setTemplateMark(t *testing.T, name, label, counter string) {
	t.Helper()
	if err := g.writeTemplateMark(name, label, counter); err != nil {
		t.Fatal(err)
	}
}

// awaitSuspendedReport waits for the controller stand-in's report that the launch's Sandbox is
// Suspended at its current generation (reportSuspended; sandbox.condition reads a condition of the
// current generation alone). The stand-in writes that report once for each generation, at a new
// resourceVersion, so each write that changes the spec of a Suspended Sandbox is followed by one.
// A report landing between a write's read and its patch, or between a refused patch and its read
// again, would move the Sandbox under that write, so a test waits for it before it lets a launch's
// next fenced write go, or before the launch starts.
func (l *markLaunch) awaitSuspendedReport(t *testing.T) {
	t.Helper()
	l.g.eventually("the controller stand-in's report that "+l.name+" is Suspended", func() bool {
		s := l.g.sandbox(l.name)
		if s == nil {
			return false
		}
		c := s.condition(conditionSuspended)
		return c != nil && c.Status == metav1.ConditionTrue
	})
}

// writeTemplateMark is setTemplateMark answering its error: a reactor answers a launch's request on
// the launch's goroutine, off the test's, where a test cannot be failed with Fatal. It holds
// trackerEdits, so the controller stand-in's status report writes no stale copy over it.
func (g *rig) writeTemplateMark(name, label, counter string) error {
	g.trackerEdits.Lock()
	defer g.trackerEdits.Unlock()
	object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
	if err != nil {
		return err
	}
	u := object.(*unstructured.Unstructured).DeepCopy()
	for key, value := range map[string]string{"labels." + labelGatewayClass: label, "annotations." + gatewayClassSeqAnnotation: counter} {
		field, mark, _ := strings.Cut(key, ".")
		path := []string{"spec", "podTemplate", "metadata", field, mark}
		if value == "" {
			unstructured.RemoveNestedField(u.Object, path...)
		} else if err := unstructured.SetNestedField(u.Object, value, path...); err != nil {
			return err
		}
	}
	u.SetResourceVersion(nextRigVersion())
	return g.dyn.Tracker().Update(sandboxGVR, u, testNamespace)
}

// wantTemplateMark fails t unless the tracker's Sandbox name carries, on its template, the label
// high where high is set and no label of the key otherwise, the counter ("" for none), and the
// label and pod shape of the launch's own; and its own labels carry no mark.
func wantTemplateMark(t *testing.T, g *rig, name string, high bool, counter string) {
	t.Helper()
	s := g.sandbox(name)
	if s == nil {
		t.Fatalf("no Sandbox %s", name)
	}
	m := markOf(s)
	if m.high() != high || (!high && m.labelled) || m.seqText != counter || m.counted != (counter != "") {
		t.Errorf("the template of %s carries %+v, want high %t at counter %q", name, m, high, counter)
	}
	meta := s.Spec.PodTemplate.Metadata
	if meta.Labels[keptTemplateLabel] != keptTemplateValue || meta.Annotations[podShapeAnnotation] != keptTemplateShape {
		t.Errorf("the template of %s lost the launch's own label or pod shape: %+v", name, meta)
	}
	if _, marked := s.Labels[labelGatewayClass]; marked {
		t.Errorf("the Sandbox %s carries the mark among its own labels: %v", name, s.Labels)
	}
	if _, counted := s.Annotations[gatewayClassSeqAnnotation]; counted {
		t.Errorf("the Sandbox %s carries the counter among its own annotations: %v", name, s.Annotations)
	}
}

// wantOnlyTheMarkMoved fails t unless after is before with only its template's gateway-class label
// and counter, and the resourceVersion and generation a write moves, changed.
func wantOnlyTheMarkMoved(t *testing.T, before, after *sandbox) {
	t.Helper()
	strip := func(s *sandbox) map[string]any {
		u, err := encodeSandbox(*s)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range [][]string{
			{"metadata", "resourceVersion"}, {"metadata", "generation"},
			{"spec", "podTemplate", "metadata", "labels", labelGatewayClass},
			{"spec", "podTemplate", "metadata", "annotations", gatewayClassSeqAnnotation},
		} {
			unstructured.RemoveNestedField(u.Object, path...)
		}
		return u.Object
	}
	if b, a := strip(before), strip(after); !reflect.DeepEqual(b, a) {
		t.Errorf("the write changed more than the mark:\nbefore %v\nafter  %v", b, a)
	}
	if after.mode() != before.mode() {
		t.Errorf("the write moved the operatingMode from %s to %s", before.mode(), after.mode())
	}
}

// writeMarkOf is the runtime's write of target, failing t on its error.
func writeMarkOf(t *testing.T, g *rig, target runtime.GatewayClassTarget) runtime.GatewayClassWrite {
	t.Helper()
	got, err := g.r.WriteGatewayClass(g.ctx, target)
	if err != nil {
		t.Fatalf("WriteGatewayClass(%+v) = %v", target, err)
	}
	return got
}

// markWriting is a write of the mark running on a goroutine of its own (goWriteMark).
type markWriting struct {
	done chan struct{}
	got  runtime.GatewayClassWrite
	err  error
}

// goWriteMark starts the runtime's write of target on a goroutine of its own.
func goWriteMark(g *rig, target runtime.GatewayClassTarget) *markWriting {
	w := &markWriting{done: make(chan struct{})}
	go func() {
		defer close(w.done)
		w.got, w.err = g.r.WriteGatewayClass(g.ctx, target)
	}()
	return w
}

// wait is the write's answer once it returns, failing t on its error.
func (w *markWriting) wait(t *testing.T) runtime.GatewayClassWrite {
	t.Helper()
	testwait.Receive(t, "the write of the mark to return", w.done)
	if w.err != nil {
		t.Fatalf("WriteGatewayClass = %v", w.err)
	}
	return w.got
}

// withJSONLog has the runtime log at info and above to logs, one JSON object per line.
func withJSONLog(logs *testlog.Buffer) rigOption {
	return withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
}

// logLine is one line of a JSON log.
type logLine map[string]any

func (l logLine) msg() string   { s, _ := l["msg"].(string); return s }
func (l logLine) level() string { s, _ := l["level"].(string); return s }

// str is the line's field key as text, "" where it has none.
func (l logLine) str(key string) string {
	value, ok := l[key]
	if !ok {
		return ""
	}
	if s, isString := value.(string); isString {
		return s
	}
	return fmt.Sprint(value)
}

// num is the line's numeric field key, 0 where it has none.
func (l logLine) num(key string) float64 { n, _ := l[key].(float64); return n }

// allLines are logs' lines, decoded.
func allLines(t *testing.T, logs *testlog.Buffer) []logLine {
	t.Helper()
	var lines []logLine
	for _, text := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if text == "" {
			continue
		}
		var line logLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("a log line is no JSON: %q: %v", text, err)
		}
		lines = append(lines, line)
	}
	return lines
}

// markLines are logs' lines of the mark's writes (isMarkLine), in order.
func markLines(t *testing.T, logs *testlog.Buffer) []logLine {
	t.Helper()
	var lines []logLine
	for _, line := range allLines(t, logs) {
		if isMarkLine(line.msg()) {
			lines = append(lines, line)
		}
	}
	return lines
}

// unneededPrefix is the part of markUnneededLine before its counter.
var unneededPrefix = strings.TrimSuffix(markUnneededLine, "%d)")

// isMarkLine is whether msg is one of the eight lines an attempt of the mark's write ends in.
func isMarkLine(msg string) bool {
	switch msg {
	case markWrittenLine, markRefusedLine, markOverloadedLine, markLostLine, markGoneLine, markReadFailedLine, markRowEndedLine:
		return true
	}
	return strings.HasPrefix(msg, unneededPrefix)
}

// linesWith are the lines of lines whose message is msg.
func linesWith(lines []logLine, msg string) []logLine {
	var with []logLine
	for _, line := range lines {
		if line.msg() == msg {
			with = append(with, line)
		}
	}
	return with
}

// patchOps are the operations of a JSON patch body, failing t where it is none.
func patchOps(t *testing.T, body string) []jsonPatchOp {
	t.Helper()
	ops, ok := jsonPatchOf(body)
	if !ok {
		t.Fatalf("the patch %q is no JSON patch", body)
	}
	return ops
}

// patchTests are the paths a patch's test operations name, with their values.
func patchTests(ops []jsonPatchOp) map[string]any {
	tests := map[string]any{}
	for _, op := range ops {
		if op.Op == "test" {
			tests[op.Path] = op.Value
		}
	}
	return tests
}

// patchRemoves and patchAdds are the paths a patch's remove and add operations name, in order.
func patchRemoves(ops []jsonPatchOp) []string { return patchPaths(ops, "remove") }

func patchAdds(ops []jsonPatchOp) []string { return patchPaths(ops, "add") }

func patchPaths(ops []jsonPatchOp, kind string) []string {
	var paths []string
	for _, op := range ops {
		if op.Op == kind {
			paths = append(paths, op.Path)
		}
	}
	return paths
}

// staleStore answers its first read of a record with stale, as a read made before a change that
// committed since: the raise after it sees the store as it is.
type staleStore struct {
	*fakeStore
	once  sync.Once
	stale runtime.GatewayClass
}

func (s *staleStore) GatewayClass(ctx context.Context, project, issue string) (runtime.GatewayClass, error) {
	first := false
	s.once.Do(func() { first = true })
	if first {
		return s.stale, nil
	}
	return s.fakeStore.GatewayClass(ctx, project, issue)
}

// markSequence is the order in which a test's stand-ins saw a write's requests and its reads of the
// record.
type markSequence struct {
	mu     sync.Mutex
	events []string
}

func (s *markSequence) add(event string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

func (s *markSequence) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

// sequencedStore records each read of a record in seq.
type sequencedStore struct {
	*fakeStore
	seq *markSequence
}

func (s sequencedStore) GatewayClass(ctx context.Context, project, issue string) (runtime.GatewayClass, error) {
	s.seq.add("read")
	return s.fakeStore.GatewayClass(ctx, project, issue)
}

// applyMarkOps applies the add and remove operations of a mark patch body to stored, the httptest
// server's Sandbox, under a new resourceVersion. It answers its error rather than failing a test:
// the server's handler runs off the test's goroutine.
func applyMarkOps(stored *unstructured.Unstructured, body string) error {
	ops, ok := jsonPatchOf(body)
	if !ok {
		return fmt.Errorf("the patch %q is no JSON patch", body)
	}
	for _, op := range ops {
		path := strings.Split(strings.TrimPrefix(op.Path, "/"), "/")
		for i := range path {
			path[i] = strings.NewReplacer("~1", "/", "~0", "~").Replace(path[i])
		}
		switch op.Op {
		case "remove":
			unstructured.RemoveNestedField(stored.Object, path...)
		case "add":
			value := op.Value
			if m, ok := value.(map[string]any); ok {
				value = maps.Clone(m)
			}
			if err := unstructured.SetNestedField(stored.Object, value, path...); err != nil {
				return err
			}
		}
	}
	stored.SetResourceVersion(nextRigVersion())
	return nil
}

// mustDecode is u as a Sandbox.
func mustDecode(t *testing.T, u *unstructured.Unstructured) *sandbox {
	t.Helper()
	s, err := decodeSandbox(u)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// requestBody is req's body, failing t where it cannot be read.
func requestBody(t *testing.T, req *http.Request) string {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Error(err)
	}
	return string(body)
}
