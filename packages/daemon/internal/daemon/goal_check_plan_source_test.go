package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type goalSnapshotDispatch struct {
	dispatch.Client
	snapshot dispatch.WorkflowSnapshot
	err      error
}

func (d goalSnapshotDispatch) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return d.snapshot, d.err
}

// goalViewAnswer is what the daemon's own API answers for the record of an issue: the goal view
// (GET /legion/v1/issues/<key>/record?view=goal), or its refusal where the daemon cannot read the
// plan Dispatch selects, and the plain record, which holds the daemon's own plan.
type goalViewAnswer struct {
	refused     bool
	goal, plain api.Issue
	body        string
}

// readGoalView reads the record of key from the daemon's own API, served over the rig's store and
// d, the Dispatch answer the goal check read.
func (r *goalTimerRig) readGoalView(key string, d dispatch.Client) goalViewAnswer {
	r.t.Helper()
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		State: &source{store: r.trees, records: r.records, project: r.cfg.Project, projectToken: r.runner.project,
			runtime: r.cfg.Runtime.Name, admissionCap: r.cfg.AdmissionCap, startedAt: r.clock.Now(), now: r.clock.Now, standalone: true,
			reports: func() map[claim.Token]capabilities.Report { return nil }},
		StateTransactions: r.pool, OperatorToken: testOperatorToken, DispatchProject: r.cfg.Project, Dispatch: d, Log: quietLogger(),
	}).Handler
	read := func(target string) (int, []byte) {
		request := httptest.NewRequest(http.MethodGet, target, nil).WithContext(r.ctx)
		request.Header.Set("Authorization", "Bearer "+testOperatorToken)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Code, response.Body.Bytes()
	}
	decode := func(what string, body []byte, into any) {
		if err := json.Unmarshal(body, into); err != nil {
			r.t.Fatalf("decode %s of %s: %v: %s", what, key, err, body)
		}
	}
	var answer goalViewAnswer
	status, body := read("/legion/v1/issues/" + key + "/record")
	if status != http.StatusOK {
		r.t.Fatalf("the plain record of %s answered HTTP %d, want 200: %s", key, status, body)
	}
	decode("the plain record", body, &answer.plain)
	status, body = read("/legion/v1/issues/" + key + "/record?view=goal")
	answer.body = string(body)
	switch status {
	case http.StatusOK:
		decode("the goal view", body, &answer.goal)
		if answer.goal.Key != key {
			r.t.Fatalf("the goal view of %s answered the record of %q: %s", key, answer.goal.Key, body)
		}
	case http.StatusBadGateway:
		var refusal claim.Refusal
		decode("the goal view's refusal", body, &refusal)
		if refusal.Message != "record task state unavailable" {
			r.t.Fatalf("the goal view of %s refused with %q, want the refusal that it cannot read the plan Dispatch selects: %s",
				key, refusal.Message, body)
		}
		answer.refused = true
	default:
		r.t.Fatalf("the goal view of %s answered HTTP %d, want 200 or the 502 that it cannot read the plan Dispatch selects: %s",
			key, status, body)
	}
	return answer
}

