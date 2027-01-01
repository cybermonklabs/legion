package callerrecord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	k8stesting "k8s.io/client-go/testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type scriptedSource struct {
	mu        sync.Mutex
	callers   []runtime.Caller
	err       error
	wake      func()
	onCallers func(call int)
	calls     int
}

func newScriptedSource(callers ...runtime.Caller) *scriptedSource {
	return &scriptedSource{callers: callers}
}

func (s *scriptedSource) Callers(context.Context) ([]runtime.Caller, error) {
	s.mu.Lock()
	s.calls++
	callers, err, hook, call := slices.Clone(s.callers), s.err, s.onCallers, s.calls
	s.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	return callers, err
}

func (s *scriptedSource) WatchCallers(wake func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wake = wake
}

func (s *scriptedSource) set(callers ...runtime.Caller) {
	s.mu.Lock()
	s.callers = callers
	wake := s.wake
	s.mu.Unlock()
	if wake != nil {
		wake()
	}
}

func (s *scriptedSource) listed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

type fixedClasses struct {
	mu      sync.Mutex
	classes map[string]runtime.GatewayClass
	err     error
	asked   [][]string
}

func newClasses(classes map[string]runtime.GatewayClass) *fixedClasses {
	return &fixedClasses{classes: classes}
}

func (c *fixedClasses) GatewayClassesOf(_ context.Context, project string, issues []string) (map[string]runtime.GatewayClass, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, slices.Clone(issues))
	if c.err != nil {
		return nil, c.err
	}
	if project != testProject {
		return nil, fmt.Errorf("asked for project %q, want %q", project, testProject)
	}
	read := map[string]runtime.GatewayClass{}
	for _, issue := range issues {
		if gc, ok := c.classes[issue]; ok {
			read[issue] = gc
		}
	}
	return read, nil
}

func (c *fixedClasses) setClass(issue string, gc runtime.GatewayClass) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.classes[issue] = gc
}

func (c *fixedClasses) reads() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

var (
	p0 = runtime.GatewayClass{Recorded: true, High: true}
	p2 = runtime.GatewayClass{Recorded: true}
)

func issueCaller(uid, issue string) runtime.Caller {
	return runtime.Caller{UID: uid, Issue: issue}
}

func controllerCaller(uid string) runtime.Caller {
	return runtime.Caller{UID: uid, Controller: true}
}

type clock struct {
	mu   sync.Mutex
	next time.Time
}

func newClock() *clock { return &clock{next: time.Date(2026, 12, 31, 5, 0, 0, 0, time.UTC)} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := c.next
	c.next = c.next.Add(time.Minute)
	return at
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) lines(t *testing.T, msg string) []map[string]any {
	t.Helper()
	b.mu.Lock()
	text := b.buf.String()
	b.mu.Unlock()
	var matched []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if line == "" {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if fields["msg"] == msg {
			matched = append(matched, fields)
		}
	}
	return matched
}

type rig struct {
	client  *kubefake.Clientset
	source  *scriptedSource
	classes *fixedClasses
	logs    *logBuffer
	k       *Keeper
}

func newRig(t *testing.T, client *kubefake.Clientset, source *scriptedSource, classes *fixedClasses, every, retry time.Duration) *rig {
	t.Helper()
	logs := &logBuffer{}
	k, err := New(Options{Writer: newTestWriter(t, client), Source: source, Issuer: testIssuer, Classes: classes,
		Log: slog.New(slog.NewJSONHandler(logs, nil)), Every: every, Retry: retry, Now: newClock().now})
	if err != nil {
		t.Fatal(err)
	}
	return &rig{client: client, source: source, classes: classes, logs: logs, k: k}
}

func (r *rig) start() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.k.Run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (r *rig) run(t *testing.T) {
	t.Helper()
	t.Cleanup(r.start())
}

func (r *rig) writes() []string {
	var written []string
	for _, action := range actions(r.client, "update") {
		written = append(written, action.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap).Data["callers"])
	}
	return written
}

