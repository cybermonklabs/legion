// The untagged catalog lets ordinary CI reject omissions and invalid selectors without starting
// the live rig.
package daemon

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	w4ListenerOutage    = "listener-outage"
	w4NATSOutage        = "nats-outage"
	w4HeartbeatStopped  = "heartbeat-stopped"
	w4HeartbeatHung     = "heartbeat-hung"
	w4RenewalUnanswered = "renewal-unanswered"
)

var w4Ends = []string{w4ListenerOutage, w4NATSOutage, w4HeartbeatStopped, w4HeartbeatHung, w4RenewalUnanswered}

const (
	w4Idle = "idle"
	w4Wait = "wait"
)

var w4States = []string{w4Idle, w4Wait}

type w4RunName struct{ end, state string }

func (n w4RunName) String() string { return n.end + "-" + n.state }

func w4Runs() []w4RunName {
	runs := make([]w4RunName, 0, len(w4Ends)*len(w4States))
	for _, end := range w4Ends {
		for _, state := range w4States {
			runs = append(runs, w4RunName{end, state})
		}
	}
	return runs
}

// A misspelled selector must fail rather than pass with no subtest.
func w4SelectRun(name string) (w4RunName, error) {
	runs := w4Runs()
	names := make([]string, len(runs))
	for i, run := range runs {
		if run.String() == name {
			return run, nil
		}
		names[i] = run.String()
	}
	return w4RunName{}, fmt.Errorf("w4 has no run %q; its runs are %s", name, strings.Join(names, ", "))
}

func TestW4RunsAreR1sFiveEndsInBothStates(t *testing.T) {
	t.Parallel()
	want := []string{
		"listener-outage-idle", "listener-outage-wait",
		"nats-outage-idle", "nats-outage-wait",
		"heartbeat-stopped-idle", "heartbeat-stopped-wait",
		"heartbeat-hung-idle", "heartbeat-hung-wait",
		"renewal-unanswered-idle", "renewal-unanswered-wait",
	}
	var got []string
	for _, run := range w4Runs() {
		got = append(got, run.String())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("w4Runs() = %v, want R1's five ends each idle and in a wait, in that order: %v", got, want)
	}
}

func TestW4RunNamesTheScriptGivesAreRefusedWhenUnknown(t *testing.T) {
	t.Parallel()
	for _, run := range w4Runs() {
		got, err := w4SelectRun(run.String())
		if err != nil || got != run {
			t.Errorf("w4SelectRun(%q) = %v, %v; want %v and no error", run.String(), got, err, run)
		}
	}
	for _, name := range []string{"", "heartbeat-stopped", "heartbeat-stoped-idle", "heartbeat-stopped-busy", "HEARTBEAT-STOPPED-IDLE", " heartbeat-stopped-idle", "heartbeat-stopped-idle,nats-outage-idle"} {
		got, err := w4SelectRun(name)
		if err == nil {
			t.Errorf("w4SelectRun(%q) = %v with no error; a name w4Runs does not hold must be refused", name, got)
			continue
		}
		if !strings.Contains(err.Error(), "heartbeat-stopped-idle") {
			t.Errorf("w4SelectRun(%q) refused with %q, which names none of the runs it takes", name, err)
		}
	}
}
