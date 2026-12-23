package api

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// planEventsOf is every plan.recorded of issue, oldest first.
func planEventsOf(t *testing.T, database *store.Store, issue string) []recordedEvent[model.PlanRecordedEventPayload] {
	t.Helper()
	return recordedEventsOf[model.PlanRecordedEventPayload](t, database, issue, model.PlanRecordedEventType)
}

// planRead is the plan of the finished issue as a person reads the project's plans
// (GET /api/v1/projects/{key}/plans), a read of its own over HTTP, apart from the write and its
// event.
func planRead(t *testing.T, handler http.Handler, project, issue string) model.PlanRecord {
	t.Helper()
	for _, finished := range readPlans(t, handler, project, "").Issues {
		if finished.Issue == issue && finished.Plan != nil {
			return *finished.Plan
		}
	}
	t.Fatalf("the plans read of %s lists no plan of %s", project, issue)
	return model.PlanRecord{}
}

// Each plan write that sets a field appends one plan.recorded about its issue, as a row no issue
// owns, under the daemon's session and waking nobody, carrying the plan as the project's plans
// read lists it after the write and the fields it set; a write sent again, and one of a version
// at or below the one the plan holds, set nothing and append nothing. So the default plan, the
// owner's version 2 that replaces it, and that version sent again with the default after it are
// two events. A default plan states its document and version empty, so the first write names them
// among the fields it set. The issue is closed first, as a closed issue takes a plan write, so the
// plans read, which lists finished issues, lists it.
func TestAPlanWriteAppendsItsEvent(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newStepTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "LEG", "A planned run")
	closeIssue(t, handler, issue)
	daemon := daemonSessionOf("LEG")
	const id, document = "3b2a1c0d-4e5f-4a6b-8c7d-8e9f0a1b2c3d", "4c3b2a1d-5f6e-4b7a-9d8c-9f0e1a2b3c4d"

	putPlanRecordOK(t, handler, issue, id, defaultPlanBody(daemon, 1))
	recorded := planEventsOf(t, database, issue)
	if len(recorded) != 1 {
		t.Fatalf("the first plan write appended %d plan.recorded events, want one", len(recorded))
	}
	made := recorded[0]
	if made.Actor.Kind != "session" || made.Actor.ID != legionDaemonSessionOf(issue) || made.Notify {
		t.Fatalf("the plan's event is by %+v, notify %t, want the daemon's session and no wake", made.Actor, made.Notify)
	}
	if read := planRead(t, handler, "LEG", issue); !reflect.DeepEqual(made.Record.PlanRecord, read) {
		t.Fatalf("the plan's event carries %+v, want the plan the project's plans read lists, %+v", made.Record.PlanRecord, read)
	}
	// The event names the plan's workflow node by its id, which a copy of the node row is keyed by,
	// and holds what the write sent, each value read off the body rather than off a read that
	// shares the event's own conversion (planRecord).
	if plan := made.Record.PlanRecord; plan.ID != id || plan.Issue != issue || plan.Generation != 1 || plan.Source != "default" ||
		plan.ArtifactID != nil || plan.Version != nil || len(plan.Tasks) != 1 || plan.Tasks[0].ID != "default" ||
		!slices.Equal(plan.Tasks[0].Steps, defaultStepLine) {
		t.Fatalf("the plan's event carries %+v, want node %s of %s: generation 1, source default, no document, one task default of %v",
			plan, id, issue, defaultStepLine)
	}
	if want := []string{"issue", "generation", "source", "artifact_id", "version", "tasks"}; !slices.Equal(made.Record.Changed, want) {
		t.Fatalf("the plan's event names %v changed, want %v", made.Record.Changed, want)
	}

	putPlanRecordOK(t, handler, issue, id, defaultPlanBody(daemon, 1))
	if again := planEventsOf(t, database, issue); len(again) != 1 {
		t.Fatalf("the plan sent again left %d plan.recorded events, want the one the first write appended", len(again))
	}

	owners := withFields(defaultPlanBody(daemon, 1), map[string]any{
		"source": "owner", "artifact_id": document, "version": 2,
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "tester"}}},
	})
	putPlanRecordOK(t, handler, issue, id, owners)
	recorded = planEventsOf(t, database, issue)
	if len(recorded) != 2 {
		t.Fatalf("the owner's version 2 left %d plan.recorded events, want the default's and its own", len(recorded))
	}
	replaced := recorded[1].Record
	if read := planRead(t, handler, "LEG", issue); !reflect.DeepEqual(replaced.PlanRecord, read) || read.Version == nil || *read.Version != 2 {
		t.Fatalf("the owner's event carries %+v, want version 2 as the project's plans read lists it, %+v", replaced.PlanRecord, read)
	}
	if plan := replaced.PlanRecord; plan.Source != "owner" || plan.ArtifactID == nil || *plan.ArtifactID != document ||
		plan.Version == nil || *plan.Version != 2 || len(plan.Tasks) != 1 || !slices.Equal(plan.Tasks[0].Steps, []string{"implementer", "tester"}) {
		t.Fatalf("the owner's event carries %+v, want source owner, document %s at version 2, one task of implementer and tester", plan, document)
	}
	if want := []string{"source", "artifact_id", "version", "tasks"}; !slices.Equal(replaced.Changed, want) {
		t.Fatalf("the owner's event names %v changed, want %v", replaced.Changed, want)
	}

	putPlanRecordOK(t, handler, issue, id, owners)
	putPlanRecordOK(t, handler, issue, id, defaultPlanBody(daemon, 1))
	if after := planEventsOf(t, database, issue); len(after) != 2 {
		t.Fatalf("version 2 sent again and the default after it left %d plan.recorded events, want two", len(after))
	}
	ownedByNoIssue(t, issue, planEventsOf(t, database, issue))
}

