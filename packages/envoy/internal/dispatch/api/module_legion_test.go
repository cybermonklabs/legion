package api

import (
	"net/http"
	"net/url"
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
	"GET /api/v1/issues/{key}/attestations",
	"GET /api/v1/projects/{key}/legion/board",
	"GET /api/v1/projects/{key}/legion/daemon",
	"GET /api/v1/projects/{key}/legion/observations",
	"GET /api/v2/issues/{key}/attestations",
	"GET /api/v2/issues/{key}/step-tasks",
	"GET /api/v2/issues/{key}/steps",
	"GET /api/v2/legion/admission-blocks",
	"GET /api/v2/projects/{key}/legion/board",
	"GET /api/v2/projects/{key}/legion/daemon",
	"GET /api/v2/projects/{key}/legion/observations",
	"GET /api/v2/projects/{key}/plans",
	"GET /api/v2/workflow-changes",
	"POST /api/v2/projects/{key}/legion-outages",
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set",
	"PUT /api/v1/projects/{key}/legion/daemon",
	"PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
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
	"GET /api/v2/workflow-changes": {
		target:    "/api/v2/workflow-changes?day=2026-12-07",
		statement: statementOf(`\bfrom\s+workflow_tuples\b`),
	},
})

var _ = AddReadRowDrives(driveAtBothVersions("/issues/{key}/attestations", "/issues/$issue/attestations", `\bt\.from_kind\s*=\s*'attestation'`))

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/issues/{key}/steps":                 {from: "GET /api/v1/issues/{key}/steps"},
	"GET /api/v2/projects/{key}/legion/board":        {from: "GET /api/v1/projects/{key}/legion/board"},
	"GET /api/v2/projects/{key}/legion/daemon":       {from: "GET /api/v1/projects/{key}/legion/daemon"},
	"GET /api/v2/projects/{key}/legion/observations": {from: "GET /api/v1/projects/{key}/legion/observations"},
	"GET /api/v2/projects/{key}/plans":               {from: "GET /api/v1/projects/{key}/plans"},
	"GET /api/v2/issues/{key}/step-tasks":            {from: "GET /api/v1/issues/{key}/steps", target: "/api/v2/issues/$issue/step-tasks"},
})

var _ = AddV2CreateCalls(map[string]v2CreateCall{
	// The outage route opens the project's one outage issue, with its spec, and records the
	// obligation as a comment on it. Only /api/v2 serves it (declareRow, onlyV2), and only the
	// project's own proven daemon may call it, so a join is sent as the daemon of the fixture's
	// project, held to a 2xx, and the issue, its spec and the comment are held to their nodes.
	"POST /api/v2/projects/{key}/legion-outages": {
		postCall: postCall{succeeds: true, body: map[string]any{
			"action": "join", "item": 1, "effect": 1, "kind": "step",
			"subject": "LOCK-1/a/1/tester/1", "episode": 1, "last_error": "launch refused",
		}},
		daemon: true,
	},
})

