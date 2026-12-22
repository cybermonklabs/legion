package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRefusalExistingPullRequestConflict(t *testing.T) {
	t.Parallel()
	const task, reason = "t", "Merge conflict in x.txt: main and the dependency update change its only line."
	r := newExistingPullRig(t, config.Project{}, true, map[string]string{"x.txt": "dependency update\n"})
	r.registerExistingPullPlan(existingPullTask(task, r.pullRequest(), "acceptance:owner", ""))
	if got := r.selectedPullTasks(1); !slices.Equal(got, []string{task + "=" + r.pullRequest()}) {
		t.Fatalf("selected pull request tasks = %v, want %s=%s", got, task, r.pullRequest())
	}
	r.openGate(phase.Accepting)
	r.githubMu.Lock()
	r.mergeChecks = make(map[string]bool)
	r.githubMu.Unlock()
	r.signOff(r.key)

	retro, step := r.stepWhere("retro of "+task, func(s taskStep) bool {
		return s.task == task && s.phase == string(phase.Retro)
	})
	r.retroOf(retro, step)
	merger, step := r.nextStep("the merge of " + r.pullRequest())
	if step.task != task || step.phase != string(phase.Merging) || !strings.Contains(step.text, r.pullRequest()) {
		t.Fatalf("the merger did not receive %s for %s: %q", r.pullRequest(), task, step.text)
	}
	r.assertImportedCopyOffer(step, importedBranch)
	main := r.repo.Commit(t, "main", map[string]string{"x.txt": "main changes the line\n"}, "Change the same line on main")
	request := map[string]string{"base": "main", "head": r.head}
	r.hub(task, http.MethodPost, "/repos/"+liveRepo+"/merges", request, http.StatusMethodNotAllowed, nil)
	r.passExistingPullCheck(r.head, 1)
	r.reportExistingPullMerge(merger, r.head)
	var rejected struct{ Message string }
	r.hub(task, http.MethodPost, "/repos/"+liveRepo+"/merges", request, http.StatusConflict, &rejected)
	if !strings.Contains(rejected.Message, "Merge conflict") || r.repo.Head(t, "main") != main {
		t.Fatalf("GitHub refused the checked head with %q, want a merge conflict with main unchanged", rejected.Message)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward",
		api.PhaseBackwardRequest{GrantID: merger.grant(), To: phase.Implementing, Reason: reason}, false)
	if status != http.StatusOK {
		t.Fatalf("the merger's conflict return = %d %s, want 200", status, body)
	}
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the conflict return to be recorded on the issue", func() bool {
		type thread struct {
			Message struct{ Body string } `json:"message"`
		}
		var messages []thread
		r.person(http.MethodGet, "/api/v1/issues/"+r.key+"/messages", nil, http.StatusOK, &messages)
		return slices.ContainsFunc(messages, func(t thread) bool { return strings.Contains(t.Message.Body, reason) })
	})
	mergeNotices := func() []listenerPublish {
		topic := notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))
		return slices.DeleteFunc(r.notices.acceptedOn(topic), func(notice listenerPublish) bool {
			return notice.Message != noticeSummary("merge-returned", r.key)
		})
	}
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the owner to receive the conflict notice", func() bool {
		return slices.ContainsFunc(mergeNotices(), func(notice listenerPublish) bool {
			_, why := decodeNotice(t, notice.Payload)
			return strings.Contains(why, reason) && strings.Contains(why, r.pullRequest())
		})
	})
	merger.endTurn()

	resolved := r.resolveExistingPullConflict()
	fields, err := json.Marshal(map[string]string{
		"action": "synchronize", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(r.number),
		"before": r.head, "head_sha": resolved, "base_ref": "main", "head_ref": importedBranch, "head_repo": liveRepo,
		"sender": "bot", "updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.waitProcessed(r.publish(fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), r.number), "github", "bot-resolved-conflict", string(fields)))
	r.passExistingPullCheck(resolved, 2)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the same merger to hear that checks passed at the resolved head", func() bool {
		return slices.ContainsFunc(r.notices.acceptedOn(notify.RoleTopicPrefix+string(merger.token)), func(notice listenerPublish) bool {
			return strings.Contains(notice.Payload, resolved) && strings.Contains(notice.Payload, "unit")
		})
	})
	merger.ownTurn()
	r.reportExistingPullMerge(merger, resolved)
	r.mergeOf(step)
	r.assertExistingPullMerge(task, r.number, resolved)
	if got := r.attestationsOf(task); len(got) != 0 {
		t.Errorf("acceptance:owner recorded attestations %v, want none", got)
	}
	r.waitStepsOf(r.key, "the one acceptance, retro and merge", func(read stepRecordsRead) error {
		var kinds []string
		for _, row := range read.records() {
			if row.Task != task || !pullRecordNames(row, r.number) || row.EndedAt == nil {
				return fmt.Errorf("unexpected step record %+v for %s", row, r.pullRequest())
			}
			if row.Kind == "step" && (row.Step != 1 || row.Role != "acceptance" || row.Attempt != 1) {
				return fmt.Errorf("only acceptance:owner was planned: unexpected step record %+v", row)
			}
			kinds = append(kinds, row.Kind)
		}
		slices.Sort(kinds)
		if !slices.Equal(kinds, []string{"merge", "retro", "step"}) {
			return fmt.Errorf("record kinds = %v, want one merge, retro and acceptance", kinds)
		}
		return nil
	})
	if notices := mergeNotices(); len(notices) != 1 {
		t.Errorf("the owner received %d conflict notices, want one", len(notices))
	}
	if got := r.fileAt("main", "x.txt"); got != "main and dependency update\n" {
		t.Errorf("main's x.txt = %q, want the bot's resolution", got)
	}
	r.head = resolved
	r.nothingWritten()
	t.Logf("GitHub refused %s at %s for a conflict; the owner was notified before the bot pushed %s; the same merger merged that head",
		r.pullRequest(), request["head"], resolved)
}

