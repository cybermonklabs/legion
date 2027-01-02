package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (r *ownerStepsRig) launchedInOrder(steps []claim.Role) error {
	r.t.Helper()
	want := append(slices.Clone(steps), claim.RoleMerger)
	var got []claim.Role
	for _, launch := range r.launchesOf(r.key) {
		if role := launch.Spec.Role; role != claim.RoleArchitect && !slices.Contains(got, role) {
			got = append(got, role)
		}
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("%s's workers were first launched in the order %s, want %s", r.key, runtime.JoinRoles(got), runtime.JoinRoles(want))
	}
	return nil
}

const testerFirstReason = "step 1 of task a names tester, and no step before it names the role implementer, whose pull request tester reads; a role of the issue's plan that reports pass or fail needs none. This release of Legion does not carry it out yet."

func (r *ownerStepsRig) testerFirstRefused() string {
	t := r.t
	t.Helper()
	status, body := r.registerPlan(r.document("tester-first.md", planOf("tester", "implementer", "reviewer")), 1)
	var refusal api.PlanRefusal
	if status == http.StatusConflict {
		if err := json.Unmarshal([]byte(body), &refusal); err != nil {
			t.Fatalf("decode the refusal of register_plan %q: %v", body, err)
		}
	}
	want := []api.PlanReason{{Task: "a", Reason: testerFirstReason}}
	if status != http.StatusConflict || refusal.Code != "PLAN_REFUSED" || !slices.Equal(refusal.Reasons, want) {
		t.Fatalf("register_plan of the plan `tester implementer reviewer` = %d %s, want 409 PLAN_REFUSED with the one reason %+v", status, body, want)
	}
	if rows := r.planRows(); rows != 0 {
		t.Fatalf("the refused plan left %d plan rows on %s, want none", rows, r.key)
	}
	return body
}

func (r *ownerStepsRig) pullRequest() *record.PullRequest {
	r.t.Helper()
	var pr *record.PullRequest
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = r.records.PullRequestOnBranch(ctx, tx, r.key, claim.IssueBranch(r.key))
		return err
	}); err != nil {
		r.t.Fatalf("read the pull request of %s: %v", r.key, err)
	}
	return pr
}

const releaseBeforeTaskText = "Make the change the issue asks for."

func (r *inFlightRig) seedPlanInReviewing(issue *inFlightIssue) {
	r.t.Helper()
	key := issue.key
	r.exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 1, 'owner', $2, $3, now() - interval '4 hours')`, key, uuid.NewSHA1(uuid.NameSpaceURL, []byte("plan-"+key)).String(),
		string(r.tokenOf(key, claim.RoleArchitect)))
	r.exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, pass, rounds, backward_moves)
		values ($1, 1, 'a', 1, $2, 'running', 'step', 2, 1, 1, '{"reviewing-implementing": 1}')`, key, releaseBeforeTaskText)
	r.exec(`insert into plan_steps (issue, generation, task, position, role, type)
		values ($1, 1, 'a', 1, 'implementer', 'implementation'), ($1, 1, 'a', 2, 'reviewer', 'review')`, key)
	r.exec(`update phases set step_task = 'a', step_place = case role when 'implementer' then 1 else 2 end, pass = 0, rounds = 0
		where issue = $1`, key)
	r.exec(`update claims set plugin_contract = $2 where issue = $1`, key, api.OwnerPlanContract)
}
