package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

const requestShapesFixture = "request-shapes.json"

type requestShape struct {
	Contract   int      `json:"contract"`
	Route      string   `json:"route"`
	FieldPaths []string `json:"fieldPaths"`
}

var frozenPluginRequests = map[string]reflect.Type{
	"POST /legion/v1/claims/register":         reflect.TypeFor[claim.RegisterRequest](),
	"POST /legion/v1/claims/ready":            reflect.TypeFor[claim.ReadyRequest](),
	"POST /legion/v1/claims/ready-for-update": reflect.TypeFor[claim.ReadyForUpdateRequest](),
	"POST /legion/v1/claims/exit":             reflect.TypeFor[claim.ExitRequest](),
	"POST /legion/v1/claims/turn-outcome":     reflect.TypeFor[claim.TurnOutcomeRequest](),
	"POST /legion/v1/claims/activity":         reflect.TypeFor[claim.ActivityRequest](),
	"POST /legion/v1/claims/release-records":  reflect.TypeFor[ReleaseRecordsRequest](),
	"POST /legion/v1/grants":                  reflect.TypeFor[GrantRequest](),
	"POST /legion/v1/handoff/complete":        reflect.TypeFor[HandoffCompleteRequest](),
	"POST /legion/v1/issues/status":           reflect.TypeFor[IssueStatusRequest](),
	"POST /legion/v1/claims/fresh-session":    reflect.TypeFor[ClaimRequest](),
	"POST /legion/v1/claims/compact":          reflect.TypeFor[ClaimRequest](),
	"POST /legion/v1/gates/register":          reflect.TypeFor[GateRegisterRequest](),
	"POST /legion/v1/plans/register":          reflect.TypeFor[PlanRegisterRequest](),
	"POST /legion/v1/tasks/stop":              reflect.TypeFor[TaskStopRequest](),
	"POST /legion/v1/waves/release":           reflect.TypeFor[WaveReleaseRequest](),
	"POST /legion/v1/phase/backward":          reflect.TypeFor[PhaseBackwardRequest](),
	"POST /legion/v1/phase/retry":             reflect.TypeFor[PhaseRetryRequest](),
	"POST /legion/v1/signoff":                 reflect.TypeFor[SignOffRequest](),
	"POST /legion/v1/roots/close":             reflect.TypeFor[RootCloseRequest](),
	"POST /legion/v1/children/rerun":          reflect.TypeFor[ChildRequest](),
	"POST /legion/v1/project/pause":           reflect.TypeFor[ProjectPauseRequest](),
	"POST /legion/v1/project/resume":          reflect.TypeFor[ProjectResumeRequest](),
	"POST /legion/v1/intake/replay":           reflect.TypeFor[IntakeReplayRequest](),
	"POST /legion/v1/intake/discard":          reflect.TypeFor[IntakeDiscardRequest](),
}

func pluginRequests() map[string]reflect.Type {
	requests := maps.Clone(frozenPluginRequests)
	for _, rows := range entriesTestRows() {
		maps.Copy(requests, rows.requests)
	}
	for route := range RemovedRoutes() {
		delete(requests, route)
	}
	return requests
}

const sameBuild = "the `legion` command sends this body, and it is built from the daemon's own commit, so no older build sends it"

var routesWithNoPluginBody = map[string]string{
	"POST /legion/v1/controller/secret":                      sameBuild + " (`legion controller start`)",
	"POST /legion/v1/controller/github-credential":           sameBuild + " (`legion controller start`)",
	"POST /legion/v1/operator/claims":                        sameBuild + " (`legion claims spawn`)",
	"POST /legion/v1/operator/claims/{token}/deliver":        sameBuild + " (`legion claims deliver`)",
	"POST /legion/v1/operator/claims/{token}/retry":          sameBuild + " (`legion claims retry`)",
	"POST /legion/v1/operator/claims/{token}/forget-session": sameBuild + " (`legion claims forget-session`)",
	"POST /legion/v1/operator/project/pause":                 sameBuild + " (`legion project pause`)",
	"POST /legion/v1/operator/project/resume":                sameBuild + " (`legion project resume`)",
	"POST " + ProjectReleaseRoute:                            sameBuild + " (`legion project release`)",
	"POST /legion/v1/operator/intake/replay":                 sameBuild + " (`legion intake replay`)",
	"POST /legion/v1/operator/intake/discard":                sameBuild + " (`legion intake discard`)",
	"POST /legion/v1/operator/project/p0-bound":              sameBuild + " (`legion project set-p0-bound`)",
	"POST /legion/v1/operator/project/p0-bound/clear":        sameBuild + " (`legion project clear-p0-bound`)",

	"POST /legion/v1/operator/issues/pod-release-confirmation": sameBuild + " (`legion issue confirm-pod-release`)",
}

