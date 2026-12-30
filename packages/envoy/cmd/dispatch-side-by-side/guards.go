package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// guardedWrite is what the base answered a route's write with one of its guards filled in: Held with what
// had just been read, and Stale with the same value once another write had changed it. Each is "" where the
// run holds no such request.
type guardedWrite struct {
	Route string `json:"route"`
	Guard string `json:"guard"`
	Held  string `json:"held"`
	Stale string `json:"stale"`
}

func accepted(answer string) bool { return strings.HasPrefix(answer, "2") }

// guardReport is the report's part on the guards of writes. None of it fails a run: both sides may ignore a
// guard alike, and a guard that no accepted write names is one whose break the run would not see.
type guardReport struct {
	Guards []guardedWrite `json:"guarded_writes"`
}

func newGuardReport(run *runLog, of scope) guardReport {
	var r guardReport
	for at, request := range run.Requests {
		if request.Kind != sidebyside.KindGuard || request.Setup > 0 || !request.Sent() || at >= len(run.Answered) || !of.route(request.Mount) {
			continue
		}
		guard, stale := strings.CutSuffix(request.Detail, sidebyside.GuardStale)
		guard = strings.TrimSuffix(guard, sidebyside.GuardHeld)
		k := slices.IndexFunc(r.Guards, func(write guardedWrite) bool { return write.Route == request.Mount && write.Guard == guard })
		if k < 0 {
			k = len(r.Guards)
			r.Guards = append(r.Guards, guardedWrite{Route: request.Mount, Guard: guard})
		}
		answer := strings.TrimSpace(fmt.Sprint(run.Answered[at].Status, " ", run.Answered[at].Code))
		if stale {
			r.Guards[k].Stale = answer
		} else {
			r.Guards[k].Held = answer
		}
	}
	slices.SortFunc(r.Guards, func(a, b guardedWrite) int { return strings.Compare(a.Guard+"\x00"+a.Route, b.Guard+"\x00"+b.Route) })
	return r
}

func (r guardReport) sections(line func(format string, args ...any)) {
	line("")
	line("## Writes guarded by what was just read (%d)", len(r.Guards))
	for _, part := range []struct {
		title string
		holds func(write guardedWrite) bool
		says  func(write guardedWrite) string
	}{
		{"A gap: guards that no accepted write names, though the value was just read",
			func(write guardedWrite) bool { return !accepted(write.Held) },
			func(write guardedWrite) string { return "the base answered " + orNone(write.Held) }},
		{"A finding: guards whose stale value the base accepts, so they stop no lost write there",
			func(write guardedWrite) bool { return accepted(write.Stale) },
			func(write guardedWrite) string { return "the base answered " + write.Stale }},
	} {
		listed := slices.DeleteFunc(slices.Clone(r.Guards), func(write guardedWrite) bool { return !part.holds(write) })
		line("")
		line("%s (%d):", part.title, len(listed))
		line("")
		for _, write := range listed {
			line("- `%s` on %s: %s", write.Guard, write.Route, part.says(write))
		}
	}
}

func orNone(answer string) string {
	if answer == "" {
		return "no such request"
	}
	return answer
}
