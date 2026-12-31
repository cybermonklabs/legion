package callerrecord

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// scriptedSource is a CallerSource whose callers a test sets by place.
type scriptedSource struct {
	mu      sync.Mutex
	callers map[string]runtime.Caller
	note    func(runtime.CallerEvent)
	// callersErr is the error Callers returns with the callers; callerAtErr is CallerAt's.
	callersErr  error
	callerAtErr error
	// onCallers runs inside Callers after it took its list; onCallerAt inside CallerAt.
	onCallers  func()
	onCallerAt func(place string)
	// callersRead and callerAtRead count the calls.
	callersRead  int
	callerAtRead int
}

func newScriptedSource(callers ...runtime.Caller) *scriptedSource {
	s := &scriptedSource{callers: map[string]runtime.Caller{}}
	for _, c := range callers {
		s.callers[c.Place] = c
	}
	return s
}

func (s *scriptedSource) CallerPlace(target runtime.GatewayClassTarget) (string, error) {
	if target.Controller {
		return "controller", nil
	}
	if target.Issue == "" {
		return "", errors.New("no issue")
	}
	return "sandbox-" + target.Issue, nil
}

func (s *scriptedSource) CallerAt(_ context.Context, place string) (runtime.Caller, bool, error) {
	s.mu.Lock()
	s.callerAtRead++
	c, ok := s.callers[place]
	err, hook := s.callerAtErr, s.onCallerAt
	s.mu.Unlock()
	if hook != nil {
		hook(place)
	}
	if err != nil {
		return runtime.Caller{}, false, err
	}
	return c, ok, nil
}

func (s *scriptedSource) Callers(context.Context) ([]runtime.Caller, error) {
	s.mu.Lock()
	s.callersRead++
	listed := slices.Collect(maps.Values(s.callers))
	err, hook := s.callersErr, s.onCallers
	s.mu.Unlock()
	sort.Slice(listed, func(i, j int) bool { return listed[i].Place < listed[j].Place })
	if hook != nil {
		hook()
	}
	return listed, err
}

func (s *scriptedSource) WatchCallers(note func(runtime.CallerEvent)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note = note
}

func (s *scriptedSource) watched() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.note != nil
}

func (s *scriptedSource) reads() (callers, callerAt int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.callersRead, s.callerAtRead
}

// notify tells the watcher of an event, as a runtime's informer does.
func (s *scriptedSource) notify(e runtime.CallerEvent) {
	s.mu.Lock()
	note := s.note
	s.mu.Unlock()
	if note != nil {
		note(e)
	}
}

// run sets the caller at its place and tells the watcher, as a runtime does when a pod starts.
func (s *scriptedSource) run(c runtime.Caller, ended runtime.CallerKey) {
	s.mu.Lock()
	s.callers[c.Place] = c
	s.mu.Unlock()
	s.notify(runtime.CallerEvent{Place: c.Place, Ended: ended})
}

type fixedClasses map[string]runtime.GatewayClass

func (f fixedClasses) GatewayClass(_ context.Context, _, issue string) (runtime.GatewayClass, error) {
	return f[issue], nil
}

func (f fixedClasses) GatewayClassesOf(_ context.Context, _ string, issues []string) (map[string]runtime.GatewayClass, error) {
	known := map[string]runtime.GatewayClass{}
	for _, issue := range issues {
		if gc, ok := f[issue]; ok {
			known[issue] = gc
		}
	}
	return known, nil
}

// countingClasses is fixedClasses that counts its reads and keeps the issues each read named.
type countingClasses struct {
	known  fixedClasses
	mu     sync.Mutex
	asked  [][]string
	single int
}

func (c *countingClasses) GatewayClass(ctx context.Context, project, issue string) (runtime.GatewayClass, error) {
	c.mu.Lock()
	c.single++
	c.mu.Unlock()
	return c.known.GatewayClass(ctx, project, issue)
}

func (c *countingClasses) GatewayClassesOf(ctx context.Context, project string, issues []string) (map[string]runtime.GatewayClass, error) {
	c.mu.Lock()
	c.asked = append(c.asked, slices.Clone(issues))
	c.mu.Unlock()
	return c.known.GatewayClassesOf(ctx, project, issues)
}

func (c *countingClasses) reads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.single + len(c.asked)
}

// logLine is one line a recorder kept.
type logLine struct {
	level slog.Level
	msg   string
	attrs map[string]slog.Value
}

// recorder is a slog handler that keeps every line.
type recorder struct {
	mu    sync.Mutex
	lines []logLine
}