var routesReadingNoBody = map[string]bool{
	"POST /legion/v1/operator/claims/{token}/suspend":       true,
	"POST /legion/v1/operator/claims/{token}/resume":        true,
	"POST /legion/v1/operator/claims/{token}/stop":          true,
	"POST /legion/v1/operator/claims/{token}/compact":       true,
	"POST /legion/v1/operator/claims/{token}/release-names": true,
	"POST /legion/v1/operator/claims/{token}/close":         true,
	"POST /legion/v1/children/park":                         true,
}

func requestFieldPaths(t *testing.T, typ reflect.Type) []string {
	t.Helper()
	shape := declaredShape{paths: map[string]declaredField{}, maps: map[string]bool{}, opaque: map[string]bool{}}
	walkDeclaredType(t, typ, "", declaredField{}, shape, nil)
	return slices.Sorted(maps.Keys(shape.paths))
}

func walkedRequests(t *testing.T) map[string][]string {
	t.Helper()
	requests := pluginRequests()
	walked := make(map[string][]string, len(requests))
	for route, typ := range requests {
		walked[route] = requestFieldPaths(t, typ)
	}
	return walked
}

func acceptedRow(declared []AcceptedField, route, field string) (AcceptedField, bool) {
	at := slices.IndexFunc(declared, func(row AcceptedField) bool { return row.Route == route && row.Field == field })
	if at < 0 {
		return AcceptedField{}, false
	}
	return declared[at], true
}

func acceptedLeft(declared []AcceptedField, route, field string, contract int) bool {
	row, isDeclared := acceptedRow(declared, route, field)
	return isDeclared && row.LeftAt <= contract
}

func requestShapesAt(walked map[string][]string, declared []AcceptedField, contract int) []requestShape {
	records := make([]requestShape, 0, len(walked))
	for _, route := range slices.Sorted(maps.Keys(walked)) {
		paths := slices.DeleteFunc(slices.Clone(walked[route]), func(path string) bool {
			return acceptedLeft(declared, route, path, contract)
		})
		records = append(records, requestShape{Contract: contract, Route: route, FieldPaths: paths})
	}
	return records
}

func sortedRequestShapes(records []requestShape) []requestShape {
	sorted := slices.Clone(records)
	slices.SortFunc(sorted, func(a, b requestShape) int {
		if a.Contract != b.Contract {
			return a.Contract - b.Contract
		}
		return strings.Compare(a.Route, b.Route)
	})
	return sorted
}

func readRequestShapes(t *testing.T) ([]requestShape, bool) {
	t.Helper()
	encoded, err := os.ReadFile(apifixture.Path(requestShapesFixture))
	if os.IsNotExist(err) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read %s: %v", requestShapesFixture, err)
	}
	var records []requestShape
	if err := json.Unmarshal(encoded, &records); err != nil {
		t.Fatalf("decode %s: %v", requestShapesFixture, err)
	}
	return records, true
}

