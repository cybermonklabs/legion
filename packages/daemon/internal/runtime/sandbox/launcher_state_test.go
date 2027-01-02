package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func runtimeOfARunningPod(t *testing.T) *Runtime {
	t.Helper()
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "root", UID: "pod"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	r := &Runtime{
		namespace: testNamespace, launchers: testLaunchers(), bootTimeout: 5 * time.Second, terminationGrace: time.Second,
		clock: clock.Real(), changed: make(chan struct{}), pods: cache.NewSharedIndexInformer(nil, pod, 0, nil),
	}
	if err := r.pods.GetStore().Add(pod); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestArchitectCleanupRetriesPastCachedStopRefusals(t *testing.T) {
	t.Parallel()
	r := runtimeOfARunningPod(t)
	connect := func() (*launcherconn.Session, *shimwire.Reader, *shimwire.Writer) {
		session := r.launchers.Accept(rootToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
		server, peer := net.Pipe()
		t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
		if err := peer.SetDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
			t.Fatal(err)
		}
		go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		reader, writer := shimwire.NewReader(peer), shimwire.NewWriter(peer)
		if err := writer.WriteFrame(launcherFirstState(7)); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the launcher to report generation 7", func() bool {
			state, ready := r.launchers.State(rootToken, "pod")
			return ready && state.Child != nil && state.Child.Generation == 7
		})
		return session, reader, writer
	}
	session, reader, writer := connect()
	ctx := t.Context()
	retry := r.retryIssuedStop(rootToken, "root", "pod", 7)
	cached := map[string]shimwire.LauncherStopResult{}
	for attempt := 1; attempt <= 3; attempt++ {
		stopped := make(chan error, 1)
		go func() {
			if attempt == 1 {
				stopped <- r.stopIssuedChild(ctx, rootToken, "root", "pod", 7, errors.New("lost Start reply"))
				return
			}
			stopped <- retry(ctx)
		}()
		line, err := reader.ReadLine()
		if err != nil {
			t.Fatal(err)
		}
		frame, err := shimwire.Decode(line)
		stop, ok := frame.(shimwire.LauncherStop)
		if err != nil || !ok || stop.Generation != 7 || stop.GraceMs != 1000 || stop.ID == "" {
			t.Fatalf("attempt %d sent %+v, %v, want a stop of generation 7", attempt, frame, err)
		}
		reply, seen := cached[stop.ID]
		if !seen {
			reply = shimwire.LauncherStopResult{ID: stop.ID, OK: attempt == 3}
			if !reply.OK {
				reply.Error = "the generation did not exit"
			}
			cached[stop.ID] = reply
		}
		if err := writer.WriteFrame(reply); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the generation stop", stopped); (err == nil) != (attempt == 3) || seen {
			t.Fatalf("attempt %d returned %v, reused a cached refusal %t", attempt, err, seen)
		}
		if attempt == 1 {
			session.Close()
			_, reader, writer = connect()
		}
	}
	state, connected := r.launchers.State(rootToken, "pod")
	if !connected || state.Child != nil || state.LastExit == nil || state.LastExit.Generation != 7 {
		t.Fatalf("launcher state after the confirmed stop = %+v, connected %t", state, connected)
	}
	if r.launchers.NativeScopeEnded(rootToken, "pod", 7, false) {
		t.Fatal("the successful stop reply was mistaken for a native scope observation")
	}
	if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 7}}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launcher reports generation 7 drained", func() bool {
		return r.launchers.NativeScopeEnded(rootToken, "pod", 7, false)
	})
	if r.launchers.NativeScopeEnded(rootToken, "replacement", 7, false) || r.launchers.NativeScopeEnded(rootToken, "pod", 8, false) {
		t.Fatal("the launcher reported a drain for another pod or generation")
	}
}

func TestTheStopOfAnUnansweredStartWaitsForItsLauncherUntilLaunchersCanNoLongerConnect(t *testing.T) {
	t.Parallel()
	t.Run("a launcher that connects after the launch and the daemon's supervision ended gets the stop", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			supervising, halt := context.WithCancel(context.Background())
			halt()
			launchersClosed := make(chan struct{})
			r := runtimeOfARunningPod(t)
			r.lifetime, r.launchersClosed = supervising, launchersClosed
			stopped := stopUnansweredStart(r)
			synctest.Wait()
			stillStopping(t, stopped, "before any launcher connected, while launchers can still connect")

			answer := make(chan struct{})
			stops := heldStops(t, r, answer)
			select {
			case <-stops:
			case err := <-stopped:
				t.Fatalf("the stop returned %v without reaching the launcher that connected", err)
			}
			close(launchersClosed)
			synctest.Wait()
			stillStopping(t, stopped, "before its launcher answered the stop it was sent")
			close(answer)
			if err := <-stopped; err != nil {
				t.Fatalf("stopIssuedChild = %v, want nil once its launcher answered the stop of generation 7", err)
			}
		})
	})
	t.Run("the wait for a launcher ends once launchers can no longer connect", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			launchersClosed := make(chan struct{})
			r := runtimeOfARunningPod(t)
			r.launchersClosed = launchersClosed
			stopped := stopUnansweredStart(r)
			synctest.Wait()
			stillStopping(t, stopped, "while launchers can still connect")

			close(launchersClosed)
			synctest.Wait()
			select {
			case err := <-stopped:
				if err == nil || !strings.Contains(err.Error(), "stop generation 7, which its unanswered Start may have begun") ||
					!strings.Contains(err.Error(), "did not connect") || !errors.Is(err, context.Canceled) {
					t.Fatalf("stopIssuedChild = %v, want the stop of generation 7 failed as no launcher connected", err)
				}
			default:
				t.Errorf("the stop still waits for a launcher after launchers can no longer connect, up to its bound of %v", r.bootTimeout+r.terminationGrace)
				<-stopped
			}
		})
	})
}