func (r *recorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	line := logLine{level: rec.Level, msg: rec.Message, attrs: map[string]slog.Value{}}
	rec.Attrs(func(a slog.Attr) bool {
		line.attrs[a.Key] = a.Value.Resolve()
		return true
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, line)
	return nil
}

func (r *recorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *recorder) WithGroup(string) slog.Handler      { return r }

func (r *recorder) at(level slog.Level) []logLine {
	r.mu.Lock()
	defer r.mu.Unlock()
	var lines []logLine
	for _, line := range r.lines {
		if line.level == level {
			lines = append(lines, line)
		}
	}
	return lines
}

func issueCaller(uid, issue string) runtime.Caller {
	return runtime.Caller{CallerKey: runtime.CallerKey{Issuer: testIssuer, UID: uid}, Place: "sandbox-" + issue, Issue: issue}
}

func recordData(uid, class, issue string) map[string]string {
	data := map[string]string{"issuer": testIssuer, "uid": uid, "class": class}
	if issue != "" {
		data["issue"] = issue
	}
	return data
}

func heldRecord(uid, class, issue string) *corev1.ConfigMap {
	cm := foreignRecord(Name(testProject, testIssuer, uid), testProject, testNamespace)
	cm.Data = recordData(uid, class, issue)
	return cm
}

func newTestKeeper(t *testing.T, w *Writer, source runtime.CallerSource, classes Classes, every, retry time.Duration) *Keeper {
	t.Helper()
	return newLoggedKeeper(t, w, source, classes, slog.NewTextHandler(io.Discard, nil), every, retry)
}

func newLoggedKeeper(t *testing.T, w *Writer, source runtime.CallerSource, classes Classes, log slog.Handler, every, retry time.Duration) *Keeper {
	t.Helper()
	k, err := New(Options{Writer: w, Source: source, Classes: classes, Log: slog.New(log), ReconcileEvery: every, Retry: retry})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// runKeeper runs k until the returned stop, or the test's end.
func runKeeper(t *testing.T, k *Keeper) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		k.Run(ctx)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(stop)
	return stop
}

func refuseWhile(client interface {
	PrependReactor(verb, resource string, reaction k8stesting.ReactionFunc)
}, verb string, refusing *atomic.Bool, err func(k8stesting.Action) error) {
	client.PrependReactor(verb, "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if refusing.Load() {
			return true, nil, err(action)
		}
		return false, nil, nil
	})
}

func createdName(action k8stesting.Action) string {
	return action.(k8stesting.CreateAction).GetObject().(*corev1.ConfigMap).Name
}

func TestASettleDeletesTheRecordOfTheCallerThatRanAtThePlaceBeforeAndWritesTheCurrentOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := versioned(t)
	w := newTestWriter(t, client)
	first := issueCaller("uid-pod-1", "LEGION-208")
	source := newScriptedSource(first)
	classes := fixedClasses{"LEGION-208": {Recorded: true, High: true}}
	k := newTestKeeper(t, w, source, classes, time.Hour, time.Hour)
	if errs, absent := k.settle(ctx, first.Place, nil); len(errs) > 0 || absent != nil {
		t.Fatal(errs, absent)
	}
	firstName := Name(testProject, testIssuer, first.UID)
	if cm, ok := readRecord(t, client, testNamespace, firstName); !ok || cm.Data["class"] != "high" || cm.Data["issue"] != "LEGION-208" {
		t.Fatalf("the first pod's record is %v, want a high record of LEGION-208", cm)
	}

	second := issueCaller("uid-pod-2", "LEGION-208")
	source.run(second, runtime.CallerKey{})
	// The event names the place alone, as an informer that missed the old pod's end does: the
	// keeper must still delete the record of the pod it placed there before.
	if errs, absent := k.settle(ctx, second.Place, []runtime.CallerKey{second.CallerKey}); len(errs) > 0 || absent != nil {
		t.Fatal(errs, absent)
	}
	if _, ok := readRecord(t, client, testNamespace, firstName); ok {
		t.Error("the replaced pod's record still stands, want it deleted")
	}
	if cm, ok := readRecord(t, client, testNamespace, Name(testProject, testIssuer, second.UID)); !ok || cm.Data["uid"] != second.UID {
		t.Errorf("the new pod's record is %v, want it written even though an event named its key as ended", cm)
	}
}