func awaitTrue(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func wantObject(t *testing.T, client *kubefake.Clientset, callers, writtenAt string) {
	t.Helper()
	cm, ok := stored(client, testNamespace, testName)
	if !ok {
		t.Fatalf("no stored %s/%s", testNamespace, testName)
	}
	wantLabels := map[string]string{"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": "legion"}
	wantData := map[string]string{"callers": callers, "writtenAt": writtenAt}
	if cm.Name != testName || cm.Namespace != testNamespace || !maps.Equal(cm.Labels, wantLabels) || !maps.Equal(cm.Data, wantData) || cm.BinaryData != nil {
		t.Errorf("stored %s/%s labels %v data %v binaryData %v;\nwant %s/%s labels %v data %v and no binaryData",
			cm.Namespace, cm.Name, cm.Labels, cm.Data, cm.BinaryData, testNamespace, testName, wantLabels, wantData)
	}
}

func TestAPassListsEachRunningCallerWithItsClassAndIssue(t *testing.T) {
	t.Parallel()
	source := newScriptedSource(
		issueCaller("uid-4", "LEGION-4"),
		controllerCaller("uid-0"),
		issueCaller("uid-2", "LEGION-2"),
		issueCaller("uid-1", "LEGION-1"),
		issueCaller("uid-3", "LEGION-3"),
	)
	classes := newClasses(map[string]runtime.GatewayClass{
		"LEGION-1": p0,
		"LEGION-2": p2,
		"LEGION-3": {Recorded: true, High: false, Seq: 7},
	})
	r := newRig(t, versioned(t, deployed()), source, classes, time.Hour, time.Hour)
	if result := r.k.pass(context.Background()); result.absent != nil || result.err != nil || len(result.leftOut) > 0 {
		t.Fatalf("pass = %+v, want a clean pass", result)
	}
	wantObject(t, r.client, "["+entryJSON("uid-0", "high", "")+","+entryJSON("uid-1", "high", "LEGION-1")+","+
		entryJSON("uid-2", "normal", "LEGION-2")+","+entryJSON("uid-3", "normal", "LEGION-3")+","+
		entryJSON("uid-4", "normal", "LEGION-4")+"]", "2026-12-31T05:00:00Z")
	if got, want := r.classes.reads(), [][]string{{"LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4"}}; !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("store reads = %v, want one read of the running callers' issues alone %v", got, want)
	}
}

func TestAClassChangeAndBackRewritesTheSameCallersEntry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	classes := newClasses(map[string]runtime.GatewayClass{"LEGION-209": p2})
	r := newRig(t, versioned(t, deployed()), newScriptedSource(issueCaller("uid-pod-1", "LEGION-209")), classes, time.Hour, time.Hour)
	r.k.pass(ctx)
	classes.setClass("LEGION-209", p0)
	r.k.pass(ctx)
	classes.setClass("LEGION-209", p2)
	r.k.pass(ctx)
	normal, high := "["+entryJSON("uid-pod-1", "normal", "LEGION-209")+"]", "["+entryJSON("uid-pod-1", "high", "LEGION-209")+"]"
	if got, want := r.writes(), []string{normal, high, normal}; !slices.Equal(got, want) {
		t.Errorf("writes = %v, want %v", got, want)
	}
	wantObject(t, r.client, normal, "2026-12-31T05:02:00Z")
}

func TestAnEndedOrReplacedCallerIsAbsentFromTheNextList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	classes := newClasses(map[string]runtime.GatewayClass{"LEGION-1": p0, "LEGION-2": p2})
	source := newScriptedSource(issueCaller("uid-a", "LEGION-1"), issueCaller("uid-b", "LEGION-2"))
	r := newRig(t, versioned(t, deployed()), source, classes, time.Hour, time.Hour)
	r.k.pass(ctx)
	source.set(issueCaller("uid-a2", "LEGION-1"))
	r.k.pass(ctx)
	wantObject(t, r.client, "["+entryJSON("uid-a2", "high", "LEGION-1")+"]", "2026-12-31T05:01:00Z")
	source.set()
	r.k.pass(ctx)
	wantObject(t, r.client, "[]", "2026-12-31T05:02:00Z")
}

func TestAPassWithNoChangeStillWritesANewWrittenAt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t, versioned(t, deployed()), newScriptedSource(controllerCaller("uid-0")), newClasses(nil), time.Hour, time.Hour)
	r.k.pass(ctx)
	wantObject(t, r.client, "["+entryJSON("uid-0", "high", "")+"]", "2026-12-31T05:00:00Z")
	r.k.pass(ctx)
	wantObject(t, r.client, "["+entryJSON("uid-0", "high", "")+"]", "2026-12-31T05:01:00Z")
	if n := len(r.writes()); n != 2 {
		t.Errorf("%d writes for two passes, want 2: each pass writes, also when no entry differs", n)
	}
}