func TestExistingPullRequestConflictWakesItsNamedReviewer(t *testing.T) {
	t.Parallel()
	const task, reason = "t", "Merge conflict in x.txt: main and the dependency update change its only line."
	r := newExistingPullRig(t, config.Project{}, true, map[string]string{"x.txt": "dependency update\n"})
	r.registerExistingPullPlan(existingPullTask(task, r.pullRequest(), "reviewer:dependency acceptance:owner", ""))
	r.openGate(phase.Reviewing)

	reviewer, review := r.nextStep("review of " + task)
	if review.task != task || review.phase != string(phase.Reviewing) || reviewer.role != claim.RoleReviewer {
		t.Fatalf("got task %q in %s on %s (%s), want the reviewer of %s", review.task, review.phase, reviewer.token, reviewer.role, task)
	}
	// The first keyed reviewer can hold the same token as an unkeyed reviewer.
	var key, activeClaim string
	if err := r.st.Pool().QueryRow(t.Context(), `select p.agent_key, s.claim from plan_steps p
		join step_starts s on s.issue = p.issue and s.generation = p.generation and s.task = p.task and s.place = p.position
		where p.issue = $1 and p.generation = (select generation from issues where key = $1)
			and p.task = $2 and p.position = 1 and p.role = 'reviewer' and s.kind = 'step' and s.run = $3`,
		r.key, task, string(record.RunOpen)).Scan(&key, &activeClaim); err != nil {
		t.Fatalf("read the active reviewer step of %s: %v", task, err)
	}
	if key != "dependency" || activeClaim != string(reviewer.token) {
		t.Fatalf("the active reviewer of %s has key %q and claim %s, want key dependency and claim %s", task, key, activeClaim, reviewer.token)
	}
	r.notices.holds(string(reviewer.token), reviewer.session)
	r.review(reviewer, review)
	r.signOff(r.key)
	retro, step := r.stepWhere("retro of "+task, func(s taskStep) bool {
		return s.task == task && s.phase == string(phase.Retro)
	})
	r.retroOf(retro, step)
	merger, step := r.nextStep("merge of " + task)
	if step.task != task || step.phase != string(phase.Merging) {
		t.Fatalf("got task %q in %s, want %s in merging", step.task, step.phase, task)
	}

	main := r.repo.Commit(t, "main", map[string]string{"x.txt": "main changes the line\n"}, "Change the same line on main")
	r.reportExistingPullMerge(merger, r.head)
	r.hub(task, http.MethodPost, "/repos/"+liveRepo+"/merges",
		map[string]string{"base": "main", "head": r.head}, http.StatusConflict, nil)
	status, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward",
		api.PhaseBackwardRequest{GrantID: merger.grant(), To: phase.Implementing, Reason: reason}, false)
	if status != http.StatusOK {
		t.Fatalf("the merger's conflict return = %d %s, want 200", status, body)
	}

	topic := notify.RoleTopicPrefix + string(reviewer.token)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, fmt.Sprintf(
		"%s to wake on %s with %q", reviewer.token, r.pullRequest(), reason), func() bool {
		return slices.ContainsFunc(r.notices.acceptedOn(topic), func(notice listenerPublish) bool {
			return strings.Contains(notice.Message, r.pullRequest()) && strings.Contains(notice.Message, reason)
		})
	})
	if tasks := r.d.state().Issues[r.key].Tasks; len(tasks) != 1 || tasks[0].ID != task || tasks[0].Phase != string(phase.Merging) {
		t.Errorf("tasks after the conflict return = %+v, want only %s in merging", tasks, task)
	}
	if got := r.repo.Head(t, "main"); got != main {
		t.Errorf("main after the conflict return = %s, want %s", got, main)
	}
	r.nothingWritten()
	r.noImplementer()
}