var _ = AddGoingMutatingRoutesWithNoTool([]string{
	"DELETE /api/v1/projects/{key}/legion/daemon",
	// The Legion daemon's attestation record, which its session alone writes, as it alone writes the
	// step record below: no agent's command makes it.
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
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

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v1/issues/{key}/attestations", class: noVersion, handler: "(*server).listIssueAttestations"},
	{route: "GET /api/v1/projects/{key}/legion/board", class: noVersion, handler: "(*server).getLegionBoard"},
	{route: "GET /api/v1/projects/{key}/legion/daemon", class: noVersion, handler: "(*server).getLegionSetting"},
	// Reads legion_observations alone (LegionObservationsCountQuery, LegionObservationsPageQuery), after legionProject's read of projects.
	{route: "GET /api/v1/projects/{key}/legion/observations", class: noVersion, handler: "(*server).listLegionObservations"},
	{route: "GET /api/v2/issues/{key}/attestations", class: noVersion, handler: "(*server).listIssueAttestations"},
	{route: "GET /api/v2/issues/{key}/step-tasks", class: noVersion, handler: "(*server).listIssueStepTasksV2"},
	{route: "GET /api/v2/issues/{key}/steps", class: noVersion, handler: "(*server).listIssueStepsV2"},
	// legion.ListAdmissionBlocks reads legion_settings and legion_current; AdmissionOf decodes stored JSON.
	{route: "GET /api/v2/legion/admission-blocks", class: noVersion, handler: "(*server).getLegionAdmissionBlocks"},
	{route: "GET /api/v2/projects/{key}/legion/board", class: noVersion, handler: "(*server).getLegionBoard"},
	{route: "GET /api/v2/projects/{key}/legion/daemon", class: noVersion, handler: "(*server).getLegionSetting"},
	// Reads legion_observations alone (LegionObservationsCountQuery, LegionObservationsPageQuery), after legionProject's read of projects.
	{route: "GET /api/v2/projects/{key}/legion/observations", class: noVersion, handler: "(*server).listLegionObservations"},
	{route: "GET /api/v2/projects/{key}/plans", class: noVersion, handler: "(*server).listProjectPlansV2"},
	// Reads workflow_tuples, workflow_nodes and issues (workflowChangesStatement).
	{route: "GET /api/v2/workflow-changes", class: noVersion, handler: "(*server).getWorkflowChanges"},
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
// plan of two tasks, b needing a, a run of a, and b unrun. Last, an issue's attestations: the
// daemon's write of one, which makes it whatever key it names, so only its {key} names a missing
// object, and the read of an issue's attestations, one written.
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
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return attestationWriteOf(tour.issue(t))
			},
			Missing: []tourMissing{issueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/attestations", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				route := tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"})
				if written := tour.send(t, route, attestationWriteOf(issue), ""); written.Code != http.StatusOK {
					t.Fatalf("write an attestation of %s: %d %s", issue.Key, written.Code, written.Body.String())
				}
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: tourPerson("alice")}
			},
			Missing: []tourMissing{issueMissing},
		},
	}
}

var _ = AddTourSteps("workflow-changes", workflowChangesTourSteps)

// workflowChangesTourSteps reads the workflow changes of a day holding one write of the toured
// issue's plan, so the tour's contract holds a change's members to the committed document.
func workflowChangesTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/workflow-changes", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			seedExec(t, tour.database, "a plan of the toured issue",
				`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('plan', 'tour-plan', 'plan', 'project', 'live', jsonb_build_object('issue', $1::text), '2026-12-07T10:00:00Z', '{}', 0)`, issue.Key)
			seedExec(t, tour.database, "a write of that plan",
				`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('plan', 'tour-plan', 'issue', 'value', $1, '2026-12-07T10:00:00Z', '{}', 0)`, issue.Key)
			return tourRequest{Query: url.Values{"day": {"2026-12-07"}}, As: tourPerson("alice")}
		},
	}}
}

var _ = AddTourSteps("legion-outages", legionOutagesTourSteps)

// legionOutagesTourSteps are the route tour's step of the dedicated outage route: a project's own
// proven daemon opens the project's one outage issue with a join. The daemon credential is a broker
// token proving session legion-daemon:<key>, naming the project, holding legion-status.
func legionOutagesTourSteps() []tourStep {
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/legion-outages", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project := tour.project(t)
				return outageByItsDaemon(t, tour, project, map[string]any{
					"action": "join", "item": 1, "effect": 1, "kind": "step",
					"subject": project + "-9/a/1/tester/1", "episode": 1, "last_error": "no start error is recorded",
				})
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.ProjectScope}},
		},
	}
}

// outageByItsDaemon is a request to key's outage route as key's own proven daemon.
func outageByItsDaemon(t *testing.T, tour *routeTour, key string, body map[string]any) tourRequest {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "a-tour-outage-daemon-token-" + key
	answer := liveDaemonTokenOf(caller.jkt, key)
	tour.brokerTokens.Says(token, answer)
	return tourRequest{
		Path: map[string]string{"key": key},
		Body: body,
		As:   tourCaller{Token: token, Broker: caller},
	}
}
