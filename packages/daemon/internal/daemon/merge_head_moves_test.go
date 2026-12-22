package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A gate that carries every push misses new work. A gate that requires the old
// branch head in a rewrite refuses a valid rerun. A forward merge keeps every
// pass even when its tree includes a conflict resolution.
func TestRealGitHeadMovesAtAnOpenMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		newWork      bool
		incoming     string
		conflict     bool
		rewrite      bool
		withoutOwner bool
	}{
		{name: "single_parent", newWork: true},
		{name: "single_parent_without_owner_acceptance", newWork: true, withoutOwner: true},
		{name: "needed_task_merge", newWork: true, incoming: "a"},
		{name: "force_push_same_tree", newWork: true, rewrite: true},
		{name: "rebase_on_main", newWork: true, incoming: "main", rewrite: true},
		{name: "clean_main_merge", incoming: "main"},
		{name: "conflict_resolving_main_merge", incoming: "main", conflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proof := newLiveProofOn(t, workflowNATS(t))
			r := newTasksPodRig(t, &proof, false)
			var compared sync.Map
			r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				serveMergeHeadComparison(t, r, &compared, w, req)
			}})
			r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, nil)
			r.boot()
			r.registerArchitects()
			owner := r.worker(claim.RoleArchitect)
			ownerSession := owner.session
			r.keepSessionFile(r.key, ownerSession)

			bSteps := "implementer tester reviewer"
			if !tc.withoutOwner {
				bSteps += " acceptance:owner"
			}
			r.giveTasksPlan(tasksPlan{order: []string{"a", "b"}, needs: map[string][]string{"b": {"a"}},
				steps: map[string]string{"a": "implementer reviewer", "b": bSteps}})
			r.openGate(phase.Implementing)
			stepAt := func(task string, at phase.Phase) (*stepClaimant, taskStep) {
				t.Helper()
				return r.stepWhere(task+" in "+string(at), func(s taskStep) bool { return s.task == task && s.phase == string(at) })
			}
			a, input := stepAt("a", phase.Implementing)
			r.implement(a, input)
			inputReviewer, inputReview := stepAt("a", phase.Reviewing)
			r.review(inputReviewer, inputReview)
			b, implementation := stepAt("b", phase.Implementing)
			r.implement(b, implementation)
			tester, tests := stepAt("b", phase.Testing)
			testerSession := tester.session
			r.test(tester, tests)
			reviewer, review := stepAt("b", phase.Reviewing)
			reviewerSession := reviewer.session
			r.review(reviewer, review)
			signOff := func(want int, readHead string) {
				t.Helper()
				status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{
					GrantID: owner.grant(), Issue: r.key, Task: "b", Head: readHead,
				}, false)
				if status != want {
					t.Fatalf("owner sign-off = %d %s, want %d", status, body, want)
				}
			}
			if !tc.withoutOwner {
				r.waitPhase(phase.Accepting)
				signOff(http.StatusOK, "")
			}
			retro, retrospective := stepAt("b", phase.Retro)
			r.retroOf(retro, retrospective)
			merger, merge := stepAt("b", phase.Merging)
			mergerSession := merger.session
			const (
				implement = 1
				test      = 2
				reviewAt  = 3
				accept    = 4
			)
			number := r.openPullOf(merge.branch)
			if number == 0 {
				t.Fatal("the merger has no open pull request")
			}
			old := r.repo.Head(t, merge.branch)
			source := r.lasts["a"]
			if !r.ancestor(source, old) {
				t.Fatalf("the originally accepted head %s does not contain the needed task at %s", old, source)
			}
			base := r.repo.Head(t, "main")
			inputReviewPlace := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}
			testPlace := record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: test}
			reviewPlace := record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: reviewAt}
			checkEvidence := func(wantHead string, runs map[record.StepPlace]record.Run) {
				t.Helper()
				mergeHeadEvidence(t, r, source, wantHead, map[record.StepPlace]int64{
					inputReviewPlace: runs[inputReviewPlace].Entry.Entry,
					testPlace:        runs[testPlace].Entry.Entry,
					reviewPlace:      runs[reviewPlace].Entry.Entry,
				})
			}
			acceptance := record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: accept}
			mergePlace := record.StepPlace{Task: "b", Kind: record.PlaceMerge}
			prior := map[record.StepPlace]record.Run{}
			for _, at := range []record.StepPlace{
				{Task: "a", Kind: record.PlaceStep, Place: implement}, {Task: "b", Kind: record.PlaceStep, Place: implement},
				inputReviewPlace, testPlace, reviewPlace,
				{Task: "b", Kind: record.PlaceRetro}, mergePlace,
			} {
				prior[at] = mergeHeadRun(t, r, at)
			}
			for _, place := range []int{test, reviewAt} {
				run := prior[record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: place}]
				if run.Mark != record.RunEnded || run.EndCommit != old {
					t.Fatalf("original step %d did not pass head %s: %+v", place, old, run)
				}
			}
			if !tc.withoutOwner {
				run := mergeHeadRun(t, r, acceptance)
				prior[acceptance] = run
				if run.Claim != owner.token || run.Mark != record.RunEnded {
					t.Fatalf("the original owner's acceptance did not finish: %+v", run)
				}
			}
			if run := prior[mergePlace]; run.Claim != merger.token || run.Mark != record.RunOpen {
				t.Fatalf("the original merge is not open under its merger: %+v", run)
			}
			mergeHeadStanding(t, r, number, old, old, old, nil, "")
			checkEvidence(old, prior)

			var head string
			parents := []string{old}
			switch tc.incoming {
			case "":
				if tc.rewrite {
					parents = []string{source}
					r.inPod(merge.dir, "commit", "--amend", "-m", "Rewrite the same work")
					head = r.inPod(merge.dir, "rev-parse", "HEAD")
					pushReplacement(r, merge, old, head)
					break
				}
				head = r.repo.Commit(t, merge.branch, map[string]string{"ordinary.txt": "new work\n"}, "New work after acceptance")
			case "a":
				incoming := r.repo.Commit(t, input.branch, map[string]string{"a.txt": "new needed work\n"}, "New work on the needed task")
				parents = append(parents, incoming)
				head = mergeHeadInWorkingCopy(t, r, merge, input.branch, false)
			case "main":
				files := map[string]string{"unrelated.txt": "main moved\n"}
				if tc.conflict {
					files["b.txt"] = "main independently added b.txt\n"
				}
				mainBefore := base
				parents = append(parents, r.repo.Commit(t, "main", files, "Advance main"))
				base = parents[1]
				if tc.rewrite {
					if r.ancestor(source, base) || r.ancestor(old, base) {
						t.Fatalf("independent main %s already contains the needed task %s or the tested head %s", base, source, old)
					}
					assertMergeHeadParents(t, r, base, []string{mainBefore})
					r.inPod(merge.dir, "fetch", "--quiet", "origin")
					// Carry the original input on the branch, not on main, so the
					// daemon can still prove ancestry of the recorded source SHA.
					r.inPod(merge.dir, "checkout", "--quiet", "--detach", base)
					r.inPod(merge.dir, "merge", "--no-ff", "--no-edit", source)
					replayBase := r.inPod(merge.dir, "rev-parse", "HEAD")
					parents = []string{replayBase}
					r.inPod(merge.dir, "rebase", "--onto", replayBase, source, merge.branch)
					head = r.inPod(merge.dir, "rev-parse", "HEAD")
					pushReplacement(r, merge, old, head)
					assertMergeHeadParents(t, r, replayBase, []string{base, source})
					before := r.git.Run(r.repo.Dir(), "git", "diff", source, old)
					if after := r.git.Run(r.repo.Dir(), "git", "diff", replayBase, head); before == "" || after != before {
						t.Fatalf("rebase did not replay the tested branch patch: got %q, want nonempty %q", after, before)
					}
					break
				}
				head = mergeHeadInWorkingCopy(t, r, merge, "main", tc.conflict)
			}
			assertMergeHeadParents(t, r, head, parents)
			if tc.rewrite && (r.ancestor(old, head) || !r.ancestor(source, head)) {
				t.Fatalf("rewrite must discard %s but keep prerequisite %s: got %s", old, source, head)
			}
			if tc.rewrite && tc.incoming == "" {
				before := r.git.Run(r.repo.Dir(), "git", "rev-parse", old+"^{tree}")
				after := r.git.Run(r.repo.Dir(), "git", "rev-parse", head+"^{tree}")
				if before != after {
					t.Fatalf("force-push changed the tree: %s to %s", before, after)
				}
			}
			payload, err := json.Marshal(map[string]string{
				"kind": "pr", "action": "synchronize", "repo": liveRepo, "number": strconv.Itoa(number),
				"head_ref": merge.branch, "head_repo": liveRepo, "head_sha": head, "base_ref": "main", "before": old,
				"sender": stepRecordsPerson, "updated_at": time.Now().UTC().Format(time.RFC3339Nano),
			})
			if err != nil {
				t.Fatal(err)
			}
			r.waitProcessed(r.publish(fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), number), "github", "sync-"+head, string(payload)))
			if _, ok := compared.Load(old + "..." + head); !ok {
				t.Fatalf("daemon did not read the Git commit list for %s...%s", old, head)
			}
			if len(parents) == 2 {
				if _, ok := compared.Load("main..." + head); !ok {
					t.Fatalf("daemon did not compare %s with main", head)
				}
			}

			approvalHead := old
			mergeReport := api.HandoffCompleteRequest{Summary: "merged the task's pull request", Commit: head}
			refuseMerge := func(owed phase.Phase) {
				t.Helper()
				status, body := r.complete(merger, mergeReport)
				var failure api.Failure
				if err := json.Unmarshal([]byte(body), &failure); err != nil || status != http.StatusConflict || failure.Code != "STALE_STEPS_PENDING" {
					t.Fatalf("merge completion while %s is owed = %d %s, want 409 STALE_STEPS_PENDING", owed, status, body)
				}
				if row := mergeHeadHandoff(t, r); row.Completed() || !row.CompletedAt.IsZero() {
					t.Fatalf("refused merge completion while %s is owed recorded a handoff: %+v", owed, row)
				}
				if run := mergeHeadRun(t, r, mergePlace); run.Ref != prior[mergePlace].Ref || run.Mark != record.RunOpen {
					t.Fatalf("refused merge completion while %s is owed changed the merge run: %+v", owed, run)
				}
			}
			if tc.newWork {
				reruns := []int64{test, reviewAt}
				if !tc.withoutOwner {
					reruns = append(reruns, accept)
				}
				mergeHeadStanding(t, r, number, head, head, "", reruns, "hold")
				if !tc.withoutOwner {
					signOff(http.StatusConflict, head)
				}
				r.waitProcessed(r.personReviews(number, "approved", head))
				mergeHeadStanding(t, r, number, head, head, "", reruns, "hold")
				// The merger yields its turn while waiting for the stale steps.
				merger.endTurn()
				for _, stale := range []struct {
					phase   phase.Phase
					session string
					place   int
				}{{phase.Testing, testerSession, test}, {phase.Reviewing, reviewerSession, reviewAt}} {
					actor, step := stepAt("b", stale.phase)
					at := record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: stale.place}
					if actor.token != prior[at].Claim || actor.session != stale.session {
						t.Fatalf("%s rerun went to %s/%s, want the prior %s/%s", stale.phase, actor.token, actor.session, prior[at].Claim, stale.session)
					}
					if run := mergeHeadRun(t, r, at); run.Ref.Starts() != prior[at].Ref.Starts()+1 || run.Mark != record.RunOpen || run.StartCommit != head {
						t.Fatalf("%s rerun did not start exactly once at %s: %+v", stale.phase, head, run)
					}
					refuseMerge(stale.phase)
					r.workStep(actor, step)
					if run := mergeHeadRun(t, r, at); run.Mark != record.RunEnded || run.EndCommit != head {
						t.Fatalf("%s rerun did not pass %s: %+v", stale.phase, head, run)
					}
					if stale.place == test {
						mergeHeadStanding(t, r, number, head, head, "", reruns[1:], "hold")
					}
				}
				if !tc.withoutOwner {
					mergeHeadStanding(t, r, number, head, head, head, []int64{accept}, "hold")
					refuseMerge(phase.Accepting)
					if got := r.d.claim(owner.token).Session; got != ownerSession {
						t.Fatalf("renewed acceptance is on session %q, want original owner %s", got, ownerSession)
					}
					signOff(http.StatusOK, head)
				}
				approvalHead = head
			}
			mergeHeadStanding(t, r, number, head, approvalHead, approvalHead, nil, "merge")
			afterRuns := make(map[record.StepPlace]record.Run, len(prior))
			for at, before := range prior {
				want := before.Ref.Starts()
				if tc.newWork && at.Task == "b" && at.Kind == record.PlaceStep && at.Place >= test {
					want++
				}
				after := mergeHeadRun(t, r, at)
				afterRuns[at] = after
				if after.Ref.Starts() != want || after.Claim != before.Claim || after.Mark != before.Mark {
					t.Fatalf("run at %+v = %d/%s/%s, want %d/%s/%s", at, after.Ref.Starts(), after.Claim, after.Mark, want, before.Claim, before.Mark)
				}
				if want == before.Ref.Starts() && after.EndCommit != before.EndCommit {
					t.Fatalf("unchanged run at %+v lost its completed head: got %q, want %q", at, after.EndCommit, before.EndCommit)
				}
			}
			checkEvidence(approvalHead, afterRuns)
			if got := r.d.claim(merger.token).Session; got != mergerSession {
				t.Fatalf("merge was released to session %q, want original merger %s", got, mergerSession)
			}
			if got := r.repo.Head(t, "main"); got != base {
				t.Fatalf("main moved before the scripted merger acted: %s, want %s", got, base)
			}
			takeMergeHead(t, r, merger, merge, number, base, mergeReport, prior[mergePlace])
			if pr := mergeHeadPull(t, r, number); pr.State != record.PullRequestMerged || pr.HeadSHA != head || pr.MergeSHA != r.repo.Head(t, "main") {
				t.Fatalf("final pull request = %+v, want #%d merged at head %s", pr, number, head)
			}
			retroPlace := record.StepPlace{Task: "b", Kind: record.PlaceRetro}
			if run := mergeHeadRun(t, r, retroPlace); run.Ref != prior[retroPlace].Ref {
				t.Fatalf("taking the merge started a second retro: %+v", run)
			}
		})
	}
}

