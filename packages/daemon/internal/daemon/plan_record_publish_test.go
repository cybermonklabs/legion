package daemon

import (
	"context"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	planRecordID  = "5d6e7f80-91a2-5b3c-8d4e-5f6a7b8c9d0e"
	retroRecordID = "7a1c3e55-2b6d-5f48-9c0e-1d2b3a4c5e6f"
)

const planRefusedLine = "outbox plan record refused by Dispatch and dropped"

type planPut struct {
	Issue string
	ID    string
	Plan  dispatch.PlanWrite
}

func planRecordOf() record.PlanRecord {
	return record.PlanRecord{ID: planRecordID, Generation: 2, Source: "default",
		Tasks: []record.PlanRecordTask{{ID: "default", Steps: ownerStepsDefault, Needs: &[]string{}}}}
}

func ratingRecordOf() record.StepRecord {
	return record.StepRecord{ID: retroRecordID, Task: "default", Step: 0, Kind: "retro", Role: "implementer",
		Agent: "legion-legion-legion-1-implementer", Generation: 2,
		PlanRating: &record.PlanRating{Rating: 3, Reason: "The plan put the tests after the review."}}
}

func TestAPlanRecordIsWrittenUnderItsIssueAndItsID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		plan record.PlanRecord
		want dispatch.PlanWrite
	}{
		{name: "the default plan", plan: planRecordOf(), want: dispatch.PlanWrite{Generation: 2, Source: "default",
			Tasks: []dispatch.PlanTask{{ID: "default", Steps: ownerStepsDefault, Needs: &[]string{}}}}},
		{name: "a row of the release before, with no needs", plan: func() record.PlanRecord {
			p := planRecordOf()
			p.Tasks[0].Needs = nil
			return p
		}(), want: dispatch.PlanWrite{Generation: 2, Source: "default", Tasks: []dispatch.PlanTask{{ID: "default", Steps: ownerStepsDefault}}}},
		{
			name: "an owner's plan of two tasks",
			plan: record.PlanRecord{ID: planRecordID, Generation: 3, Source: "owner", PlanDocument: &record.PlanDocument{ArtifactID: "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b", Version: 4},
				Tasks: []record.PlanRecordTask{{ID: "ui", BlockID: "LEGION-208/plan-md#ui@4", Steps: []string{"tester", "implementer:ui"}, Needs: &[]string{"api"}, Attesters: &[]record.PlanAttester{}},
					{ID: "api", BlockID: "LEGION-208/plan-md#api@1", Steps: []string{"reviewer", "implementer"}, Needs: &[]string{}, Attesters: &[]record.PlanAttester{{Task: "ui", Place: 1}}}}},
			want: dispatch.PlanWrite{Generation: 3, Source: "owner", PlanDocument: &dispatch.PlanDocument{ArtifactID: "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b", Version: 4},
				Tasks: []dispatch.PlanTask{{ID: "ui", BlockID: "LEGION-208/plan-md#ui@4", Steps: []string{"tester", "implementer:ui"}, Needs: &[]string{"api"}, Attesters: &[]dispatch.PlanAttester{}},
					{ID: "api", BlockID: "LEGION-208/plan-md#api@1", Steps: []string{"reviewer", "implementer"}, Needs: &[]string{}, Attesters: &[]dispatch.PlanAttester{{Task: "ui", Place: 1}}}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newStepRecordRigOf(t, tc.plan, nil)
			rig.run()
			if left := rig.left(); left != 0 {
				t.Fatalf("rows left after Dispatch took the plan = %d, want none", left)
			}
			plans, steps := rig.client.receivedPlans(), rig.client.received()
			want := planPut{Issue: stepIssue, ID: planRecordID, Plan: tc.want}
			if len(plans) != 1 || len(steps) != 0 || !reflect.DeepEqual(plans[0], want) {
				t.Fatalf("Dispatch received the plans %+v and the step writes %+v, want the one plan %+v", plans, steps, want)
			}
		})
	}
}

