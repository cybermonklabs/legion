package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	conflictRecoveryBranch = "conflict-recovery"
	conflictRecoveryFile   = "wording.txt"
	conflictRecoveryWait   = 20 * time.Second
)

// TestARunningPlanWithoutAnAttesterReturnsAMergeConflictToItsArchitectAndRetriesTheSamePull selects,
// before the daemon starts, the plan the earlier defaults gave an issue with an existing pull
// request: the architect's acceptance merges that pull request, and no task attests it. Main then
// takes a change to the line the pull request changes, so the merger's base merge stops on a real
// conflict and the merger returns the acceptance with that cause. The architect gets the cause in its
// next acceptance, resolves the conflict on the same pull request and adds a reviewer; no checker
// exists or starts while the conflict is open, and the merger starts again on the same pull request
// only after the added reviewer passes the corrected head.
func TestARunningPlanWithoutAnAttesterReturnsAMergeConflictToItsArchitectAndRetriesTheSamePull(t *testing.T) {
	t.Parallel()
	var base, head string
	var pull int
	var provider *pgx.Conn
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		r.holdArchitectPrompt = func(p shimwire.Prompt) bool {
			return strings.HasPrefix(p.Message, "Work on task ")
		}
		base = r.repo.Head(t, "main")
		head = r.repo.Commit(t, conflictRecoveryBranch, map[string]string{conflictRecoveryFile: "The pull request's wording.\n"}, "Reword the shared line")
		provider, pull = attestationPull(r, conflictRecoveryBranch, head, base)
		conflictRecoveryExec(t, provider, "record main's merge rules", `insert into merge_window_repositories
			(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, liveRepo, base)
		if opened := conflictRecoveryExec(t, provider, "open the issue from pull request #"+fmt.Sprint(pull), `update events
			set payload = jsonb_set(payload, '{external_links}', jsonb_build_array(jsonb_build_object('url', $2::text, 'kind', 'github_pr')))
			where id = (select id from events where issue_key = $1 and type = 'issue.created' order by seq limit 1)`,
			r.key, fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull)); opened != 1 {
			t.Fatalf("open %s from pull request #%d: %d issue creations changed", r.key, pull, opened)
		}
		seeded, err := typedPlanDispatchClient(t, r.cfg).PutTaskPlan(t.Context(), r.key, workflow.PlanID(r.key, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{{
				ID: "acceptance", Role: "acceptance", Type: "review", Agent: "owner", Needs: []string{},
				Repository: liveRepo, PullRequest: pull, Merges: new(true),
			}},
		})
		if err != nil || seeded.Source != "default" || len(seeded.Tasks) != 1 {
			t.Fatalf("select the running plan of pull request #%d before the daemon starts: %+v, %v", pull, seeded, err)
		}
	})
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	selected := view()
	if selected.Plan == nil || selected.Plan.Source != "default" || len(selected.Plan.Tasks) != 1 ||
		selected.Plan.Tasks[0].PullRequest != pull || len(selected.Plan.Tasks[0].Attests) != 0 {
		t.Fatalf("the daemon did not keep the running plan of pull request #%d: %+v", pull, selected.Plan)
	}
	approveTypedPlan(r)
	if !testwait.Holds(conflictRecoveryWait, testwait.Poll, func() bool { return typedPlanSlot(t, view(), "acceptance").Attempt != "" }) {
		late := view()
		t.Fatalf("the running plan's acceptance did not start on pull request #%d: slot %+v, opening %+v, pulls %+v, status %s",
			pull, typedPlanSlot(t, late, "acceptance"), late.OpeningPullRequest, late.PullRequests, late.Status)
	}
	accept := takeAttestationTask(r, client, "acceptance", "acceptance", head, pull)
	if accept.worker.token != r.token(claim.RoleArchitect) {
		t.Fatalf("the acceptance went to %s, want the architect", accept.worker.token)
	}
	accepted := accept.submit(t, client, report.Facts{Summary: "The architect accepted the pull request.", Commit: head, Verdict: "pass"})
	accept.worker.endTurn()
	acceptKey := typedPlanSlot(t, view(), "acceptance").Key
	generation := view().Plan.Generation
	mergerID := fmt.Sprintf("generated/merger/%d/%s", generation, acceptKey)
	retroID := fmt.Sprintf("generated/retro/%d/%s", generation, acceptKey)
	takeAttestationTask(r, client, retroID, claim.RoleRetro, head, pull)
	merger := takeAttestationTask(r, client, mergerID, claim.RoleMerger, head, pull)
	known := map[string]bool{acceptKey: true}
	for _, slot := range view().Tasks {
		if slot.ID == mergerID || slot.ID == retroID {
			known[slot.Key] = true
		}
	}
	if plan := view().PlanTask; plan != nil {
		known[plan.Key] = true
	}
	requireNoChecker := func(t *testing.T, stage string) {
		t.Helper()
		var slots []string
		for _, slot := range view().Tasks {
			if slot.Role == string(claim.RoleReviewer) || slot.Role == string(claim.RoleTester) ||
				strings.HasPrefix(slot.ID, "generated/") && slot.ID != mergerID && slot.ID != retroID {
				slots = append(slots, slot.ID)
			}
		}
		takes := conflictRecoveryKeys(t, provider, `select task_key from workflow_task_take_requests where issue_key = $1`, r.key, known)
		takes = append(takes, conflictRecoveryKeys(t, r.st.Pool(), `select task_key from task_take_requests where issue = $1`, r.key, known)...)
		starts := taskRoleRuntimeStarts(r, claim.RoleReviewer) + taskRoleRuntimeStarts(r, claim.RoleTester)
		if len(slots) != 0 || starts != 0 || len(takes) != 0 {
			t.Errorf("%s: the conflict invented checker slots %v, started %d checker processes and asked to take checker tasks %v, want none",
				stage, slots, starts, takes)
		}
	}

	r.repo.Commit(t, "main-wording", map[string]string{conflictRecoveryFile: "Main's wording.\n"}, "Reword the shared line on main")
	moved := mergeAttestationInput(r, "main", "main-wording")
	var refused struct {
		Message string `json:"message"`
	}
	r.hub("merger", http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{"base": conflictRecoveryBranch, "head": "main"},
		http.StatusConflict, &refused)
	if refused.Message != "Merge conflict" || r.repo.Head(t, conflictRecoveryBranch) != head {
		t.Fatalf("the merger's base merge of main at %s into pull request #%d was not stopped by a conflict: %q, head %s",
			moved, pull, refused.Message, r.repo.Head(t, conflictRecoveryBranch))
	}
	var pullID int64
	if err := provider.QueryRow(t.Context(), `select pull_request_id from pull_request_heads where repo = $1 and number = $2`,
		liveRepo, pull).Scan(&pullID); err != nil || pullID <= 0 {
		t.Fatalf("read the provider's id of pull request #%d: %d, %v", pull, pullID, err)
	}
	conflictRecoveryExec(t, provider, "watch the pull request's repository", `insert into workflow_task_readiness_repositories (repo)
		values ($1) on conflict do nothing`, liveRepo)
	conflictRecoveryExec(t, provider, "record main's new tip", `insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at)
		values ($1, 'main', $2, now()) on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at`, liveRepo, moved)
	conflictRecoveryExec(t, provider, "record main's new merge base", `update merge_window_repositories set base_sha = $2, read_at = now()
		where repo = $1`, liveRepo, moved)
	recordWindow := func(at, conflict string) {
		t.Helper()
		conflictRecoveryExec(t, provider, "record the merge window's read of pull request #"+fmt.Sprint(pull), `insert into pull_request_window_facts
			(repo, number, head_sha, github_readiness) values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main',
			'base', $4::text, 'conflict', $5::text, 'review', 'NONE', 'open_review_requests', 0,
			'read_at', clock_timestamp(), 'repository_id', $6::bigint, 'pull_id', $7::bigint))
			on conflict (repo, number) do update set head_sha = excluded.head_sha, github_readiness = excluded.github_readiness`,
			liveRepo, pull, at, moved, conflict, int64(attestationRepositoryID), pullID)
	}
	recordWindow(head, "CONFLICTING")
	if !testwait.Holds(conflictRecoveryWait, testwait.Poll, func() bool {
		return slices.ContainsFunc(view().PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Number == pull && p.Head == head && p.GitHubReadiness != nil && p.GitHubReadiness.State == report.GitHubReadinessNo
		})
	}) {
		t.Fatalf("Dispatch did not read the conflict of pull request #%d with main at %s: %+v", pull, moved, view().PullRequests)
	}

	cause := fmt.Sprintf("Pull request %s#%d at %s conflicts with main at %s in %s: both change the same line, and the merger cannot choose between the two wordings.",
		liveRepo, pull, head, moved, conflictRecoveryFile)
	decision := merger.submit(t, client, report.Facts{Summary: cause, Commit: head, Verdict: "fail", FailedTasks: []string{acceptKey}})
	testwait.WithinPolling(t, conflictRecoveryWait, testwait.Poll, "the daemon to settle the merger's launch from its return", func() bool {
		launch, err := r.st.ReadTaskLaunch(t.Context(), merger.saved.TaskLaunch, merger.saved.TeamRun)
		if err != nil {
			t.Fatalf("read the daemon's merger launch %s/%d: %v", merger.start.Run, merger.start.Launch, err)
		}
		return launch.Settled
	})
	merger.worker.waitState(supervise.StateWorking)
	merger.worker.endTurn()
	r.rt.Emit(runtime.Observation{Locator: *merger.saved.ProcessLocator, Kind: runtime.Gone, At: time.Now().UTC().Truncate(time.Microsecond)})
	merger.worker.closeConn()

	var returned dispatch.WorkflowSnapshot
	if !testwait.Holds(conflictRecoveryWait, testwait.Poll, func() bool {
		returned = view()
		id := typedPlanSlot(t, returned, "acceptance").Attempt
		return id != "" && id != accepted.Run
	}) {
		t.Fatalf("the merger's conflict return %s did not give the acceptance a new attempt on pull request #%d: slot %+v, attempts %+v, rounds %+v",
			decision.ID, pull, typedPlanSlot(t, returned, "acceptance"), returned.Attempts, returned.FailureRounds)
	}
	retryID := typedPlanSlot(t, returned, "acceptance").Attempt
	t.Run("the merger's conflict return gives the acceptance a new attempt and names no CI failure", func(t *testing.T) {
		retry := attestationAttempt(t, returned, retryID)
		mergerAttempt := attestationAttempt(t, returned, merger.start.Run)
		if retry.Previous != accepted.Run || !slices.Contains(retry.Findings, decision.ID) || len(returned.CIFailures) != 0 ||
			mergerAttempt.Report == nil || mergerAttempt.Report.ID != decision.ID || mergerAttempt.Decision != "fail" {
			t.Errorf("the conflict return %s did not author the acceptance's next attempt alone: retry %+v, merger %+v, CI failures %+v",
				decision.ID, retry, mergerAttempt, returned.CIFailures)
		}
	})
	t.Run("no checker exists or starts after the conflict return", func(t *testing.T) {
		requireNoChecker(t, "after the merger's return")
	})
	if t.Failed() {
		t.FailNow()
	}

	retried := takeAttestationTask(r, client, "acceptance", "acceptance", head, pull)
	t.Run("the architect receives the merger's conflict cause", func(t *testing.T) {
		if retried.worker.token != r.token(claim.RoleArchitect) || retried.start.Run != retryID ||
			!strings.Contains(retried.message, "Report "+decision.ID) || !strings.Contains(retried.message, cause) {
			t.Errorf("the architect's next acceptance %s on %s does not carry the merger's conflict report %s: %q",
				retried.start.Run, retried.worker.token, decision.ID, retried.message)
		}
	})

	resolution := r.repo.Commit(t, "wording-resolution", map[string]string{conflictRecoveryFile: "Main's wording, then the pull request's wording.\n"},
		"Keep both wordings")
	tree := r.git.Run(r.repo.Dir(), "git", "rev-parse", resolution+"^{tree}")
	resolved := r.git.Run(r.repo.Dir(), "git", "commit-tree", tree, "-p", head, "-p", moved, "-m", "Merge main and keep both wordings")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+conflictRecoveryBranch, resolved, head)
	if out, err := r.git.Try(r.repo.Dir(), "git", "merge-tree", "--write-tree", moved, resolved); err != nil {
		t.Fatalf("the resolved head %s still conflicts with main at %s: %v %s", resolved, moved, err, out)
	}
	moveAttestationPull(r, provider, pull, head, resolved)
	recordWindow(resolved, "MERGEABLE")
	if !testwait.Holds(conflictRecoveryWait, testwait.Poll, func() bool {
		return slices.ContainsFunc(view().PullRequests, func(p dispatch.WorkflowPull) bool { return p.Number == pull && p.Head == resolved })
	}) {
		t.Fatalf("Dispatch did not read the resolved head %s of pull request #%d: %+v", resolved, pull, view().PullRequests)
	}
	t.Run("no checker exists or starts while the conflict is open", func(t *testing.T) {
		requireNoChecker(t, "at the resolution")
	})
	if t.Failed() {
		t.FailNow()
	}
	if view().PlanTask != nil {
		takeRefusalPlanGrant(r, client)
	}
	write := refusalPlanWriter(r)
	link := "dispatch://" + r.key + "/artifact/plan-md#b-acceptance"
	artifact := publishRefusalPlan(r, write, "", 1, fmt.Sprintf(":::plan_task{#acceptance role=\"acceptance\" agent=\"owner\" merges=\"true\"}\n"+
		"Accept pull request %s#%d.\n:::\n\n:::plan_task{#review role=\"reviewer\" attests=%q}\nReview the resolved pull request independently.\n:::\n",
		liveRepo, pull, link))
	held := selectedTask(view(), "acceptance")
	acceptance := map[string]any{"id": "acceptance", "role": held.Role, "agent": held.Agent, "merges": true,
		"repository": held.Repository, "pull_request": held.PullRequest, "needs": []string{}}
	if held.Type != "" {
		acceptance["type"] = held.Type
	}
	status, body := write(http.MethodPut, "/api/v2/issues/"+r.key+"/plans/"+workflow.PlanID(r.key, 1), map[string]any{
		"source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": artifact, "version": 1,
		"tasks": []map[string]any{acceptance, {"id": "review", "role": "reviewer", "attests": []string{"acceptance"}}},
	})
	if status != http.StatusOK {
		t.Fatalf("the architect's plan amendment that adds a reviewer = HTTP %d %s", status, body)
	}
	if slot := typedPlanSlot(t, view(), "acceptance"); slot.Attempt != retryID || slot.Key != acceptKey {
		t.Fatalf("the amendment that adds a reviewer replaced the acceptance's attempt %s in slot %s: %+v", retryID, acceptKey, slot)
	}
	requireMergerHeld := func(t *testing.T, stage string) {
		t.Helper()
		slot := typedPlanSlot(t, view(), mergerID)
		if slot.Attempt != "" && slot.Attempt != merger.start.Run || slot.Ready || slot.LaunchReady || taskRoleRuntimeStarts(r, claim.RoleMerger) != 1 {
			t.Errorf("%s: the merger started again before the added reviewer passed the resolved head %s: %+v, %d merger starts",
				stage, resolved, slot, taskRoleRuntimeStarts(r, claim.RoleMerger))
		}
	}
	retried.submit(t, client, report.Facts{Summary: "The conflict is resolved on the same pull request; this launch is bound to the conflicting head.",
		Commit: head, Verdict: "pass"})
	retried.worker.endTurn()
	stale := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, 0)
	t.Run("the merger waits while the acceptance stands only at the conflicting head", func(t *testing.T) {
		requireMergerHeld(t, "after the acceptance at "+head)
	})
	rejected := stale.submit(t, client, report.Facts{Summary: "The acceptance stands at the conflicting head, not at the resolved head " + resolved + ".",
		Commit: head, Verdict: "fail", FailedTasks: []string{"acceptance"}, Body: "{}"})
	stale.worker.endTurn()
	reaccept := takeAttestationTask(r, client, "acceptance", "acceptance", resolved, pull)
	t.Run("the architect accepts the resolved head of the same pull request", func(t *testing.T) {
		reacceptance := attestationAttempt(t, view(), reaccept.start.Run)
		if reaccept.start.Run == retryID || reaccept.worker.token != r.token(claim.RoleArchitect) ||
			!slices.Contains(reacceptance.Findings, rejected.ID) || reaccept.placement.PullRequest != merger.placement.PullRequest ||
			reaccept.placement.RepositoryID != merger.placement.RepositoryID || reaccept.placement.PullID != merger.placement.PullID {
			t.Errorf("the reviewer's return %s did not give the architect a new acceptance of pull request #%d at %s: attempt %+v, placement %+v, merger placement %+v",
				rejected.ID, pull, resolved, reacceptance, reaccept.placement, merger.placement)
		}
	})
	reaccept.submit(t, client, report.Facts{Summary: "The architect accepts the resolved pull request.", Commit: resolved, Verdict: "pass"})
	reaccept.worker.endTurn()
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, resolved, 0)
	t.Run("the merger waits for the added reviewer's pass at the resolved head", func(t *testing.T) {
		requireMergerHeld(t, "before the reviewer's pass at "+resolved)
	})
	review.submit(t, client, report.Facts{Summary: "The resolved pull request passes an independent review.", Commit: resolved, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()
	if !testwait.Holds(conflictRecoveryWait, testwait.Poll, func() bool {
		slot := typedPlanSlot(t, view(), mergerID)
		return slot.LaunchReady || slot.Attempt != "" && slot.Attempt != merger.start.Run
	}) {
		slot := typedPlanSlot(t, view(), mergerID)
		_, takeErr := client.TakeTask(t.Context(), r.key, mergerID, dispatch.TaskTake{TeamRun: slot.TeamRun, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision})
		t.Fatalf("the merger did not start again on pull request #%d after the added reviewer passed %s: ready %t, launch ready %t, attempt %s, revision %d, a take now answers %v; merger takes %v; claims %v; deliveries %v; outbox %v",
			pull, resolved, slot.Ready, slot.LaunchReady, slot.Attempt, slot.ReadinessRevision, takeErr,
			conflictRecoveryKeys(t, r.st.Pool(), `select readiness_revision || ':' || coalesce(attempt::text, '-') || ':' || refused from task_take_requests
				where issue = $1 and task_key like 'generated/merger/%'`, r.key, nil),
			conflictRecoveryKeys(t, r.st.Pool(), `select role || ':' || state || ':' || failure || ':' || last_start_failure from claims where issue = $1`, r.key, nil),
			conflictRecoveryKeys(t, r.st.Pool(), `select c.role || ':' || left(p.task, 60) || ':' || (p.delivered_at is not null) || ':' || (p.confirmed_at is not null)
				from pending_task_deliveries p join claims c on c.token = p.claim_token where c.issue = $1`, r.key, nil),
			conflictRecoveryKeys(t, r.st.Pool(), `select kind from outbox where issue = $1`, r.key, nil))
	}
	again := takeAttestationTask(r, client, mergerID, claim.RoleMerger, resolved, pull)
	t.Run("the merger retries on the same pull request", func(t *testing.T) {
		if again.start.Run == merger.start.Run || again.placement.PullRequest != merger.placement.PullRequest ||
			!strings.EqualFold(again.placement.Repository, merger.placement.Repository) ||
			again.placement.RepositoryID != merger.placement.RepositoryID || again.placement.PullID != merger.placement.PullID {
			t.Errorf("the merger's retry %s is bound to %+v, want a new attempt on the first merger's pull request %+v",
				again.start.Run, again.placement, merger.placement)
		}
	})
}

func conflictRecoveryExec(t *testing.T, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, what, query string, args ...any) int64 {
	t.Helper()
	tag, err := db.Exec(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return tag.RowsAffected()
}

func conflictRecoveryKeys(t *testing.T, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, query, issue string, known map[string]bool) []string {
	t.Helper()
	rows, err := db.Query(t.Context(), query, issue)
	if err != nil {
		t.Fatalf("read the take requests of %s: %v", issue, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the take requests of %s: %v", issue, err)
	}
	return slices.DeleteFunc(keys, func(key string) bool { return known[key] })
}
