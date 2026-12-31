package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestADecisionThatFailedOnTheReleasesWaitAloneIsLoggedBelowError(t *testing.T) {
	t.Parallel()
	const token = claim.Token("legion-legion-legion-209-implementer")
	const failed = "supervise: an event failed"
	stopped, stop := context.WithCancel(context.Background())
	stop()
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		err    error
		level  string
		failed bool
	}{
		{"the release's wait alone", context.Background(), fmt.Errorf("launch %s: %w", token, errProjectReleased), "DEBUG", true},
		{"the release's wait joined to a fault", context.Background(),
			errors.Join(errProjectReleased, errors.New("the store did not answer")), "ERROR", true},
		{"a fault alone", context.Background(), errors.New("the store did not answer"), "ERROR", true},
		{"the daemon's stop", stopped, fmt.Errorf("launch %s: %w", token, errProjectReleased), "INFO", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs, log := debugLog()
			s := &supervisor{ctx: tc.ctx, log: log}
			if got := s.decisionFailed(token, "supervise.Timer", tc.err, failed); got != tc.failed {
				t.Errorf("decisionFailed = %t, want %t", got, tc.failed)
			}
			lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
			if len(lines) != 1 || !strings.Contains(lines[0], "level="+tc.level+" ") {
				t.Fatalf("decisionFailed wrote %q, want one line at %s", lines, tc.level)
			}
		})
	}
}

func TestAnEventWhoseDecisionEndsInALaunchWaitIsLoggedAsAWarning(t *testing.T) {
	t.Parallel()
	const failed = "supervise: an event failed"
	for _, tc := range []struct {
		name  string
		ended error
		level string
	}{
		{"a launch wait alone", fmt.Errorf("the launch gate did not confirm the start: %w", supervise.ErrLaunchWaits), "WARN"},
		{"a launch wait joined to a fault", errors.Join(supervise.ErrLaunchWaits, errors.New("the store did not answer")), "ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBootRig(t, 1, &outboxClaimStore{})
			logs, log := debugLog()
			r.sup.log = log
			r.rt.OnSpawn = func(context.Context) error { return tc.ended }
			token := r.claims[0].Token
			m, ok := r.sup.Machine(token)
			if !ok || r.s.releaseUnfinishedClaim(context.Background(), token, m) != releaseQueued {
				t.Fatal("the restored launch did not reach the queued state")
			}
			if !r.sup.post(token, supervise.RequestSpawn{Claim: token, Unfinished: true}) {
				t.Fatal("the supervisor did not take the start event")
			}
			done := make(chan struct{})
			r.sup.drained(token, done)
			testwait.Receive(t, "the start event to be decided", done)
			lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
			if len(lines) != 1 || !strings.Contains(lines[0], `msg="`+failed+`"`) || !strings.Contains(lines[0], "claim="+string(token)) ||
				!strings.Contains(lines[0], "level="+tc.level+" ") {
				t.Fatalf("the supervisor wrote %q, want one %s line of %q naming %s", lines, tc.level, failed, token)
			}
		})
	}
}