func TestASettleDeletesTheEndedCallersRecordsWhenTheSourceCannotTellWhoRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	placed := issueCaller("uid-pod-1", "LEGION-1")
	gone := runtime.CallerKey{Issuer: testIssuer, UID: "uid-pod-gone"}
	client := versioned(t, heldRecord(gone.UID, "high", "LEGION-1"))
	source := newScriptedSource(placed)
	k := newTestKeeper(t, newTestWriter(t, client), source, fixedClasses{"LEGION-1": {Recorded: true, High: true}}, time.Hour, time.Hour)
	if errs, absent := k.settle(ctx, placed.Place, nil); len(errs) > 0 || absent != nil {
		t.Fatal(errs, absent)
	}

	source.mu.Lock()
	source.callerAtErr = errors.New("the Sandbox informer is not in step")
	source.mu.Unlock()
	errs, absent := k.settle(ctx, placed.Place, []runtime.CallerKey{gone})
	if len(errs) != 1 || absent != nil {
		t.Errorf("the settle with no view = %v, %v; want the view's error alone", errs, absent)
	}
	if _, ok := readRecord(t, client, testNamespace, Name(testProject, testIssuer, gone.UID)); ok {
		t.Error("the record of a caller the source saw end stands, want it deleted without the view")
	}
	if _, ok := readRecord(t, client, testNamespace, Name(testProject, testIssuer, placed.UID)); !ok {
		t.Error("the settle with no view deleted the record of the caller placed there, which may still run")
	}
}

func TestAPassKeepsTheRecordOfARunningCallerWhoseRecordItCouldNotBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// A caller with no issue that is not the controller has no class the keeper can give it.
	odd := runtime.Caller{CallerKey: runtime.CallerKey{Issuer: testIssuer, UID: "uid-pod-9"}, Place: "sandbox-odd"}
	held := foreignRecord(Name(testProject, testIssuer, odd.UID), testProject, testNamespace)
	orphan := foreignRecord(Name(testProject, testIssuer, "uid-gone"), testProject, testNamespace)
	client := versioned(t, held, orphan)
	k := newTestKeeper(t, newTestWriter(t, client), newScriptedSource(odd), fixedClasses{}, time.Hour, time.Hour)
	if err := k.Reconcile(ctx); err == nil {
		t.Error("the pass over a caller with no class passed, want its error")
	}
	if _, ok := readRecord(t, client, testNamespace, held.Name); !ok {
		t.Error("the pass deleted the record of a caller that runs, want it kept")
	}
	if _, ok := readRecord(t, client, testNamespace, orphan.Name); ok {
		t.Error("the pass left the record of a caller that does not run, want it deleted")
	}
}

func TestAPassOverIncompleteCallersWritesTheirRecordsAndDeletesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	read := issueCaller("uid-pod-1", "LEGION-1")
	// The record of a caller in a Sandbox the source could not read.
	unseen := heldRecord("uid-pod-unseen", "high", "LEGION-2")
	client := versioned(t, unseen)
	source := newScriptedSource(read)
	source.callersErr = fmt.Errorf("sandbox runtime: one Sandbox does not decode: %w", runtime.ErrCallersIncomplete)
	k := newTestKeeper(t, newTestWriter(t, client), source, fixedClasses{"LEGION-1": {Recorded: true, High: true}}, time.Hour, time.Hour)
	if err := k.Reconcile(ctx); !errors.Is(err, runtime.ErrCallersIncomplete) {
		t.Errorf("the pass over incomplete callers = %v, want it to report them incomplete", err)
	}
	if cm, ok := readRecord(t, client, testNamespace, Name(testProject, testIssuer, read.UID)); !ok || !maps.Equal(cm.Data, recordData(read.UID, "high", "LEGION-1")) {
		t.Errorf("the record of the caller the source read is %v, want it written", cm)
	}
	if n := len(verbs(client, "delete")); n != 0 {
		t.Errorf("the pass over incomplete callers sent %d deletes, want none", n)
	}
	if _, ok := readRecord(t, client, testNamespace, unseen.Name); !ok {
		t.Error("the pass over incomplete callers deleted the record of a caller it could not see")
	}

	// The control: the same pass with every place read deletes that record.
	source.mu.Lock()
	source.callersErr = nil
	source.mu.Unlock()
	if err := k.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := readRecord(t, client, testNamespace, unseen.Name); ok {
		t.Error("a complete pass left the record of a caller that does not run, want it deleted")
	}
}

