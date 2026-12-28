package main

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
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
	// ServedOtherwise is each request the base answered with another status than the recorder's
	// own server did: the run did not send it to the world its drive meant.
	ServedOtherwise []servedOtherwise
}

type servedOtherwise struct {
	Request  int    `json:"request"`
	Route    string `json:"route"`
	Caller   string `json:"caller"`
	Recorded int    `json:"recorded"`
	Served   int    `json:"served"`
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

// located is a difference with the request it is charged to: a drive's own request, or the Setup-th
// request its Setup sent before it.
type located struct {
	difference
	Route  string `json:"route"`
	Step   string `json:"step,omitempty"`
	Setup  int    `json:"setup,omitempty"`
	Caller string `json:"caller,omitempty"`
	Target string `json:"target,omitempty"`
}

// tallied counts the differences at one place, with the first and last request they are charged
// to: a table, a table's column, an event type or its column, or a member of an answer or of a
// published envelope, with each array index written *.
type tallied struct {
	Where       string `json:"where"`
	Differences int    `json:"differences"`
	First       int    `json:"first"`
	Last        int    `json:"last"`
}

// eventPlace is an event's place in a difference: its type, then its number and owner, which a
// tally leaves out, since an event the head leaves out shifts the number of every later event.
var eventPlace = regexp.MustCompile(`^event (\S+) #\S+(?: of \S+ \S+)?( column \S+)?$`)

// placeOf is where a difference is, as tallied counts it.
func placeOf(where string) string {
	if strings.HasPrefix(where, "event ") {
		return eventPlace.ReplaceAllString(where, "event $1$2")
	}
	return anyIndex.ReplaceAllString(where, "/*$1")
}

type report struct {
	Base            string            `json:"base"`
	Head            string            `json:"head"`
	Worlds          []string          `json:"worlds"`
	Requests        int               `json:"requests"`
	SetupRequests   int               `json:"setup_requests"`
	Sent            []routeCount      `json:"sent"`
	NotSent         []notCovered      `json:"not_sent"`
	UnchangedTables []string          `json:"unchanged_tables"`
	LeftOut         []notCovered      `json:"left_out"`
	Matched         []notCovered      `json:"matched_not_held_equal"`
	Background      []notCovered      `json:"background_not_covered"`
	NotCovered      []notCovered      `json:"not_covered"`
	Replayed        []notCovered      `json:"replayed_not_served"`
	ServedOtherwise []servedOtherwise `json:"served_otherwise"`
	Differences     []located         `json:"differences"`
	// First is every difference charged to the first request, in the order of the requests, that
	// differs; Tally counts all the differences by where they are, in the order each place first
	// differs. A fault's first difference can shift what every later request writes, and these
	// name it before the differences that follow from it.
	First []located `json:"first"`
	Tally []tallied `json:"tally"`
}

func newReport(input []sidebyside.Mount, tables []string, run *runLog) report {
	var r report
	sent := map[string]*routeCount{}
	callers := map[string]map[string]bool{}
	worlds := map[string]bool{}
	replayed := map[string]map[string]bool{}
	for _, request := range run.Requests {
		worlds[request.World] = true
		if request.Replay != nil {
			drive := request.Mount
			if request.Step != "" {
				drive += " step " + request.Step
			}
			if replayed[drive] == nil {
				replayed[drive] = map[string]bool{}
			}
			for _, row := range request.Replay {
				replayed[drive][row.Table] = true
			}
			continue
		}
		r.Requests++
		if request.Setup > 0 {
			r.SetupRequests++
			continue
		}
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
	for member, why := range leftOutAnswerMembers {
		r.LeftOut = append(r.LeftOut, notCovered{What: "member " + member + " of an answer", Why: why})
	}
	for member, why := range leftOutEnvelopeMembers {
		r.LeftOut = append(r.LeftOut, notCovered{What: "member " + member + " of a published envelope", Why: why})
	}
	for column, why := range leftOutColumns {
		r.LeftOut = append(r.LeftOut, notCovered{What: "column " + column, Why: why})
	}
	for column, members := range leftOutColumnMembers {
		for member, why := range members {
			r.LeftOut = append(r.LeftOut, notCovered{What: "member " + member + " of column " + column, Why: why})
		}
	}
	for column, spec := range segmentedColumns {
		r.LeftOut = append(r.LeftOut, notCovered{What: "the transaction ids in column " + column, Why: spec.why})
	}
	slices.SortFunc(r.LeftOut, func(a, b notCovered) int { return cmp.Compare(a.What, b.What) })
	for _, route := range slices.Sorted(maps.Keys(run.Owed)) {
		owed := slices.Sorted(maps.Keys(run.Owed[route]))
		r.Background = append(r.Background, notCovered{What: route, Why: "leaves work owed in " + strings.Join(owed, ", ") + " after the settle"})
	}
	r.NotCovered = run.NotCovered
	for _, drive := range slices.Sorted(maps.Keys(replayed)) {
		r.Replayed = append(r.Replayed, notCovered{What: drive, Why: "its Setup wrote " + strings.Join(slices.Sorted(maps.Keys(replayed[drive])), ", ") +
			" through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped"})
	}
	r.ServedOtherwise = run.ServedOtherwise
	for _, found := range run.Differences {
		switch {
		case found.Request < 0:
			r.Differences = append(r.Differences, located{difference: found, Route: "(the servers' boot)"})
		case found.Request >= len(run.Requests):
			r.Differences = append(r.Differences, located{difference: found, Route: "(after the last request)"})
		default:
			request := run.Requests[found.Request]
			found.World = request.World
			r.Differences = append(r.Differences, located{difference: found, Route: request.Mount, Step: request.Step, Setup: request.Setup,
				Caller: request.Caller, Target: request.Method + " " + request.Target})
			if request.Replay != nil {
				r.Differences[len(r.Differences)-1].Target = "the Setup's store writes, replayed"
			}
		}
	}
	r.First, r.Tally = firstAndTally(r.Differences)
	return r
}

func firstAndTally(differences []located) ([]located, []tallied) {
	if len(differences) == 0 {
		return nil, nil
	}
	first := slices.MinFunc(differences, func(a, b located) int { return cmp.Compare(a.Request, b.Request) }).Request
	var leading []located
	var tally []tallied
	at := map[string]int{}
	for _, found := range differences {
		if found.Request == first {
			leading = append(leading, found)
		}
		place := placeOf(found.Where)
		k, seen := at[place]
		if !seen {
			k, at[place] = len(tally), len(tally)
			tally = append(tally, tallied{Where: place, First: found.Request, Last: found.Request})
		}
		tally[k].Differences++
		tally[k].First, tally[k].Last = min(tally[k].First, found.Request), max(tally[k].Last, found.Request)
	}
	slices.SortStableFunc(tally, func(a, b tallied) int { return cmp.Compare(a.First, b.First) })
	return leading, tally
}

const shownDifferences = 200

func (r report) markdown() string {
	var text strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&text, format+"\n", args...) }
	line("# Side-by-side run")
	line("")
	line("Base `%s`, head `%s`: %d requests to %d routes (%d of them a drive's Setup sent), in %d worlds.", r.Base, r.Head, r.Requests,
		len(r.Sent), r.SetupRequests, len(r.Worlds))
	line("")
	if len(r.ServedOtherwise) > 0 {
		line("**%d requests the base answered otherwise than the recorder: the run is not as its drives meant.**", len(r.ServedOtherwise))
		line("")
		for _, served := range r.ServedOtherwise {
			line("- request %d, %s as %s: recorded %d, served %d", served.Request, served.Route, served.Caller, served.Recorded, served.Served)
		}
		line("")
	}
	if len(r.Differences) == 0 {
		line("**No difference.**")
	} else {
		line("**%d differences.**", len(r.Differences))
		line("")
		line("## The first difference")
		line("")
		line("Request %d, %s: %s.", r.First[0].Request, r.First[0].drive(), countOf(len(r.First)))
		line("")
		for _, found := range r.First {
			line("- %s%s: base %s, head %s", found.Where, found.row(), clip(found.Base), clip(found.Head))
		}
		line("")
		line("## Differences by where they are (%d)", len(r.Tally))
		line("")
		for _, place := range r.Tally {
			requests := fmt.Sprintf("requests %d to %d", place.First, place.Last)
			if place.First == place.Last {
				requests = fmt.Sprintf("request %d", place.First)
			}
			line("- %s: %s, %s", place.Where, countOf(place.Differences), requests)
		}
		line("")
		line("## Every difference")
		line("")
		for k, found := range r.Differences {
			if k == shownDifferences {
				line("- … and %d more, in report.json", len(r.Differences)-shownDifferences)
				break
			}
			line("- request %d, %s: %s%s: base %s, head %s", found.Request, found.drive(), found.Where, found.row(), clip(found.Base), clip(found.Head))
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
	section("Store writes replayed, not served", r.Replayed)
	section("Not covered", r.NotCovered)
	return text.String()
}

func countOf(differences int) string {
	if differences == 1 {
		return "1 difference"
	}
	return fmt.Sprintf("%d differences", differences)
}

// drive names what sent the request: its route, its tour step, its caller and its world, and for a
// Setup's request its place among them and what it sent.
func (found located) drive() string {
	name := found.Route
	if found.Step != "" {
		name += " [" + found.Step + "]"
	}
	if found.Caller != "" {
		name += " as " + found.Caller
	}
	if found.Setup > 0 {
		name = fmt.Sprintf("Setup request %d (%s) of %s", found.Setup, found.Target, name)
	}
	if found.World != "" {
		name += " (" + found.World + ")"
	}
	return name
}

func (found located) row() string {
	if found.Row == "" {
		return ""
	}
	return " (" + found.Row + ")"
}

func clip(text string) string {
	const most = 300
	text = strings.ReplaceAll(text, "\n", `\n`)
	if len(text) > most {
		return "`" + text[:most] + "`…"
	}
	return "`" + text + "`"
}