func TestAConflictStartsThePassAgainFromANewListOfTheCallers(t *testing.T) {
	t.Parallel()
	classes := newClasses(map[string]runtime.GatewayClass{"LEGION-1": p0, "LEGION-2": p2})
	source := newScriptedSource(issueCaller("uid-old", "LEGION-1"))
	client := versioned(t, deployed())
	var once sync.Once
	client.PrependReactor("update", "configmaps", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		once.Do(func() {
			overtake(t, client)
			source.mu.Lock()
			source.callers = []runtime.Caller{issueCaller("uid-new", "LEGION-2")}
			source.mu.Unlock()
		})
		return false, nil, nil
	})
	r := newRig(t, client, source, classes, time.Hour, time.Hour)
	if result := r.k.pass(context.Background()); result.absent != nil || result.err != nil {
		t.Fatalf("pass = %+v, want it to write after the conflict", result)
	}
	old, renewed := "["+entryJSON("uid-old", "high", "LEGION-1")+"]", "["+entryJSON("uid-new", "normal", "LEGION-2")+"]"
	if got, want := r.writes(), []string{old, renewed}; !slices.Equal(got, want) {
		t.Errorf("writes = %v, want the refused old list and then the new list %v", got, want)
	}
	if n := source.listed(); n != 2 {
		t.Errorf("the callers were listed %d times, want 2: the conflict starts the pass again from a new list", n)
	}
	if n := len(actions(client, "get")); n != 2 {
		t.Errorf("%d reads of the record, want 2: the second attempt writes at a new resourceVersion", n)
	}
	wantObject(t, client, renewed, "2026-12-31T05:01:00Z")
}

func TestAWriteByAnotherWriterDuringTheListMakesThePassStartAgain(t *testing.T) {
	t.Parallel()
	source := newScriptedSource(issueCaller("uid-1", "LEGION-1"))
	client := versioned(t, deployed())
	source.onCallers = func(call int) {
		if call == 1 {
			overtake(t, client)
		}
	}
	r := newRig(t, client, source, newClasses(map[string]runtime.GatewayClass{"LEGION-1": p0}), time.Hour, time.Hour)
	r.k.pass(context.Background())
	if got := len(r.writes()); got != 2 || source.listed() != 2 {
		t.Errorf("%d writes and %d lists, want 2 and 2: the write after a newer write is refused and the pass starts again", got, source.listed())
	}
}

func TestAPassThatConflictsEveryTimeFailsAfterAFewAttempts(t *testing.T) {
	t.Parallel()
	client := versioned(t, deployed())
	refuse(client, "update", apierrors.NewConflict(configMaps, testName, errors.New("modified")))
	r := newRig(t, client, newScriptedSource(controllerCaller("uid-0")), newClasses(nil), time.Hour, time.Hour)
	result := r.k.pass(context.Background())
	if !apierrors.IsConflict(result.err) {
		t.Errorf("pass = %+v, want it to fail with the conflict", result)
	}
	if n := len(r.writes()); n < 2 || n > 10 {
		t.Errorf("%d writes, want a few attempts (from 2 to 10), each from a new list", n)
	}
}

func TestAnIncompleteListIsWrittenAndTheRestReported(t *testing.T) {
	t.Parallel()
	source := newScriptedSource(issueCaller("uid-1", "LEGION-1"))
	source.err = fmt.Errorf("sandbox runtime: one Sandbox does not decode: %w", runtime.ErrCallersIncomplete)
	r := newRig(t, versioned(t, deployed()), source, newClasses(map[string]runtime.GatewayClass{"LEGION-1": p0}), time.Hour, time.Hour)
	result := r.k.pass(context.Background())
	if result.err != nil || len(result.leftOut) != 1 || !errors.Is(result.leftOut[0], runtime.ErrCallersIncomplete) {
		t.Errorf("pass = %+v, want a write with the incomplete list reported", result)
	}
	wantObject(t, r.client, "["+entryJSON("uid-1", "high", "LEGION-1")+"]", "2026-12-31T05:00:00Z")
}

