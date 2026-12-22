package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var memoryKillPodKinds = []struct {
	name, issue string
	token       claim.Token
}{
	{"issue_pod", testTree, workerToken},
	{"controller_pod", "", controllerToken},
}

// heldMemoryKillLossLog holds the first loss warning before it reaches the sink, so a shutdown
// wait must include the warning's write as well as the receiver's return.
type heldMemoryKillLossLog struct {
	logtest.Buffer
	writing chan struct{}
	release chan struct{}
	once    sync.Once
}

func (l *heldMemoryKillLossLog) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("pending kill report lost")) {
		l.once.Do(func() {
			close(l.writing)
			<-l.release
		})
	}
	return l.Buffer.Write(p)
}

// retryKillReceivers keeps both pod kinds on the same controlled receiver without changing the
// identity each production callback receives.
func retryKillReceivers(receive func(context.Context, memoryKillCall) error) (runtime.MemoryGuardKilled, runtime.ControllerMemoryGuardKilled) {
	return func(ctx context.Context, issue string, token claim.Token, podUID string, report shimwire.LauncherMemoryKill) error {
			return receive(ctx, memoryKillCall{issue: issue, token: token, podUID: podUID, report: report})
		}, func(ctx context.Context, token claim.Token, podUID string, report shimwire.LauncherMemoryKill) error {
			return receive(ctx, memoryKillCall{token: token, podUID: podUID, report: report})
		}
}

func retryKillLaunchers(t *testing.T, receive func(context.Context, memoryKillCall) error) (*launchers, *clocktest.Fake, *logtest.Buffer) {
	t.Helper()
	logs := &logtest.Buffer{}
	killed, controllerKilled := retryKillReceivers(receive)
	launchers := newLaunchers(testLeakCheck, nil, nil, killed, controllerKilled, nil, slogTo(logs))
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	fc := clocktest.New(rigNow)
	launchers.memoryKills.ctx, launchers.memoryKills.clock = ctx, fc
	return launchers, fc, logs
}

func awaitKillFailure(t *testing.T, logs *logtest.Buffer, attempt int) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("kill attempt %d to be logged", attempt), func() bool {
		return strings.Contains(logs.String(), fmt.Sprintf("attempt=%d ", attempt))
	})
}

// A failed call stops its attempt timer before it logs, so after awaitKillFailure the two armed
// waits are this report's arrival deadline and its backoff, never the finished call's deadline.
func stepKillRetry(t *testing.T, fc *clocktest.Fake) {
	t.Helper()
	armed := fc.AwaitArmed(t, "the kill report's backoff and arrival deadline", 2)
	fc.Set(armed[0])
}

func awaitKillQueueEmpty(t *testing.T, launchers *launchers) {
	t.Helper()
	testwait.Eventually(t, "the kill queue's worker and pending entries to be released", func() bool {
		q := &launchers.memoryKills
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.pending == nil
	})
}

func requireKillCall(t *testing.T, calls <-chan memoryKillCall, issue string, token claim.Token, pod string, report shimwire.LauncherMemoryKill) {
	t.Helper()
	want := memoryKillCall{issue: issue, token: token, podUID: pod, report: report}
	if got := nextMemoryKillCall(t, calls); got != want {
		t.Fatalf("receiver call = %+v, want %+v", got, want)
	}
}

func requireNoKillCall(t *testing.T, calls <-chan memoryKillCall) {
	t.Helper()
	select {
	case call := <-calls:
		t.Fatalf("unexpected receiver call %+v", call)
	default:
	}
}