func TestAPassWritesFromItsListWithNoReadOfARecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	wrong := issueCaller("uid-pod-1", "LEGION-1")
	missing := issueCaller("uid-pod-2", "LEGION-2")
	wrongHeld := heldRecord(wrong.UID, "normal", "LEGION-1")
	orphanHeld := heldRecord("uid-pod-gone", "high", "LEGION-3")
	client := versioned(t, wrongHeld, orphanHeld)
	wrongAtList, _ := stored(client, testNamespace, wrongHeld.Name)
	orphanAtList, _ := stored(client, testNamespace, orphanHeld.Name)
	classes := fixedClasses{"LEGION-1": {Recorded: true, High: true}, "LEGION-2": {Recorded: true}}
	k := newTestKeeper(t, newTestWriter(t, client), newScriptedSource(wrong, missing), classes, time.Hour, time.Hour)
	client.ClearActions()
	if err := k.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if gets := len(verbs(client, "get")); gets != 0 {
		t.Errorf("the pass read %d records before it wrote them, want it to write from its list", gets)
	}
	if creates := verbs(client, "create"); len(creates) != 1 || createdName(creates[0]) != Name(testProject, testIssuer, missing.UID) {
		t.Errorf("the pass created %d records, want the missing caller's record alone", len(creates))
	}
	updates := verbs(client, "update")
	if len(updates) != 1 || updates[0].(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap).ResourceVersion != wrongAtList.ResourceVersion {
		t.Errorf("the pass sent updates %v, want one of the wrong record at its listed resourceVersion %s", updates, wrongAtList.ResourceVersion)
	}
	deletes := verbs(client, "delete")
	if len(deletes) != 1 {
		t.Fatalf("the pass sent %d deletes, want the orphan's alone", len(deletes))
	}
	if pre := deletes[0].(k8stesting.DeleteAction).GetDeleteOptions().Preconditions; pre == nil || pre.UID == nil || *pre.UID != orphanAtList.UID ||
		pre.ResourceVersion == nil || *pre.ResourceVersion != orphanAtList.ResourceVersion {
		t.Errorf("the orphan's delete carried preconditions %+v, want its listed UID %s and resourceVersion %s", pre, orphanAtList.UID, orphanAtList.ResourceVersion)
	}
	for name, want := range map[string]map[string]string{
		wrongHeld.Name: recordData(wrong.UID, "high", "LEGION-1"),
		Name(testProject, testIssuer, missing.UID): recordData(missing.UID, "normal", "LEGION-2"),
	} {
		if cm, ok := stored(client, testNamespace, name); !ok || !maps.Equal(cm.Data, want) {
			t.Errorf("the record %s is %v after the pass, want %v", name, cm, want)
		}
	}
	if _, ok := stored(client, testNamespace, orphanHeld.Name); ok {
		t.Error("the orphan's record stands after the pass")
	}
}

func TestAPassReadsTheStoreForTheRunningCallersIssuesAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	controller := runtime.Caller{CallerKey: runtime.CallerKey{Issuer: testIssuer, UID: "uid-controller"}, Place: "controller", Controller: true}
	second := issueCaller("uid-pod-2", "LEGION-2")
	first := issueCaller("uid-pod-1", "LEGION-1")
	firstAgain := issueCaller("uid-pod-3", "LEGION-1")
	firstAgain.Place = "sandbox-LEGION-1-again"
	callers := []runtime.Caller{controller, second, first, firstAgain}
	classes := &countingClasses{known: fixedClasses{
		"LEGION-1": {Recorded: true, High: true},
		"LEGION-2": {Recorded: true},
		"LEGION-9": {Recorded: true, High: true},
	}}
	client := versioned(t)
	k := newTestKeeper(t, newTestWriter(t, client), newScriptedSource(callers...), classes, time.Hour, time.Hour)
	if err := k.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, c := range callers {
		if !c.Controller {
			want = append(want, c.Issue)
		}
	}
	slices.Sort(want)
	want = slices.Compact(want)
	classes.mu.Lock()
	asked, single := slices.Clone(classes.asked), classes.single
	classes.mu.Unlock()
	if len(asked) != 1 || !slices.Equal(asked[0], want) || single != 0 {
		t.Errorf("the pass read the store for %v and %d single issues, want one read of the running callers' issues %v", asked, single, want)
	}
	for _, tc := range []struct {
		c    runtime.Caller
		data map[string]string
	}{
		{controller, recordData(controller.UID, "high", "")},
		{first, recordData(first.UID, "high", "LEGION-1")},
		{firstAgain, recordData(firstAgain.UID, "high", "LEGION-1")},
		{second, recordData(second.UID, "normal", "LEGION-2")},
	} {
		if cm, ok := stored(client, testNamespace, Name(testProject, testIssuer, tc.c.UID)); !ok || !maps.Equal(cm.Data, tc.data) {
			t.Errorf("the record of %s is %v, want %v", tc.c.UID, cm, tc.data)
		}
	}
}