func TestASourceOutOfStepOrAFailedStoreReadWritesNothing(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]func(*scriptedSource, *fixedClasses){
		"a source out of step": func(s *scriptedSource, _ *fixedClasses) {
			s.err = errors.New("sandbox runtime: the Sandbox and pod stores have not synced")
		},
		"a failed store read": func(_ *scriptedSource, c *fixedClasses) { c.err = errors.New("pool closed") },
	} {
		source := newScriptedSource(issueCaller("uid-1", "LEGION-1"))
		classes := newClasses(map[string]runtime.GatewayClass{"LEGION-1": p0})
		broken(source, classes)
		r := newRig(t, versioned(t, deployed()), source, classes, time.Hour, time.Hour)
		if result := r.k.pass(context.Background()); result.err == nil {
			t.Errorf("%s: pass = %+v, want one failure", name, result)
		}
		if n := len(r.writes()); n != 0 {
			t.Errorf("%s: %d writes, want none: a list the keeper could not see is not written", name, n)
		}
	}
}

func TestACallerWithNoEntryIsLeftOutAndOneLineNamesACountAndAtMostThreeErrors(t *testing.T) {
	t.Parallel()
	var callers []runtime.Caller
	for i := range 5 {
		callers = append(callers, runtime.Caller{UID: fmt.Sprintf("uid-odd-%d", i)})
	}
	callers = append(callers, controllerCaller("uid-0"))
	r := newRig(t, versioned(t, deployed()), newScriptedSource(callers...), newClasses(nil), time.Hour, time.Hour)
	r.k.next(r.k.pass(context.Background()))
	wantObject(t, r.client, "["+entryJSON("uid-0", "high", "")+"]", "2026-12-31T05:00:00Z")
	lines := r.logs.lines(t, leftOutLine)
	if len(lines) != 1 {
		t.Fatalf("%d left-out lines, want 1", len(lines))
	}
	if failed, errs := lines[0]["failed"], lines[0]["errors"].([]any); failed != float64(5) || len(errs) != 3 {
		t.Errorf("the line gives failed=%v and %d errors, want failed=5 and the first 3 errors", failed, len(errs))
	}
}

func TestAnEventOrAWakeWakesAPass(t *testing.T) {
	t.Parallel()
	source := newScriptedSource(issueCaller("uid-1", "LEGION-1"))
	r := newRig(t, versioned(t, deployed()), source, newClasses(map[string]runtime.GatewayClass{"LEGION-1": p2}), time.Hour, time.Hour)
	r.run(t)
	awaitTrue(t, "the boot's pass", func() bool { return len(r.writes()) == 1 })
	source.set(issueCaller("uid-1", "LEGION-1"), issueCaller("uid-2", "LEGION-1"))
	awaitTrue(t, "the pass the event wakes", func() bool { return len(r.writes()) == 2 })
	r.classes.setClass("LEGION-1", p0)
	r.k.Wake()
	awaitTrue(t, "the pass the wake wakes", func() bool { return len(r.writes()) == 3 })
	wantObject(t, r.client, "["+entryJSON("uid-1", "high", "LEGION-1")+","+entryJSON("uid-2", "high", "LEGION-1")+"]", "2026-12-31T05:02:00Z")
}

func TestAnEventDuringAPassWakesAnotherPassAfterIt(t *testing.T) {
	t.Parallel()
	source := newScriptedSource(issueCaller("uid-1", "LEGION-1"))
	source.onCallers = func(call int) {
		if call == 1 {
			source.set()
		}
	}
	r := newRig(t, versioned(t, deployed()), source, newClasses(map[string]runtime.GatewayClass{"LEGION-1": p0}), time.Hour, time.Hour)
	r.run(t)
	awaitTrue(t, "a pass after the event", func() bool {
		w := r.writes()
		return len(w) >= 2 && w[len(w)-1] == "[]"
	})
}