func requireLostKills(t *testing.T, logs *logtest.Buffer, issue string, token claim.Token, pod string, attempts []int, reports ...shimwire.LauncherMemoryKill) {
	t.Helper()
	if len(attempts) != len(reports) {
		t.Fatalf("loss assertion has %d attempt counts for %d reports", len(attempts), len(reports))
	}
	text := logs.String()
	if got := strings.Count(text, "pending kill report lost at daemon shutdown or 24-hour expiry"); got != len(reports) {
		t.Fatalf("log = %q, want exactly %d identified losses, got %d", text, len(reports), got)
	}
	issueField := "issue=" + issue
	if issue == "" {
		issueField = `issue=""`
	}
	for index, report := range reports {
		matches := 0
		for _, line := range strings.Split(text, "\n") {
			if !strings.Contains(line, "pending kill report lost") || !strings.Contains(line, fmt.Sprintf("sequence=%d ", report.Sequence)) {
				continue
			}
			matches++
			for _, field := range []string{issueField, "launcher=" + string(token), "pod=" + pod, "guard=" + report.Guard,
				fmt.Sprintf("pid=%d ", report.PID), fmt.Sprintf("attempt=%d ", attempts[index]), "error="} {
				if !strings.Contains(line, field) {
					t.Fatalf("loss line = %q, want field %q", line, field)
				}
			}
		}
		if matches != 1 {
			t.Fatalf("log = %q, want sequence %d lost exactly once, got %d", text, report.Sequence, matches)
		}
	}
}

func TestMemoryGuardAReportSentWhileTheOneBeforeItWaitsAppliesAfterIt(t *testing.T) {
	t.Parallel()
	for _, tc := range memoryKillPodKinds {
		t.Run(tc.name, func(t *testing.T) {
			calls := make(chan memoryKillCall, 8)
			release := make(chan struct{})
			var firstAttempts atomic.Int32
			launchers, fc, logs := retryKillLaunchers(t, func(ctx context.Context, call memoryKillCall) error {
				calls <- call
				if call.token == tc.token && call.report.Sequence == 1 && firstAttempts.Add(1) == 1 {
					select {
					case <-release:
						return context.DeadlineExceeded
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return nil
			})
			session := launchers.accept(tc.token, tc.issue, time.Time{}, shimwire.LauncherHello{PodUID: "pod-ordered", LauncherID: "ordered"})
			writer, _ := serveLauncherPipe(t, session)
			first, second := memoryKillReport(1), memoryKillReport(2)
			sendFrame(t, writer, first)
			requireKillCall(t, calls, tc.issue, tc.token, "pod-ordered", first)
			sendFrame(t, writer, second)
			state := shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 77}}
			sendFrame(t, writer, state)
			sendFrame(t, writer, state)
			if got, ok := launchers.state(tc.token, "pod-ordered"); !ok || got.Child == nil || got.Child.Generation != 77 {
				t.Fatalf("launcher state = %+v, connected %t, want the frame after both reports served while the receiver waits", got, ok)
			}
			requireNoKillCall(t, calls)
			otherToken := claim.Token("legion-other-tester")
			other := launchers.accept(otherToken, tc.issue, time.Time{}, shimwire.LauncherHello{PodUID: "other-pod", LauncherID: "other"})
			otherWriter, _ := serveLauncherPipe(t, other)
			sendFrame(t, otherWriter, memoryKillReport(9))
			requireKillCall(t, calls, tc.issue, otherToken, "other-pod", memoryKillReport(9))
			close(release)
			awaitKillFailure(t, logs, 1)
			stepKillRetry(t, fc)
			requireKillCall(t, calls, tc.issue, tc.token, "pod-ordered", first)
			requireKillCall(t, calls, tc.issue, tc.token, "pod-ordered", second)
			awaitKillQueueEmpty(t, launchers)
			requireNoKillCall(t, calls)
		})
	}
}