func requestShapeProblems(onFile []requestShape, walked map[string][]string, declared []AcceptedField, removed map[string]int, current int) []string {
	problems := []string{}
	for _, record := range onFile {
		read, routed := walked[record.Route]
		if !routed {
			switch leftAt, isRemoved := removed[record.Route]; {
			case !isRemoved:
				problems = append(problems, fmt.Sprintf(
					"contract %d sends a body to %s, and no route of this daemon reads one there: a plugin of that contract is answered \"no route\"",
					record.Contract, record.Route))
			case leftAt <= record.Contract:
				problems = append(problems, fmt.Sprintf(
					"contract %d sends a body to %s, and requests.go's RemovedRoutes says the route left at %d, at or below that contract: correct its contract",
					record.Contract, record.Route, leftAt))
			}
			continue
		}
		for _, field := range record.FieldPaths {
			row, isDeclared := acceptedRow(declared, record.Route, field)
			switch {
			case isDeclared && row.LeftAt <= record.Contract:
				problems = append(problems, fmt.Sprintf(
					"%s: `%s` is a field of contract %d's request, and requests.go's AcceptedByName says it left at %d, at or below that contract: correct the row's LeftAt",
					record.Route, field, record.Contract, row.LeftAt))
			case slices.Contains(read, field), isDeclared:
			default:
				problems = append(problems, fmt.Sprintf(
					"%s: `%s` is a field of contract %d's request, and this daemon's request type no longer reads it, so readBody refuses every plugin of contract %d that sends it. Keep the field in the type and declare it in requests.go's AcceptedByName, with the contract it left at and what ignoring it means, or refuse its value with a sentence of its own where ignoring it would change what the call means.",
					record.Route, field, record.Contract, record.Contract))
			}
		}
		if record.Contract != current {
			continue
		}
		for _, field := range read {
			if _, isDeclared := acceptedRow(declared, record.Route, field); isDeclared || slices.Contains(record.FieldPaths, field) {
				continue
			}
			problems = append(problems, fmt.Sprintf(
				"%s: `%s` is a field this daemon's request type reads by name, and the record of contract %d does not hold it, and requests.go's AcceptedByName declares no row for it. If it is a field of contract %d's request, it is a contract change: add an entry (scripts/daemon-contract-entry.sh) and run `go test ./internal/api/ -update`, which writes its fixture (`-update-entry=<id>` writes an entry's fixture again). If the type reads it only so that an older plugin's body is read, declare it in AcceptedByName, with the contract it left at and what ignoring it means.",
				record.Route, field, current, current))
		}
	}
	for _, row := range declared {
		read, routed := walked[row.Route]
		switch {
		case !routed:
			problems = append(problems, fmt.Sprintf(
				"requests.go's AcceptedByName declares `%s` on %s, which is no route a plugin's body reaches", row.Field, row.Route))
		case !slices.Contains(read, row.Field):
			problems = append(problems, fmt.Sprintf(
				"%s: requests.go's AcceptedByName declares `%s` accepted by name, and the request type does not read it by name, so readBody refuses the body the row is written for as an unknown member",
				row.Route, row.Field))
		}
		if row.LeftAt <= ServingFloor || row.LeftAt > current {
			problems = append(problems, fmt.Sprintf(
				"%s: requests.go's AcceptedByName says `%s` left at %d, which is no contract above the floor %d and at or below this daemon's %d",
				row.Route, row.Field, row.LeftAt, ServingFloor, current))
		}
		if strings.TrimSpace(row.Ignoring) == "" {
			problems = append(problems, fmt.Sprintf(
				"%s: requests.go's AcceptedByName declares `%s` and does not say what ignoring it means", row.Route, row.Field))
		}
	}
	for _, route := range slices.Sorted(maps.Keys(removed)) {
		if leftAt := removed[route]; leftAt <= ServingFloor || leftAt > current {
			problems = append(problems, fmt.Sprintf(
				"requests.go's RemovedRoutes says %s left at %d, which is no contract above the floor %d and at or below this daemon's %d",
				route, leftAt, ServingFloor, current))
		}
	}
	return problems
}

// The frozen fixture itself, held to its own order and format. No flag writes it: the record of a
// contract above L is an entry's, in that entry's fixture (TestEntryFixtures), and
// TestEveryRecordedRequestFieldIsReadByName holds each record to the types.
func TestRequestShapesFixture(t *testing.T) {
	onFile, written := readRequestShapes(t)
	if !written {
		t.Fatalf("%s is missing: it holds the frozen records of the numbered entries, which no flag writes", requestShapesFixture)
	}
	frozenGolden(t, requestShapesFixture, sortedRequestShapes(onFile))
}

// Every field a recorded contract's plugin sends is a field this daemon's request type reads by
// name, or a row of AcceptedByName says why it no longer needs to be, and every row of that
// table is a field the type does read by name. The records are this build's: the frozen ones and
// those the entry fixtures compose (requestRecordsOfBuild). The record of this daemon's own
// contract is among them, and each of its routes is held to equal the type's field paths less the
// fields AcceptedByName declares for the route: a request type that loses a field before
// `-update` is red here, and so is one that reads a field its record does not hold and no row
// declares.
func TestEveryRecordedRequestFieldIsReadByName(t *testing.T) {
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten; run the suite again without -update")
	}
	for _, problem := range recordedRequestProblems(t) {
		t.Error(problem)
	}
}