func TestAMissingObjectOrARefusedReadIsNotDeployedWithOneWarningAndPassesAtThePeriod(t *testing.T) {
	t.Parallel()
	for name, deploy := range map[string]func(*testing.T) *kubefake.Clientset{
		"no object": func(t *testing.T) *kubefake.Clientset { return versioned(t) },
		"a 403": func(t *testing.T) *kubefake.Clientset {
			c := versioned(t, deployed())
			refuse(c, "get", apierrors.NewForbidden(configMaps, testName, errors.New("no grant")))
			return c
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				client := deploy(t)
				source := newScriptedSource(issueCaller("uid-1", "LEGION-1"))
				r := newRig(t, client, source, newClasses(map[string]runtime.GatewayClass{"LEGION-1": p0}), 0, 0)
				stop := r.start()
				for range 630 {
					source.set(issueCaller("uid-1", "LEGION-1"))
					time.Sleep(time.Second)
				}
				stop()
				if reads := len(actions(client, "get")); reads != 11 {
					t.Errorf("%d reads in 10m30s with an event each second, want 11: one pass a minute, at 0 to 10 minutes", reads)
				}
				if n := len(r.logs.lines(t, notDeployedLine)); n != 1 {
					t.Errorf("%d not-deployed warnings, want 1", n)
				}
				if n, asked := source.listed(), len(r.classes.reads()); n != 0 || asked != 0 {
					t.Errorf("%d lists of the callers and %d store reads while the record is not deployed, want none", n, asked)
				}
				if n := len(r.writes()) + len(actions(client, "create")); n != 0 {
					t.Errorf("%d writes or creates, want none", n)
				}
			})
		})
	}
}

func TestAFailedPassWhileNotDeployedLogsNoSecondWarningAndNoDeployedLine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := versioned(t, deployed())
	var gets atomic.Int64
	client.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		switch gets.Add(1) {
		case 1, 3:
			return true, nil, apierrors.NewForbidden(configMaps, testName, errors.New("no grant"))
		case 2:
			return true, nil, apierrors.NewTimeoutError("the request timed out", 1)
		}
		return false, nil, nil
	})
	r := newRig(t, client, newScriptedSource(controllerCaller("uid-0")), newClasses(nil), time.Hour, time.Hour)
	for range 3 {
		r.k.next(r.k.pass(ctx))
	}
	if warned, deployedAgain, failed := len(r.logs.lines(t, notDeployedLine)), len(r.logs.lines(t, deployedLine)), len(r.logs.lines(t, passFailedLine)); warned != 1 || deployedAgain != 0 || failed != 1 {
		t.Fatalf("after a 403, a timeout and a 403: %d not-deployed warnings, %d deployed lines and %d failed-pass warnings; want 1, 0 and 1", warned, deployedAgain, failed)
	}
	r.k.next(r.k.pass(ctx))
	if n := len(r.logs.lines(t, deployedLine)); n != 1 || len(r.writes()) != 1 {
		t.Errorf("after a pass that wrote: %d deployed lines and %d writes, want 1 and 1", n, len(r.writes()))
	}
}

func TestNewRefusesAnEmptyIssuerOrOneWithWhitespace(t *testing.T) {
	t.Parallel()
	client := versioned(t, deployed())
	for _, issuer := range []string{"", " " + testIssuer, testIssuer + "\n"} {
		if _, err := New(Options{Writer: newTestWriter(t, client), Source: newScriptedSource(), Issuer: issuer, Classes: newClasses(nil)}); err == nil {
			t.Errorf("New with the issuer %q made a keeper, want a refusal", issuer)
		}
	}
	if _, err := New(Options{Writer: newTestWriter(t, client), Source: newScriptedSource(), Issuer: testIssuer, Classes: newClasses(nil)}); err != nil {
		t.Errorf("New with the issuer %q: %v, want a keeper", testIssuer, err)
	}
}

func TestTheRecordDeployedAgainIsWrittenWithOneInfoLine(t *testing.T) {
	t.Parallel()
	client := versioned(t)
	r := newRig(t, client, newScriptedSource(controllerCaller("uid-0")), newClasses(nil), 50*time.Millisecond, 10*time.Millisecond)
	r.run(t)
	awaitTrue(t, "the not-deployed warning", func() bool { return len(r.logs.lines(t, notDeployedLine)) == 1 })
	if err := client.Tracker().Add(deployed()); err != nil {
		t.Fatal(err)
	}
	awaitTrue(t, "the write once the record is deployed", func() bool { return len(r.writes()) >= 1 })
	awaitTrue(t, "the line that the record is deployed", func() bool { return len(r.logs.lines(t, deployedLine)) == 1 })
	if n := len(r.logs.lines(t, notDeployedLine)); n != 1 {
		t.Errorf("%d not-deployed warnings, want 1", n)
	}
}