func TestMemoryGuardAReportThatWaitsWhenItsConnectionClosesAppliesBeforeTheNextConnectionsReport(t *testing.T) {
	t.Parallel()
	for _, tc := range memoryKillPodKinds {
		t.Run(tc.name, func(t *testing.T) {
			calls := make(chan memoryKillCall, 8)
			firstAttempt := true
			launchers, fc, logs := retryKillLaunchers(t, func(_ context.Context, call memoryKillCall) error {
				calls <- call
				if firstAttempt {
					firstAttempt = false
					return context.DeadlineExceeded
				}
				return nil
			})
			hello := shimwire.LauncherHello{PodUID: "original-pod", LauncherID: "reconnecting"}
			original := launchers.accept(tc.token, tc.issue, time.Time{}, hello)
			writer, done := serveLauncherPipe(t, original)
			first, second, third := memoryKillReport(1), memoryKillReport(2), memoryKillReport(3)
			sendFrame(t, writer, first)
			requireKillCall(t, calls, tc.issue, tc.token, hello.PodUID, first)
			awaitKillFailure(t, logs, 1)
			fc.AwaitArmed(t, "a retry waiting independently of the connection", 2)
			original.close()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the disconnected launcher's frame loop did not stop")
			}
			redialed := launchers.accept(tc.token, tc.issue, time.Time{}, hello)
			writer, _ = serveLauncherPipe(t, redialed)
			sendFrame(t, writer, second)
			sendFrame(t, writer, shimwire.LauncherState{})
			// Replacement also changes the authenticated pod: old queued reports must keep the
			// original identity, while the replacement's report must keep its own.
			hello.PodUID, hello.LauncherID = "replacement-pod", "replacement"
			replacement := launchers.accept(tc.token, tc.issue, time.Time{}, hello)
			writer, _ = serveLauncherPipe(t, replacement)
			sendFrame(t, writer, third)
			sendFrame(t, writer, shimwire.LauncherState{})
			requireNoKillCall(t, calls)
			stepKillRetry(t, fc)
			requireKillCall(t, calls, tc.issue, tc.token, "original-pod", first)
			requireKillCall(t, calls, tc.issue, tc.token, "original-pod", second)
			requireKillCall(t, calls, tc.issue, tc.token, "replacement-pod", third)
			awaitKillQueueEmpty(t, launchers)
			requireNoKillCall(t, calls)
			if strings.Contains(logs.String(), "pending kill report lost") {
				t.Fatalf("log = %q, want no loss at a connection change", logs.String())
			}
		})
	}
}

