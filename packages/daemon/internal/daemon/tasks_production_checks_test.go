package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// With production checking off, the same walk takes both merges and fails for both missing checks.
func TestTwoMergingTasksEachGetACheckBeforeTheIssueCloses(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	r := newTasksPodRig(t, &proof, false)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1,
		config.Project{ProductionCheck: claim.RoleTester}, nil)
	r.boot()
	r.registerArchitects()
	owner := r.worker(claim.RoleArchitect)
	owner.walksSteps.Store(true)
	owner.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, owner.session)

	const line = "implementer tester acceptance:owner"
	r.giveTasksPlan(tasksPlan{order: []string{"a", "b"}, steps: map[string]string{"a": line, "b": line}})
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	step := func(task string, at phase.Phase) (*stepClaimant, taskStep) {
		return r.stepWhere(task+" at "+string(at), func(s taskStep) bool { return s.task == task && s.phase == string(at) })
	}
	checks := func() (rows []record.ProductionCheck) {
		t.Helper()
		if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
			rows, err = r.records.ProductionChecksOfIssue(ctx, tx, r.key)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	merge := func(task string) (*stepClaimant, int, string) {
		t.Helper()
		impl := starts[task]
		implementation, _ := taskStepOf(impl.prompt)
		r.implement(impl.agent, implementation)
		tester, testing := step(task, phase.Testing)
		r.test(tester, testing)
		owner.ownTurn()
		if status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{GrantID: owner.grant(), Issue: r.key, Task: task}, false); status != http.StatusOK {
			t.Fatalf("sign off %s = %d %s, want 200", task, status, body)
		}
		retro, retroStep := step(task, phase.Retro)
		merger, merging := step(task, phase.Merging)
		r.retroOf(retro, retroStep)
		head := r.repo.Head(t, merging.branch)
		if status, body := r.complete(merger, api.HandoffCompleteRequest{Summary: "Ready to merge task " + task, Commit: head}); status != http.StatusOK {
			t.Fatalf("complete %s's merger before merging head %s = %d %s, want 200", task, head, status, body)
		}
		number, sha := publishProductionTestMerge(r, merging)
		merger.endTurn()
		return tester, number, sha
	}
	look := func(task string, tester *stepClaimant, number int, sha string) record.ProductionCheck {
		t.Helper()
		rows := checks()
		var found record.ProductionCheck
		for _, row := range rows {
			if row.Task == task {
				found = row
				break
			}
		}
		if found.Number == 0 {
			t.Errorf("no production check at %s's merge #%d (%s); checks: %+v", task, number, sha, rows)
			return record.ProductionCheck{}
		}
		if found.Number != number || found.MergeSHA != sha || found.Repo != liveRepo || !found.LookOpen || found.Looks != 1 {
			t.Fatalf("production check at %s's merge #%d (%s) = %+v; want its first look open on that merge", task, number, sha, rows)
		}
		for {
			c, prompt := r.nextPrompt("the production look for " + task)
			opened, err := checkOpenedAt(prompt.Message)
			if err != nil {
				r.passOver(c, prompt)
				continue
			}
			id, err := lookIDOf(prompt.Message)
			if err != nil || !opened.Equal(found.OpenedAt) || id != found.CurrentLookID() || c.token != tester.token || c.session != tester.session || !strings.Contains(prompt.Message, sha) {
				t.Fatalf("look for %s came to %s in session %s for opening %s, id parse %v; want its existing tester %s in session %s for opening %s", task, c.token, c.session, opened, err, tester.token, tester.session, found.OpenedAt)
			}
			if before, begun := c.begunAt(prompt); begun {
				c.awaitTurn(prompt, before)
			} else {
				c.answer()
				c.startTurn(prompt)
			}
			return found
		}
	}
	report := func(tester *stepClaimant, check record.ProductionCheck) {
		t.Helper()
		if status, body := r.complete(tester, api.HandoffCompleteRequest{Verdict: "pass", Summary: "Production passed.",
			CheckOpenedAt: &check.OpenedAt, LookID: check.CurrentLookID()}); status != http.StatusOK {
			t.Fatalf("report the check of %s = %d %s, want 200", check.Task, status, body)
		}
		tester.endTurn()
	}

	aTester, aPR, aSHA := merge("a")
	aCheck := look("a", aTester, aPR, aSHA)
	if rows, standing := r.taskRows(), r.issue(r.key).Phase; standing != phase.Implementing || rows["a"].state != record.TaskDone || !rows["b"].open {
		t.Fatalf("look after a's merge: issue in %s with tasks %+v, want b's implementation still open while a checks", standing, rows)
	}
	bTester, bPR, bSHA := merge("b")
	bCheck := look("b", bTester, bPR, bSHA)
	if aPR == bPR || aSHA == bSHA {
		t.Fatalf("the two merges share a pull request or commit")
	}
	if aCheck.Number == 0 && bCheck.Number == 0 {
		r.waitPhase(phase.Done)
		t.Logf("the issue closed after merges #%d and #%d without production checks", aPR, bPR)
		return
	}
	if aCheck.Number == 0 || bCheck.Number == 0 {
		return // The missing check is already reported; only existing looks can be completed.
	}
	if aCheck.OpenedAt.Equal(bCheck.OpenedAt) || aCheck.CurrentLookID() == bCheck.CurrentLookID() {
		t.Fatalf("the two merges or their production looks share an identity")
	}
	r.waitPhase(phase.Verifying)
	report(aTester, aCheck)
	rows := checks()
	if len(rows) != 2 || rows[0].Outcome != record.CheckRecorded || !rows[1].LookOpen || rows[1].CurrentLookID() != bCheck.CurrentLookID() {
		t.Fatalf("reporting a's earlier check changed the wrong record: %+v", rows)
	}
	if standing := r.issue(r.key).Phase; standing != phase.Verifying {
		t.Fatalf("the issue is %s while b's production check is open, want verifying", standing)
	}
	report(bTester, bCheck)
	r.waitPhase(phase.Done)
	rows = checks()
	if len(rows) != 2 || rows[0].Outcome != record.CheckRecorded || rows[1].Outcome != record.CheckRecorded {
		t.Fatalf("the closed issue must keep one passing check per merge: %+v", rows)
	}
}

func publishProductionTestMerge(r *tasksRig, step taskStep) (int, string) {
	t := r.t
	t.Helper()
	number := r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("task %s has no open pull request on %s", step.task, step.branch)
	}
	head := r.repo.Head(t, step.branch)
	var merge struct {
		SHA string `json:"sha"`
	}
	r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{"base": "main", "head": step.branch}, http.StatusCreated, &merge)
	r.hub(step.task, http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merge.SHA
	r.githubMu.Unlock()
	payload, err := json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": liveRepo, "number": fmt.Sprint(number), "merged": "true",
		"merge_commit_sha": merge.SHA, "head_sha": head, "base_ref": "main", "head_ref": step.branch, "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		t.Fatal(err)
	}
	event := r.publish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), number), "github", fmt.Sprintf("pr-%d-merged", number), string(payload))
	r.waitProcessed(event)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, step.task+" to finish at its own merge", func() bool {
		return r.taskStates()[step.task] == record.TaskDone
	})
	return number, merge.SHA
}