func TestAPlanRecordCarriesTheMergeDecisionsOfItsStoredVersion(t *testing.T) {
	t.Parallel()
	const artifact = "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b"
	tasks := []record.PlanRecordTask{{ID: "input", Steps: []string{"implementer"}, Needs: &[]string{}},
		{ID: "joins", Steps: []string{"implementer"}, Needs: &[]string{"input"}}}
	for _, tc := range []struct {
		name                string
		plan                record.PlanRecord
		storedVersion       int
		storedSource        string
		wantInput, wantJoin *bool
	}{
		{name: "the stored version", storedVersion: 2, storedSource: record.PlanSourceOwner, wantInput: new(false), wantJoin: new(true),
			plan: record.PlanRecord{ID: planRecordID, Generation: 1, Source: record.PlanSourceOwner,
				PlanDocument: &record.PlanDocument{ArtifactID: artifact, Version: 2}, Tasks: tasks}},
		{name: "an earlier version", storedVersion: 2, storedSource: record.PlanSourceOwner,
			plan: record.PlanRecord{ID: planRecordID, Generation: 1, Source: record.PlanSourceOwner,
				PlanDocument: &record.PlanDocument{ArtifactID: artifact, Version: 1}, Tasks: tasks}},
		{name: "a default record over an owner's plan", storedVersion: 2, storedSource: record.PlanSourceOwner,
			plan: record.PlanRecord{ID: planRecordID, Generation: 1, Source: record.PlanSourceDefault, Tasks: tasks}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newStepRecordRigOf(t, tc.plan, nil)
			version := record.PlanVersion{Issue: stepIssue, Generation: 1, Version: tc.storedVersion, ArtifactID: artifact,
				Source: tc.storedSource, GivenBy: "owner", GivenAt: time.Now().UTC().Truncate(time.Microsecond)}
			if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPlan(ctx, tx, version, []record.PlanTask{
					{Issue: stepIssue, Generation: 1, Task: "input", PlanVersion: tc.storedVersion, BlockText: "Make the input.", State: record.TaskWaiting},
					{Issue: stepIssue, Generation: 1, Task: "joins", PlanVersion: tc.storedVersion, BlockText: "Build on it.", Needs: []string{"input"}, State: record.TaskWaiting},
				}, []record.PlanStep{
					{Issue: stepIssue, Generation: 1, Task: "input", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
					{Issue: stepIssue, Generation: 1, Task: "joins", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
				})
			}); err != nil {
				t.Fatalf("store the plan %s publishes from: %v", stepIssue, err)
			}
			rig.run()
			plans := rig.client.receivedPlans()
			if len(plans) != 1 || len(plans[0].Plan.Tasks) != 2 {
				t.Fatalf("Dispatch received the plans %+v, want one plan of two tasks", plans)
			}
			got := plans[0].Plan.Tasks
			if !reflect.DeepEqual(got[0].MergesSeparately, tc.wantInput) || !reflect.DeepEqual(got[1].MergesSeparately, tc.wantJoin) {
				decision := func(merges *bool) string {
					if merges == nil {
						return "none"
					}
					return strconv.FormatBool(*merges)
				}
				t.Fatalf("the plan's tasks carry the merge decisions %s and %s, want %s and %s",
					decision(got[0].MergesSeparately), decision(got[1].MergesSeparately), decision(tc.wantInput), decision(tc.wantJoin))
			}
		})
	}
}

func TestTheRetrosRatingReachesDispatch(t *testing.T) {
	t.Parallel()
	rig := newStepRecordRigOf(t, ratingRecordOf(), nil)
	rig.run()
	if left := rig.left(); left != 0 {
		t.Fatalf("rows left after Dispatch took the rating = %d, want none", left)
	}
	steps := rig.client.received()
	want := stepPut{Issue: stepIssue, ID: retroRecordID, Write: dispatch.StepWrite{Task: "default", Step: 0, Kind: "retro",
		Role: "implementer", Agent: "legion-legion-legion-1-implementer", Generation: 2},
		Rating: &dispatch.PlanRating{Rating: 3, Reason: "The plan put the tests after the review."}}
	if len(steps) != 1 || !reflect.DeepEqual(steps[0], want) {
		t.Fatalf("Dispatch received %+v, want the one rating %+v", steps, want)
	}
}