func TestFailedPassesBackOffAndEventsDoNotBringThemForward(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		client := versioned(t, deployed())
		refuse(client, "update", apierrors.NewInternalError(errors.New("etcd")))
		source := newScriptedSource(controllerCaller("uid-0"))
		r := newRig(t, client, source, newClasses(nil), 0, 0)
		stop := r.start()
		for range 200 {
			source.set(controllerCaller("uid-0"))
			time.Sleep(time.Second)
		}
		stop()
		if passes := len(r.writes()); passes != 7 {
			t.Errorf("%d passes in 200s with an event each second, want 7: at 0, 5, 15, 35, 75, 135 and 195 seconds", passes)
		}
		lines := r.logs.lines(t, passFailedLine)
		if len(lines) != 7 {
			t.Fatalf("%d failed-pass warnings, want one for each of the 7 failed passes", len(lines))
		}
		for _, line := range lines {
			if errs := line["errors"].([]any); line["failed"] != float64(1) || len(errs) != 1 {
				t.Errorf("a warning gives failed=%v and %d errors, want the pass's one failure", line["failed"], len(errs))
			}
		}
	})
}

type hangingClient struct {
	*kubefake.Clientset
	hang *atomic.Bool
}

func (c hangingClient) CoreV1() corev1client.CoreV1Interface {
	return hangingCore{CoreV1Interface: c.Clientset.CoreV1(), hang: c.hang}
}

type hangingCore struct {
	corev1client.CoreV1Interface
	hang *atomic.Bool
}

func (c hangingCore) ConfigMaps(namespace string) corev1client.ConfigMapInterface {
	return hangingConfigMaps{ConfigMapInterface: c.CoreV1Interface.ConfigMaps(namespace), hang: c.hang}
}

type hangingConfigMaps struct {
	corev1client.ConfigMapInterface
	hang *atomic.Bool
}

func (c hangingConfigMaps) Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.ConfigMap, error) {
	if c.hang.Swap(false) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c.ConfigMapInterface.Get(ctx, name, opts)
}

func TestARequestThatHangsDoesNotLetTheRecordLapseAtTheGateway(t *testing.T) {
	t.Parallel()
	const gatewayCountsARecordFor = 3 * time.Minute
	synctest.Test(t, func(t *testing.T) {
		client := versioned(t, deployed())
		var mu sync.Mutex
		var writes []time.Time
		client.PrependReactor("update", "configmaps", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
			mu.Lock()
			defer mu.Unlock()
			writes = append(writes, time.Now())
			return false, nil, nil
		})
		hang := &atomic.Bool{}
		writer, err := NewWriter(hangingClient{Clientset: client, hang: hang}, testProject)
		if err != nil {
			t.Fatal(err)
		}
		logs := &logBuffer{}
		k, err := New(Options{Writer: writer, Source: newScriptedSource(controllerCaller("uid-0")), Issuer: testIssuer,
			Classes: newClasses(nil), Log: slog.New(slog.NewJSONHandler(logs, nil))})
		if err != nil {
			t.Fatal(err)
		}
		r := &rig{client: client, logs: logs, k: k}
		stop := r.start()
		synctest.Wait()
		hang.Store(true)
		time.Sleep(5 * time.Minute)
		stop()
		mu.Lock()
		defer mu.Unlock()
		if len(writes) < 3 {
			t.Fatalf("%d writes in 5 minutes with one read that hangs, want the first write and at least two after the hang", len(writes))
		}
		for i := 1; i < len(writes); i++ {
			if gap := writes[i].Sub(writes[i-1]); gap >= gatewayCountsARecordFor {
				t.Errorf("write %d came %s after the write before it, across a read that hung; the gateway counts a record for %s after its writtenAt", i+1, gap, gatewayCountsARecordFor)
			}
		}
		if lines := logs.lines(t, passFailedLine); len(lines) != 1 {
			t.Errorf("%d failed-pass warnings, want one, for the pass whose read hung", len(lines))
		}
	})
}
