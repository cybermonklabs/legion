package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *ownerStepsRig) implementAfterTheTestersFail() {
	t := r.t
	t.Helper()
	tested := r.phaseOf(claim.RoleTester)
	if tested.HandoffRecord == "" || tested.Verdict != "fail" {
		t.Fatalf("%s's tester row holds the handoff record %q and the verdict %q after it failed the task, want a record and fail: this check proves nothing",
			r.key, tested.HandoffRecord, tested.Verdict)
	}
	implementer := r.worker(claim.RoleImplementer)
	told := implementer.take().Message
	testwait.Eventually(t, "the send-back event of the tester's failed handoff", func() bool {
		for _, publish := range r.notices.acceptedOn("notifications.legion." + r.project + ".worker") {
			var message struct {
				Events []struct {
					Kind, Issue, Role, From, To, Reason string
					TextSHA256                          string `json:"text_sha256"`
				} `json:"events"`
			}
			if err := json.Unmarshal([]byte(publish.Payload), &message); err != nil {
				t.Fatal(err)
			}
			for _, event := range message.Events {
				if event.Kind != "send_back" || event.Issue != r.key {
					continue
				}
				if event.Role != "tester" || event.From != "testing" || event.To != "implementing" ||
					event.Reason != "tester_failed" || event.TextSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(told))) {
					t.Fatalf("send-back = %+v, want tester's move from testing to implementing and digest of the actual prompt", event)
				}
				return true
			}
		}
		return false
	})
	for _, want := range []string{
		fmt.Sprintf("Handoff: test version %d (dispatch handoff-read --issue %s --phase test --version %d), written for the tester's session %s.",
			tested.HandoffVersion, r.key, tested.HandoffVersion, tested.HandoffSession),
		"Tester's verdict: fail.",
	} {
		if !strings.Contains(told, want) {
			t.Fatalf("%s's implementer was told %q after the tester failed the task, want the tester's report %q", r.key, told, want)
		}
	}
	if launches := r.launchesOfRole(claim.RoleImplementer); len(launches) != 1 {
		t.Fatalf("%s's implementer was launched %v by the time it took the task again, want its first launch alone: it starts again in its session", r.key, launches)
	}
	if got := r.d.claim(implementer.token).Session; got != implementer.session {
		t.Fatalf("%s's implementer holds the session %q when it takes the task again, want %q, the one it implemented in", r.key, got, implementer.session)
	}
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Reviewing)
}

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

func (r *inFlightRig) approvedIntoRetro() error {
	r.t.Helper()
	reviewer := r.worker(claim.RoleReviewer)
	reviewer.take()
	reviewer.endTurn()
	r.approve(reviewer, r.number)
	var stands string
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, r.key+" to leave reviewing at its reviewer's approval", func() bool {
		stands = string(r.d.state().Issues[r.key].Phase)
		return stands != "" && stands != string(phase.Reviewing)
	})
	if stands != string(phase.Retro) {
		return fmt.Errorf("%s stands in %s after its reviewer's approval, want retro, the step after the review on the plan implementer reviewer", r.key, stands)
	}
	return nil
}

func (r *inFlightRig) seedPlanInReviewing(issue *inFlightIssue) {
	r.t.Helper()
	key := issue.key
	r.exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 1, 'owner', $2, $3, now() - interval '4 hours')`, key, "plan-"+key, string(r.tokenOf(key, claim.RoleArchitect)))
	r.exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, pass, rounds, backward_moves)
		values ($1, 1, 'a', 1, $2, 'running', 'step', 2, 1, 1, '{"reviewing-implementing": 1}')`, key, releaseBeforeTaskText)
	r.exec(`insert into plan_steps (issue, generation, task, position, role, type)
		values ($1, 1, 'a', 1, 'implementer', 'implementation'), ($1, 1, 'a', 2, 'reviewer', 'review')`, key)
	r.exec(`update phases set step_task = 'a', step_place = case role when 'implementer' then 1 else 2 end, pass = 0, rounds = 0
		where issue = $1`, key)
	r.exec(`update claims set plugin_contract = $2 where issue = $1`, key, api.OwnerPlanContract)
}
