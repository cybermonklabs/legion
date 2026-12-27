package main

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// runLog is what the run gathers as it sends: the requests in their order, the differences, the
// tables any request changed on either side, and for each route the owed tables its requests left
// work in after the settle.
type runLog struct {
	Requests    []sidebyside.Request
	Differences []difference
	Changed     map[string]bool
	Owed        map[string]map[string]bool
	// Unbuilt is the recorder's reason for each mount it built no request for.
	Unbuilt map[string]string
	// NotCovered is what the run itself found it could not compare.
	NotCovered []notCovered
}

type notCovered struct {
	What string `json:"what"`
	Why  string `json:"why"`
}

type routeCount struct {
	Route    string `json:"route"`
	Requests int    `json:"requests"`
	Callers  int    `json:"callers"`
}

// located is a difference with the request it is charged to.
type located struct {
	difference
	Route  string `json:"route"`
	Caller string `json:"caller,omitempty"`
	Target string `json:"target,omitempty"`
}

type report struct {
	Base            string       `json:"base"`
	Head            string       `json:"head"`
	Worlds          []string     `json:"worlds"`
	Requests        int          `json:"requests"`
	Sent            []routeCount `json:"sent"`
	NotSent         []notCovered `json:"not_sent"`
	UnchangedTables []string     `json:"unchanged_tables"`
	LeftOut         []notCovered `json:"left_out"`
	Matched         []notCovered `json:"matched_not_held_equal"`
	Background      []notCovered `json:"background_not_covered"`
	NotCovered      []notCovered `json:"not_covered"`
	Differences     []located    `json:"differences"`
}

func newReport(input []sidebyside.Mount, tables []string, run *runLog) report {
	var r report
	r.Requests = len(run.Requests)
	sent := map[string]*routeCount{}
	callers := map[string]map[string]bool{}
	worlds := map[string]bool{}
	for _, request := range run.Requests {
		worlds[request.World] = true
		count := sent[request.Mount]
		if count == nil {
			count = &routeCount{Route: request.Mount}
			sent[request.Mount], callers[request.Mount] = count, map[string]bool{}
		}
		count.Requests++
		callers[request.Mount][request.Caller] = true
		count.Callers = len(callers[request.Mount])
	}
	r.Worlds = slices.Sorted(maps.Keys(worlds))
	for _, mount := range input {
		if count := sent[mount.Name()]; count != nil {
			r.Sent = append(r.Sent, *count)
			continue
		}
		why := "the recorder built no request for it"
		if reason, ok := run.Unbuilt[mount.Name()]; ok {
			why = reason
		}
		if !mount.Driven {
			why = "no drive holds a request for it"
		}
		r.NotSent = append(r.NotSent, notCovered{What: mount.Name(), Why: why})
	}
	for _, table := range tables {
		if _, out := leftOutTables[table]; !out && !run.Changed[table] {
			r.UnchangedTables = append(r.UnchangedTables, table)
		}
	}
	for name, why := range leftOutHeaders {
		r.LeftOut = append(r.LeftOut, notCovered{What: "header " + name, Why: why})
	}
	for name, why := range derivedHeaders {
		r.LeftOut = append(r.LeftOut, notCovered{What: "header " + name, Why: why})
	}
	for table, why := range leftOutTables {
		r.LeftOut = append(r.LeftOut, notCovered{What: "table " + table, Why: why})
	}
	for member, why := range leftOutMembers {
		r.LeftOut = append(r.LeftOut, notCovered{What: "member " + member + " of any JSON object", Why: why})
	}
	slices.SortFunc(r.LeftOut, func(a, b notCovered) int { return cmp.Compare(a.What, b.What) })
	for _, route := range slices.Sorted(maps.Keys(run.Owed)) {
		owed := slices.Sorted(maps.Keys(run.Owed[route]))
		r.Background = append(r.Background, notCovered{What: route, Why: "leaves work owed in " + strings.Join(owed, ", ") + " after the settle"})
	}
	r.NotCovered = run.NotCovered
	for _, found := range run.Differences {
		switch {
		case found.Request < 0:
			r.Differences = append(r.Differences, located{difference: found, Route: "(the servers' boot)"})
		case found.Request >= len(run.Requests):
			r.Differences = append(r.Differences, located{difference: found, Route: "(after the last request)"})
		default:
			request := run.Requests[found.Request]
			found.World = request.World
			r.Differences = append(r.Differences, located{difference: found, Route: request.Mount, Caller: request.Caller, Target: request.Target})
		}
	}
	return r
}

const shownDifferences = 200

func (r report) markdown() string {
	var text strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&text, format+"\n", args...) }
	line("# Side-by-side run")
	line("")
	line("Base `%s`, head `%s`: %d requests to %d routes, in %d worlds.", r.Base, r.Head, r.Requests, len(r.Sent), len(r.Worlds))
	line("")
	if len(r.Differences) == 0 {
		line("**No difference.**")
	} else {
		line("**%d differences.**", len(r.Differences))
		line("")
		for k, found := range r.Differences {
			if k == shownDifferences {
				line("- … and %d more, in report.json", len(r.Differences)-shownDifferences)
				break
			}
			row := ""
			if found.Row != "" {
				row = " (" + found.Row + ")"
			}
			line("- request %d, %s as %s (%s): %s%s: base %s, head %s", found.Request, found.Route, found.Caller, found.World,
				found.Where, row, clip(found.Base), clip(found.Head))
		}
	}
	section := func(title string, items []notCovered) {
		line("")
		line("## %s (%d)", title, len(items))
		line("")
		for _, item := range items {
			line("- %s: %s", item.What, item.Why)
		}
	}
	section("Routes of the input sent nothing", r.NotSent)
	line("")
	line("## Tables no request changed (%d)", len(r.UnchangedTables))
	line("")
	line("%s", strings.Join(r.UnchangedTables, ", "))
	section("Fields left out of the comparison", r.LeftOut)
	section("Values matched rather than held equal", r.Matched)
	section("Background work not covered", r.Background)
	section("Not covered", r.NotCovered)
	return text.String()
}

func clip(text string) string {
	const most = 300
	text = strings.ReplaceAll(text, "\n", `\n`)
	if len(text) > most {
		return "`" + text[:most] + "`…"
	}
	return "`" + text + "`"
}
