package sandbox

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// This regression uses only the launcher's existing constructor and frame-loop test helpers, so
// the same file can run against the baseline sandbox package as a behavioral negative control.
func TestMemoryGuardAKillTheReceiverRefusesTwiceAppliesOnTheThirdAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, issue string
		token       claim.Token
	}{
		{"issue_pod", testTree, workerToken},
		{"controller_pod", "", controllerToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs logtest.Buffer
			calls := make(chan memoryKillCall, 4)
			attempt := 0
			receive := func(ctx context.Context, issue string, token claim.Token, podUID string, report shimwire.LauncherMemoryKill) error {
				attempt++
				deadline, bounded := ctx.Deadline()
				calls <- memoryKillCall{issue: issue, token: token, podUID: podUID, report: report,
					bounded: bounded && time.Until(deadline) <= apiTimeout}
				if attempt < 3 {
					return context.DeadlineExceeded
				}
				return nil
			}
			controllerReceive := func(ctx context.Context, token claim.Token, podUID string, report shimwire.LauncherMemoryKill) error {
				return receive(ctx, "", token, podUID, report)
			}
			// Only the appropriate receiver exists: routing to the other pod kind cannot pass.
			launchers := newLaunchers(testLeakCheck, nil, nil, receive, nil, nil, slogTo(&logs))
			if tc.issue == "" {
				launchers = newLaunchers(testLeakCheck, nil, nil, nil, controllerReceive, nil, slogTo(&logs))
			}
			session := launchers.accept(tc.token, tc.issue, time.Time{}, shimwire.LauncherHello{PodUID: "pod-retry", LauncherID: "launcher-retry"})
			writer, _ := serveLauncherPipe(t, session)
			report := memoryKillReport(17)
			report.Cause = shimwire.MemoryKillCauseKernelProtected
			sendFrame(t, writer, report)
			want := memoryKillCall{issue: tc.issue, token: tc.token, podUID: "pod-retry", report: report, bounded: true}
			for n := 1; n <= 3; n++ {
				var got memoryKillCall
				select {
				case got = <-calls:
				case <-time.After(5 * time.Second):
					t.Fatalf("the receiver was called %d times, want 3; log = %q", n-1, logs.String())
				}
				if got != want {
					t.Fatalf("attempt %d = %+v, want the original report and authenticated identity %+v", n, got, want)
				}
			}
			sendFrame(t, writer, shimwire.LauncherState{})
			text := logs.String()
			if strings.Contains(text, "which is dropped") || strings.Contains(text, "pending kill report lost") {
				t.Fatalf("log = %q, want no dropped or lost report", text)
			}
			for n := 1; n <= 2; n++ {
				if got := strings.Count(text, fmt.Sprintf("attempt=%d ", n)); got != 1 {
					t.Fatalf("log = %q, want failed attempt %d numbered exactly once, got %d", text, n, got)
				}
			}
			if strings.Contains(text, "attempt=3 ") {
				t.Fatalf("log = %q, want no failure for the accepted attempt", text)
			}
			issueField := "issue=" + tc.issue
			if tc.issue == "" {
				issueField = `issue=""`
			}
			for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
				for _, field := range []string{issueField, "launcher=" + string(tc.token), "pod=pod-retry", "guard=guard-1", "sequence=17", "pid=4242", `error="context deadline exceeded"`} {
					if !strings.Contains(line, field) {
						t.Fatalf("failure line = %q, want field %q", line, field)
					}
				}
			}
		})
	}
}