func TestANoteSettlesBeforeTheCallerEventsQueuedBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, b, c := issueCaller("uid-pod-1", "LEGION-1"), issueCaller("uid-pod-2", "LEGION-2"), issueCaller("uid-pod-3", "LEGION-3")
	for _, tc := range []struct {
		name   string
		events []runtime.Caller
		noted  runtime.Caller
		want   []runtime.Caller
	}{
		{"a note of a place no event queued", []runtime.Caller{a, b}, c, []runtime.Caller{c, a, b}},
		{"a note of a place an event queued", []runtime.Caller{a, b, c}, c, []runtime.Caller{c, a, b}},
	} {
		client := versioned(t)
		k := newTestKeeper(t, newTestWriter(t, client), newScriptedSource(a, b, c), fixedClasses{}, time.Hour, time.Hour)
		k.due = time.Now().Add(time.Hour)
		for _, e := range tc.events {
			k.noteEvent(runtime.CallerEvent{Place: e.Place})
		}
		k.Note(runtime.GatewayClassTarget{Issue: tc.noted.Issue})
		k.drain(ctx)
		var got, want []string
		for _, action := range verbs(client, "create") {
			got = append(got, createdName(action))
		}
		for _, c := range tc.want {
			want = append(want, Name(testProject, testIssuer, c.UID))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: the records were created in the order %v, want the noted place first, then the events in order: %v", tc.name, got, want)
		}
	}
}

func TestAWriteThatFailsBringsThePassForward(t *testing.T) {
	t.Parallel()
	client := versioned(t)
	var refuseOnce atomic.Bool
	client.PrependReactor("create", "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if refuseOnce.CompareAndSwap(true, false) {
			return true, nil, apierrors.NewServiceUnavailable("the API server is busy")
		}
		return false, nil, nil
	})
	source := newScriptedSource()
	classes := fixedClasses{"LEGION-208": {Recorded: true, High: true}}
	k := newTestKeeper(t, newTestWriter(t, client), source, classes, time.Hour, 50*time.Millisecond)
	runKeeper(t, k)
	testwait.Eventually(t, "the keeper to watch its source and pass once", func() bool {
		return source.watched() && len(verbs(client, "list")) == 1
	})
	refuseOnce.Store(true)
	caller := issueCaller("uid-pod-1", "LEGION-208")
	source.run(caller, runtime.CallerKey{})
	name := Name(testProject, testIssuer, caller.UID)
	testwait.Eventually(t, "a pass a retry after the refused write to write the record", func() bool {
		cm, ok := readRecord(t, client, testNamespace, name)
		return ok && cm.Data["class"] == "high"
	})
	if n := len(verbs(client, "list")); n != 2 {
		t.Errorf("the keeper listed the records %d times, want the boot pass and the pass the failure brought forward", n)
	}
	var created int
	for _, action := range verbs(client, "create") {
		if createdName(action) == name {
			created++
		}
	}
	if created != 2 {
		t.Errorf("the record was created %d times, want the refused write and the pass's write", created)
	}
}

func TestAnEventDuringAPassIsSettledAfterThePass(t *testing.T) {
	t.Parallel()
	first := issueCaller("uid-pod-1", "LEGION-1")
	source := newScriptedSource(first)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	source.onCallers = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	client := versioned(t)
	k := newTestKeeper(t, newTestWriter(t, client), source, fixedClasses{}, time.Hour, time.Hour)
	runKeeper(t, k)
	testwait.Receive(t, "the boot pass to read the callers", entered)
	// The pass took its list of callers before this caller started, so only the settle of the
	// event can write its record: the next pass is an hour away.
	second := issueCaller("uid-pod-2", "LEGION-2")
	source.run(second, runtime.CallerKey{})
	close(release)
	testwait.Eventually(t, "the event during the pass to write its caller's record", func() bool {
		_, ok := stored(client, testNamespace, Name(testProject, testIssuer, second.UID))
		return ok
	})
	if n := len(verbs(client, "list")); n != 1 {
		t.Errorf("the keeper listed the records %d times, want the boot pass alone", n)
	}
	if _, ok := stored(client, testNamespace, Name(testProject, testIssuer, first.UID)); !ok {
		t.Error("the boot pass wrote no record of the caller it listed")
	}
}