// A plan written with no attesters and then at the same version with them is filled (#11138's rule
// for a plan whose tasks carried none): that write sets the plan's fact again, so it appends one
// more plan.recorded, carrying the attesters as the project's plans read lists them and naming
// the fact's four fields changed. The attesters write sent again sets nothing and appends nothing.
func TestAPlanWriteThatFillsItsAttestersAppendsItsEvent(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newStepTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "LEG", "A planned run with attesters")
	closeIssue(t, handler, issue)
	daemon := daemonSessionOf("LEG")
	const id = "5d4c3b2a-6f7e-4c8b-9a0d-1e2f3a4b5c6d"

	putPlanRecordOK(t, handler, issue, id, defaultPlanBody(daemon, 1))
	attested := withFields(defaultPlanBody(daemon, 1), map[string]any{
		"tasks": []map[string]any{{"id": "default", "steps": defaultStepLine, "attesters": []map[string]any{{"task": "default", "place": 3}}}},
	})
	putPlanRecordOK(t, handler, issue, id, attested)
	recorded := planEventsOf(t, database, issue)
	if len(recorded) != 2 {
		t.Fatalf("the plan and its attesters left %d plan.recorded events, want the plan's and the fill's", len(recorded))
	}
	filled := recorded[1].Record
	if read := planRead(t, handler, "LEG", issue); !reflect.DeepEqual(filled.PlanRecord, read) {
		t.Fatalf("the fill's event carries %+v, want the plan the project's plans read lists, %+v", filled.PlanRecord, read)
	}
	want := []model.PlanAttester{{Task: "default", Place: 3}}
	if tasks := filled.PlanRecord.Tasks; len(tasks) != 1 || tasks[0].Attesters == nil || !slices.Equal(*tasks[0].Attesters, want) {
		t.Fatalf("the fill's event carries the tasks %+v, want the one task attested by %+v", tasks, want)
	}
	if changed := []string{"source", "artifact_id", "version", "tasks"}; !slices.Equal(filled.Changed, changed) {
		t.Fatalf("the fill's event names %v changed, want %v", filled.Changed, changed)
	}

	putPlanRecordOK(t, handler, issue, id, attested)
	if after := planEventsOf(t, database, issue); len(after) != 2 {
		t.Fatalf("the attesters sent again left %d plan.recorded events, want two", len(after))
	}
	ownedByNoIssue(t, issue, planEventsOf(t, database, issue))
}