func TestMemoryGuardAReportNotAppliedIn24HoursIsLoggedLostOnceAndTriedNoMore(t *testing.T) {
	t.Parallel()
	for _, tc := range memoryKillPodKinds {
		calls := make(chan memoryKillCall, 8)
		cancelled := make(chan error, 1)
		attempt := 0
		launchers, fc, logs := retryKillLaunchers(t, func(ctx context.Context, call memoryKillCall) error {
			attempt++
			calls <- call
			if attempt < 3 {
				return context.DeadlineExceeded
			}
			<-ctx.Done()
			cancelled <- ctx.Err()
			return ctx.Err()
		})
		session := launchers.accept(tc.token, tc.issue, time.Time{}, shimwire.LauncherHello{PodUID: "expiry-pod", LauncherID: "expiry"})
		writer, _ := serveLauncherPipe(t, session)
		report := memoryKillReport(1)
		report.At = rigNow.Add(-100 * 24 * time.Hour)
		sendFrame(t, writer, report)
		requireKillCall(t, calls, tc.issue, tc.token, "expiry-pod", report)
		awaitKillFailure(t, logs, 1)
		stepKillRetry(t, fc)
		requireKillCall(t, calls, tc.issue, tc.token, "expiry-pod", report)
		awaitKillFailure(t, logs, 2)
		fc.AwaitArmed(t, "the next retry before the arrival deadline", 2)
		fc.Set(rigNow.Add(memoryKillLifetime - 10*time.Second))
		requireKillCall(t, calls, tc.issue, tc.token, "expiry-pod", report)
		awaitArmedAt(t, fc, "the original arrival deadline to bound the in-flight attempt", rigNow.Add(memoryKillLifetime), nil)
		fc.Advance(10 * time.Second)
		select {
		case err := <-cancelled:
			if err != context.DeadlineExceeded {
				t.Fatalf("attempt cancellation = %v, want context.DeadlineExceeded", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the arrival deadline did not cancel the in-flight attempt")
		}
		awaitKillQueueEmpty(t, launchers)
		requireLostKills(t, logs, tc.issue, tc.token, "expiry-pod", []int{3}, report)
		fc.Advance(memoryKillLifetime)
		requireNoKillCall(t, calls)
	}
	checkQueuedMemoryKillArrivalAge(t)
}

func checkQueuedMemoryKillArrivalAge(t *testing.T) {
	t.Helper()
	for _, tc := range memoryKillPodKinds {
		calls := make(chan memoryKillCall, 4)
		launchers, fc, logs := retryKillLaunchers(t, func(_ context.Context, call memoryKillCall) error {
			calls <- call
			return context.DeadlineExceeded
		})
		session := launchers.accept(tc.token, tc.issue, time.Time{}, shimwire.LauncherHello{PodUID: "queued-pod", LauncherID: "queued"})
		writer, _ := serveLauncherPipe(t, session)
		first, second := memoryKillReport(1), memoryKillReport(2)
		second.At = rigNow.Add(memoryKillLifetime)
		sendFrame(t, writer, first)
		requireKillCall(t, calls, tc.issue, tc.token, "queued-pod", first)
		sendFrame(t, writer, second)
		sendFrame(t, writer, shimwire.LauncherState{})
		awaitKillFailure(t, logs, 1)
		fc.AwaitArmed(t, "the head's retry with a report queued behind it", 2)
		fc.Advance(memoryKillLifetime)
		awaitKillQueueEmpty(t, launchers)
		requireNoKillCall(t, calls)
		requireLostKills(t, logs, tc.issue, tc.token, "queued-pod", []int{1, 0}, first, second)
		fc.Advance(memoryKillLifetime)
		requireNoKillCall(t, calls)
	}
}

func TestMemoryGuardADaemonStopWhileAReportWaitsLogsItLostOnceAndTriesNoMore(t *testing.T) {
	t.Parallel()
	// Keep the real rig's cancellation wiring outside the bubble: its event-wait helpers read
	// the test binary's deadline. The bubble below exercises the real queue and runtime join.
	for _, tc := range memoryKillPodKinds {
		var logs logtest.Buffer
		calls := make(chan memoryKillCall, 1)
		cancelled := make(chan error, 1)
		killed, controllerKilled := retryKillReceivers(func(ctx context.Context, call memoryKillCall) error {
			calls <- call
			<-ctx.Done()
			cancelled <- ctx.Err()
			return ctx.Err()
		})
		g := newRig(t, nil, withOptions(func(opts *Options) {
			opts.MemoryGuardKilled, opts.ControllerMemoryGuardKilled, opts.Log = killed, controllerKilled, slogTo(&logs)
		}))
		session := g.r.launchers.accept(tc.token, tc.issue, time.Time{}, shimwire.LauncherHello{PodUID: "wired-shutdown-pod", LauncherID: "wired-shutdown"})
		writer, _ := serveLauncherPipe(t, session)
		report := memoryKillReport(1)
		sendFrame(t, writer, report)
		requireKillCall(t, calls, tc.issue, tc.token, "wired-shutdown-pod", report)
		g.stop()
		select {
		case err := <-cancelled:
			if err != context.Canceled {
				t.Fatalf("runtime cancellation = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("stopping the runtime did not cancel the receiver")
		}
		joined := make(chan struct{})
		go func() {
			g.r.WaitMemoryKillReports()
			close(joined)
		}()
		select {
		case <-joined:
		case <-time.After(5 * time.Second):
			t.Fatal("the cancelled runtime did not join its report worker")
		}
		requireLostKills(t, &logs, tc.issue, tc.token, "wired-shutdown-pod", []int{1}, report)
	}

	synctest.Test(t, func(t *testing.T) {
		for _, tc := range memoryKillPodKinds {
			for _, waiting := range []string{"backoff", "in-flight"} {
				logs := heldMemoryKillLossLog{writing: make(chan struct{}), release: make(chan struct{})}
				releaseLogs := sync.OnceFunc(func() { close(logs.release) })
				t.Cleanup(releaseLogs)
				calls := make(chan memoryKillCall, 4)
				cancelled := make(chan error, 1)
				receiverReturn := make(chan struct{})
				releaseReceiver := sync.OnceFunc(func() { close(receiverReturn) })
				t.Cleanup(releaseReceiver)
				killed, controllerKilled := retryKillReceivers(func(ctx context.Context, call memoryKillCall) error {
					calls <- call
					if waiting == "backoff" {
						return context.DeadlineExceeded
					}
					<-ctx.Done()
					cancelled <- ctx.Err()
					<-receiverReturn
					return ctx.Err()
				})
				launchers := newLaunchers(testLeakCheck, nil, nil, killed, controllerKilled, nil, slogTo(&logs))
				ctx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				launchers.memoryKills.ctx = ctx
				r := &Runtime{launchers: launchers}
				session := launchers.accept(tc.token, tc.issue, time.Time{}, shimwire.LauncherHello{PodUID: "shutdown-pod", LauncherID: "shutdown"})
				writer, _ := serveLauncherPipe(t, session)
				first, second, third := memoryKillReport(1), memoryKillReport(2), memoryKillReport(3)
				sendFrame(t, writer, first)
				requireKillCall(t, calls, tc.issue, tc.token, "shutdown-pod", first)
				sendFrame(t, writer, second)
				sendFrame(t, writer, third)
				sendFrame(t, writer, shimwire.LauncherState{})
				synctest.Wait()
				if waiting == "backoff" && !strings.Contains(logs.String(), "attempt=1 ") {
					t.Fatal("the first failed attempt never reached backoff")
				}
				cancel()
				joined := make(chan struct{})
				go func() {
					r.WaitMemoryKillReports()
					close(joined)
				}()
				synctest.Wait()
				if waiting == "in-flight" {
					select {
					case err := <-cancelled:
						if err != context.Canceled {
							t.Fatalf("in-flight cancellation = %v, want context.Canceled", err)
						}
					default:
						t.Fatal("cancellation did not reach the in-flight receiver")
					}
					select {
					case <-joined:
						t.Fatal("the shutdown wait returned before the in-flight receiver returned")
					default:
					}
				}
				releaseReceiver()
				synctest.Wait()
				select {
				case <-logs.writing:
				default:
					t.Fatal("the shutdown never reached the pending loss warning")
				}
				select {
				case <-joined:
					t.Fatal("the shutdown wait returned while the loss warning's write was held")
				default:
				}
				releaseLogs()
				synctest.Wait()
				select {
				case <-joined:
				default:
					t.Fatal("the shutdown wait did not return after the receiver and loss warnings finished")
				}
				requireLostKills(t, &logs.Buffer, tc.issue, tc.token, "shutdown-pod", []int{1, 0, 0}, first, second, third)
				time.Sleep(2 * memoryKillLifetime)
				requireNoKillCall(t, calls)
				session.close()
			}
		}
	})
}

func TestMemoryGuardTheLaunchersOtherFramesAreServedWhileAReportWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range memoryKillPodKinds {
		t.Run(tc.name, func(t *testing.T) {
			calls := make(chan memoryKillCall, 2)
			release := make(chan struct{})
			accepted := make(chan struct{})
			launchers, _, _ := retryKillLaunchers(t, func(ctx context.Context, call memoryKillCall) error {
				calls <- call
				select {
				case <-release:
					close(accepted)
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			session := launchers.accept(tc.token, tc.issue, time.Time{}, shimwire.LauncherHello{PodUID: "frames-pod", LauncherID: "frames"})
			writer, _ := serveLauncherPipe(t, session)
			report := memoryKillReport(1)
			sendFrame(t, writer, report)
			requireKillCall(t, calls, tc.issue, tc.token, "frames-pod", report)
			state := shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 91}}
			sendFrame(t, writer, state)
			sendFrame(t, writer, state)
			if got, ok := launchers.state(tc.token, "frames-pod"); !ok || got.Child == nil || got.Child.Generation != 91 {
				t.Fatalf("state = %+v, connected %t, want the frame served before the report applies", got, ok)
			}
			select {
			case <-accepted:
				t.Fatal("the report applied before the test released its receiver")
			default:
			}
			close(release)
			awaitKillQueueEmpty(t, launchers)
			requireNoKillCall(t, calls)
		})
	}
}

func TestMemoryGuardAReportTheFrameRuleRefusesIsDroppedAndNeverRetried(t *testing.T) {
	t.Parallel()
	for _, tc := range memoryKillPodKinds {
		calls := make(chan memoryKillCall, 2)
		launchers, fc, logs := retryKillLaunchers(t, func(_ context.Context, call memoryKillCall) error {
			calls <- call
			return nil
		})
		session := launchers.accept(tc.token, tc.issue, time.Time{}, shimwire.LauncherHello{PodUID: "invalid-pod", LauncherID: "invalid"})
		writer, _ := serveLauncherPipe(t, session)
		report := memoryKillReport(1)
		report.Guard = ""
		sendFrame(t, writer, report)
		state := shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 92}}
		sendFrame(t, writer, state)
		sendFrame(t, writer, state)
		if got, ok := launchers.state(tc.token, "invalid-pod"); !ok || got.Child == nil || got.Child.Generation != 92 {
			t.Fatalf("state = %+v, connected %t, want the frame after the refused report served", got, ok)
		}
		fc.Advance(2 * memoryKillLifetime)
		requireNoKillCall(t, calls)
		awaitKillQueueEmpty(t, launchers)
		if text := logs.String(); strings.Count(text, "the pod's launcher sent a kill report the daemon cannot apply") != 1 ||
			strings.Contains(text, "attempt=") || strings.Contains(text, "pending kill report lost") {
			t.Fatalf("log = %q, want one invalid-frame drop and no retry or pending loss", text)
		}
		valid := memoryKillReport(2)
		sendFrame(t, writer, valid)
		requireKillCall(t, calls, tc.issue, tc.token, "invalid-pod", valid)
		awaitKillQueueEmpty(t, launchers)
	}
}

func TestMemoryGuardEachFailedAttemptLogsOneLineNamingTheReportAndTheAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range memoryKillPodKinds {
		calls := make(chan memoryKillCall, 4)
		attempt := 0
		launchers, fc, logs := retryKillLaunchers(t, func(ctx context.Context, call memoryKillCall) error {
			attempt++
			calls <- call
			if attempt <= 2 {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		})
		session := launchers.accept(tc.token, tc.issue, time.Time{}, shimwire.LauncherHello{PodUID: "logged-pod", LauncherID: "logged"})
		writer, _ := serveLauncherPipe(t, session)
		report := memoryKillReport(7)
		sendFrame(t, writer, report)
		for n := 1; n <= 2; n++ {
			requireKillCall(t, calls, tc.issue, tc.token, "logged-pod", report)
			awaitArmedAt(t, fc, "the receiver call's 30-second deadline", fc.Now().Add(apiTimeout), nil)
			fc.Advance(apiTimeout)
			awaitKillFailure(t, logs, n)
			stepKillRetry(t, fc)
		}
		requireKillCall(t, calls, tc.issue, tc.token, "logged-pod", report)
		awaitKillQueueEmpty(t, launchers)
		text := logs.String()
		if got := strings.Count(text, "kill report attempt failed"); got != 2 {
			t.Fatalf("log = %q, want two failed-attempt lines, got %d", text, got)
		}
		issueField := "issue=" + tc.issue
		if tc.issue == "" {
			issueField = `issue=""`
		}
		for n := 1; n <= 2; n++ {
			matches := 0
			for _, line := range strings.Split(text, "\n") {
				if !strings.Contains(line, fmt.Sprintf("attempt=%d ", n)) {
					continue
				}
				matches++
				for _, field := range []string{issueField, "launcher=" + string(tc.token), "pod=logged-pod", "guard=guard-1", "sequence=7", "pid=4242", `error="context deadline exceeded"`} {
					if !strings.Contains(line, field) {
						t.Fatalf("failure line = %q, want %q", line, field)
					}
				}
			}
			if matches != 1 {
				t.Fatalf("log = %q, want attempt %d logged once, got %d", text, n, matches)
			}
		}
		if strings.Contains(text, "which is dropped") || strings.Contains(text, "pending kill report lost") {
			t.Fatalf("log = %q, want the valid report retained through both failed calls", text)
		}
		requireNoKillCall(t, calls)
	}
}
