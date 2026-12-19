package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// The routes module dispatch-legion holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-legion",
	"DELETE /api/v1/projects/{key}/legion/daemon",
	"DELETE /api/v2/projects/{key}/legion/daemon",
	"GET /api/v1/projects/{key}/legion/board",
	"GET /api/v1/projects/{key}/legion/daemon",
	"GET /api/v1/projects/{key}/legion/observations",
	"GET /api/v2/issues/{key}/step-tasks",
	"GET /api/v2/issues/{key}/steps",
	"GET /api/v2/legion/admission-blocks",
	"GET /api/v2/projects/{key}/legion/board",
	"GET /api/v2/projects/{key}/legion/daemon",
	"GET /api/v2/projects/{key}/legion/observations",
	"GET /api/v2/projects/{key}/plans",
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set",
	"PUT /api/v1/projects/{key}/legion/daemon",
	"PUT /api/v2/issues/{key}/plans/{id}",
	"PUT /api/v2/issues/{key}/steps/{id}",
	"PUT /api/v2/issues/{key}/steps/{id}/commit-set",
	"PUT /api/v2/issues/{key}/steps/{id}/experiment",
	"PUT /api/v2/issues/{key}/steps/{id}/rating",
	"PUT /api/v2/projects/{key}/legion/daemon",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v2/legion/admission-blocks": {target: "/api/v2/legion/admission-blocks",
		statement: statementOf(`\bfrom\s+legion_settings\s+s\s+left\s+join\s+legion_current\b`)},
	"GET /api/v1/projects/{key}/legion/daemon": {target: "/api/v1/projects/$project/legion/daemon", statement: statementOf(`\bfrom\s+legion_settings\s+where\s+project\b`)},
	"GET /api/v1/projects/{key}/legion/board": {target: "/api/v1/projects/$project/legion/board", statement: statementOf(`\bfrom\s+legion_reads\b`),
		volatile: []volatileMember{{"computed_at", readTime}}},
	"GET /api/v1/projects/{key}/legion/observations": {
		target:    "/api/v1/projects/$project/legion/observations?from=2026-01-01T00:00:00Z&to=2027-01-01T00:00:00Z",
		statement: statementOf(`\bfrom\s+legion_observations\s+where\s+project\b`),
	},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/issues/{key}/steps":                 {from: "GET /api/v1/issues/{key}/steps"},
	"GET /api/v2/projects/{key}/legion/board":        {from: "GET /api/v1/projects/{key}/legion/board"},
	"GET /api/v2/projects/{key}/legion/daemon":       {from: "GET /api/v1/projects/{key}/legion/daemon"},
	"GET /api/v2/projects/{key}/legion/observations": {from: "GET /api/v1/projects/{key}/legion/observations"},
	"GET /api/v2/projects/{key}/plans":               {from: "GET /api/v1/projects/{key}/plans"},
	"GET /api/v2/issues/{key}/step-tasks":            {from: "GET /api/v1/issues/{key}/steps", target: "/api/v2/issues/$issue/step-tasks"},
})

var _ = AddGoingMutatingRoutesWithNoTool([]string{
	"DELETE /api/v1/projects/{key}/legion/daemon",
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set",
	"PUT /api/v1/projects/{key}/legion/daemon",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"PUT /api/v2/issues/{key}/steps/{id}/experiment": {
		{Name: "an experiment outside the daemon's rule for names", Change: refusalBody("experiment", "Not A Name"), Code: apicode.StepInput},
		{Name: "a variant without its experiment", Change: refusalBody("experiment", nil), Code: apicode.StepInput},
		{Name: "neither the experiment nor the variant", Change: refusalWithoutExperiment, Code: apicode.StepInput},
		{Name: "a writer other than the issue's daemon", Change: refusalBody("actor", map[string]any{"kind": "session", "id": legionDaemonSessionPrefix + "OTHER"}), Code: apicode.StepWriter},
		{Name: "an id whose record is a run of another issue", Change: refusalStepOfAnotherIssue, Code: apicode.StepOtherIssue},
	},
	"PUT /api/v2/issues/{key}/steps/{id}/commit-set": {
		{Name: "a start_commit that is no whole commit id", Change: refusalBody("start_commit", headX[:39]), Code: apicode.StepInput},
		{Name: "a fix_check of a run named a retro", Change: refusalBody("kind", "retro"), Code: apicode.StepInput},
		{Name: "a writer other than the issue's daemon", Change: refusalBody("actor", map[string]any{"kind": "session", "id": legionDaemonSessionPrefix + "OTHER"}), Code: apicode.StepWriter},
		{Name: "an id whose record is a run of another issue", Change: refusalStepOfAnotherIssue, Code: apicode.StepOtherIssue},
	},
})

var _ = AddTourSteps("misc-legion", miscLegionTourSteps)

// miscLegionTourSteps is the route tour's step of the Legion admission blocks.
func miscLegionTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/legion/admission-blocks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project := tour.project(t)
				nameLegionDaemon(t, tour.handler, project, "http://legion-tour.example:13370")
				seedLegionObservation(t, tour.database, project, legion.AdmissionKey, legion.FieldAdmission, `{"cap":2}`,
					time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
				return tourRequest{As: alice}
			},
		},
	}
}

var _ = AddTourSteps("steps", stepsTourSteps)

// stepsTourSteps are the route tour's steps of an issue's step records, their rating, their
// experiment and their commits: the read of the runs of an issue, the end of a run its start has
// made, as the issue's daemon writes it, the rating of a retro its start has made, the experiment
// and the variant of a run its start has made, and the commits of a run its start has made. A
// run's {id} names a stored record only to a write that cannot make one, so the write's missing
// step is a write that names no identity, the end, the rating, the experiment or the commits, sent
// to an id no record has. It holds the plans too: the plan of a run, whose write makes the plan
// whatever id it names, so its {id} names no missing object, and the read of a project's finished
// issues, one closed with its plan. And it holds the read of an issue's tasks with their needs: a
// plan of two tasks, b needing a, a run of a, and b unrun.
func stepsTourSteps() []tourStep {
	issueMissing := tourMissing{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/step-tasks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.writeTwoTasks(t, issue)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: tourPerson("alice")}
			},
			Missing: []tourMissing{issueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/steps", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.writeStep(t, issue, uuid.NewString(), tourStepStart())
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: tourPerson("alice")}
			},
			Missing: []tourMissing{issueMissing},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				run := uuid.NewString()
				tour.writeStep(t, issue, run, tourStepStart())
				return stepWriteOf(issue, run, tourStepEnd())
			},
			Missing: []tourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/rating", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				run := uuid.NewString()
				tour.writeStep(t, issue, run, tourRetroStart())
				return stepWriteOf(issue, run, tourRating())
			},
			Missing: []tourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/experiment", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				run := uuid.NewString()
				tour.writeStep(t, issue, run, tourStepStart())
				return stepWriteOf(issue, run, tourExperiment())
			},
			Missing: []tourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				run := uuid.NewString()
				tour.writeStep(t, issue, run, tourStepStart())
				return stepWriteOf(issue, run, tourCommits())
			},
			Missing: []tourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/plans/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return stepWriteOf(tour.issue(t), uuid.NewString(), tourDefaultPlan())
			},
			Missing: []tourMissing{issueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/plans", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.writePlan(t, issue, uuid.NewString(), tourDefaultPlan())
				closeIssue(t, tour.handler, issue.Key)
				return tourRequest{Path: map[string]string{"key": tour.projectOf(t, issue)}, As: tourPerson("alice")}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
	}
}
