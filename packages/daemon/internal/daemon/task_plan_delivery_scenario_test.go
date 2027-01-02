package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAContextReviewHoldsNoMergeAndAnUnmergedChangeDeliversNothing follows two issues through the real
// daemon, the scratch Dispatch and a controlled runtime. In the first, a standalone reviewer starts
// with no pull request and no merger, two separately merged changes each get their own independent
// pass and their mergers start without waiting on each other, and a reviewer that only needs A stays
// open while A's protected merge delivers A. In the second, an attested change with its own commit and
// no merge task starts no merger, opens no pull request, leaves the default branch where it was and
// delivers nothing, so verified close names the missing delivery alone; an added checker keeps the
// original attempt, report and pass, and a separately verified outside merge then delivers the change.
func TestAContextReviewHoldsNoMergeAndAnUnmergedChangeDeliversNothing(t *testing.T) {
	t.Parallel()
	t.Run("separate merges beside a standalone and a context-only review", func(t *testing.T) {
		t.Parallel()
		deliverySeparateMerges(t)
	})
	t.Run("an attested change with no merge task", func(t *testing.T) {
		t.Parallel()
		deliveryUnmergedChange(t)
	})
}

func deliverySeparateMerges(t *testing.T) {
	r, client := newAttestationRig(t)
	base := r.repo.Head(t, "main")
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#lone role="reviewer" merges="false"}
Read the starting revision on its own.
:::

:::plan_task{#a role="implementer" merges="true" workspace="worktree"}
Implement A.
:::

:::plan_task{#review-a role="reviewer" needs=%[1]q attests=%[1]q}
Review A.
:::

:::plan_task{#context role="reviewer" needs=%[1]q merges="false"}
Read A for context.
:::

:::plan_task{#b role="implementer" merges="true" workspace="worktree"}
Implement B.
:::

:::plan_task{#review-b role="reviewer" needs=%[2]q attests=%[2]q}
Review B.
:::
`, block+"a", block+"b"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("select the plan of separate merges: HTTP %d %s", status, body)
	}
	approveTypedPlan(r)
	provider := deliveryDefaultBranch(r, base)
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }

	lone := takeAttestationTask(r, client, "lone", claim.RoleReviewer, "", 0)
	t.Run("the standalone reviewer starts with no pull request and no merger", func(t *testing.T) {
		started := view()
		loneKey := typedPlanSlot(t, started, "lone").Key
		if lone.placement.PullRequest != 0 || slices.ContainsFunc(started.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Serves != nil && *slot.Serves == loneKey
		}) || taskRoleRuntimeStarts(r, claim.RoleMerger) != 0 {
			t.Errorf("the standalone reviewer started at pull request #%d with tasks %+v and %d merger starts, want no pull request and no merger",
				lone.placement.PullRequest, started.Tasks, taskRoleRuntimeStarts(r, claim.RoleMerger))
		}
	})

	produce := func(id string) (report.Receipt, string, int) {
		t.Helper()
		work := takeAttestationTask(r, client, id, claim.RoleImplementer, base, 0)
		name := briefBranch.FindStringSubmatch(work.message)
		if len(name) != 2 {
			t.Fatalf("the launch of %s names no branch: %q", id, work.message)
		}
		head := r.repo.Commit(t, name[1], map[string]string{id + ".txt": "the change of " + id + "\n"}, "Implement "+id)
		_, pull := attestationPull(r, name[1], head, base)
		receipt := work.submit(t, client, report.Facts{Summary: "Implemented " + id + ".", Commit: head, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
		work.worker.endTurn()
		return receipt, name[1], pull
	}
	resultA, branchA, pullA := produce("a")
	resultB, branchB, pullB := produce("b")
	passReview := func(id string, input report.Receipt, pull int) report.Receipt {
		t.Helper()
		review := takeAttestationTask(r, client, id, claim.RoleReviewer, input.Commit, pull)
		passed := review.submit(t, client, report.Facts{Summary: "The change passes review.", Commit: input.Commit, Verdict: "pass", Body: "{}"})
		review.worker.endTurn()
		return passed
	}
	context := takeAttestationTask(r, client, "context", claim.RoleReviewer, "", 0, pullA)
	passA := passReview("review-a", resultA, pullA)
	passB := passReview("review-b", resultB, pullB)

	merger := func(id string) string {
		current := view()
		return fmt.Sprintf("generated/merger/%d/%s", current.Plan.Generation, typedPlanSlot(t, current, id).Key)
	}
	mergerA, mergerB := merger("a"), merger("b")
	t.Run("A's merge is ready on its own pass while the context-only review stays open", func(t *testing.T) {
		var slots []dispatch.WorkflowTaskSlot
		if !testwait.Holds(15*time.Second, testwait.Poll, func() bool {
			slots = view().Tasks
			return slices.ContainsFunc(slots, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == mergerA && slot.LaunchReady })
		}) {
			t.Fatalf("the open context-only review holds A's merge: A's merger %s is not ready in %+v", mergerA, slots)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	takeA := takeAttestationTask(r, client, mergerA, claim.RoleMerger, resultA.Commit, pullA)
	takeB := takeAttestationTask(r, client, mergerB, claim.RoleMerger, resultB.Commit, pullB)
	t.Run("the two ready separate merges start without waiting on each other", func(t *testing.T) {
		started := view()
		if attestationAttempt(t, started, resultA.Run).Delivered || attestationAttempt(t, started, resultB.Run).Delivered ||
			takeA.start.Run == takeB.start.Run || taskRoleRuntimeStarts(r, claim.RoleMerger) != 2 {
			t.Errorf("the separate merges did not both start before either delivered: %d merger starts, A %+v, B %+v",
				taskRoleRuntimeStarts(r, claim.RoleMerger), attestationAttempt(t, started, resultA.Run), attestationAttempt(t, started, resultB.Run))
		}
	})

	mergedA := deliveryProtectedMerge(r, client, provider, branchA, pullA, resultA.Commit)
	t.Run("A's protected merge delivers A while the context-only review stays open", func(t *testing.T) {
		delivered := view()
		open := attestationAttempt(t, delivered, context.start.Run)
		if !attestationAttempt(t, delivered, resultA.Run).Delivered || r.repo.Head(t, "main") != mergedA ||
			!slices.ContainsFunc(delivered.PullRequests, func(p dispatch.WorkflowPull) bool {
				return p.Number == pullA && p.Protected && p.Merge == mergedA && p.State == "merged"
			}) {
			t.Errorf("A's protected merge %s did not deliver A: %+v, pulls %+v", mergedA, attestationAttempt(t, delivered, resultA.Run), delivered.PullRequests)
		}
		if !open.Current || open.Report != nil || !slices.ContainsFunc(open.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return launch.Number == context.start.Launch && !launch.Retired && launch.EndedAt == nil
		}) {
			t.Errorf("the context-only review did not stay open through A's merge: %+v", open)
		}
		if !slices.Equal(open.Inputs, []dispatch.WorkflowInput{{Attempt: resultA.Run}}) || len(open.Independent) != 0 {
			t.Errorf("the context-only review holds inputs %+v and attests %v, want A's report without attestation", open.Inputs, open.Independent)
		}
		if pass := attestationAttempt(t, delivered, passA.Run); !pass.PassStands || !slices.Equal(pass.Independent, []string{typedPlanSlot(t, delivered, "a").Key}) {
			t.Errorf("A's separate independent pass does not stand: %+v", pass)
		}
	})
	mergedB := deliveryProtectedMerge(r, client, provider, branchB, pullB, resultB.Commit)
	t.Run("B's merge delivers B on its own pass", func(t *testing.T) {
		delivered := view()
		if !attestationAttempt(t, delivered, resultB.Run).Delivered || !attestationAttempt(t, delivered, passB.Run).PassStands ||
			r.repo.Head(t, "main") != mergedB || !r.ancestor(mergedA, mergedB) {
			t.Errorf("B's protected merge %s did not deliver B after A's %s: %+v", mergedB, mergedA, attestationAttempt(t, delivered, resultB.Run))
		}
	})
}

func deliveryUnmergedChange(t *testing.T) {
	r, client := newAttestationRig(t)
	base := r.repo.Head(t, "main")
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	plan := fmt.Sprintf(`:::plan_task{#work role="implementer" merges="false" workspace="worktree"}
Implement the change on its own branch.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q}
Review the change.
:::
`, block+"work")
	artifact := r.document("plan.md", plan)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("select the plan with no merge task: HTTP %d %s", status, body)
	}
	approveTypedPlan(r)
	deliveryDefaultBranch(r, base)
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }

	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	name := briefBranch.FindStringSubmatch(work.message)
	if len(name) != 2 {
		t.Fatalf("the launch names no branch: %q", work.message)
	}
	branch := name[1]
	head := r.repo.Commit(t, branch, map[string]string{"work.txt": "the unmerged change\n"}, "Implement the change")
	written := work.submit(t, client, report.Facts{Summary: "Implemented the change on its branch.", Commit: head, Body: "{}"})
	work.worker.endTurn()
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, 0)
	passed := review.submit(t, client, report.Facts{Summary: "The change passes review.", Commit: head, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()
	workKey := typedPlanSlot(t, view(), "work").Key

	t.Run("the attested change enters no merge path", func(t *testing.T) {
		finished := view()
		for _, slot := range finished.Tasks {
			if slot.Role == string(claim.RoleMerger) || slot.Serves != nil && *slot.Serves == workKey {
				t.Errorf("the plan without a merge task gained a merge task %s with role %s: %+v", slot.ID, slot.Role, slot)
			}
		}
		if starts := taskRoleRuntimeStarts(r, claim.RoleMerger); starts != 0 {
			t.Errorf("the plan without a merge task started %d mergers", starts)
		}
	})
	t.Run("the change keeps its commit off the default branch and opens no pull request", func(t *testing.T) {
		finished := view()
		attempt := attestationAttempt(t, finished, work.start.Run)
		if attempt.Report == nil || attempt.Report.ID != written.ID || attempt.Report.Commit != head || attempt.Report.PullRequest != nil {
			t.Errorf("the change's report is not its own commit %s without a pull request: %+v", head, attempt.Report)
		}
		if pulls := r.repo.PullRequests(); len(pulls) != 0 || len(finished.PullRequests) != 0 {
			t.Errorf("the unmerged change opened pull requests %+v (Dispatch knows %+v), want none", pulls, finished.PullRequests)
		}
		if got := r.repo.Head(t, "main"); got != base {
			t.Errorf("the default branch moved from %s to %s for an unmerged change", base, got)
		}
		if got := r.repo.Head(t, branch); got != head {
			t.Errorf("the work branch %s holds %s, want the reported commit %s", branch, got, head)
		}
		if check := attestationAttempt(t, finished, passed.Run); !check.PassStands || !slices.Equal(check.Independent, []string{workKey}) {
			t.Errorf("the change lacks its standing independent pass: %+v", check)
		}
	})
	t.Run("finishing the unmerged change supplies no delivery and verified close names it", func(t *testing.T) {
		if attempt := attestationAttempt(t, view(), work.start.Run); attempt.Delivered {
			t.Errorf("the unmerged change %s reads as delivered with no protected merge: %+v", work.start.Run, attempt)
		}
		closed, err := deliveryRequestClose(t, client, r.key)
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Code != "CLOSE_DELIVERY_MISSING" ||
			!strings.Contains(refusal.Message, "no pull request of it merged into its repository's default branch with a merge commit") {
			t.Errorf("the verified close of the unmerged change answered %+v (%v), want CLOSE_DELIVERY_MISSING naming the missing merge", closed, err)
		}
		state, err := client.ReadCloseState(t.Context(), r.key)
		if err != nil || state.State != "open" || len(state.Blockers) != 1 || state.Blockers[0].Rule != "CLOSE_DELIVERY_MISSING" {
			t.Errorf("the unmerged change's close state is %+v (%v), want it open for the missing delivery alone", state, err)
		}
		if r.repo.Head(t, "main") != base || r.repo.Head(t, branch) != head {
			t.Errorf("the close request moved a reference: main %s (was %s), %s %s (was %s)", r.repo.Head(t, "main"), base, branch, r.repo.Head(t, branch), head)
		}
	})
	if t.Failed() {
		t.FailNow()
	}

	if edited := r.upload("plan.md", plan+fmt.Sprintf("\n:::plan_task{#extra-review role=\"reviewer\" needs=%[1]q attests=%[1]q}\nReview the change again.\n:::\n", block+"work"),
		r.live(artifact).Token).id; edited != artifact {
		t.Fatalf("the added checker went to document %s, want %s", edited, artifact)
	}
	if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
		t.Fatalf("select the plan with an added checker: HTTP %d %s", status, body)
	}
	extra := takeAttestationTask(r, client, "extra-review", claim.RoleReviewer, head, 0)
	t.Run("the added checker keeps the original attempt, report and pass", func(t *testing.T) {
		amended := view()
		kept := attestationAttempt(t, amended, work.start.Run)
		check := attestationAttempt(t, amended, passed.Run)
		if typedPlanSlot(t, amended, "work").Attempt != work.start.Run || kept.Report == nil || kept.Report.ID != written.ID ||
			typedPlanSlot(t, amended, "review").Attempt != passed.Run || !check.PassStands || check.Report == nil || check.Report.ID != passed.ID {
			t.Errorf("adding a checker replaced the original work %+v or its pass %+v", kept, check)
		}
		requireAttestationInputs(t, amended, extra.start.Run, []dispatch.WorkflowInput{{Attempt: written.Run, Attests: true}})
	})
	again := extra.submit(t, client, report.Facts{Summary: "The change passes a second review.", Commit: head, Verdict: "pass", Body: "{}"})
	extra.worker.endTurn()

	provider, pull := attestationPull(r, branch, head, base)
	merged := deliveryProtectedMerge(r, client, provider, branch, pull, head)
	t.Run("a separately verified outside merge delivers the change", func(t *testing.T) {
		delivered := view()
		if !attestationAttempt(t, delivered, work.start.Run).Delivered || !attestationAttempt(t, delivered, again.Run).PassStands ||
			r.repo.Head(t, "main") != merged || taskRoleRuntimeStarts(r, claim.RoleMerger) != 0 {
			t.Errorf("the outside merge %s of pull request #%d did not deliver the change: %+v", merged, pull, attestationAttempt(t, delivered, work.start.Run))
		}
		if closed, err := deliveryRequestClose(t, client, r.key); err != nil || closed.Outcome != "closed" {
			t.Errorf("the verified close after the outside merge answered %+v (%v), want closed", closed, err)
		}
	})
}

func deliveryDefaultBranch(r *tasksRig, base string) *pgx.Conn {
	t := r.t
	t.Helper()
	provider := attestationProvider(r)
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base); err != nil {
		t.Fatalf("record the protected default branch at %s: %v", base, err)
	}
	return provider
}

func deliveryRequestClose(t *testing.T, client *dispatch.HTTPClient, issue string) (dispatch.CloseRecord, error) {
	t.Helper()
	for attempt := 0; ; attempt++ {
		state, err := client.ReadCloseState(t.Context(), issue)
		if err != nil {
			t.Fatalf("read the close of %s: %v", issue, err)
		}
		closed, err := client.RequestClose(t.Context(), issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: state.Revision})
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Code == dispatch.CloseRevisionStale && attempt < 5 {
			continue
		}
		return closed, err
	}
}

// deliveryProtectedMerge merges the pull request's branch into the default branch through the
// repository stand-in and records what the provider would: the default branch's tip, the pull
// request's protected merge and Dispatch's finalization event on the bus.
func deliveryProtectedMerge(r *tasksRig, client *dispatch.HTTPClient, provider *pgx.Conn, branch string, pull int, head string) string {
	t := r.t
	t.Helper()
	merged := mergeAttestationInput(r, "main", branch)
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now()) on conflict (repo) do update set base_sha = excluded.base_sha, read_at = excluded.read_at`,
		liveRepo, merged); err != nil {
		t.Fatalf("record the default branch's tip %s: %v", merged, err)
	}
	tag, err := provider.Exec(t.Context(), `update pull_request_heads
		set state = 'merged', base_ref = 'main', merge_commit_sha = $4,
		    merged_at = now(), event_at = now(), checked_at = now(), verified_repository_event_at = now()
		where repo = $1 and number = $2 and head_sha = $3`, liveRepo, pull, head, merged)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the protected merge of pull request #%d at %s: %v, %v", pull, head, tag, err)
	}
	const finalized = "pull_request.finalized"
	var eventID int64
	if err := provider.QueryRow(t.Context(), `with next as (
			update issues set last_seq = last_seq + 1 where key = $1 returning last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, last_seq, $2, '{"kind":"system","id":"pull-request-finalized"}',
			jsonb_build_object('repository', $3::text, 'number', $4::int, 'head', $5::text, 'merge', $6::text,
				'base', 'main', 'state', 'merged', 'protected', true), false from next
		returning id`, r.key, finalized, liveRepo, pull, head, merged).Scan(&eventID); err != nil {
		t.Fatalf("record the protected finalization of pull request #%d: %v", pull, err)
	}
	raw, found, err := client.IssueEvent(t.Context(), r.key, eventID)
	if err != nil || !found {
		t.Fatalf("read the protected finalization %d: found %t, error %v", eventID, found, err)
	}
	subject := "notifications.dispatch.issue." + r.cfg.Project + "." + r.key + "." + finalized
	event, err := json.Marshal(dispatchEnvelope(subject, eventID, raw))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.Publish(t.Context(), subject, event); err != nil {
		t.Fatalf("publish the protected finalization of pull request #%d: %v", pull, err)
	}
	return merged
}
