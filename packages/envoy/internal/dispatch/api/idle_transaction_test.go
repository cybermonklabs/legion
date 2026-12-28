package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

func TestAPlanReviewPastItsLimitIsServiceUnavailable(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable")
	path, _ := w.propose(t, "Rename the ferry timetable", e4Rename(t, issue, "Approved ferry timetable"))
	plan := w.readPlan(t, path)
	hold := lockstep.HoldRow(t, w.db, &lockstep.Hold{Name: "the run's row"}, `select 1 from going_runs where id = $1::uuid for update`, plan.Run)
	const limit = 300 * time.Millisecond
	err := w.server.withinReviewLimit(context.Background(), limit, func(ctx context.Context) error {
		_, err := w.server.keepGoingReview(ctx, limit, plan.Run, model.Actor{Kind: "user", ID: commandWitnessAlice}, goingGrant{kind: goingGrantSignIn},
			goingReviewInput{Decision: "approve", Plan: plan.Number, Version: plan.Version, Rows: nil})
		return err
	})
	hold.Release()
	answer := httptest.NewRecorder()
	w.server.writeHandlerError(answer, httptest.NewRequest(http.MethodPut, path+"/plan-review", nil), err)
	if code, _ := refusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != apicode.TransactionTimeout.Name() {
		t.Fatalf("a review that ran past its limit: status=%d body=%s, want 503 %s", answer.Code, answer.Body.String(), apicode.TransactionTimeout.Name())
	}
	if again := w.readPlan(t, path); again.State != "waiting" || again.Version != plan.Version {
		t.Fatalf("the review that ran past its limit left the plan %s at %s, want it waiting at %s", again.State, again.Version, plan.Version)
	}
}