func recordedRequestProblems(t *testing.T) []string {
	t.Helper()
	onFile := requestRecordsOfBuild(t)
	problems := requestShapeProblems(onFile, walkedRequests(t), AcceptedByName(), RemovedRoutes(), DaemonAPIVersion())
	routes := map[string]bool{}
	for _, record := range onFile {
		if record.Contract == DaemonAPIVersion() {
			routes[record.Route] = true
		}
	}
	for _, route := range slices.Sorted(maps.Keys(pluginRequests())) {
		if !routes[route] {
			problems = append(problems, fmt.Sprintf("%s has no record at contract %d: an entry that adds the route writes it into its fixture, with `go test ./internal/api/ -update`", route, DaemonAPIVersion()))
		}
	}
	return problems
}

func withScratchRequestEntry(t *testing.T, records []requestShape, walked map[string][]string, declared []AcceptedField, next int) []requestShape {
	t.Helper()
	before := contractRecords{Contract: DaemonAPIVersion()}
	for _, record := range records {
		if record.Contract == DaemonAPIVersion() {
			before.Requests = append(before.Requests, record)
		}
	}
	fixture, err := entryFixtureOf(before, contractRecords{Contract: next, Requests: requestShapesAt(walked, declared, next)})
	if err != nil {
		t.Fatalf("write the scratch entry's fixture: %v", err)
	}
	composed, err := composeEntries(before, []numberedFixture{{name: "scratch", number: next, fixture: fixture}})
	if err != nil {
		t.Fatalf("compose the scratch entry's record: %v", err)
	}
	return append(slices.Clone(records), composed[0].Requests...)
}

// What the request gate catches, shown by scratch changes to copies of the walked types and the
// declarations. A change of what a plugin sends is a new entry, a scratch one here, whose number
// is next, one above this daemon's own: the records of this build stay where they are, the types
// and the table are read as that entry's, and the scratch entry's record is the one `-update`
// writes into its fixture (withScratchRequestEntry).
func TestTheRequestGateCatchesARemovedField(t *testing.T) {
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten; run the suite again without -update")
	}
	onFile := requestRecordsOfBuild(t)
	const route, field = "POST /legion/v1/roots/close", "reason"
	next := DaemonAPIVersion() + 1
	walked := walkedRequests(t)
	if !slices.Contains(walked[route], field) {
		t.Fatalf("%s reads no `%s`; removing it proves nothing", route, field)
	}
	without := maps.Clone(walked)
	without[route] = slices.DeleteFunc(slices.Clone(walked[route]), func(path string) bool { return path == field })

	t.Run("a field leaves a request type with no declaration", func(t *testing.T) {
		var holding []int
		for _, record := range onFile {
			if record.Route == route && slices.Contains(record.FieldPaths, field) {
				holding = append(holding, record.Contract)
			}
		}
		if !slices.Contains(holding, DaemonAPIVersion()) {
			t.Fatalf("the record of contract %d holds no `%s` at %s; removing it proves nothing", DaemonAPIVersion(), field, route)
		}
		problems := requestShapeProblems(withScratchRequestEntry(t, onFile, without, AcceptedByName(), next), without, AcceptedByName(), RemovedRoutes(), next)
		if len(problems) != len(holding) {
			t.Fatalf("the gate reported %d problems, want one naming the field for each recorded contract whose request holds it, %v:\n%s",
				len(problems), holding, strings.Join(problems, "\n"))
		}
		for i, contract := range holding {
			t.Logf("the gate reported: %s", problems[i])
			for _, want := range []string{route, "`" + field + "`", fmt.Sprintf("contract %d", contract)} {
				if !strings.Contains(problems[i], want) {
					t.Errorf("the problem reads %q, want it to name %s", problems[i], want)
				}
			}
		}
		own := fmt.Sprintf("contract %d", DaemonAPIVersion())
		if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, own) }) {
			t.Errorf("no problem names %s, this daemon's own contract:\n%s", own, strings.Join(problems, "\n"))
		}
	})

	t.Run("a field leaves the contract and the type reads it by name with a declaration", func(t *testing.T) {
		declared := append(slices.Clone(AcceptedByName()), AcceptedField{Route: route, Field: field, LeftAt: next, Ignoring: "a scratch row"})
		if problems := requestShapeProblems(withScratchRequestEntry(t, onFile, walked, declared, next), walked, declared, RemovedRoutes(), next); len(problems) != 0 {
			t.Errorf("the gate reported problems for a declared field the type still reads:\n%s", strings.Join(problems, "\n"))
		}
		for _, record := range requestShapesAt(walked, declared, next) {
			if record.Route == route && slices.Contains(record.FieldPaths, field) {
				t.Errorf("the record of contract %d carries `%s`, which the declaration says left at %d", next, field, next)
			}
		}
	})

	t.Run("a declared field the type does not read by name", func(t *testing.T) {
		declared := append(slices.Clone(AcceptedByName()), AcceptedField{Route: route, Field: field, LeftAt: next, Ignoring: "a scratch row"})
		problems := requestShapeProblems(onFile, without, declared, RemovedRoutes(), next)
		if len(problems) != 1 || !strings.Contains(problems[0], "does not read it by name") {
			t.Fatalf("the gate reported %q, want the one problem saying the type does not read `%s` by name", problems, field)
		}
		t.Logf("the gate reported: %s", problems[0])
	})
}