func (r *importedRig) passExistingPullCheck(head string, run int64) {
	r.t.Helper()
	r.githubMu.Lock()
	r.mergeChecks[head] = true
	r.githubMu.Unlock()
	settlement := fmt.Sprintf("checks-%d-%d", r.number, run)
	none := map[string]any{"count": 0, "checks": []string{}}
	data, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": liveRepo, "number": r.number, "sha": head,
		"check_runs": []map[string]any{{"name": "unit", "id": run}},
		"generation": 0, "snapshot": settlement, "settled_at": time.Now().UnixMilli(),
		"failed": none, "cancelled": none, "statuses": []any{},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.waitProcessed(r.publish(fmt.Sprintf("%s.pr.%d.checks", r.githubSubjectPrefix(), r.number), "github", settlement, string(data)))
}

func (r *importedRig) reportExistingPullMerge(merger *stepClaimant, head string) {
	r.t.Helper()
	if status, body := r.complete(merger, api.HandoffCompleteRequest{Summary: "Merge " + r.pullRequest(), Commit: head}); status != http.StatusOK {
		r.t.Fatalf("the merger's handoff of %s at %s = %d %s, want 200", r.pullRequest(), head, status, body)
	}
}

func (r *importedRig) resolveExistingPullConflict() string {
	r.t.Helper()
	dir := r.t.TempDir()
	r.git.Run(dir, "git", "clone", "--quiet", "--branch", importedBranch, r.repo.Dir(), ".")
	r.git.Run(dir, "git", "config", "user.name", "Dependency bot")
	r.git.Run(dir, "git", "config", "user.email", "bot@example.invalid")
	if out, err := r.git.Try(dir, "git", "merge", "--no-commit", "origin/main"); err == nil || !strings.Contains(out, "CONFLICT") {
		r.t.Fatalf("the bot's merge of main = %q (%v), want a conflict", out, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x.txt"), []byte("main and dependency update\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.git.Run(dir, "git", "add", "x.txt")
	r.git.Run(dir, "git", "commit", "-m", "Resolve main's conflict")
	r.git.Run(dir, "git", "push", "origin", "HEAD:refs/heads/"+importedBranch)
	return r.repo.Head(r.t, importedBranch)
}

func TestRefusalExistingPullRequestRevision(t *testing.T) {
	t.Parallel()
	r := newImportedRig(t, config.Project{})
	const holder, other = "holder", "replacement"
	artifact := r.registerExistingPullPlan(existingPullTask(holder, r.pullRequest(), "reviewer", ""))
	before := r.selectedPullTasks(1)
	want := []string{holder + "=" + r.pullRequest()}
	if !slices.Equal(before, want) {
		t.Fatalf("selected pull request tasks before revision = %v, want %v", before, want)
	}
	starts := r.stepStarts()
	launches, _ := r.podLaunches()

	var revised struct {
		Artifact struct{ ID string }
		Version  struct{ Number int }
	}
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts", map[string]string{
		"name": "plan.md", "content": existingPullTask(other, r.pullRequest(), "reviewer", ""),
	}, http.StatusCreated, &revised)
	if revised.Artifact.ID != artifact || revised.Version.Number != 2 {
		t.Fatalf("Dispatch saved revision as %+v, want version 2 of the selected plan document %s", revised, artifact)
	}
	status, body := r.registerPlan(artifact, 2)
	var refused api.PlanRefusal
	if status != http.StatusConflict || json.Unmarshal([]byte(body), &refused) != nil || refused.Code != "PLAN_REFUSED" ||
		!slices.ContainsFunc(refused.Reasons, func(reason api.PlanReason) bool {
			return reason.Task == other && strings.Contains(reason.Reason, r.pullRequest()) && strings.Contains(reason.Reason, holder)
		}) {
		t.Errorf("revision that gives %s to %s = %d %s, want refusal naming the pull request and its holder %s", r.pullRequest(), other, status, body, holder)
	}
	if after := r.selectedPullTasks(1); !slices.Equal(after, before) {
		t.Errorf("selected plan or binding changed after refused revision: before %v, after %v", before, after)
	}
	if after := r.stepStarts(); !slices.Equal(after, starts) {
		t.Errorf("refused revision changed step starts from %v to %v", starts, after)
	}
	if after, _ := r.podLaunches(); len(after) != len(launches) {
		t.Errorf("refused revision changed launches from %d to %d", len(launches), len(after))
	}
}