func stopUnansweredStart(r *Runtime) <-chan error {
	launch, endLaunch := context.WithCancel(context.Background())
	endLaunch()
	stopped := make(chan error, 1)
	go func() {
		stopped <- r.stopIssuedChild(launch, rootToken, "root", "pod", 7, errors.New("lost Start reply"))
	}()
	return stopped
}

func stillStopping(t *testing.T, stopped <-chan error, when string) {
	t.Helper()
	select {
	case err := <-stopped:
		t.Fatalf("the stop of the unanswered Start returned %v %s", err, when)
	default:
	}
}

func heldStops(t *testing.T, r *Runtime, answer <-chan struct{}) <-chan shimwire.LauncherStop {
	t.Helper()
	session := r.launchers.Accept(rootToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	reader, writer := shimwire.NewReader(peer), shimwire.NewWriter(peer)
	stops, ended := make(chan shimwire.LauncherStop, 1), t.Context().Done()
	go func() {
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			stop, ok := frame.(shimwire.LauncherStop)
			if err != nil || !ok || stop.Generation != 7 {
				continue
			}
			stops <- stop
			select {
			case <-answer:
			case <-ended:
				return
			}
			if writer.WriteFrame(shimwire.LauncherStopResult{ID: stop.ID, OK: true}) != nil {
				return
			}
		}
	}()
	if err := writer.WriteFrame(launcherFirstState(7)); err != nil {
		t.Fatal(err)
	}
	return stops
}

func TestServeLeakCheckWithoutALauncherIsNoLeakCheckRefusal(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setting leakguard.Setting
		source  LeakCheckReader
	}{
		"a deployment that names no check": {setting: leakguard.Setting{}},
		"a deployment that names one":      {setting: testLeakCheck, source: servedLeakCheck()},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithDeadline(context.Background(), time.Now())
			defer cancel()
			launchers := testLaunchers()
			launchers.leakCheckSetting, launchers.leakCheck = tc.setting, tc.source
			prepared := false
			session, err := launchers.serveLeakCheck(ctx, workerToken, "pod", func(_ *launcherconn.Session, served leakguard.Served) (string, error) {
				prepared = true
				return served.ManifestSHA256, nil
			})
			if session != nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("serveLeakCheck with no launcher = (%p, %v), want no session and the deadline it ran out on", session, err)
			}
			if cause := runtime.LeakCheckCause(err); cause != "" {
				t.Fatalf("serveLeakCheck with no launcher failed with %v carrying the leak-check cause %q, want none", err, cause)
			}
			if prepared {
				t.Fatal("serveLeakCheck prepared a record before a launcher session existed")
			}
		})
	}
}

func TestAnEarlierLaunchersRestoreReportIsDroppedAndLeavesTheConnection(t *testing.T) {
	t.Parallel()
	logs := &bytes.Buffer{}
	launchers := newLaunchers(testLeakCheck, nil, nil, nil, nil, nil, nil, slog.New(slog.NewTextHandler(logs, nil)))
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)
	for _, report := range []shimwire.LauncherRestored{
		{ID: "restore-sequence-1", Release: 9, OK: true},
		{ID: "restore-sequence-2", Release: 10, Error: "the saved work's base commit is gone"},
	} {
		if err := writer.WriteFrame(report); err != nil {
			t.Fatalf("write the earlier launcher's restore report: %v", err)
		}
	}
	if err := writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 4}}); err != nil {
		t.Fatalf("write the state frame after the reports: %v", err)
	}
	if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool {
		state, connected := launchers.State(workerToken, "pod")
		return connected && state.Child != nil && state.Child.Generation == 4
	}) {
		state, connected := launchers.State(workerToken, "pod")
		t.Fatalf("after an earlier launcher's restore reports the launcher is connected=%t state=%+v, want the connection still serving", connected, state)
	}
	const line = "an earlier launcher reported a restore of a released workspace's saved work"
	if said := strings.Count(logs.String(), line); said != 2 {
		t.Errorf("the daemon logged %d lines saying %q, want one for each of the two reports: %s", said, line, logs.String())
	}
	if warned := strings.Count(logs.String(), "level=WARN"); warned != 1 {
		t.Errorf("the daemon logged %d warnings, want one, for the restore that failed: %s", warned, logs.String())
	}
}

func TestALaterGenerationProvesTheEarlierOneDrained(t *testing.T) {
	t.Parallel()
	r := &Runtime{launchers: testLaunchers(), bootTimeout: 5 * time.Second, terminationGrace: time.Second}
	session := r.launchers.Accept(rootToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)
	if err := writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 3, PID: 7}}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launcher reports generation 3 running", func() bool {
		state, ok := r.launchers.State(rootToken, "pod")
		return ok && state.Child != nil
	})
	if !r.launchers.NativeScopeEnded(rootToken, "pod", 2, false) {
		t.Error("generation 3 runs, so generation 2 of the same agent drained before it began, and still counts as running")
	}
	if r.launchers.NativeScopeEnded(rootToken, "pod", 3, false) {
		t.Error("generation 3 runs, and counts as drained")
	}
	if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 3}}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launcher reports generation 3 drained", func() bool {
		return r.launchers.NativeScopeEnded(rootToken, "pod", 3, false)
	})
	if !r.launchers.NativeScopeEnded(rootToken, "pod", 2, false) {
		t.Error("task B's generation 3 has started and drained, and task A still waits for generation 2 of the same agent")
	}
	if r.launchers.NativeScopeEnded(rootToken, "pod", 4, false) {
		t.Error("generation 4 has not run, and counts as drained")
	}
}
