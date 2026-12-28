package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func TestAPlanReviewWhoseCommitLostItsConnectionIsUnknownOnlyPastItsLimit(t *testing.T) {
	t.Parallel()
	plain := storetest.Open(t)
	gate := storetest.NewStatementGate()
	w := newCookieCommandWitness(t, storetest.Reopened(t, plain, func(config *pgxpool.Config) { config.ConnConfig.Tracer = gate }), false)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable")
	path, _ := w.propose(t, "Rename the ferry timetable", e4Rename(t, issue, "Approved ferry timetable"))
	plan := w.readPlan(t, path)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPut, path+"/plan-review", nil)
	request.AddCookie(w.aliceCookie)
	person := model.Actor{Kind: "user", ID: commandWitnessAlice}
	signIn, ok := w.server.goingGrantOf(request, person, true)
	if !ok {
		t.Fatal("the reviewer's cookie gives no sign-in")
	}
	reached := false
	isCommit := func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update going_plans set state")
	}, func(_ context.Context, review *pgx.Conn) {
		var atItsCommit func(context.Context, *pgx.Conn)
		atItsCommit = func(_ context.Context, conn *pgx.Conn) {
			if conn != review {
				gate.Arm(isCommit, atItsCommit)
				return
			}
			reached = true
			pid := conn.PgConn().PID()
			if _, err := plain.Pool.Exec(context.Background(), `select pg_terminate_backend($1)`, int64(pid)); err != nil {
				t.Errorf("terminate the review's session: %v", err)
			}
			testwait.Until(t, "the review's session to end", func() (storetest.Backend, bool) {
				backend := storetest.ReadBackend(plain, pid)
				return backend, backend.Err == nil && !backend.There
			})
		}
		gate.Arm(isCommit, atItsCommit)
	})
	_, lost := w.server.keepGoingReview(context.Background(), time.Minute, plan.Run, person, signIn,
		goingReviewInput{Decision: "reject", Plan: plan.Number, Version: plan.Version})
	var unknown *commitUnknownError
	if !reached || !errors.As(lost, &unknown) {
		t.Fatalf("the review whose commit lost its connection = %v (reached its commit: %t), want its result marked unknown", lost, reached)
	}
	if err := w.server.withinReviewLimit(context.Background(), time.Minute, func(context.Context) error { return lost }); err != unknown.err {
		t.Errorf("within its limit the review answered %v, want the commit's own error %v", err, unknown.err)
	}
	past := w.server.withinReviewLimit(context.Background(), time.Millisecond, func(ctx context.Context) error {
		<-ctx.Done()
		return lost
	})
	answer := httptest.NewRecorder()
	w.server.writeHandlerError(answer, request, past)
	if code, _ := refusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != apicode.TransactionOutcomeUnknown.Name() {
		t.Fatalf("a commit that failed before the limit, in a review that returned after it: status=%d body=%s, want 503 %s", answer.Code, answer.Body.String(), apicode.TransactionOutcomeUnknown.Name())
	}
}