func TestRegisterPlanTakesTwoDistinctExistingPullRequests(t *testing.T) {
	t.Parallel()
	r := newImportedRig(t, config.Project{})
	number, _ := r.openExistingPull("bot", "deps/y", map[string]string{"other.txt": "Another dependency update\n"})
	second := fmt.Sprintf("%s#%d", liveRepo, number)
	needsFirst := fmt.Sprintf(" needs=%q", "dispatch://"+r.key+"/artifact/plan-md#b-first")
	r.registerExistingPullPlan(existingPullTask("first", r.pullRequest(), "reviewer", "") +
		existingPullTask("second", second, "reviewer", needsFirst))
	if got, want := r.selectedPullTasks(1), []string{"first=" + r.pullRequest(), "second=" + second}; !slices.Equal(got, want) {
		t.Fatalf("registration stored pull request assignments %v, want %v", got, want)
	}
}

func TestRegisterPlanAddsAnUnboundPullRequestToAMixedPlan(t *testing.T) {
	t.Parallel()
	r := newImportedRig(t, config.Project{})
	need := func(task string) string {
		return "dispatch://" + r.key + "/artifact/plan-md#b-" + task
	}
	build := func(after string) string {
		return fmt.Sprintf(":::plan_task{#build needs=%q steps=\"implementer reviewer\"}\nBuild the change.\n:::\n\n", need(after))
	}
	holder := existingPullTask("holder", r.pullRequest(), "reviewer", "")
	artifact := r.registerExistingPullPlan(holder + build("holder"))
	r.openGate(phase.Reviewing)
	r.nextExistingPullReview("holder", importedBranch, r.pullRequest(), r.head)

	number, _ := r.openExistingPull("bot", "deps/y", map[string]string{"other.txt": "Another dependency update\n"})
	added := fmt.Sprintf("%s#%d", liveRepo, number)
	var revised struct {
		Artifact struct{ ID string }
		Version  struct{ Number int }
	}
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts", map[string]string{
		"name":    "plan.md",
		"content": holder + existingPullTask("adopt", added, "reviewer", fmt.Sprintf(" needs=%q", need("holder"))) + build("adopt"),
	}, http.StatusCreated, &revised)
	if revised.Artifact.ID != artifact || revised.Version.Number != 2 {
		t.Fatalf("Dispatch saved revision as %+v, want version 2 of %s", revised, artifact)
	}
	if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
		t.Fatalf("registration with an unbound pull request = %d %s, want 200", status, body)
	}
	if got, want := r.selectedPullTasks(2), []string{"adopt=" + added, "build=#0", "holder=" + r.pullRequest()}; !slices.Equal(got, want) {
		t.Fatalf("revised plan stored pull request assignments %v, want %v", got, want)
	}
}

