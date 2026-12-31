package callerrecord

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// scriptedSource is a CallerSource whose callers a test sets by place.
type scriptedSource struct {
	mu      sync.Mutex
	callers map[string]runtime.Caller
	note    func(runtime.CallerEvent)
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
	defer s.mu.Unlock()
	c, ok := s.callers[place]
	return c, ok, nil
}

func (s *scriptedSource) Callers(context.Context) ([]runtime.Caller, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	listed := slices.Collect(maps.Values(s.callers))
	sort.Slice(listed, func(i, j int) bool { return listed[i].Place < listed[j].Place })
	return listed, nil
}

func (s *scriptedSource) WatchCallers(note func(runtime.CallerEvent)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note = note
}

// run sets the caller at its place and tells the watcher, as a runtime does when a pod starts.
func (s *scriptedSource) run(c runtime.Caller, ended runtime.CallerKey) {
	s.mu.Lock()
	s.callers[c.Place] = c
	note := s.note
	s.mu.Unlock()
	if note != nil {
		note(runtime.CallerEvent{Place: c.Place, Ended: ended})
	}
}

type fixedClasses map[string]runtime.GatewayClass

func (f fixedClasses) GatewayClass(_ context.Context, _, issue string) (runtime.GatewayClass, error) {
	return f[issue], nil
}

func (f fixedClasses) GatewayClasses(context.Context, string) (map[string]runtime.GatewayClass, error) {
	return maps.Clone(f), nil
}

func issueCaller(uid, issue string) runtime.Caller {
	return runtime.Caller{CallerKey: runtime.CallerKey{Issuer: testIssuer, UID: uid}, Place: "sandbox-" + issue, Issue: issue}
}

func newTestKeeper(t *testing.T, w *Writer, source runtime.CallerSource, classes Classes, every, retry time.Duration) *Keeper {
	t.Helper()
	k, err := New(Options{Writer: w, Source: source, Classes: classes, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ReconcileEvery: every, Retry: retry})
	if err != nil {
		t.Fatal(err)
	}
	return k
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
	if err := k.settle(ctx, first.Place, nil); err != nil {
		t.Fatal(err)
	}
	firstName := Name(testProject, testIssuer, first.UID)
	if cm, ok := readRecord(t, client, testNamespace, firstName); !ok || cm.Data["class"] != "high" || cm.Data["issue"] != "LEGION-208" {
		t.Fatalf("the first pod's record is %v, want a high record of LEGION-208", cm)
	}

	second := issueCaller("uid-pod-2", "LEGION-208")
	source.run(second, runtime.CallerKey{})
	// The event names the place alone, as an informer that missed the old pod's end does: the
	// keeper must still delete the record of the pod it placed there before.
	if err := k.settle(ctx, second.Place, []runtime.CallerKey{second.CallerKey}); err != nil {
		t.Fatal(err)
	}
	if _, ok := readRecord(t, client, testNamespace, firstName); ok {
		t.Error("the replaced pod's record still stands, want it deleted")
	}
	if cm, ok := readRecord(t, client, testNamespace, Name(testProject, testIssuer, second.UID)); !ok || cm.Data["uid"] != second.UID {
		t.Errorf("the new pod's record is %v, want it written even though an event named its key as ended", cm)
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

func TestAWriteThatFailsBringsThePassForward(t *testing.T) {
	t.Parallel()
	client := versioned(t)
	var refuse atomic.Bool
	client.PrependReactor("create", "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if refuse.CompareAndSwap(true, false) {
			return true, nil, apierrors.NewServiceUnavailable("the API server is busy")
		}
		return false, nil, nil
	})
	source := newScriptedSource()
	classes := fixedClasses{"LEGION-208": {Recorded: true, High: true}}
	k := newTestKeeper(t, newTestWriter(t, client), source, classes, time.Hour, 50*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		k.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	testwait.Eventually(t, "the keeper to watch its source and pass once", func() bool {
		source.mu.Lock()
		defer source.mu.Unlock()
		return source.note != nil && len(verbs(client, "list")) == 1
	})
	refuse.Store(true)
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
		if action.(k8stesting.CreateAction).GetObject().(*corev1.ConfigMap).Name == name {
			created++
		}
	}
	if created != 2 {
		t.Errorf("the record was created %d times, want the refused write and the pass's write", created)
	}
}
