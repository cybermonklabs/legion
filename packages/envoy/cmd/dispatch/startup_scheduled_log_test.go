package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embedqueue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAScheduledArchitecturePassEndsAndFreesItsLeaseWhileStandardErrorIsHeld(t *testing.T) {
	t.Parallel()
	pipe := newFillablePipe(t)
	database := storetest.Open(t)
	github := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(github.Close)
	env := githubAppEnv(t, github.URL)
	env["DISPATCH_TEST_LEASE_INTERVAL"] = "2s"
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env, Stderr: pipe.write})
	pipe.follow(p)
	p.waitHealthy(t)

	pipe.block(t)
	held := time.Now()
	reading := testwait.ReadingContext(t)
	for _, lease := range []string{"architecture-import", embedqueue.ReportLease} {
		testwait.Until(t, "a pass of "+lease+" due after standard error was held to end and free its lease", func() (string, bool) {
			var recorded bool
			if err := database.Pool.QueryRow(reading, `select exists (
				select from duty_passes where lease = $1 and boundary > $2)`, lease, held).Scan(&recorded); err != nil {
				t.Fatalf("read the pass's record: %v", err)
			}
			leased, err := duty.LeaseHeld(reading, database.Pool, lease)
			if err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf("pass recorded=%t, lease held=%t", recorded, leased), recorded && !leased
		})
	}
	if took := pipe.fill(t); took != 0 {
		t.Fatalf("Dispatch's standard error took %d more bytes by the passes' end, want it held throughout", took)
	}
	released := time.Now()

	pipe.resume(t, p)
	var finished dispatchlog.Line
	testwait.Until(t, "the line of a pass that ran while standard error was held", func() (string, bool) {
		lines := p.linesMatching(logLine("dispatch architecture: scheduled pass finished"))
		at := slices.IndexFunc(lines, func(line dispatchlog.Line) bool {
			value, _ := line.Field("pass_at")
			passAt, err := time.Parse(time.RFC3339Nano, value)
			return err == nil && passAt.After(held) && passAt.Before(released)
		})
		if at >= 0 {
			finished = lines[at]
		}
		return rawLines(lines), at >= 0
	})
	if sources, found := finished.Field("sources"); finished.Level != "INFO" || !found || sources != "0" {
		t.Errorf("the held pass logged %s, want severity INFO and sources 0", finished.Raw)
	}
}