func TestRegisterPlanNamesThePullRequestHolderOnAnotherIssue(t *testing.T) {
	t.Parallel()
	for _, same := range []bool{true, false} {
		name := "different_pull_request"
		if same {
			name = "same_pull_request"
		}
		t.Run(name, func(t *testing.T) {
			proof := newLiveProofOn(t, workflowNATS(t))
			r := &importedRig{tasksRig: newTasksPodRig(t, &proof, false)}
			dispatch := startScratchDispatchOn(t, scratchDispatchOptions{env: []string{"DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_CREATE_STAGED=1"}})
			r.ownerStepsRig = seededOwnerStepsRig(t, proof, dispatch, 2, config.Project{}, nil)
			r.number, _ = r.openExistingPull("bot", importedBranch, map[string]string{"deps.txt": "Dependency update\n"})
			r.boot()
			r.registerArchitects()
			pull := r.pullRequest()
			holder := r.key + "/holder"
			wantFirst := []string{"holder=" + pull}
			r.registerExistingPullPlan(existingPullTask("holder", pull, "reviewer", ""))
			if got := r.selectedPullTasks(1); !slices.Equal(got, wantFirst) {
				t.Fatalf("first issue's selected tasks = %v, want %v", got, wantFirst)
			}
			if !same {
				number, _ := r.openExistingPull("bot", "deps/y", map[string]string{"other.txt": "Another dependency update\n"})
				pull = fmt.Sprintf("%s#%d", liveRepo, number)
			}
			r.on(r.issues[1].key)
			artifact := r.document("plan.md", existingPullTask("incoming", pull, "reviewer", ""))
			status, body := r.registerPlan(artifact, 1)
			if same {
				var refusal api.PlanRefusal
				if status != http.StatusConflict || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Code != "PLAN_REFUSED" ||
					!slices.ContainsFunc(refusal.Reasons, func(reason api.PlanReason) bool {
						return reason.Task == "incoming" && strings.Contains(reason.Reason, pull) && strings.Contains(reason.Reason, holder)
					}) {
					t.Errorf("second issue's registration = %d %s, want PLAN_REFUSED naming %s and %s", status, body, pull, holder)
				}
				if got := r.selectedPullTasks(1); len(got) != 0 {
					t.Errorf("refused registration stored bindings %v, want none", got)
				}
			} else if got, want := r.selectedPullTasks(1), []string{"incoming=" + pull}; status != http.StatusOK || !slices.Equal(got, want) {
				t.Errorf("different pull request registration = %d %s with bindings %v, want 200 and %v", status, body, got, want)
			}
			r.on(r.issues[0].key)
			if got := r.selectedPullTasks(1); !slices.Equal(got, wantFirst) {
				t.Errorf("first issue's selected tasks after registration = %v, want %v", got, wantFirst)
			}
		})
	}
}

func TestRefusalExistingPullRequestReview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		author    string
		openedFor bool
	}{
		{name: "16_persons_pull_request", author: stepRecordsPerson, openedFor: true},
		{name: "a_ordinary_issue", author: "bot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newExistingPullRig(t, config.Project{}, tc.openedFor, nil)
			const task, branch = "read", "updates/other"
			number, head := r.openExistingPull(tc.author, branch, map[string]string{"update.txt": "Other work\n"})
			pull := fmt.Sprintf("%s#%d", liveRepo, number)
			r.registerExistingPullPlan(existingPullTask(task, pull, "reviewer", ""))
			if got := r.selectedPullTasks(1); !slices.Equal(got, []string{task + "=" + pull}) {
				t.Fatalf("selected pull request tasks = %v, want %s=%s", got, task, pull)
			}
			r.openGate(phase.Reviewing)
			reviewer, step := r.nextExistingPullReview(task, branch, pull, head)
			r.review(reviewer, step)
			r.finishExistingPullMerge(task)
			r.assertExistingPullReviewRecord(task, number, head)
			r.assertExistingPullMerge(task, number, head)
			r.noImplementer()
			if got := r.openPullOf(importedBranch); got != r.number {
				t.Errorf("unselected pull request #%d is no longer open", r.number)
			}
		})
	}
}