// What the request gate catches at this daemon's own contract, shown by scratch changes to
// copies of the walked types and the declarations: a field the type reads that the record of
// this contract does not hold is either a field of this contract, which `-update` records in its
// entry's fixture, or a field read for an older plugin alone, which a row of AcceptedByName
// declares. With neither, the gate names the field, so the row that says why a field is still read
// cannot vanish unseen.
func TestTheRequestGateCatchesAReadFieldItsRecordDoesNotHold(t *testing.T) {
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten; run the suite again without -update")
	}
	onFile := requestRecordsOfBuild(t)
	walked := walkedRequests(t)
	wantNamed := func(t *testing.T, problems []string, route, field string) {
		t.Helper()
		if len(problems) != 1 {
			t.Fatalf("the gate reported %d problems, want the one naming the field:\n%s", len(problems), strings.Join(problems, "\n"))
		}
		t.Logf("the gate reported: %s", problems[0])
		for _, want := range []string{route, "`" + field + "`", fmt.Sprintf("contract %d", DaemonAPIVersion()), "-update", "AcceptedByName"} {
			if !strings.Contains(problems[0], want) {
				t.Errorf("the problem reads %q, want it to name %s", problems[0], want)
			}
		}
	}

	t.Run("a field read for an older plugin loses its declaration", func(t *testing.T) {
		const route, field = "POST /legion/v1/handoff/complete", "ready"
		if _, isDeclared := acceptedRow(AcceptedByName(), route, field); !isDeclared {
			t.Fatalf("requests.go's AcceptedByName declares no `%s` on %s; deleting the row proves nothing", field, route)
		}
		declared := slices.DeleteFunc(slices.Clone(AcceptedByName()), func(row AcceptedField) bool { return row.Route == route && row.Field == field })
		wantNamed(t, requestShapeProblems(onFile, walked, declared, RemovedRoutes(), DaemonAPIVersion()), route, field)
	})

	t.Run("a field of this contract the record does not hold yet", func(t *testing.T) {
		const route, field = "POST /legion/v1/roots/close", "scratchField"
		if slices.Contains(walked[route], field) {
			t.Fatalf("%s already reads `%s`; adding it proves nothing", route, field)
		}
		with := maps.Clone(walked)
		with[route] = slices.Sorted(slices.Values(append(slices.Clone(walked[route]), field)))
		wantNamed(t, requestShapeProblems(onFile, with, AcceptedByName(), RemovedRoutes(), DaemonAPIVersion()), route, field)
	})
}

