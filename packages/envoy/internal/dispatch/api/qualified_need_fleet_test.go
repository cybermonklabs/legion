package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func registerQualifiedNeedFixtureProcess(t *testing.T, database *store.Store, schema int) string {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys,
			schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol, legion_state_intake, heartbeat_at)
		values (gen_random_uuid(), 'qualified-need-fixture', '', '{fingerprint}', $1, $1, '', false, $2, 1, clock_timestamp())
		returning instance::text`, schema, store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register fixture process at block schema %d: %v", schema, err)
	}
	return instance
}

func beginQualifiedNeedFixtureActivation(t *testing.T, database *store.Store, want []string) string {
	t.Helper()
	registerQualifiedNeedFixtureProcess(t, database, 25)
	fence := uuid.NewString()
	var captured []string
	if err := database.Pool.QueryRow(t.Context(), `
		select public.begin_qualified_need_activation($1::uuid)::text[]`, fence).Scan(&captured); err != nil || captured == nil || !slices.Equal(captured, want) {
		t.Fatalf("begin fixture activation %s captured %v, want exactly %v (non-null): %v", fence, captured, want, err)
	}
	return fence
}

func finishQualifiedNeedFixtureActivation(t *testing.T, database *store.Store, fence string, departed []string) {
	t.Helper()
	var activated bool
	if err := database.Pool.QueryRow(t.Context(), `
		select public.finish_qualified_need_activation($1::uuid, $2::text[]::uuid[])`, fence, departed).Scan(&activated); err != nil || !activated {
		t.Fatalf("certify departure of %v for fixture fence %s: activated=%t, err=%v", departed, fence, activated, err)
	}
}

func activateQualifiedNeedFixture(t *testing.T, database *store.Store) {
	t.Helper()
	departed := []string{}
	fence := beginQualifiedNeedFixtureActivation(t, database, departed)
	finishQualifiedNeedFixtureActivation(t, database, fence, departed)
}

func removeQualifiedNeedFixtureProcess(t *testing.T, database *store.Store, instance string) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `delete from server_processes where instance = $1::uuid`, instance)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("deregister fixture process %s: %v, %d rows", instance, err, tag.RowsAffected())
	}
}

func seedHeldQualifiedNeed(t *testing.T, database *store.Store, consumer, producer dependencyPlanIssue) {
	t.Helper()
	source, err := workflowstore.NewestPlan(t.Context(), database.Pool, producer.issue.Key)
	if err != nil || source == nil || len(source.Tasks) != 1 || source.Tasks[0].ID != "work" {
		t.Fatalf("read the fixture producer %s's work task: %+v, %v", producer.issue.Key, source, err)
	}
	tag, err := database.Pool.Exec(t.Context(), `
		update workflow_nodes
		set attributes = jsonb_set(attributes, '{tasks,0,qualified_needs}', jsonb_build_array(
			jsonb_build_object('reference', $2::text, 'issue', $3::text, 'task_key', $4::text)))
		where kind = 'plan' and id = $1 and attributes #>> '{tasks,0,id}' = 'work'`,
		consumer.plan, producer.need("work"), producer.issue.Key, source.Tasks[0].TaskKey())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed the held need of %s in plan %s: %v, %d rows", consumer.issue.Key, consumer.plan, err, tag.RowsAffected())
	}
}

func useQualifiedNeedWriterSchema(t *testing.T, version int) {
	t.Helper()
	restore, err := pmdoc.UseManifestForTest(manifestAsOf(t, version))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
}

const missingQualifiedNeedActivation = "the deployment has not confirmed that every Dispatch process"

// A schema-26 plan writer adds no qualified need while an earlier process serves. Its departure
// alone still leaves the gate closed. After certification, the same selection is taken.
//
//nolint:paralleltest // it installs a process-wide document writer schema.
func TestPlanSelectionAddsNoNeedIntoAnotherIssueWhileAnEarlierBuildServes(t *testing.T) {
	tour := newRouteTour(t)
	producer := newDependencyPlanIssue(t, tour, "work")
	consumer := newDependencyPlanIssue(t, tour, "work")
	useQualifiedNeedWriterSchema(t, 26)
	earlier := registerQualifiedNeedFixtureProcess(t, tour.database, 22)
	candidate := uuid.NewString()
	task := graphTask("work", producer.need("work"))

	refused := tour.serve(consumer.selection(t, candidate, 2, task))
	assertPlanDependencyRefusal(t, refused, producer.need("work"))
	assertPlanDependencyRefusal(t, refused, missingQualifiedNeedActivation)
	consumer.assertSelected(t, consumer.plan)

	captured := []string{earlier}
	fence := beginQualifiedNeedFixtureActivation(t, tour.database, captured)
	removeQualifiedNeedFixtureProcess(t, tour.database, earlier)
	assertPlanDependencyRefusal(t, tour.serve(consumer.selection(t, candidate, 2, task)), missingQualifiedNeedActivation)
	finishQualifiedNeedFixtureActivation(t, tour.database, fence, captured)
	wantStatus(t, "select the same need after the fixture fleet is certified",
		tour.serve(consumer.selection(t, candidate, 2, task)), http.StatusOK)
	consumer.assertSelected(t, candidate)
}