func TestRefusalExistingPullRequestWaitsForNeed(t *testing.T) {
	t.Parallel()
	r, head, number := newDependentPullRig(t)
	r.openGate(phase.Reviewing)
	reviewer, prep := r.nextExistingPullReview("prep", importedBranch, r.pullRequest(), r.head)
	if testwait.Holds(liveSettle, 25*time.Millisecond, func() bool {
		for _, start := range r.stepStarts() {
			if strings.HasPrefix(start, "read ") {
				return true
			}
		}
		return false
	}) {
		t.Fatalf("the first step of read started before its prerequisite prep finished: %v", r.stepStarts())
	}
	r.review(reviewer, prep)
	reviewer, read := r.nextExistingPullReview("read", "updates/other", fmt.Sprintf("%s#%d", liveRepo, number), head)
	if before := r.walked[len(r.walked)-1].tasks["prep"].state; before != record.TaskDone {
		t.Fatalf("when read's first step started, prerequisite prep was %s, want done", before)
	}
	r.review(reviewer, read)
	r.finishExistingPullMerge("read")
	r.assertExistingPullReviewRecord("prep", r.number, r.head)
	r.assertExistingPullReviewRecord("read", number, head)
	r.assertExistingPullMerge("read", number, head)
}

func TestRefusalExistingPullRequestDoesNotMergeItsInput(t *testing.T) {
	t.Parallel()
	r, head, number := newDependentPullRig(t)
	r.openGate(phase.Reviewing)
	reviewer, prep := r.nextExistingPullReview("prep", importedBranch, r.pullRequest(), r.head)
	r.review(reviewer, prep)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "prep to finish without a merger", func() bool {
		if got := r.taskStates()["prep"]; got == record.TaskDone {
			return true
		}
		if len(r.launchesOfRole(claim.RoleMerger)) > 0 {
			t.Fatalf("a merger started for non-merging pull request task prep (%s) before read's review", r.pullRequest())
		}
		return false
	})
	reviewer, read := r.nextExistingPullReview("read", "updates/other", fmt.Sprintf("%s#%d", liveRepo, number), head)
	r.review(reviewer, read)
	r.finishExistingPullMerge("read")
	r.assertExistingPullReviewRecord("prep", r.number, r.head)
	r.assertExistingPullMerge("read", number, head)
	if launches := r.launchesOfRole(claim.RoleMerger); len(launches) != 1 {
		t.Errorf("merger launches = %v, want the merger of read alone and none for prep", launches)
	}
	if got := r.openPullOf(importedBranch); got != r.number || r.ancestor(r.head, "main") {
		t.Errorf("prep's pull request %s did not stay open and off main", r.pullRequest())
	}
}

func newDependentPullRig(t *testing.T) (*importedRig, string, int) {
	t.Helper()
	r := newImportedRig(t, config.Project{})
	number, head := r.openExistingPull("bot", "updates/other", map[string]string{"update.txt": "Other work\n"})
	pull := fmt.Sprintf("%s#%d", liveRepo, number)
	r.registerExistingPullPlan(existingPullTask("prep", r.pullRequest(), "reviewer", "") +
		existingPullTask("read", pull, "reviewer", fmt.Sprintf(" needs=%q", "dispatch://"+r.key+"/artifact/plan-md#b-prep")))
	if got := r.selectedPullTasks(1); !slices.Equal(got, []string{"prep=" + r.pullRequest(), "read=" + pull}) {
		t.Fatalf("selected pull request tasks = %v, want prep=%s and read=%s", got, r.pullRequest(), pull)
	}
	return r, head, number
}

func (r *importedRig) nextExistingPullReview(task, branch, pull, head string) (*stepClaimant, taskStep) {
	r.t.Helper()
	c, step := r.stepWhere("review of "+task, func(s taskStep) bool { return s.task == task })
	if step.phase != string(phase.Reviewing) || step.branch != branch || !strings.Contains(step.text, pull) {
		r.t.Fatalf("review of %s at %s was not given to its reviewer: %q", task, pull, step.text)
	}
	r.assertImportedCopyOffer(step, branch)
	if got := r.inPod(step.dir, "rev-parse", "HEAD"); got != head {
		r.t.Fatalf("reviewer of %s reads %s, want %s at %s", task, got, pull, head)
	}
	return c, step
}