// What the request gate catches of a removed route, shown by scratch copies of RemovedRoutes. The
// park route is the route that table names: records of this build hold its body, and no row of
// pluginRequests reads one there. Without its entry, each such record is a plugin answered "no
// route"; an entry whose contract is at or below a recorded contract is wrong for that record;
// and an entry whose contract is above this daemon's own would let this daemon's own record carry
// the route.
func TestTheRequestGateCatchesARemovedRouteItDoesNotDeclare(t *testing.T) {
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten; run the suite again without -update")
	}
	onFile := requestRecordsOfBuild(t)
	const route = "POST /legion/v1/children/park"
	if _, isRemoved := RemovedRoutes()[route]; !isRemoved {
		t.Fatalf("requests.go's RemovedRoutes declares no %s; deleting its entry proves nothing", route)
	}
	var holding []int
	for _, record := range onFile {
		if record.Route == route {
			holding = append(holding, record.Contract)
		}
	}
	if len(holding) == 0 {
		t.Fatalf("no record of this build holds %s; removing its entry proves nothing", route)
	}
	walked := walkedRequests(t)

	t.Run("the removal is not declared", func(t *testing.T) {
		removed := maps.Clone(RemovedRoutes())
		delete(removed, route)
		problems := requestShapeProblems(onFile, walked, AcceptedByName(), removed, DaemonAPIVersion())
		if len(problems) != len(holding) {
			t.Fatalf("the gate reported %d problems, want one for each recorded contract that sends %s a body, %v:\n%s",
				len(problems), route, holding, strings.Join(problems, "\n"))
		}
		for i, contract := range holding {
			t.Logf("the gate reported: %s", problems[i])
			for _, want := range []string{route, fmt.Sprintf("contract %d", contract), `"no route"`} {
				if !strings.Contains(problems[i], want) {
					t.Errorf("the problem reads %q, want it to name %s", problems[i], want)
				}
			}
		}
	})

	t.Run("the entry says the route left at a recorded contract", func(t *testing.T) {
		last := holding[len(holding)-1]
		removed := map[string]int{route: last}
		problems := requestShapeProblems(onFile, walked, AcceptedByName(), removed, DaemonAPIVersion())
		if len(problems) != 1 {
			t.Fatalf("the gate reported %d problems, want the one naming the record of contract %d:\n%s", len(problems), last, strings.Join(problems, "\n"))
		}
		t.Logf("the gate reported: %s", problems[0])
		for _, want := range []string{route, fmt.Sprintf("contract %d", last), fmt.Sprintf("left at %d", last), "correct its contract"} {
			if !strings.Contains(problems[0], want) {
				t.Errorf("the problem reads %q, want it to name %s", problems[0], want)
			}
		}
	})

	t.Run("the entry names a contract above this daemon's own", func(t *testing.T) {
		above := DaemonAPIVersion() + 1
		removed := map[string]int{route: above}
		problems := requestShapeProblems(onFile, walked, AcceptedByName(), removed, DaemonAPIVersion())
		if len(problems) != 1 {
			t.Fatalf("the gate reported %d problems, want the one naming the entry's contract %d:\n%s", len(problems), above, strings.Join(problems, "\n"))
		}
		t.Logf("the gate reported: %s", problems[0])
		for _, want := range []string{route, fmt.Sprintf("left at %d", above), "no contract above the floor"} {
			if !strings.Contains(problems[0], want) {
				t.Errorf("the problem reads %q, want it to name %s", problems[0], want)
			}
		}
	})
}

type requestDecodedPair struct {
	pattern string
	into    reflect.Type
}

var requestsDecoded = struct {
	mu    sync.Mutex
	pairs map[requestDecodedPair]bool
}{pairs: map[requestDecodedPair]bool{}}

func init() {
	requestDecoded = func(pattern string, into reflect.Type) {
		requestsDecoded.mu.Lock()
		defer requestsDecoded.mu.Unlock()
		requestsDecoded.pairs[requestDecodedPair{pattern: pattern, into: into}] = true
	}
}

func requestDecodedProblems() []string {
	requestsDecoded.mu.Lock()
	defer requestsDecoded.mu.Unlock()
	problems := []string{}
	for pair := range requestsDecoded.pairs {
		if pair.pattern == "" {
			continue
		}
		if routesReadingNoBody[pair.pattern] {
			problems = append(problems, fmt.Sprintf(
				"%s decoded a body into %s, and routesReadingNoBody says the route reads no body: correct the table, or the route", pair.pattern, pair.into))
			continue
		}
		if _, other := routesWithNoPluginBody[pair.pattern]; other {
			continue
		}
		want, plugin := pluginRequests()[pair.pattern]
		if !plugin {
			problems = append(problems, fmt.Sprintf(
				"%s decoded a body into %s, and none of pluginRequests, routesWithNoPluginBody and routesReadingNoBody names the route", pair.pattern, pair.into))
			continue
		}
		if pair.into != want {
			problems = append(problems, fmt.Sprintf(
				"%s decoded a body into %s, and pluginRequests names %s: the request gate walks a type the route does not read",
				pair.pattern, pair.into, want))
		}
	}
	slices.Sort(problems)
	return problems
}
