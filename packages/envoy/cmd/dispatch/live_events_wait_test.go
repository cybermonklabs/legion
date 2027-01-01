package main

import (
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/horizontest"
)

func (p *dispatchProcess) waitEventsStart(t *testing.T, conn *gws.Conn, sub string) {
	t.Helper()
	result := horizontest.Wait(t, "the event feed's events_start", horizontest.ReadFirstFrame(conn), p.stallWarnings(), p.database,
		horizontest.Dialed(p.databaseURL), p.Output.String)
	switch {
	case result.Err != nil:
		t.Fatalf("read the event feed's events_start: %v\n%s", result.Err, p.Output.String())
	case result.Type != "events_start" || result.Sub != sub:
		t.Fatalf("the live socket answered the event feed's subscribe with a %s frame of %q, want %s's events_start", result.Type, result.Sub, sub)
	}
}

func (p *dispatchProcess) stallWarnings() func() []horizontest.Warning {
	return horizontest.Lines(func() []string {
		var warnings []string
		for _, line := range p.linesMatching(logLine(events.StallWarning)) {
			warnings = append(warnings, line.Raw)
		}
		return warnings
	})
}