// TestTheGoalCheckNoticeNamesThePlanTheGoalViewReads: the goal-check notice names the plan the goal
// view reads for its root. An imported root runs its plan in Dispatch, so where Dispatch selects no
// plan for it the notice says so, whatever copy the daemon keeps, and names no default task, since
// none runs. The default task is named only where Dispatch selects the default plan, or the
// daemon's own record of a root never imported holds no plan document. A read of Dispatch that
// fails, or that names no document of the plan it selects, delays no notice: the notice of a root
// never imported names the daemon's own plan and the daemon logs a warning, and the notice of an
// imported root says the plan could not be read. A root Dispatch holds no workflow for keeps the
// daemon's own plan, as the goal view does, with no warning.
//
// Each case also reads the goal view of the root from the daemon's own API, over the same store and
// the same Dispatch answer, and checks that the notice names what the view answers: the plan
// document and version of the view's plan, the default task where the view's plan has no document,
// no plan where the view says Dispatch selects none. Where the view refuses because the daemon
// cannot read the plan Dispatch selects, the notice of an imported root says the plan is unknown,
// and the notice of a root never imported names the daemon's own plan, which its plain record holds.
func TestTheGoalCheckNoticeNamesThePlanTheGoalViewReads(t *testing.T) {
	t.Parallel()
	const (
		artifact    = "0c34d00c-61b9-4844-be6c-1ef49e9b2d8f"
		selected    = "5e2b9c14-7a03-4d6f-9c81-2f4a6d0b3e57"
		unread      = "outbox goal-check notice could not read the plan Dispatch selects"
		none        = "none (Dispatch selects no plan for " + goalRootA + ", and no task runs)"
		unknown     = "unknown (the daemon could not read the plan Dispatch selects for " + goalRootA + ")"
		defaultTask = "the default task (no plan document)"
	)
	reason := func(plan string) string {
		return "Run the goal check of " + goalRootA + " with skill://legion-goal-check: spec dispatch://" + goalRootA + "/spec, plan " + plan +
			", goal-check document dispatch://" + goalRootA + "/artifact/goal-check-md."
	}
	docRead := func(document string, version int) string {
		return "`dispatch doc-read --issue " + goalRootA + " --artifact " + document + " --version " + strconv.Itoa(version) + "`"
	}
	byID := func(document string, version int) string {
		return reason(docRead(document, version))
	}
	// planOf is how the notice names a plan the daemon's API answers.
	planOf := func(plan *api.PlanView) string {
		if plan == nil || plan.Document == "" {
			return defaultTask
		}
		return docRead(plan.Document, plan.Version)
	}
	selectedPlan := func(project, source string, document bool) dispatch.WorkflowSnapshot {
		snapshot := dispatch.WorkflowSnapshot{Issue: goalRootA, Project: project, Open: true, Status: "in_progress",
			Plan: &dispatch.WorkflowPlan{ID: "c4f1e8a2-3b57-4d90-8e16-9a2d7c5b0f31", Generation: 1, Source: source,
				Tasks: []dispatch.WorkflowTask{{ID: "build", Role: "implementer"}}},
			Tasks: []dispatch.WorkflowTaskSlot{{ID: "build", Key: "build", Role: "implementer", State: "running"}}}
		if document {
			snapshot.Plan.ArtifactID, snapshot.Plan.Version = new(selected), new(9)
		}
		return snapshot
	}
	outage := &dispatch.Error{Status: http.StatusBadGateway, Message: "the gateway answered no body"}
	missing := &dispatch.Error{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND", Message: "no workflow"}
	for _, tc := range []struct {
		name              string
		imported, ownPlan bool
		snapshot          func(project string) dispatch.WorkflowSnapshot
		err               error
		want              string
		warned            bool
	}{
		{name: "an imported root that Dispatch selects no plan for", imported: true, ownPlan: true, want: reason(none)},
		{name: "an imported root with no plan of its own that Dispatch selects no plan for", imported: true, want: reason(none)},
		{name: "a plan Dispatch selects and names no document of", ownPlan: true,
			snapshot: func(project string) dispatch.WorkflowSnapshot { return selectedPlan(project, "owner", false) },
			want:     byID(artifact, 7), warned: true},
		{name: "a read of Dispatch that fails", ownPlan: true, err: outage, want: byID(artifact, 7), warned: true},
		{name: "a root Dispatch holds no workflow for", ownPlan: true, err: missing, want: byID(artifact, 7)},
		{name: "a read of an imported root that fails", imported: true, ownPlan: true, err: outage, want: reason(unknown), warned: true},
		{name: "the default plan Dispatch selects", ownPlan: true,
			snapshot: func(project string) dispatch.WorkflowSnapshot { return selectedPlan(project, "default", false) },
			want:     reason(defaultTask)},
		{name: "a root never imported with no plan of its own", err: missing, want: reason(defaultTask)},
		{name: "a plan document Dispatch selects for an imported root", imported: true, ownPlan: true,
			snapshot: func(project string) dispatch.WorkflowSnapshot { return selectedPlan(project, "owner", true) },
			want:     byID(selected, 9)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			r.tx(func(ctx context.Context, tx pgx.Tx) error {
				if tc.ownPlan {
					if err := r.records.PutPlan(ctx, tx, record.PlanVersion{Issue: goalRootA, Generation: 1,
						Version: 7, ArtifactID: artifact, Source: record.PlanSourceOwner, GivenAt: r.clock.Now()}, nil, nil); err != nil {
						return err
					}
				}
				if !tc.imported {
					return nil
				}
				_, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, imported_at)
					values ($1, $2, '6a0d9e4b-21c7-4f58-b3e6-8d1f0c9a2b74', 1, '[]', '{}', now())`, goalRootA, r.cfg.Project)
				return err
			})
			snapshot := dispatch.WorkflowSnapshot{Issue: goalRootA, Project: r.cfg.Project, Open: true, Status: "in_progress"}
			if tc.snapshot != nil {
				snapshot = tc.snapshot(r.cfg.Project)
			}
			var logs syncBuffer
			r.runner.log = jsonLogger(&logs)
			answer := goalSnapshotDispatch{Client: r.runner.dispatch, snapshot: snapshot, err: tc.err}
			r.runner.dispatch = answer
			r.advance(goalHour)
			r.drainDue()
			_, _ = r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindNotice})
			published := r.publisher.publications()
			if len(published) != 1 {
				t.Fatalf("the goal check published %d notices %+v, want one", len(published), published)
			}
			got := published[0].notice.Reason
			if got != tc.want {
				t.Errorf("the goal-check notice has the reason %q, want %q", got, tc.want)
			}
			view := r.readGoalView(goalRootA, answer)
			var plan string
			switch {
			case view.refused && tc.imported:
				plan = unknown
			case view.refused:
				plan = planOf(view.plain.Plan)
			case view.goal.NoPlanSelected:
				plan = none
			default:
				plan = planOf(view.goal.Plan)
			}
			if got != reason(plan) {
				t.Errorf("the goal-check notice has the reason %q, and the goal view of %s answers %s, of which the notice says %q",
					got, goalRootA, view.body, reason(plan))
			}
			if warned := loggedMessages(t, logs.String(), unread); (len(warned) != 0) != tc.warned {
				t.Fatalf("the notice logged %d warnings that it could not read the plan Dispatch selects, want a warning %t: %s",
					len(warned), tc.warned, logs.String())
			}
		})
	}
}
