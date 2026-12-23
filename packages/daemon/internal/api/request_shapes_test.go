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
	"POST " + OperatorFlowHoldsRoute:                         sameBuild + " (`legion project flow-holds`)",
	"POST " + ProjectFlowHoldsRoute:                          "the controller grant route is available to HTTP callers; no plugin sends it",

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
