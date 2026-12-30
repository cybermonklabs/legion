package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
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
	Differences []sidebyside.ComparisonDifference
	Changed     map[string]bool
	Owed        map[string]map[string]bool
	// Unbuilt is each drive, or tour step, the recorder sent nothing of on a world, with its reason.
	Unbuilt []sidebyside.Unbuilt
	// Unset is each part of the server that the world's server is built without (sidebyside.World.Unset).
	Unset []string
	// NotCovered is what the run itself found it could not compare.
	NotCovered []notCovered
	// ServedOtherwise is each request the base answered with another status than the recorder's
	// own server did: the run did not send it to the world its drive meant.
	ServedOtherwise []servedOtherwise
	// Private holds, for each table, whether it held a row in a private project before the requests
	// on the base and on the head: in the seed of a world, or written by a Setup. NoPath is each table
	// whose rows reach no project.
	Private map[string][2]bool
	NoPath  map[string]bool
	// Unheld is each row a request or a replay names that a side holds none of in its place, or several
	// it cannot tell apart: that side was not in the state the line needs.
	Unheld []unheld
	// Emptied is each list the recorder answered with items and neither side did: the two agree, and
	// show nothing.
	Emptied []emptied
	// Sent counts the lines of the stream each side was sent, and Worlds each world's.
	Sent   [2]int
	Worlds []worldCount
	// Moved counts the requests that named a time their drive read from the recorder's clock.
	Moved int
	// Unmade is each kind of request the recorder could not make for a route.
	Unmade []sidebyside.UnmadeFor
	// Answered is what the base answered each line of Requests, zero for a line that is no request.
	Answered []baseAnswer
	// Rewritten is each row the two sides wrote in other steps, which is no difference.
	Rewritten []sidebyside.ComparisonRewrite
	// Stopped is set where the run of the world ended before its last request; Requests ends there too.
	Stopped *stoppedWorld
	// Accepted counts, for each difference the subject accepts, the rows it let pass.
	Accepted []int
}

// worldCount is how many lines a world's recorder wrote, a Setup's store writes and states among them, and
// how many each side was sent.
type worldCount struct {
	World    string `json:"world"`
	Recorded int    `json:"recorded"`
	Base     int    `json:"base"`
	Head     int    `json:"head"`
	// Stopped is set where a side never settled, so that the rest of the lines were not sent.
	Stopped *stoppedWorld `json:"stopped,omitempty"`
}

func (count worldCount) short() bool {
	return count.Stopped == nil && (count.Base < count.Recorded || count.Head < count.Recorded)
}

type emptied struct {
	Request int    `json:"request"`
	Route   string `json:"route"`
	Caller  string `json:"caller"`
	List    string `json:"list"`
}

func newRunLog(covered []notCovered) *runLog {
	return &runLog{Changed: map[string]bool{}, Owed: map[string]map[string]bool{}, NotCovered: covered,
		Private: map[string][2]bool{}, NoPath: map[string]bool{}}
}

type unheld struct {
	Request int    `json:"request"`
	Route   string `json:"route"`
	Side    string `json:"side"`
	Row     string `json:"row"`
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
	sidebyside.ComparisonDifference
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
	return sidebyside.ComparisonPointer(where)
}

type report struct {
	Base string `json:"base"`
	Head string `json:"head"`
	// SameCode is whether the base and the head build one server, so that the run judges no change.
	SameCode        bool              `json:"same_code"`
	Subject         string            `json:"subject,omitempty"`
	Filter          []string          `json:"filter,omitempty"`
	Steps           []stepsFile       `json:"steps,omitempty"`
	Worlds          []string          `json:"worlds"`
	ByWorld         []worldCount      `json:"by_world"`
	Requests        int               `json:"requests"`
	SetupRequests   int               `json:"setup_requests"`
	Sent            []routeCount      `json:"sent"`
	NotSent         []notCovered      `json:"not_sent"`
	UnchangedTables []string          `json:"unchanged_tables"`
	NoPrivateRows   []notCovered      `json:"no_private_rows"`
	LeftOut         []notCovered      `json:"left_out"`
	Matched         []notCovered      `json:"matched_not_held_equal"`
	Background      []notCovered      `json:"background_not_covered"`
	NotCovered      []notCovered      `json:"not_covered"`
	Replayed        []notCovered      `json:"replayed_not_served"`
	ServedOtherwise []servedOtherwise `json:"served_otherwise"`
	Unheld          []unheld          `json:"unheld"`
	Emptied         []emptied         `json:"emptied"`
	Unproven        []notCovered      `json:"unproven"`
	MovedTimes      int               `json:"moved_times"`
	Accepted        []acceptedCount   `json:"accepted,omitempty"`
	Rewritten       []rewriteCount    `json:"rewritten"`
	Differences     []located         `json:"differences"`
	// First is every difference charged to the first request, in the order of the requests, that
	// differs; Tally counts all the differences by where they are, in the order each place first
	// differs. A fault's first difference can shift what every later request writes, and these
	// name it before the differences that follow from it.
	First []located `json:"first"`
	Tally []tallied `json:"tally"`
	kindReport
	guardReport
	mixReport
}