func TestADuePassRunsBetweenDrainBatchesWhileEventsKeepArriving(t *testing.T) {
	t.Parallel()
	caller := issueCaller("uid-pod-1", "LEGION-1")
	source := newScriptedSource(caller)
	var streaming atomic.Bool
	// Each settle of the place queues the place again, so the queue never empties.
	source.onCallerAt = func(place string) {
		if streaming.Load() {
			source.notify(runtime.CallerEvent{Place: place})
		}
	}
	client := versioned(t)
	const every = 50 * time.Millisecond
	k := newTestKeeper(t, newTestWriter(t, client), source, fixedClasses{}, every, time.Hour)
	stop := runKeeper(t, k)
	testwait.Eventually(t, "the keeper to watch its source and pass once", func() bool {
		return source.watched() && len(verbs(client, "list")) == 1
	})
	streaming.Store(true)
	source.notify(runtime.CallerEvent{Place: caller.Place})
	_, settlesBefore := source.reads()
	testwait.WithinPolling(t, 10*time.Second, 5*time.Millisecond, "two passes to run while the events keep arriving", func() bool {
		return len(verbs(client, "list")) >= 3
	})
	_, settlesAtPasses := source.reads()
	testwait.Eventually(t, "the events to keep arriving after the passes", func() bool {
		_, settles := source.reads()
		return settles > settlesAtPasses
	})
	streaming.Store(false)
	stop()
	if settlesAtPasses <= settlesBefore {
		t.Errorf("the keeper settled the place %d times before the two passes, want the events to keep it busy", settlesAtPasses-settlesBefore)
	}
}

func TestARefusedListMakesThePassesComeAtThePeriodWithOneWarningAndOneInfoWhenItEnds(t *testing.T) {
	t.Parallel()
	caller := issueCaller("uid-pod-1", "LEGION-208")
	// The caller's record stands and is right, so the pass that finds the records deployed writes
	// nothing, and the one Info line is the line that says the records are deployed.
	client := versioned(t, heldRecord(caller.UID, "high", "LEGION-208"))
	var refusing atomic.Bool
	refusing.Store(true)
	refuseWhile(client, "list", &refusing, func(k8stesting.Action) error {
		return apierrors.NewForbidden(configMaps, "", errors.New("no RoleBinding for this project"))
	})
	source := newScriptedSource(caller)
	classes := &countingClasses{known: fixedClasses{"LEGION-208": {Recorded: true, High: true}}}
	logs := &recorder{}
	const every, retry, window = 100 * time.Millisecond, time.Millisecond, time.Second
	stop := runKeeper(t, newLoggedKeeper(t, newTestWriter(t, client), source, classes, logs, every, retry))
	testwait.Eventually(t, "the keeper to watch its source and try its first pass", func() bool {
		return source.watched() && len(verbs(client, "list")) >= 1
	})
	// An event while the records are not deployed costs no request and no line.
	source.notify(runtime.CallerEvent{Place: caller.Place})
	time.Sleep(window)
	// At the period: one pass at the start and one for each period of the window, and one more
	// for slack. A retry at the 1 ms Retry, or a backoff from it, would make more.
	passes := len(verbs(client, "list"))
	if limit := 2 + int(window/every); passes > limit || passes < 2 {
		t.Errorf("the keeper tried %d passes in %s while the list was refused, want between 2 and %d: one each %s", passes, window, limit, every)
	}
	if callers, callerAt := source.reads(); callers != 0 || callerAt != 0 {
		t.Errorf("the keeper read the callers %d times and a caller %d times while the list was refused, want none", callers, callerAt)
	}
	if reads := classes.reads(); reads != 0 {
		t.Errorf("the keeper read the store %d times while the list was refused, want none", reads)
	}
	if n := len(verbs(client, "get")) + len(verbs(client, "create")) + len(verbs(client, "update")) + len(verbs(client, "delete")); n != 0 {
		t.Errorf("the keeper sent %d record requests besides the list while the list was refused, want none", n)
	}
	if warns := logs.at(slog.LevelWarn); len(warns) != 1 {
		t.Errorf("the keeper warned %d times while the list was refused, want once as it started: %v", len(warns), warns)
	}
	if infos := logs.at(slog.LevelInfo); len(infos) != 0 {
		t.Errorf("the keeper logged %d Info lines while the list was refused, want none: %v", len(infos), infos)
	}

	refusing.Store(false)
	testwait.Eventually(t, "a pass to find the records deployed", func() bool {
		return classes.reads() > 0 && len(logs.at(slog.LevelInfo)) > 0
	})
	time.Sleep(3 * every)
	stop()
	if warns := logs.at(slog.LevelWarn); len(warns) != 1 {
		t.Errorf("the keeper warned %d times in all, want once: %v", len(warns), warns)
	}
	if infos := logs.at(slog.LevelInfo); len(infos) != 1 {
		t.Errorf("the keeper logged %d Info lines after the list passed, want one as the records came back: %v", len(infos), infos)
	}
	if n := len(verbs(client, "create")) + len(verbs(client, "update")) + len(verbs(client, "delete")); n != 0 {
		t.Errorf("the keeper sent %d writes for a record that stood right, want none", n)
	}
}