func (r *importedRig) assertImportedCopyOffer(step taskStep, headBranch string) {
	r.t.Helper()
	branch, ref, offered := workingCopyBranch(step.text)
	if want := claim.TaskBranch(r.key, step.task); !offered || branch != want || ref != headBranch {
		r.t.Fatalf("working-copy offer of %s = %q at %q (offered: %t), want task branch %q and pull request head %q",
			step.task, branch, ref, offered, want, headBranch)
	}
}

func (r *importedRig) finishExistingPullMerge(task string) {
	r.t.Helper()
	// Finishing the retro before the merge keeps both attempts available to the record reader.
	retro, step := r.stepWhere("retro of "+task, func(s taskStep) bool {
		return s.task == task && s.phase == string(phase.Retro)
	})
	r.retroOf(retro, step)
	_, step = r.nextStep("merge of " + task)
	if step.task != task || step.phase != string(phase.Merging) {
		r.t.Fatalf("expected the merge of %s, got %q", task, step.text)
	}
	r.mergeOf(step)
}

func (r *importedRig) assertExistingPullReviewRecord(task string, number int, head string) {
	r.t.Helper()
	r.waitStepsOf(r.key, "review of "+task+" recorded at its pull request head", func(read stepRecordsRead) error {
		for _, row := range read.records() {
			if row.Task == task && row.Kind == "step" && row.Role == "reviewer" && row.EndedAt != nil && row.Result == "passed" &&
				row.EndCommit != nil && *row.EndCommit == head && pullRecordNames(row, number) {
				return nil
			}
		}
		return fmt.Errorf("no finished review of %s names %s#%d at %s", task, liveRepo, number, head)
	})
}

func (r *importedRig) assertExistingPullMerge(task string, number int, head string) {
	r.t.Helper()
	if merged := r.merged[number]; merged == "" || !r.ancestor(head, "main") {
		r.t.Fatalf("%s#%d at %s did not merge on main: merge %q", liveRepo, number, head, merged)
	}
	r.waitStepsOf(r.key, "the recorded merge of "+task, func(read stepRecordsRead) error {
		var merges []stepRecordRead
		for _, row := range read.records() {
			if row.Kind == "merge" {
				merges = append(merges, row)
			}
		}
		if len(merges) != 1 || merges[0].Task != task || merges[0].EndedAt == nil || merges[0].Result != "passed" ||
			!pullRecordNames(merges[0], number) {
			return fmt.Errorf("merge records = %+v, want only the passed merge of %s on %s#%d", merges, task, liveRepo, number)
		}
		return nil
	})
}

func pullRecordNames(row stepRecordRead, number int) bool {
	return row.Repo != nil && strings.EqualFold(*row.Repo, liveRepo) && row.PullRequest != nil && *row.PullRequest == number
}

func existingPullTask(task, pull, steps, extra string) string {
	return fmt.Sprintf(":::plan_task{#%s pull_request=%q steps=%q%s}\nRead the existing pull request for %s.\n:::\n\n", task, pull, steps, extra, task)
}

func (r *importedRig) registerExistingPullPlan(text string) string {
	r.t.Helper()
	artifact := r.document("plan.md", text)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register_plan version 1 = %d %s, want 200", status, body)
	}
	return artifact
}

func (r *importedRig) selectedPullTasks(version int) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), `select p.version, t.task || '=' || t.work_repo || '#' || t.work_number::text
		from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
		join lateral (select version from issue_plans where issue = i.key and generation = i.generation order by version desc limit 1) p on true
		where i.key = $1 order by t.task`, r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var bindings []string
	for rows.Next() {
		var selected int
		var binding string
		if err := rows.Scan(&selected, &binding); err != nil {
			r.t.Fatal(err)
		}
		if selected != version {
			r.t.Errorf("selected plan version = %d, want %d", selected, version)
		}
		bindings = append(bindings, binding)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return bindings
}
