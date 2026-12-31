//go:build linux

package holddriver

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// admittedBy is one operator connect of an unenforcing-replica attempt, as the attempt's
// connectHook records it: the auth replica whose service admitted the operator.
func admittedBy(attempt int, replica string) connectObservation {
	deltas := map[string]map[string]uint64{"broker-0": {}, "broker-1": {}}
	deltas[replica]["kind=service,outcome=admitted,reason="] = 1
	return connectObservation{Attempt: attempt, Deltas: deltas}
}

// An unenforcing-replica attempt proves the case only when the hold itself refused. broker-1 does
// not read the hold row, so an operator connect it decides gets the released grant: the command then
// stops on that grant, and the hold never detects the unaware replica. Such an attempt runs again,
// whichever of the operator's connects broker-1 decided. A change to protected data fails the case
// whatever the connects were.
func TestUnenforcingReplicaRetriesAnAttemptTheUnawareReplicaDecided(t *testing.T) {
	t.Parallel()
	b0, b1 := "broker-0", "broker-1"
	for _, row := range []struct {
		name             string
		protectedChanged bool
		connects         []connectObservation
		phase            string
		exit             int
		want             string
		notPass          bool
	}{
		{
			// buckets restore stopped with "UNKNOWN preflight: STREAM.INFO of KV_legion_agents:
			// ... context deadline exceeded" under broker-1's released grant.
			name:     "broker-1 decided the second connect, before held",
			connects: []connectObservation{admittedBy(1, b0), admittedBy(2, b1)},
			phase:    "prepare", exit: 2, want: "RETRY",
		},
		{
			name:     "broker-1 decided the first connect, before held",
			connects: []connectObservation{admittedBy(1, b1)},
			phase:    "prepare", exit: 1, want: "RETRY",
		},
		{
			name:     "broker-1 decided the callback's connect",
			connects: []connectObservation{admittedBy(1, b0), admittedBy(2, b0), admittedBy(3, b1)},
			phase:    "held", exit: 1, want: "RETRY",
		},
		{
			// buckets restore stopped with "probe: the hub admitted the hold's probe under a held
			// row: the auth service does not refuse clients during the hold".
			name:     "broker-0 decided every connect and the hold refused",
			connects: []connectObservation{admittedBy(1, b0), admittedBy(2, b0), admittedBy(3, b0)},
			phase:    "held", exit: 1, want: statusPass,
		},
		{
			name:     "an UNKNOWN exit under hold-aware connects proves no detection",
			connects: []connectObservation{admittedBy(1, b0), admittedBy(2, b0)},
			phase:    "prepare", exit: 2, notPass: true,
		},
		{
			name:     "exit 0 under hold-aware connects",
			connects: []connectObservation{admittedBy(1, b0), admittedBy(2, b0), admittedBy(3, b0)},
			phase:    "held", exit: 0, want: statusFail,
		},
		{
			name:             "changed protected data fails before any retry",
			protectedChanged: true,
			connects:         []connectObservation{admittedBy(1, b0), admittedBy(2, b1)},
			phase:            "prepare", exit: 2, want: statusFail,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := unenforcingReplicaOutcome(row.protectedChanged, row.connects, row.phase, row.exit)
			if row.notPass {
				if got == statusPass {
					t.Fatalf("unenforcingReplicaOutcome = %s, want any outcome but %s", got, statusPass)
				}
				return
			}
			if got != row.want {
				t.Fatalf("unenforcingReplicaOutcome = %s, want %s", got, row.want)
			}
		})
	}
}

func TestUnenforcingReplicaTriesAgainOnRetryAloneWithinItsAllowanceAndTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		outcomes []string // the last one repeats
		each     time.Duration
		status   string
		stacks   int
		retries  int
		detail   string
	}{
		{"a retry, then a pass", []string{"RETRY", statusPass}, time.Second, statusPass, 2, 1, "(attempt 2)"},
		{"a retry, then a failure", []string{"RETRY", statusFail}, time.Second, statusFail, 2, 1, "(attempt 2)"},
		{"an unknown", []string{statusUnknown}, time.Second, statusUnknown, 1, 0, "(attempt 1)"},
		{"retries past the allowance", []string{"RETRY"}, time.Second, statusUnknown, 20, 20, "exhausted"},
		{"retries past the time", []string{"RETRY"}, 20 * time.Second, statusUnknown, 3, 3, "timed out on attempt 4"},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				report := caseReport{Status: statusUnknown, Evidence: map[string]any{}}
				tryUnenforcingReplica(ctx, &report, func(attempt int, _ *int) (map[string]any, string, string, string) {
					time.Sleep(row.each)
					return map[string]any{"retry_reason": "its reason"}, row.outcomes[min(attempt, len(row.outcomes))-1], "", ""
				})
				if report.Status != row.status || !strings.Contains(report.Detail, row.detail) || report.Evidence["stacks"] != row.stacks {
					t.Fatalf("report=%+v; want %s after %d stacks", report, row.status, row.stacks)
				}
				retries, _ := report.Evidence["retries"].([]string)
				if len(retries) != row.retries {
					t.Fatalf("retries=%q; want %d", retries, row.retries)
				}
				for i, retry := range retries {
					if want := fmt.Sprintf("stack %d: its reason", i+1); retry != want {
						t.Fatalf("retry %d is %q, want %q", i+1, retry, want)
					}
				}
			})
		})
	}
}

func TestUnenforcingReplicaEndsBeforeTheTestBinaryDoes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		report := caseReport{Evidence: map[string]any{}}
		caseUnenforcingReplica(t.Context(), driverConfig{deadline: time.Now().Add(unenforcingReplicaTeardown)}, &report)
		if report.Status != statusUnknown || report.Step != "timeout" || report.Evidence["stacks"] != 0 {
			t.Fatalf("with only the teardown's time left the case ended %+v; want a timeout with no stack started", report)
		}
		for _, row := range []struct{ left, want time.Duration }{
			{46 * time.Second, 44 * time.Second},
			{4 * time.Minute, time.Minute},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), row.left)
			if got := unenforcingReplicaCommandTimeout(ctx); got != row.want {
				t.Errorf("with %s left the command gets %s, want %s", row.left, got, row.want)
			}
			cancel()
		}
	})
}