func TestRefusedCreatesBackThePassesOffAndEachWarningNamesACountAndAtMostThreeErrors(t *testing.T) {
	t.Parallel()
	var callers []runtime.Caller
	classes := fixedClasses{}
	for i := 1; i <= 5; i++ {
		issue := fmt.Sprintf("LEGION-%d", i)
		callers = append(callers, issueCaller(fmt.Sprintf("uid-pod-%d", i), issue))
		classes[issue] = runtime.GatewayClass{Recorded: true, High: true}
	}
	client := versioned(t)
	refusing := &atomic.Bool{}
	refusing.Store(true)
	// The admission policy's refusal: 422 Invalid, which says nothing of the records' deployment.
	refuseWhile(client, "create", refusing, func(action k8stesting.Action) error {
		return apierrors.NewInvalid(schema.GroupKind{Kind: "ConfigMap"}, createdName(action), nil)
	})
	logs := &recorder{}
	const every, retry, window = 400 * time.Millisecond, 5 * time.Millisecond, 1200 * time.Millisecond
	stop := runKeeper(t, newLoggedKeeper(t, newTestWriter(t, client), newScriptedSource(callers...), classes, logs, every, retry))
	time.Sleep(window)
	passes := len(verbs(client, "list"))
	stop()
	// A backoff that doubles from Retry up to the period: one pass for each doubling until the
	// wait reaches the period, then one each period of the window, one at the start and one for
	// slack. A constant retry would make window/retry passes, here 240.
	limit := 2 + int(window/every)
	for wait := retry; wait < every; wait *= 2 {
		limit++
	}
	if passes > limit || passes < 4 {
		t.Errorf("the keeper made %d passes in %s while every create was refused, want between 4 and %d", passes, window, limit)
	}
	names := map[string]bool{}
	for _, c := range callers {
		names[Name(testProject, testIssuer, c.UID)] = true
	}
	warns := logs.at(slog.LevelWarn)
	if len(warns) == 0 || len(warns) > passes {
		t.Errorf("the keeper warned %d times in %d passes, want at most one warning for each failed pass", len(warns), passes)
	}
	for _, line := range warns {
		failed, ok := line.attrs["failed"]
		if !ok || failed.Kind() != slog.KindInt64 || failed.Int64() != int64(len(callers)) {
			t.Errorf("a warning gives the count %v, want %d refused writes: %v", failed, len(callers), line)
		}
		shown, ok := line.attrs["errors"]
		errs, isList := shown.Any().([]string)
		if !ok || !isList || len(errs) != 3 {
			t.Errorf("a warning names the errors %v, want the first 3 of %d: %v", shown, len(callers), line)
			continue
		}
		for _, err := range errs {
			var named int
			for name := range names {
				if strings.Contains(err, name) {
					named++
				}
			}
			if named != 1 {
				t.Errorf("a warning's error %q names %d refused records, want one", err, named)
			}
		}
	}
}

