package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// earlierProcess is a server_processes row of a Dispatch build below block schema 25, whose
// relationship writer walks issue links without plan needs.
type earlierProcess struct {
	tour     *routeTour
	instance string
}

// serveBelowTheReaderFloor registers a process with the columns processestest registers, then makes
// its row read block schema version. The reader floor (migration 20261228110421) refuses to insert a
// row below 25 while a stored plan needs another issue, so the row registers at this build's schema
// first, as a process that registered before such a need was stored. Its heartbeat is a minute old:
// past processes.LiveWindow and inside processes.PruneAge, the window the writers read.
func serveBelowTheReaderFloor(t *testing.T, tour *routeTour, version int) earlierProcess {
	t.Helper()
	process := earlierProcess{tour: tour}
	if err := tour.database.Pool.QueryRow(t.Context(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys,
			schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol, legion_state_intake)
		values (gen_random_uuid(), 'a-build-below-the-reader-floor', '', '{fingerprint}', $1, $2, '', false, $3, 1)
		returning instance::text`, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol).Scan(&process.instance); err != nil {
		t.Fatalf("register a process: %v", err)
	}
	process.reads(t, version)
	return process
}

func (p earlierProcess) reads(t *testing.T, version int) {
	t.Helper()
	tag, err := p.tour.database.Pool.Exec(t.Context(), `update server_processes
		set schema_version = $2, heartbeat_at = now() - interval '1 minute' where instance = $1::uuid`, p.instance, version)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make process %s read block schema %d: %v, %d rows", p.instance, version, err, tag.RowsAffected())
	}
}

func (p earlierProcess) leaves(t *testing.T) {
	t.Helper()
	tag, err := p.tour.database.Pool.Exec(t.Context(), `delete from server_processes where instance = $1::uuid`, p.instance)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("deregister process %s: %v, %d rows", p.instance, err, tag.RowsAffected())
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

const belowTheReaderFloor = "below block schema 25"

// A plan writer at block schema 26, which creates needs into other issues, adds none while a process
// below 25 serves, and stores nothing; once every process reads 25, the same selection is taken.
//
//nolint:paralleltest // it installs a process-wide document writer schema.
func TestPlanSelectionAddsNoNeedIntoAnotherIssueWhileAnEarlierBuildServes(t *testing.T) {
	tour := newRouteTour(t)
	producer := newDependencyPlanIssue(t, tour, "work")
	consumer := newDependencyPlanIssue(t, tour, "work")
	useQualifiedNeedWriterSchema(t, 26)
	earlier := serveBelowTheReaderFloor(t, tour, 22)
	candidate := uuid.NewString()
	task := graphTask("work", producer.need("work"))

	refused := tour.serve(consumer.selection(t, candidate, 2, task))
	assertPlanDependencyRefusal(t, refused, producer.need("work"))
	assertPlanDependencyRefusal(t, refused, belowTheReaderFloor)
	consumer.assertSelected(t, consumer.plan)

	earlier.reads(t, 25)
	wantStatus(t, "select the same need once every process reads block schema 25",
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
	candidate := uuid.NewString()
	task := graphTask("work", producer.need("work"))
	wantStatus(t, "select the need while every process reads block schema 25",
		tour.serve(consumer.selection(t, candidate, 2, task)), http.StatusOK)
	consumer.plan = candidate

	serveBelowTheReaderFloor(t, tour, 22)
	editToVersion(t, tour.handler, consumer.issue.Document, 2, map[string]any{
		"op": "replace", "find": "Carry out work.", "with": "Carry out the revised work.",
	})
	wantStatus(t, "select a later version that keeps the held need",
		tour.serve(consumer.versionSelection(t, candidate, 2, 2, task)), http.StatusOK)
	consumer.assertSelectedVersion(t, 2)

	added := tour.serve(consumer.versionSelection(t, candidate, 2, 2, graphTask("work", producer.need("work"), other.need("work"))))
	assertPlanDependencyRefusal(t, added, other.need("work"))
	assertPlanDependencyRefusal(t, added, belowTheReaderFloor)
	consumer.assertSelectedVersion(t, 2)
}

// A take of a task that needs another issue's work is refused with a 503 while a process below 25
// serves, and writes no attempt; a take of a task without such a need is not; once the process
// leaves, the same take is granted.
func TestTaskTakeNeedingAnotherIssueWaitsForEveryProcessToReadPlanNeeds(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	producer := newDependencyPlanIssue(t, tour, "work")
	consumer := newDependencyPlanIssue(t, tour, "work", "independent")
	source := graphTask("work")
	source["repository"] = "example/producer"
	wantStatus(t, "select the producer's repository", tour.serve(producer.selection(t, uuid.NewString(), 2, source)), http.StatusOK)
	wantStatus(t, "select the waiter", tour.serve(consumer.selection(t, uuid.NewString(), 2,
		graphTask("work", producer.need("work")), graphTask("independent"))), http.StatusOK)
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

	earlier := serveBelowTheReaderFloor(t, tour, 24)
	before := attempts()
	request := uuid.NewString()
	refused := tour.serve(take(consumer, "work", request))
	if refused.Code != http.StatusServiceUnavailable || !strings.Contains(refused.Body.String(), "TASK_TAKE_FLEET_BEHIND") ||
		!strings.Contains(refused.Body.String(), belowTheReaderFloor) {
		t.Fatalf("take of the waiter beside a process at block schema 24 = %d %s, want 503 TASK_TAKE_FLEET_BEHIND naming %q",
			refused.Code, refused.Body.String(), belowTheReaderFloor)
	}
	if after := attempts(); after != before {
		t.Fatalf("the refused take left %d attempts of %s, want %d", after, consumer.issue.Key, before)
	}
	wantStatus(t, "take independent work beside the earlier process",
		tour.serve(take(consumer, "independent", uuid.NewString())), http.StatusOK)

	earlier.leaves(t)
	wantStatus(t, "send the same take once the earlier process left", tour.serve(take(consumer, "work", request)), http.StatusOK)
}