func mergeHeadRun(t *testing.T, r *tasksRig, at record.StepPlace) record.Run {
	t.Helper()
	run, err := store.ReadOnly(t.Context(), r.st.Pool(), "read merge head proof run", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
		run, found, err := r.records.LatestRun(ctx, tx, r.key, at)
		if err == nil && !found {
			err = fmt.Errorf("no run at %+v", at)
		}
		return run, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func mergeHeadStanding(t *testing.T, r *tasksRig, number int, head, passed, approved string, reruns []int64, instruction string) {
	t.Helper()
	task, err := store.ReadOnly(t.Context(), r.st.Pool(), "read task at open merge", func(ctx context.Context, tx pgx.Tx) (record.PlanTask, error) {
		p, err := r.records.Plan(ctx, tx, r.key, 1)
		if err != nil {
			return record.PlanTask{}, err
		}
		if task, ok := p.TaskOf("b"); ok {
			return task, nil
		}
		return record.PlanTask{}, fmt.Errorf("task b is absent from the plan of %s", r.key)
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.State != record.TaskRunning || task.Place.Kind != record.PlaceMerge || task.Counts.Pass != 0 || len(task.Counts.BackwardMoves) != 0 || !slices.Equal(task.Reruns, reruns) {
		t.Fatalf("head %s: task %s at %+v with returns %+v and reruns %v; want same open merge, no returns, and reruns %v",
			head, task.State, task.Place, task.Counts, task.Reruns, reruns)
	}
	if task.PassedHead != passed {
		t.Fatalf("at pull request head %s, task b passed head = %q, want %s", head, task.PassedHead, passed)
	}
	pr := mergeHeadPull(t, r, number)
	if pr.Number != number || pr.State != record.PullRequestOpen || pr.HeadSHA != head || pr.Approval == nil ||
		pr.Approval.Yes != (approved != "") || pr.Approval.Head != approved || (instruction != "" && pr.Approval.MergerTold != instruction+"@"+head) {
		t.Fatalf("pull request at %s = %+v, approval %+v; want #%d open, approved head %q, merger instruction %q", head, pr, pr.Approval, number, approved, instruction)
	}
}

func mergeHeadEvidence(t *testing.T, r *tasksRig, source, taskHead string, entries map[record.StepPlace]int64) {
	t.Helper()
	type snapshot struct {
		plan     *record.StoredPlan
		evidence []record.Attestation
	}
	got, err := store.ReadOnly(t.Context(), r.st.Pool(), "read passes at open merge", func(ctx context.Context, tx pgx.Tx) (snapshot, error) {
		p, err := r.records.Plan(ctx, tx, r.key, 1)
		if err != nil {
			return snapshot{}, err
		}
		evidence, err := r.records.Attestations(ctx, tx, r.key, 1)
		return snapshot{plan: p, evidence: evidence}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.plan == nil {
		t.Fatal("no stored plan at the open merge")
	}
	for task, head := range map[string]string{"a": source, "b": taskHead} {
		if row, ok := got.plan.TaskOf(task); !ok || row.PassedHead != head {
			t.Fatalf("task %s passed head = %q (found %t), want %s", task, row.PassedHead, ok, head)
		}
	}
	if row, _ := got.plan.TaskOf("b"); row.JoinedInputs["a"] != source {
		t.Fatalf("task b joined a at %q, want original source %s", row.JoinedInputs["a"], source)
	}
	if len(got.evidence) != len(entries) {
		t.Fatalf("attestations = %+v, want only the original reviewer of a and the tester and reviewer of b", got.evidence)
	}
	for _, a := range got.evidence {
		at := record.StepPlace{Task: a.Task, Kind: record.PlaceStep, Place: a.Position}
		entry := entries[at]
		head := taskHead
		if a.Task == "a" {
			head = source
		}
		if entry == 0 || a.Attester != a.Task || a.Entry != entry || a.Verdict != "pass" || a.SourceHead != head || a.ReadHead != head {
			t.Fatalf("attestation at %+v = %+v, want self-attestation at entry %d passing source and read head %s", at, a, entry, head)
		}
		delete(entries, at)
	}
}

func mergeHeadHandoff(t *testing.T, r *tasksRig) record.PhaseRow {
	t.Helper()
	row, err := store.ReadOnly(t.Context(), r.st.Pool(), "read merger handoff", func(ctx context.Context, tx pgx.Tx) (record.PhaseRow, error) {
		rows, err := r.records.Phases(ctx, tx, r.key)
		for _, row := range rows {
			if row.Role == claim.RoleMerger && row.StepTask == "b" {
				return row, err
			}
		}
		return record.PhaseRow{}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func takeMergeHead(t *testing.T, r *tasksRig, merger *stepClaimant, step taskStep, number int, base string, req api.HandoffCompleteRequest, run record.Run) {
	t.Helper()
	// Like the merger tool, report completion against the tested branch head
	// before asking GitHub to merge. The report must not move the work.
	if status, body := r.complete(merger, req); status != http.StatusOK {
		t.Fatalf("merge completion after all passes at %s = %d %s, want 200", req.Commit, status, body)
	}
	if got := mergeHeadHandoff(t, r); !got.Completed() || got.HandoffCommit != req.Commit || got.Claim != run.Claim {
		t.Fatalf("merger handoff at %s was not recorded under %s: %+v", req.Commit, run.Claim, got)
	}
	if got := mergeHeadRun(t, r, run.Ref.Place()); got.Ref != run.Ref || got.Entry.Entry != run.Entry.Entry {
		t.Fatalf("merger handoff replaced the original entry %d at %s: %+v", run.Entry.Entry, req.Commit, got)
	}
	if got := readIssue(t, r.st.Pool(), r.key); got.Phase != phase.Merging || got.Merge.Merged() {
		t.Fatalf("the merger's handoff moved the work before GitHub merged it: %+v", got)
	}
	var merge struct {
		SHA string `json:"sha"`
	}
	r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{"base": "main", "head": step.branch,
		"commit_message": fmt.Sprintf("Merge pull request #%d from %s", number, step.branch)}, http.StatusCreated, &merge)
	assertMergeHeadParents(t, r, merge.SHA, []string{base, req.Commit})
	r.hub(step.task, http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merge.SHA
	r.githubMu.Unlock()
	payload, err := json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(number), "merged": "true",
		"merge_commit_sha": merge.SHA, "head_sha": req.Commit, "base_ref": "main", "head_ref": step.branch, "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	subject := fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), number)
	r.waitProcessed(r.publish(subject, "github", fmt.Sprintf("pr-%d-merged", number), string(payload)))
	got := readIssue(t, r.st.Pool(), r.key)
	if got.MergerCompletionOwed || !got.Merge.Merged() {
		t.Fatalf("GitHub merged %s after the merger reported; the merge is not recorded or still owes a report: %+v", merge.SHA, got)
	}
	merger.endTurn()
	r.waitPhase(phase.Done)
	r.done = true
}

func assertMergeHeadParents(t *testing.T, r *tasksRig, head string, parents []string) {
	t.Helper()
	if got := strings.Fields(r.git.Run(r.repo.Dir(), "git", "show", "-s", "--format=%P", head)); !slices.Equal(got, parents) {
		t.Fatalf("parents of %s = %v, want %v", head, got, parents)
	}
}

func mergeHeadPull(t *testing.T, r *tasksRig, number int) *record.PullRequest {
	t.Helper()
	pr, err := store.ReadOnly(t.Context(), r.st.Pool(), "read merge head proof pull request", func(ctx context.Context, tx pgx.Tx) (*record.PullRequest, error) {
		return r.records.PullRequestRowByNumber(ctx, tx, liveRepo, number)
	})
	if err != nil || pr == nil {
		t.Fatalf("read pull request #%d: %v, %v", number, pr, err)
	}
	return pr
}

func pushReplacement(r *tasksRig, step taskStep, old, head string) {
	ref := "refs/heads/" + step.branch
	r.inPod(step.dir, "push", "--quiet", "--force-with-lease="+ref+":"+old, "origin", head+":"+ref)
}

func mergeHeadInWorkingCopy(t *testing.T, r *tasksRig, step taskStep, incoming string, conflict bool) string {
	t.Helper()
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	if !conflict {
		r.inPod(step.dir, "merge", "--no-ff", "--no-edit", "origin/"+incoming)
	} else {
		dir := r.local(r.key, step.dir)
		r.pod.mu.Lock()
		out, err := r.pod.gitLocked(dir, "merge", "--no-ff", "--no-edit", "origin/"+incoming)
		r.pod.mu.Unlock()
		if err == nil || r.inPod(step.dir, "diff", "--name-only", "--diff-filter=U") != "b.txt" {
			t.Fatalf("merging main did not produce the intended b.txt conflict: %v\n%s", err, out)
		}
		if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("resolve the competing changes\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "unrelated.txt"), []byte("edit outside the conflict\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r.inPod(step.dir, "add", "b.txt", "unrelated.txt")
		r.inPod(step.dir, "commit", "--no-edit")
	}
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	return r.repo.Head(t, step.branch)
}

// The shared fake compare serves status, counts and changed files. Add the commit list
// GitHub serves on the same endpoint, from the same bare repository, for its head reader.
func serveMergeHeadComparison(t *testing.T, r *tasksRig, compared *sync.Map, w http.ResponseWriter, req *http.Request) {
	pair, ok := strings.CutPrefix(req.URL.Path, "/repos/"+liveRepo+"/compare/")
	if !ok || req.Method != http.MethodGet || req.URL.Query().Get("per_page") == "" {
		r.serveGitHub(w, req)
		return
	}
	capture := httptest.NewRecorder()
	r.serveGitHub(capture, req)
	if capture.Code != http.StatusOK {
		w.WriteHeader(capture.Code)
		_, _ = w.Write(capture.Body.Bytes())
		return
	}
	var answer struct {
		Status       string          `json:"status"`
		TotalCommits int             `json:"total_commits"`
		BaseCommit   json.RawMessage `json:"base_commit"`
		Commits      []compareCommit `json:"commits"`
	}
	from, to, valid := strings.Cut(pair, "...")
	if err := json.Unmarshal(capture.Body.Bytes(), &answer); err != nil || !valid {
		t.Errorf("read GitHub compare %q: %v (%s)", pair, err, capture.Body)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	out, err := r.git.Try(r.repo.Dir(), "git", "rev-list", "--topo-order", "--reverse", "--parents", "--end-of-options", from+".."+to)
	if err != nil {
		t.Errorf("read commits for GitHub compare %q: %v: %s", pair, err, out)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	answer.Commits = []compareCommit{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		c := compareCommit{SHA: fields[0]}
		for _, sha := range fields[1:] {
			c.Parents = append(c.Parents, struct {
				SHA string `json:"sha"`
			}{SHA: sha})
		}
		answer.Commits = append(answer.Commits, c)
	}
	page := req.URL.Query().Get("page")
	if len(answer.Commits) != answer.TotalCommits || len(answer.Commits) > compareCommitsPage || page != "" && page != "1" {
		t.Errorf("compare %q: page %q has %d commits, fake GitHub reported %d", pair, page, len(answer.Commits), answer.TotalCommits)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	compared.Store(pair, true)
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		t.Errorf("answer GitHub compare %q: %v", pair, err)
	}
}