func TestACreateInAMissingNamespaceCountsAsRecordsNotDeployed(t *testing.T) {
	t.Parallel()
	callers := []runtime.Caller{issueCaller("uid-pod-1", "LEGION-1"), issueCaller("uid-pod-2", "LEGION-2"), issueCaller("uid-pod-3", "LEGION-3")}
	client := versioned(t)
	refusing := &atomic.Bool{}
	refusing.Store(true)
	refuseWhile(client, "create", refusing, func(k8stesting.Action) error { return apierrors.NewNotFound(namespaces, testNamespace) })
	source := newScriptedSource(callers...)
	logs := &recorder{}
	const every, retry, window = 100 * time.Millisecond, time.Millisecond, time.Second
	stop := runKeeper(t, newLoggedKeeper(t, newTestWriter(t, client), source, fixedClasses{}, logs, every, retry))
	testwait.Eventually(t, "the keeper to watch its source and try its first pass", func() bool {
		return source.watched() && len(verbs(client, "create")) >= 1
	})
	// An event while the records are not deployed costs no request: a settle would read first.
	source.notify(runtime.CallerEvent{Place: callers[0].Place})
	time.Sleep(window)
	stop()
	passes, creates := len(verbs(client, "list")), len(verbs(client, "create"))
	if limit := 2 + int(window/every); passes > limit || passes < 2 {
		t.Errorf("the keeper made %d passes in %s while the namespace was missing, want between 2 and %d: one each %s", passes, window, limit, every)
	}
	if creates > passes {
		t.Errorf("the keeper tried %d creates in %d passes, want the first refusal to end each pass", creates, passes)
	}
	if gets := len(verbs(client, "get")); gets != 0 {
		t.Errorf("the keeper read %d records while the namespace was missing, want no settle of the event", gets)
	}
	if warns := logs.at(slog.LevelWarn); len(warns) != 1 {
		t.Errorf("the keeper warned %d times while the namespace was missing, want once as it started: %v", len(warns), warns)
	}
}

func TestAPassRewritesARecordThatCarriesMetadataBeyondTheContract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	classes := fixedClasses{}
	var callers []runtime.Caller
	var held []k8sruntime.Object
	want := map[string]map[string]string{}
	for i, extra := range extras {
		issue := fmt.Sprintf("LEGION-%d", i+1)
		classes[issue] = runtime.GatewayClass{Recorded: true, High: true}
		// One caller whose record is right but for the extra, so the extra alone makes the pass
		// write it; one whose class is wrong too, so the pass writes it in any case and must not
		// carry the extra over.
		for _, class := range []string{"high", "normal"} {
			c := issueCaller(fmt.Sprintf("uid-pod-%d-%s", i+1, class), issue)
			c.Place = "sandbox-" + issue + "-" + class
			callers = append(callers, c)
			cm := heldRecord(c.UID, class, issue)
			extra.add(cm)
			held = append(held, cm)
			want[cm.Name] = recordData(c.UID, "high", issue)
		}
	}
	client := versioned(t, held...)
	k := newTestKeeper(t, newTestWriter(t, client), newScriptedSource(callers...), classes, time.Hour, time.Hour)
	client.ClearActions()
	if err := k.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if updates := len(verbs(client, "update")); updates != len(want) {
		t.Errorf("the pass sent %d updates, want one for each of the %d records that carry more than the contract", updates, len(want))
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		cm, ok := stored(client, testNamespace, name)
		if !ok {
			t.Errorf("the record %s is gone after the pass, want it rewritten", name)
			continue
		}
		if wrong := contractShape(cm, want[name]); wrong != "" {
			t.Errorf("after the pass the record %s has %s", name, wrong)
		}
	}
}

func TestAnIssueRecordedButNotHighGetsANormalRecordWithItsIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	normal := issueCaller("uid-pod-1", "LEGION-5")
	// The control: the same keeper gives an issue that is recorded and high a high record.
	high := issueCaller("uid-pod-2", "LEGION-6")
	classes := fixedClasses{"LEGION-5": {Recorded: true}, "LEGION-6": {Recorded: true, High: true}}
	wants := []struct {
		c    runtime.Caller
		data map[string]string
	}{
		{normal, recordData(normal.UID, "normal", "LEGION-5")},
		{high, recordData(high.UID, "high", "LEGION-6")},
	}
	// A settle reads one issue's class; a pass reads the running callers' classes at once.
	for _, way := range []struct {
		name  string
		write func(*Keeper) error
	}{
		{"a settle", func(k *Keeper) error {
			for _, want := range wants {
				if errs, absent := k.settle(ctx, want.c.Place, nil); len(errs) > 0 || absent != nil {
					return errors.Join(append(errs, absent)...)
				}
			}
			return nil
		}},
		{"a pass", func(k *Keeper) error { return k.Reconcile(ctx) }},
	} {
		client := versioned(t)
		k := newTestKeeper(t, newTestWriter(t, client), newScriptedSource(normal, high), classes, time.Hour, time.Hour)
		if err := way.write(k); err != nil {
			t.Fatalf("%s: %v", way.name, err)
		}
		for _, want := range wants {
			if cm, ok := stored(client, testNamespace, Name(testProject, testIssuer, want.c.UID)); !ok || !maps.Equal(cm.Data, want.data) {
				t.Errorf("%s: the record of %s is %v, want %v", way.name, want.c.Issue, cm, want.data)
			}
		}
	}
}