// scope is what the report names as not covered: the subject's routes and tables, or every route
// and table where no subject is given, and the --route filter and --steps files of the run, if any.
// Differences are reported whole, whatever route they are on.
type scope struct {
	subject string
	routes  map[string]bool
	tables  map[string]bool
	filter  []string
	steps   []stepsFile
	// accepted are the differences the subject's owner accepts.
	accepted []acceptance
}

// subjectFile is the --subject file: the subject's name, its routes as --route names them, its tables,
// and the differences its owner accepts.
type subjectFile struct {
	Name     string       `json:"name"`
	Routes   []string     `json:"routes"`
	Tables   []string     `json:"tables"`
	Accepted []acceptance `json:"accepted"`
}

// readSubject reads the --subject file. A route that names no mount is refused, as a mistyped one.
func readSubject(path string, mounts []sidebyside.Mount) (scope, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return scope{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	var file subjectFile
	if err := decoder.Decode(&file); err != nil {
		return scope{}, fmt.Errorf("decode the subject %s: %w", path, err)
	}
	if file.Name == "" || len(file.Routes) == 0 || len(file.Tables) == 0 {
		return scope{}, fmt.Errorf("the subject %s names no name, route or table", path)
	}
	routes, err := selectRoutes(mounts, file.Routes)
	if err != nil {
		return scope{}, fmt.Errorf("the subject %s: %w", path, err)
	}
	for _, order := range file.Accepted {
		if err := order.check(mounts); err != nil {
			return scope{}, fmt.Errorf("the subject %s: %w", path, err)
		}
	}
	of := scope{subject: file.Name, routes: map[string]bool{}, tables: map[string]bool{}, accepted: file.Accepted}
	for _, mount := range routes {
		of.routes[mount.Name()] = true
	}
	for _, table := range file.Tables {
		of.tables[table] = true
	}
	return of, nil
}

// holds refuses a subject that names a table the servers' databases do not hold, as a mistyped one.
func (of scope) holds(tables []string) error {
	named := slices.Collect(maps.Keys(of.tables))
	for _, order := range of.accepted {
		named = append(named, order.Table)
	}
	slices.Sort(named)
	for _, table := range named {
		if !slices.Contains(tables, table) {
			return fmt.Errorf("the subject %s names the table %q, which the servers' databases do not hold", of.subject, table)
		}
	}
	return nil
}

func (of scope) route(name string) bool { return of.routes == nil || of.routes[name] }

// table holds a table, or a column or member of a table written table.column.
func (of scope) table(name string) bool {
	table, _, _ := strings.Cut(name, ".")
	return of.tables == nil || of.tables[table]
}

func newReport(input []sidebyside.Mount, tables []string, run *runLog, of scope) report {
	r := report{Subject: of.subject, Filter: of.filter, Steps: of.steps, Rewritten: countRewritten(run), kindReport: newKindReport(input, run, of), guardReport: newGuardReport(run, of)}
	for k, order := range of.accepted {
		counted := acceptedCount{acceptance: order}
		if k < len(run.Accepted) {
			counted.Count = run.Accepted[k]
		}
		r.Accepted = append(r.Accepted, counted)
	}
	sent := map[string]*routeCount{}
	callers := map[string]map[string]bool{}
	worlds := map[string]bool{}
	replayed := map[string]map[string]bool{}
	// accounted is each drive that was sent, or that the report names as failed.
	accounted := map[[2]string]bool{}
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
		if !request.Sent() {
			continue
		}
		r.Requests++
		if request.Setup > 0 {
			r.SetupRequests++
			continue
		}
		accounted[[2]string{request.Mount, request.Step}] = true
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
	unbuilt := map[string]bool{}
	for _, drive := range run.Unbuilt {
		unbuilt[drive.Mount] = true
		named := notCovered{What: drive.Mount, Why: drive.Reason + " (on " + drive.World + ")"}
		if drive.Step != "" {
			named.What += " step " + drive.Step
		}
		if drive.Failed {
			accounted[[2]string{drive.Mount, drive.Step}] = true
			r.Unproven = append(r.Unproven, named)
		}
		if of.route(drive.Mount) {
			r.NotSent = append(r.NotSent, named)
		}
	}
	for _, file := range of.steps {
		for _, step := range file.Steps {
			filtered := len(of.filter) > 0 && !slices.ContainsFunc(input, func(mount sidebyside.Mount) bool { return mount.Name() == step.Mount })
			if !filtered && !accounted[[2]string{step.Mount, step.Name}] {
				r.Unproven = append(r.Unproven, notCovered{What: step.Mount + " step " + step.Name, Why: file.Name + " adds it, and no world was sent its request"})
			}
		}
	}
	for _, mount := range input {
		if count := sent[mount.Name()]; count != nil {
			r.Sent = append(r.Sent, *count)
			continue
		}
		if !of.route(mount.Name()) || unbuilt[mount.Name()] {
			continue
		}
		why := "the recorder built no request for it"
		if !mount.Driven {
			why = "no drive holds a request for it"
		} else if slices.ContainsFunc(run.Worlds, func(count worldCount) bool { return count.Stopped != nil && count.Stopped.unsent[mount.Name()] }) {
			why = "its requests come after the one at which a world stopped"
		}
		r.NotSent = append(r.NotSent, notCovered{What: mount.Name(), Why: why})
	}
	slices.SortStableFunc(r.NotSent, func(a, b notCovered) int { return cmp.Compare(a.What, b.What) })
	for _, table := range tables {
		if _, out := sidebyside.ProcessTables[table]; !out && !run.Changed[table] && of.table(table) {
			r.UnchangedTables = append(r.UnchangedTables, table)
		}
	}
	for _, table := range tables {
		private := run.Private[table]
		var why string
		switch {
		case !of.table(table):
			continue
		case run.NoPath[table]:
			why = "its rows reach no project"
		case !private[sidebyside.ComparisonBase] && !private[sidebyside.ComparisonHead]:
			why = "no row in a private project on the base or the head before the requests, from the seed or a Setup"
		case !private[sidebyside.ComparisonBase]:
			why = "no row in a private project on the base before the requests, from the seed or a Setup"
		case !private[sidebyside.ComparisonHead]:
			why = "no row in a private project on the head before the requests, from the seed or a Setup"
		default:
			continue
		}
		r.NoPrivateRows = append(r.NoPrivateRows, notCovered{What: table, Why: why})
	}
	for name, why := range sidebyside.TraceHeaders {
		r.LeftOut = append(r.LeftOut, notCovered{What: "header " + name, Why: why})
	}
	for name, why := range sidebyside.LeftOutHeaders {
		r.LeftOut = append(r.LeftOut, notCovered{What: "header " + name, Why: why})
	}
	for name, why := range sidebyside.DerivedHeaders {
		r.LeftOut = append(r.LeftOut, notCovered{What: "header " + name, Why: why})
	}
	for table, why := range sidebyside.ProcessTables {
		if of.table(table) {
			r.LeftOut = append(r.LeftOut, notCovered{What: "table " + table, Why: why})
		}
	}
	for table, why := range sidebyside.UnorderedTables {
		if of.table(table) {
			r.LeftOut = append(r.LeftOut, notCovered{What: "the order of the rows of table " + table, Why: why})
		}
	}
	for member, why := range sidebyside.LeftOutAnswerMembers {
		r.LeftOut = append(r.LeftOut, notCovered{What: "member " + member + " of an answer", Why: why})
	}
	for route, members := range sidebyside.LeftOutRouteMembers {
		for member, why := range members {
			r.LeftOut = append(r.LeftOut, notCovered{What: "member " + member + " of an answer of " + route, Why: why})
		}
	}
	for member, why := range sidebyside.LeftOutEnvelopeMembers {
		r.LeftOut = append(r.LeftOut, notCovered{What: "member " + member + " of a published envelope", Why: why})
	}
	for column, why := range sidebyside.LeftOutColumns {
		if of.table(column) {
			r.LeftOut = append(r.LeftOut, notCovered{What: "column " + column, Why: why})
		}
	}
	for column, members := range sidebyside.LeftOutColumnMembers {
		for member, why := range members {
			if of.table(column) {
				r.LeftOut = append(r.LeftOut, notCovered{What: "member " + member + " of column " + column, Why: why})
			}
		}
	}
	for column, spec := range sidebyside.SegmentedColumns {
		if of.table(column) {
			r.LeftOut = append(r.LeftOut, notCovered{What: "the transaction ids in column " + column, Why: spec.Why})
		}
	}
	slices.SortFunc(r.LeftOut, func(a, b notCovered) int { return cmp.Compare(a.What, b.What) })
	for _, route := range slices.Sorted(maps.Keys(run.Owed)) {
		owed := slices.Sorted(maps.Keys(run.Owed[route]))
		r.Background = append(r.Background, notCovered{What: route, Why: "leaves work owed in " + strings.Join(owed, ", ") + " after the settle"})
	}
	r.NotCovered = run.NotCovered
	for _, member := range slices.Sorted(maps.Keys(sidebyside.ComputedTimes)) {
		r.Matched = append(r.Matched, notCovered{What: "member " + member + " of an answer", Why: sidebyside.ComputedTimes[member] + sidebyside.ComputedMatch})
	}
	for _, name := range slices.Sorted(maps.Keys(sidebyside.ComputedColumns)) {
		if table, _, _ := strings.Cut(name, "."); of.table(table) {
			r.Matched = append(r.Matched, notCovered{What: "column " + name, Why: sidebyside.ComputedColumns[name] + sidebyside.ComputedMatch})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(sidebyside.MicrosecondColumns)) {
		if of.table(name) {
			r.Matched = append(r.Matched, notCovered{What: "column " + name, Why: sidebyside.MicrosecondColumns[name] + sidebyside.MicrosecondsMatch})
		}
	}
	for _, member := range slices.Sorted(maps.Keys(sidebyside.Ages)) {
		r.Matched = append(r.Matched, notCovered{What: "member " + member + " of an answer", Why: sidebyside.Ages[member] + sidebyside.AgesMatch})
	}
	for _, column := range slices.Sorted(maps.Keys(sidebyside.SealedTokens)) {
		if name := sidebyside.ConnectionsTable + "." + column; of.table(name) {
			r.Matched = append(r.Matched, notCovered{What: "column " + name, Why: sidebyside.SealedMatch})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(sidebyside.TimesLeft)) {
		r.Matched = append(r.Matched, notCovered{What: "header " + name, Why: sidebyside.TimesLeft[name] + sidebyside.TimesLeftMatch})
	}
	for _, mount := range input {
		if order, listed := idOrdered[mount.Name()]; listed {
			r.Matched = append(r.Matched, notCovered{What: "the rows " + mount.Name() + " lists", Why: "it lists them " + order})
		}
	}
	for _, drive := range slices.Sorted(maps.Keys(replayed)) {
		r.Replayed = append(r.Replayed, notCovered{What: drive, Why: "its Setup wrote " + strings.Join(slices.Sorted(maps.Keys(replayed[drive])), ", ") +
			" through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped"})
	}
	r.ServedOtherwise, r.Unheld, r.Emptied, r.MovedTimes = run.ServedOtherwise, run.Unheld, run.Emptied, run.Moved
	r.ByWorld = run.Worlds
	for _, found := range run.Differences {
		switch {
		case found.Request < 0:
			r.Differences = append(r.Differences, located{ComparisonDifference: found, Route: "(the servers' boot)"})
		case found.Request >= len(run.Requests):
			r.Differences = append(r.Differences, located{ComparisonDifference: found, Route: "(after the last request)"})
		default:
			request := run.Requests[found.Request]
			found.World = request.World
			r.Differences = append(r.Differences, located{ComparisonDifference: found, Route: request.Mount, Step: request.Step, Setup: request.Setup,
				Caller: request.Caller, Target: request.Method + " " + request.Target})
			if request.Replay != nil {
				r.Differences[len(r.Differences)-1].Target = "the Setup's store writes, replayed"
			}
			if request.State != nil {
				r.Differences[len(r.Differences)-1].Target = "what the Setup set outside the database"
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

// verdict is the run's exit and why.
func (r report) verdict() (int, string) {
	exit, why := r.outcome()
	accepted := 0
	for _, order := range r.Accepted {
		accepted += order.Count
	}
	if accepted > 0 {
		why += fmt.Sprintf("; besides %d differences that the subject accepts", accepted)
	}
	rows, stopped := 0, 0
	for _, count := range r.Rewritten {
		rows += count.Rows
	}
	if rows > 0 {
		why += fmt.Sprintf("; besides %d rows written another number of times or in other steps, which end the same", rows)
	}
	for _, count := range r.ByWorld {
		if count.Stopped != nil {
			stopped++
		}
	}
	if stopped > 0 {
		why += fmt.Sprintf("; %d worlds stopped where a side never settled, so what follows there was not compared", stopped)
	}
	if r.SameCode {
		why += "; both sides are the same code, so the run judges no change"
	}
	return exit, why
}

func (r report) outcome() (int, string) {
	var amiss []string
	short, unsettled := 0, 0
	for _, count := range r.ByWorld {
		if count.Stopped != nil && len(count.Stopped.Never) == 2 {
			unsettled++
		}
		if count.short() {
			short++
		}
	}
	for _, count := range []struct {
		found int
		what  string
	}{
		{len(r.ServedOtherwise), "requests the base answered otherwise than the recorder"},
		{len(r.Unheld), "rows a request or a replay names that a side does not hold, or holds beside others just like them"},
		{len(r.Emptied), "lists the recorder filled and neither side did"},
		{short, "worlds of which a side was sent fewer lines than the recorder wrote"},
		{unsettled, "worlds in which neither side settled"},
		{len(r.Unproven), "drives that failed on the recorder or were sent nowhere"},
		{len(r.Silent), "kinds of request neither sent nor named for a route"},
		{len(r.Unreached), "routes of the mix that none of its requests reached"},
	} {
		if count.found > 0 {
			amiss = append(amiss, fmt.Sprintf("%d %s", count.found, count.what))
		}
	}
	if len(amiss) > 0 {
		return 2, fmt.Sprintf("the run is not as its drives meant: %s; %d differences in what was sent", strings.Join(amiss, ", "), len(r.Differences))
	}
	if len(r.Differences) > 0 {
		return 1, fmt.Sprintf("%d differences", len(r.Differences))
	}
	return 0, "no difference"
}

const shownDifferences = 200

func (r report) markdown() string {
	var text strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&text, format+"\n", args...) }
	line("# Side-by-side run")
	line("")
	if len(r.Filter) > 0 {
		line("**Filtered by --route (`%s`): only the routes it names were sent, so this report is no record of a run.**", strings.Join(r.Filter, "`, `"))
		line("")
	}
	if r.SameCode {
		line("**Both sides are the same code: the base and the head build one server, so this run judges no change.**")
		line("")
	}
	line("Base `%s`, head `%s`: %d requests to %d routes (%d of them a drive's Setup sent), in %d worlds.", r.Base, r.Head, r.Requests,
		len(r.Sent), r.SetupRequests, len(r.Worlds))
	line("")
	if r.Subject != "" {
		line("Subject `%s`: the routes sent nothing, the tables no request changed and the fields left out below are the subject's; the differences are every route's.", r.Subject)
		line("")
	}
	for _, file := range r.Steps {
		place := "beside the base's own files"
		if file.Replaces {
			place = "in place of the base's own file of that name"
		}
		line("The base's binary, which records the requests, was built with `%s` (SHA-256 `%s`) %s. Its steps:", file.Name, file.SHA256, place)
		line("")
		for _, step := range file.Steps {
			line("- %s step %s", step.Mount, step.Name)
		}
		line("")
	}
	if len(r.ServedOtherwise) > 0 {
		line("**%d requests the base answered otherwise than the recorder: the run is not as its drives meant.**", len(r.ServedOtherwise))
		line("")
		for _, served := range r.ServedOtherwise {
			line("- request %d, %s as %s: recorded %d, served %d", served.Request, served.Route, served.Caller, served.Recorded, served.Served)
		}
		line("")
	}
	if len(r.Unheld) > 0 {
		line("**%d rows a request or a replay names are not on a side, or stand there beside others just like them: the run is not as its drives meant.**", len(r.Unheld))
		line("")
		for _, row := range r.Unheld {
			line("- request %d, %s: the %s holds no such row, or several it cannot tell apart: %s", row.Request, row.Route, row.Side, clip(row.Row))
		}
		line("")
	}
	if len(r.Emptied) > 0 {
		line("**%d lists the recorder filled and neither side did: the two sides agree there and show nothing.**", len(r.Emptied))
		line("")
		for _, list := range r.Emptied {
			line("- request %d, %s as %s: %s", list.Request, list.Route, list.Caller, list.List)
		}
		line("")
	}
	if len(r.Unproven) > 0 {
		line("**%d drives failed on the recorder or were sent nowhere: the run does not show what they were written to show.**", len(r.Unproven))
		line("")
		for _, drive := range r.Unproven {
			line("- %s: %s", drive.What, drive.Why)
		}
		line("")
	}
	if r.MovedTimes > 0 {
		line("%d requests named a time their drive read from the recorder's clock; both sides were sent it moved to the run's.", r.MovedTimes)
		line("")
	}
	for _, count := range r.ByWorld {
		if stopped := count.Stopped; stopped != nil {
			line("**The world %s stopped at request %d, after which the %s never settled: %d of its %d lines were not sent.** What request %d wrote was not compared.",
				count.World, stopped.Request, strings.Join(stopped.Never, " and the "), stopped.Unsent, count.Recorded, stopped.Request)
			line("")
		}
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
			line("- %s%s%s: base %s, head %s", found.Where, found.row(), found.passing(), clip(found.Base), clip(found.Head))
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
		line("%s holds, by the request's number, the whole of what both sides were sent, answered, stored and published there.", differingFile)
		line("")
		if slices.ContainsFunc(r.Differences, func(found located) bool { return found.Passing }) {
			line("A write that is %s is no value the request left: the run finds no difference in the rows of its table as each transaction left them, and no other transaction reads what stood between.", replacedLater)
			line("")
		}
		for k, found := range r.Differences {
			if k == shownDifferences {
				line("- … and %d more, in report.json", len(r.Differences)-shownDifferences)
				break
			}
			line("- request %d, %s: %s%s%s: base %s, head %s", found.Request, found.drive(), found.Where, found.row(), found.passing(), clip(found.Base), clip(found.Head))
		}
	}
	if len(r.Accepted) > 0 {
		line("")
		line("## Differences the subject accepts (%d)", len(r.Accepted))
		line("")
		for _, order := range r.Accepted {
			met := fmt.Sprintf("met %d times", order.Count)
			if order.Count == 0 {
				met = "matched nothing, so the subject can drop it"
			}
			line("- %s: %s. Accepted in %s", order, met, order.By)
		}
	}
	line("")
	line("## Rows written another number of times, or in other steps, by one transaction (%d)", len(r.Rewritten))
	line("")
	if len(r.Rewritten) > 0 {
		line("No difference. At each of these requests the run compared, once the transaction had ended, every row with all its values, the events with their order, and the answer: all are the same on both sides. %s holds both sides' writes there.", differingFile)
		line("")
	}
	for _, count := range r.Rewritten {
		steps := ""
		if count.Base == count.Head {
			steps = ", in other steps"
		}
		line("- %s: the base wrote a row %d times and the head %d%s, at %d requests, the first request %d, %s", count.Table, count.Base, count.Head, steps,
			count.Requests, count.First, count.Route)
	}
	section := func(title string, items []notCovered) {
		line("")
		line("## %s (%d)", title, len(items))
		line("")
		for _, item := range items {
			line("- %s: %s", item.What, item.Why)
		}
	}
	line("")
	line("## What each world was sent (%d)", len(r.ByWorld))
	line("")
	for _, count := range r.ByWorld {
		if count.Recorded == 0 {
			line("- %s: nothing recorded, so nothing sent", count.World)
			continue
		}
		line("- %s: %d lines recorded, %d sent to the base and %d to the head", count.World, count.Recorded, count.Base, count.Head)
	}
	section("Routes, and drives of a route, sent nothing", r.NotSent)
	line("")
	r.kindReport.sections(line)
	r.guardReport.sections(line)
	r.mixReport.sections(line)
	line("")
	line("## Tables no request changed (%d)", len(r.UnchangedTables))
	line("")
	line("%s", strings.Join(r.UnchangedTables, ", "))
	section("Tables with no private-project row", r.NoPrivateRows)
	section("Values left out of the comparison (but for a trace header and a table, whether each side holds one, how many times and as which JSON kind is compared)", r.LeftOut)
	section("Values matched rather than held equal", r.Matched)
	section("Background work not covered", r.Background)
	section("Store writes replayed, not served", r.Replayed)
	section("Not covered", r.NotCovered)
	r.kindReport.byRoute(line)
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

// replacedLater is how the report marks a difference that is Passing.
const replacedLater = "replaced later in its transaction"

func (found located) passing() string {
	if !found.Passing {
		return ""
	}
	return ", " + replacedLater
}

func clip(text string) string {
	const most = 300
	text = strings.ReplaceAll(text, "\n", `\n`)
	if len(text) > most {
		return "`" + text[:most] + "`…"
	}
	return "`" + text + "`"
}