func TestAPlanAndARatingWaitForADispatchThatHasNoRouteForThem(t *testing.T) {
	t.Parallel()
	notFound := &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no route for PUT /api/v1/issues/LEGION-1/…"}
	for _, route := range []struct {
		name    string
		payload record.OutboxPayload
		dropped string
	}{
		{name: "the plan route", payload: planRecordOf(), dropped: planRefusedLine},
		{name: "the rating route", payload: ratingRecordOf(), dropped: stepRefusedLine},
	} {
		t.Run(route.name, func(t *testing.T) {
			rig := newStepRecordRigOf(t, route.payload, answersInTurn(notFound, notFound))
			rig.runner.log = slog.New(slog.NewJSONHandler(rig.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			for attempt := 1; attempt <= 2; attempt++ {
				rig.run()
				if left := rig.left(); left != 1 {
					t.Fatalf("rows left after attempt %d = %d, want the write kept for its next run", attempt, left)
				}
			}
			rig.run()
			if left := rig.left(); left != 0 {
				t.Fatalf("rows left after Dispatch took the write = %d, want none", left)
			}
			plans, steps := rig.client.receivedPlans(), rig.client.received()
			if len(plans)+len(steps) != 3 {
				t.Fatalf("PUTs = %d plans and %d step writes, want three of one: two the old router refused, one stored", len(plans), len(steps))
			}
			rig.waitedNeverFailed(route.dropped, []string{"INFO", "DEBUG"})
		})
	}
}

func TestARatingOnARecordOfAnotherKindEndsWithAWarning(t *testing.T) {
	t.Parallel()
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: steprecord.CodeInput,
		Message: "rating is the rating a retro gives its plan, and step " + retroRecordID + " is a run of kind step"}
	rig := newStepRecordRigOf(t, ratingRecordOf(), answersInTurn(refusal))
	rig.run()
	if left := rig.left(); left != 0 {
		t.Fatalf("rows left after Dispatch refused the rating = %d, want none", left)
	}
	if puts := rig.client.received(); len(puts) != 1 {
		t.Fatalf("PUTs of the rating = %d, want the one Dispatch refused", len(puts))
	}
	rig.endedWithOneWarning(stepRefusedLine, "step", retroRecordID, refusal)
}

func TestAPlanRecordThatDispatchRefusesEndsWithAWarning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  *dispatch.Error
	}{
		{name: "404 ISSUE_NOT_FOUND", err: &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound, Message: "no issue LEGION-1"}},
		{name: "400 " + steprecord.CodePlanInput, err: &dispatch.Error{Status: http.StatusBadRequest, Code: steprecord.CodePlanInput, Message: "source must be one of default owner"}},
		{name: "400 INVALID_JSON", err: &dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_JSON", Message: "invalid JSON body: unexpected EOF"}},
		{name: "403 " + steprecord.CodeWriter, err: &dispatch.Error{Status: http.StatusForbidden, Code: steprecord.CodeWriter, Message: "only the session legion-daemon:LEGION writes a plan of LEGION-1"}},
		{name: "409 " + steprecord.CodePlanOtherIssue, err: &dispatch.Error{Status: http.StatusConflict, Code: steprecord.CodePlanOtherIssue, Message: "the plan belongs to LEGION-9"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newStepRecordRigOf(t, planRecordOf(), answersInTurn(tc.err))
			rig.run()
			if left := rig.left(); left != 0 {
				t.Fatalf("rows left after Dispatch refused the plan = %d, want none", left)
			}
			if plans := rig.client.receivedPlans(); len(plans) != 1 {
				t.Fatalf("PUTs of the plan = %d, want the one Dispatch refused", len(plans))
			}
			rig.endedWithOneWarning(planRefusedLine, "plan", planRecordID, tc.err)
		})
	}
}