// A selection that keeps a need into another issue the selected plan already holds is taken while a
// process below 25 serves: the stored edge is not new. A need it adds beside that one is refused.
//
//nolint:paralleltest // it installs a process-wide document writer schema.
func TestPlanSelectionKeepsAHeldNeedIntoAnotherIssueWhileAnEarlierBuildServes(t *testing.T) {
	tour := newRouteTour(t)
	producer := newDependencyPlanIssue(t, tour, "work")
	other := newDependencyPlanIssue(t, tour, "work")
	consumer := newDependencyPlanIssue(t, tour, "work")
	useQualifiedNeedWriterSchema(t, 26)
	registerQualifiedNeedFixtureProcess(t, tour.database, 22)
	seedHeldQualifiedNeed(t, tour.database, consumer, producer)
	candidate := consumer.plan
	task := graphTask("work", producer.need("work"))
	editToVersion(t, tour.handler, consumer.issue.Document, 2, map[string]any{
		"op": "replace", "find": "Carry out work.", "with": "Carry out the revised work.",
	})
	wantStatus(t, "select a later version that keeps the held need",
		tour.serve(consumer.versionSelection(t, candidate, 1, 2, task)), http.StatusOK)
	consumer.assertSelectedVersion(t, 2)

	added := tour.serve(consumer.versionSelection(t, candidate, 1, 2, graphTask("work", producer.need("work"), other.need("work"))))
	assertPlanDependencyRefusal(t, added, other.need("work"))
	assertPlanDependencyRefusal(t, added, missingQualifiedNeedActivation)
	consumer.assertSelectedVersion(t, 2)
}

// A qualified take waits for fleet certification and writes no attempt while waiting.
// Independent work can start immediately. After certification, the same take is granted.
func TestTaskTakeNeedingAnotherIssueWaitsForEveryProcessToReadPlanNeeds(t *testing.T) {
	tour := newRouteTour(t)
	producer := newDependencyPlanIssue(t, tour, "work")
	consumer := newDependencyPlanIssue(t, tour, "work", "independent")
	source := graphTask("work")
	source["repository"] = "example/producer"
	wantStatus(t, "select the producer's repository", tour.serve(producer.selection(t, uuid.NewString(), 2, source)), http.StatusOK)
	earlier := registerQualifiedNeedFixtureProcess(t, tour.database, 24)
	seedHeldQualifiedNeed(t, tour.database, consumer, producer)
	team := uuid.NewString()
	take := func(rig dependencyPlanIssue, taskID, request string) *http.Request {
		t.Helper()
		body := takeTaskBody(team, request, rig.revision(t, taskID))
		for _, slot := range readDependencyWorkflow(t, rig.taskWorkflowRig).Tasks {
			if slot.ID == taskID && !slot.Cancelled && len(slot.DependencyInputs) != 0 {
				body["dependency_inputs"] = slot.DependencyInputs
			}
		}
		return rig.requestFor(t, http.MethodPost, "/tasks/"+selectedDependencyTaskPath(t, rig, taskID)+"/take", rig.daemon, body)
	}
	prerequisite := decodeBody[taskTakeResult](t, wantStatus(t, "take the producer's work",
		tour.serve(take(producer, "work", uuid.NewString())), http.StatusOK))
	worker := producer.worker(t, "session-fleet-source")
	binding := producer.confirm(t, prerequisite.Attempt, team, worker)
	wantStatus(t, "report the producer's result", producer.submit(t, prerequisite.Attempt, binding, worker,
		report.Facts{Summary: "Finished", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	attempts := func() int {
		t.Helper()
		var count int
		if err := tour.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_attempts where issue_key = $1`,
			consumer.issue.Key).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}

	before := attempts()
	request := uuid.NewString()
	refused := tour.serve(take(consumer, "work", request))
	if refused.Code != http.StatusServiceUnavailable || !strings.Contains(refused.Body.String(), "TASK_TAKE_FLEET_BEHIND") ||
		!strings.Contains(refused.Body.String(), missingQualifiedNeedActivation) {
		t.Fatalf("take of the waiter before fleet certification = %d %s, want 503 TASK_TAKE_FLEET_BEHIND naming %q",
			refused.Code, refused.Body.String(), missingQualifiedNeedActivation)
	}
	if after := attempts(); after != before {
		t.Fatalf("the refused take left %d attempts of %s, want %d", after, consumer.issue.Key, before)
	}
	wantStatus(t, "take independent work beside the earlier process",
		tour.serve(take(consumer, "independent", uuid.NewString())), http.StatusOK)

	captured := []string{earlier}
	fence := beginQualifiedNeedFixtureActivation(t, tour.database, captured)
	removeQualifiedNeedFixtureProcess(t, tour.database, earlier)
	finishQualifiedNeedFixtureActivation(t, tour.database, fence, captured)
	wantStatus(t, "send the same take after the fixture fleet is certified", tour.serve(take(consumer, "work", request)), http.StatusOK)
}
