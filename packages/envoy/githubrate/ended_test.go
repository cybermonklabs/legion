package githubrate

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

// A counter's window ends when the clock passes its reset, whether or not a call comes after it,
// and a Counter made to keep ended windows (KeepEndedWindows, githubmeter's) keeps each, with its
// reset and its final own calls and writes by consumer, until a line takes it: the next line built
// for the installation with Fill and WriteCipherd, as githubmeter builds each, carries every window
// that ended since the last, oldest first, whatever its reading did, and no later line carries it
// again. A Counter that keeps none, the daemon's and Dispatch's, holds none.
func TestAnEndedWindowIsKeptUntilALineCarriesIt(t *testing.T) {
	const airlock, cipherd = "airlock:GITHUB_WRITE:legion-implementer", "cipherd"
	first := time.Date(2026, 12, 7, 12, 30, 0, 0, time.UTC)
	second, third := first.Add(time.Hour), first.Add(2*time.Hour)
	at := func(reset time.Time) string { return reset.Format(time.RFC3339) }
	reading := func(seq int, failure string) CipherdReading {
		return CipherdReading{
			Reading:     Reading{Program: "cipherd", Process: "cipherd-0", InstallationID: "101", Error: failure},
			Incarnation: "6f1c2a9d4e7b40c58a3f2e1d0c9b8a76", Seq: seq,
		}
	}
	// checkLine holds that each field of want is line's, nil for a field line must not hold.
	checkLine := func(t *testing.T, line, want map[string]any) {
		t.Helper()
		for field, value := range want {
			got, present := line[field]
			if value == nil {
				if present {
					t.Errorf("the line holds %s %v, want none: %v", field, got, line)
				}
				continue
			}
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(value)
			if !present || !bytes.Equal(gotJSON, wantJSON) {
				t.Errorf("the line's %s is %s, want %s: %v", field, gotJSON, wantJSON, line)
			}
		}
	}
	noQuota := func(fields map[string]any) map[string]any {
		for _, field := range cipherdQuota {
			fields[field] = nil
		}
		return fields
	}

	t.Run("an idle first reading after a reset holds the ended window", func(t *testing.T) {
		rig := newMeterRig(t, first.Add(-30*time.Minute), first, true)
		rig.get(t, airlock)
		rig.post(t, airlock)
		rig.at(first.Add(2*time.Minute), second)
		// GitHub's quota read answers both counters idle: no call has begun their next windows.
		read := reading(1, "")
		idle := Bucket{Used: 0, Limit: 15000, Reset: first.Add(2*time.Minute + time.Hour)}
		var err error
		if read.Core, err = rig.counter.Observe("101", Core, idle); err != nil {
			t.Fatal(err)
		}
		if read.GraphQL, err = rig.counter.Observe("101", GraphQL, idle); err != nil {
			t.Fatal(err)
		}
		_, line := rig.line(t, read)
		checkLine(t, line, map[string]any{
			"core_used": float64(0), "core_own": map[string]any{}, "core_own_writes": map[string]any{}, "core_own_reset": nil,
			"core_ended":    []any{endedWindow(first, map[string]any{airlock: float64(2)}, map[string]any{airlock: float64(1)})},
			"graphql_ended": nil,
		})
	})

	t.Run("two resets during one secondary hold are both on the skipped reading's line, oldest first", func(t *testing.T) {
		rig := newMeterRig(t, first.Add(-30*time.Minute), first, true)
		rig.get(t, airlock)
		rig.post(t, airlock)
		rig.at(first.Add(time.Second), second)
		rig.get(t, airlock)
		rig.post(t, cipherd)
		rig.at(second.Add(time.Second), third)
		rig.get(t, airlock)
		failure := "GitHub's secondary limit holds the installation until " + at(third.Add(-30*time.Minute))
		_, line := rig.line(t, reading(1, failure))
		checkLine(t, line, noQuota(map[string]any{
			"error": failure,
			"core_ended": []any{
				endedWindow(first, map[string]any{airlock: float64(2)}, map[string]any{airlock: float64(1)}),
				endedWindow(second, map[string]any{airlock: float64(1), cipherd: float64(1)}, map[string]any{cipherd: float64(1)}),
			},
			"core_own": map[string]any{airlock: float64(1)}, "core_own_writes": map[string]any{}, "core_own_reset": at(third),
		}))
	})

	t.Run("an error line holds the ended window and the own counts", func(t *testing.T) {
		rig := newMeterRig(t, first.Add(-30*time.Minute), first, true)
		rig.get(t, airlock)
		rig.post(t, airlock)
		rig.at(first.Add(time.Second), second)
		rig.post(t, airlock)
		failure := "read the core counter: GitHub answered 502"
		_, line := rig.line(t, reading(1, failure))
		checkLine(t, line, noQuota(map[string]any{
			"error":      failure,
			"core_ended": []any{endedWindow(first, map[string]any{airlock: float64(2)}, map[string]any{airlock: float64(1)})},
			"core_own":   map[string]any{airlock: float64(1)}, "core_own_writes": map[string]any{airlock: float64(1)}, "core_own_reset": at(second),
		}))
	})

	t.Run("a window carried once is not carried again", func(t *testing.T) {
		rig := newMeterRig(t, first.Add(-30*time.Minute), first, true)
		rig.get(t, airlock)
		rig.at(first.Add(time.Second), second)
		rig.post(t, airlock)
		_, line := rig.line(t, reading(1, ""))
		checkLine(t, line, map[string]any{"core_ended": []any{endedWindow(first, map[string]any{airlock: float64(1)}, map[string]any{})}})
		_, line = rig.line(t, reading(2, ""))
		checkLine(t, line, map[string]any{"core_ended": nil, "core_own": map[string]any{airlock: float64(1)}, "core_own_reset": at(second)})
		var after Reading
		rig.counter.Fill("101", &after)
		if len(after.Core.Ended) != 0 || len(after.GraphQL.Ended) != 0 {
			t.Errorf("a Fill after a line carried the window takes core %v and GraphQL %v, want none", after.Core.Ended, after.GraphQL.Ended)
		}
	})

	t.Run("a counter that keeps no ended window holds none", func(t *testing.T) {
		rig := newMeterRig(t, first.Add(-30*time.Minute), first, false)
		rig.get(t, airlock)
		rig.post(t, airlock)
		rig.at(first.Add(time.Second), second)
		rig.get(t, airlock)
		rig.at(second.Add(time.Second), third)
		// The daemon and Dispatch never take ended windows with Fill.
		if len(rig.counter.ended) != 0 {
			t.Errorf("the Counter holds the ended windows %v, want none", rig.counter.ended)
		}
		var filled Reading
		rig.counter.Fill("101", &filled)
		if filled.Core.Ended != nil || filled.GraphQL.Ended != nil {
			t.Errorf("Fill takes the ended windows core %v and GraphQL %v, want none", filled.Core.Ended, filled.GraphQL.Ended)
		}
		_, line := rig.line(t, reading(1, ""))
		checkLine(t, line, map[string]any{"core_ended": nil, "graphql_ended": nil})
	})
}
