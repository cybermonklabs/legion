package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

// A cursor write a walk left unsettled (unsettledConfirm) that settleConfirm reads back as stored
// has landed, whether or not the walk set a report for its copy: a forward's confirm has nothing
// more to report, since the forward's outcome is reported before it, and its walk's failure still
// no longer stands once the write is read back (cursorWriteSettled). A report that is set runs once.
func TestAnUnsettledCursorWriteReadBackAsStoredLandsWithOrWithoutAReport(t *testing.T) {
	t.Parallel()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	cfg := listenerDeliveryHandlerConfig{client: client, logger: logging.NewWithWriter("test", &cmdtest.LockedBuffer{})}
	for _, row := range []struct {
		name    string
		report  bool
		reports int
	}{
		{name: "no report", report: false, reports: 0},
		{name: "a report", report: true, reports: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			role := "settle-confirm-" + strings.ReplaceAll(row.name, " ", "-")
			lane := &roleKeepLaneCursor{cfg: cfg, role: role, subject: bus.KeptRoleCursorSubject(role)}
			const kept = 7
			if err := lane.write(testwait.Context(t), bus.KeptRoleCursor{Kept: kept}); err != nil {
				t.Fatalf("store the cursor write: %v", err)
			}
			unsettled := &unsettledConfirm{role: role, subject: lane.subject, kept: kept, stands: lane.stands(bus.KeptRoleCursor{Kept: kept}),
				err: errors.New("the write's answer was lost"), readErr: bus.ErrRequestLostWithConnection}
			reports := 0
			if row.report {
				unsettled.report = func() { reports++ }
			}
			walkErr := fmt.Errorf("walk: %w", unsettled)
			settleConfirm(testwait.Context(t), cfg, walkErr)
			if !cursorWriteSettled(walkErr) || reports != row.reports {
				t.Fatalf("settled %t with %d reports after the write was read back as stored, want settled with %d", cursorWriteSettled(walkErr), reports, row.reports)
			}
		})
	}
}
