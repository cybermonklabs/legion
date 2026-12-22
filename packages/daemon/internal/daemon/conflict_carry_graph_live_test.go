package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The merger uses the daemon's decision to act, but GitHub alone enforces its
// required check. A successful GitHub review is not a substitute for owner sign-off.
func TestConflictCarryGraphLive(t *testing.T) {
	for _, tc := range []struct {
		name, edit, content string
		mergeB              bool
	}{
		{name: "only-conflict"},
		{name: "extra-b-go", edit: "b.go", content: "edited during the merge\n"},
		{name: "dropped-c-go", edit: "c.go", content: "old main\n"},
		{name: "task-b-head", mergeB: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newConflictCarryGraph(t)
			r.giveTasksPlan(tasksPlan{order: []string{"b", "a"}, needs: map[string][]string{"a": {"b"}},
				steps: map[string]string{"b": "implementer", "a": "implementer tester reviewer acceptance:owner"}})
			r.openGate(phase.Implementing)
			workerB, b := r.takeStep("b", phase.Implementing)
			r.implement(workerB, b)
			workerA, a := r.takeStep("a", phase.Implementing)
			r.writeFile(r.local(r.key, a.dir), "a.go", "task A\n")
			r.implement(workerA, a)
			approved := r.lasts["a"]
			r.startsFrom("a", "b")
			number, merger, before := r.acceptA(a.branch, approved)

			main := r.repo.Commit(t, "main", map[string]string{"a.go": "main\n", "c.go": "new main\n"}, "main changes a.go and c.go")
			intoA := main
			if tc.mergeB {
				r.hub("merger", http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{"base": b.branch, "head": main}, http.StatusCreated, nil)
				intoA = r.repo.Commit(t, b.branch, map[string]string{"b.txt": "more work from task B\n"}, "task B adds work after merging main")
			}
			moved := r.mergeIntoA(a.branch, approved, intoA, tc.edit, tc.content)
			r.publishPull(number, "synchronize", a.branch, approved, moved, "")

			decision := r.awaitMergeDecision(number, moved)
			want := "merge@" + moved
			if tc.mergeB {
				want = "hold@" + moved
			}
			if decision != want {
				t.Fatalf("daemon's merge decision at %s = %q, want %q", moved, decision, want)
			}
			r.attemptMerge(number, approved, http.StatusConflict, nil)
			r.attemptMerge(number, moved, http.StatusMethodNotAllowed, nil)
			if got := r.repo.Head(t, "main"); got != main {
				t.Fatalf("main moved to %s before the required check passed at %s", got, moved)
			}
			r.passRequiredCheck(number, moved, 2)

			if tc.mergeB {
				r.renewA(number, merger, moved, before)
			}

			r.awaitMergerPermit(merger.token, moved)
			var merged struct{ SHA string }
			r.attemptMerge(number, moved, http.StatusOK, &merged)
			r.publishPull(number, "closed", a.branch, "", moved, merged.SHA)
			r.waitPhase(phase.Done)
			if tip := r.repo.Head(t, "main"); tip != merged.SHA || !r.ancestor(moved, tip) {
				t.Fatalf("main at %s, want GitHub's merge %s containing %s", tip, merged.SHA, moved)
			}
			after := r.runsOfA()
			for place, run := range before {
				if tc.mergeB && place.Kind == record.PlaceStep && place.Place != 1 {
					continue
				}
				if after[place].Ref != run.Ref {
					t.Fatalf("task a reran %v after its head moved: %v replaced by %v", place, run.Ref, after[place].Ref)
				}
			}
			r.awaitPasses(after, moved, 0)
			if !tc.mergeB {
				r.awaitPasses(after, approved, 1, 2, 3, 4)
			}
		})
	}
}

type conflictCarryGraph struct {
	*tasksRig
	checks  sync.Map // head SHA of each passing run of the required check
	bases   sync.Map // pull request number -> retargeted base
	reviews sync.Map // pull request number -> GitHub reviews
}

const conflictCarryRequiredCheck = "build"

func newConflictCarryGraph(t *testing.T) *conflictCarryGraph {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	r := &conflictCarryGraph{tasksRig: newTasksPodRig(t, &proof, false)}
	r.repo.Commit(t, "main", map[string]string{"a.go": "base\n", "b.go": "unchanged\n", "c.go": "old main\n"}, "starting tree")
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: r.serve})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, nil)
	r.boot()
	r.registerArchitects()
	owner := r.worker(claim.RoleArchitect)
	r.notices.holds(string(owner.token), owner.session)
	r.keepSessionFile(r.key, owner.session)
	return r
}

func (r *conflictCarryGraph) takeStep(task string, at phase.Phase) (*stepClaimant, taskStep) {
	r.t.Helper()
	var held []takenPrompt
	for {
		c, prompt := r.nextPrompt(task + " at " + string(at))
		step, ok := taskStepOf(prompt)
		if !ok {
			r.passOver(c, prompt)
			continue
		}
		if step.task != task || step.phase != string(at) {
			held = append(held, takenPrompt{agent: c, prompt: prompt})
			continue
		}
		r.queue = append(held, r.queue...)
		r.take(c, prompt, step)
		return c, step
	}
}

func (r *conflictCarryGraph) acceptA(branch, head string) (int, *stepClaimant, map[record.StepPlace]record.Run) {
	r.t.Helper()
	number := r.openPullOf(branch)
	if number == 0 {
		r.t.Fatalf("task a has no pull request on %s", branch)
	}
	tester, step := r.takeStep("a", phase.Testing)
	r.test(tester, step)
	r.reviewAt(number, head)
	r.waitPhase(phase.Accepting)
	r.signOffA()
	r.waitPhase(phase.Merging)
	retro, retrospective := r.takeStep("a", phase.Retro)
	r.retroOf(retro, retrospective)
	merger, _ := r.takeStep("a", phase.Merging)
	r.notices.holds(string(merger.token), merger.session)
	merger.endTurn()
	before := r.runsOfA()
	r.awaitPasses(before, head, 1, 2, 3, 4)
	r.passRequiredCheck(number, head, 1)
	return number, merger, before
}

func (r *conflictCarryGraph) renewA(number int, merger *stepClaimant, head string, before map[record.StepPlace]record.Run) {
	r.t.Helper()
	tester, step := r.takeStep("a", phase.Testing)
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	r.inPod(step.dir, "checkout", "--quiet", "--detach", head)
	r.test(tester, step)
	r.reviewAt(number, head)
	ownerPlace := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 4}
	owner := r.worker(claim.RoleArchitect)
	testwait.Eventually(r.t, "the acceptance rerun is delivered to the original owner at the moved head", func() bool {
		run := r.runsOfA()[ownerPlace]
		return run.Mark == record.RunOpen && run.Ref.Starts() == before[ownerPlace].Ref.Starts()+1 && run.StartCommit == head &&
			run.Claim == owner.token && run.Role == claim.RoleArchitect && run.OwnerTold.Session == owner.session
	})
	r.requireTaskAtMerge(4)
	if code, body := r.complete(merger, api.HandoffCompleteRequest{Summary: "ready to merge", Commit: head}); code != http.StatusConflict ||
		!strings.Contains(body, "STALE_STEPS_PENDING") {
		r.t.Fatalf("merger preflight before renewed acceptance = %d %s, want STALE_STEPS_PENDING", code, body)
	}
	if got := r.awaitMergeDecision(number, head); got != "hold@"+head {
		r.t.Fatalf("the daemon let the merger proceed at %s before the owner signed off: %q", head, got)
	}
	r.signOffA()
	r.requireTaskAtMerge()
	testwait.Eventually(r.t, "the merger released after the owner's new sign-off", func() bool {
		return r.mergeDecision(number, head) == "merge@"+head
	})
	rerun := r.runsOfA()
	for _, position := range []int{2, 3, 4} {
		place := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: position}
		run := rerun[place]
		if run.Ref.Starts() != before[place].Ref.Starts()+1 || run.StartCommit != head {
			r.t.Fatalf("step %d ran at %s, attempt %d; want exactly one new run at %s after %d", position, run.StartCommit, run.Ref.Starts(), head, before[place].Ref.Starts())
		}
	}
	r.awaitPasses(rerun, head, 2, 3, 4)
}

func (r *conflictCarryGraph) reviewAt(number int, head string) {
	r.t.Helper()
	reviewer, step := r.takeStep("a", phase.Reviewing)
	if head != r.repo.Head(r.t, step.branch) || number != r.openPullOf(step.branch) {
		r.t.Fatalf("the reviewer did not take pull request #%d at %s", number, head)
	}
	r.review(reviewer, step)
}

func (r *conflictCarryGraph) signOffA() {
	r.t.Helper()
	owner := r.worker(claim.RoleArchitect)
	owner.ownTurn()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{
		GrantID: owner.grant(), Issue: r.key, Task: "a",
	}, false); status != http.StatusOK {
		r.t.Fatalf("owner sign-off of task a = %d %s, want 200", status, body)
	}
}

func (r *conflictCarryGraph) requireTaskAtMerge(reruns ...int64) {
	r.t.Helper()
	err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, r.key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("issue %s is missing", r.key)
		}
		plan, err := r.records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		if plan == nil {
			return fmt.Errorf("issue %s has no plan", issue.Key)
		}
		task, ok := plan.TaskOf("a")
		if !ok || task.State != record.TaskRunning || task.Place.Kind != record.PlaceMerge {
			return fmt.Errorf("task a = %s at %+v, want running at its original merge", task.State, task.Place)
		}
		if !slices.Equal(task.Reruns, reruns) {
			return fmt.Errorf("task a at the merge has stale steps %v, want %v", task.Reruns, reruns)
		}
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *conflictCarryGraph) runsOfA() map[record.StepPlace]record.Run {
	r.t.Helper()
	runs := make(map[record.StepPlace]record.Run)
	if err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		all, err := r.records.Runs(ctx, tx, []string{r.key})
		for _, run := range all {
			if place := run.Ref.Place(); place.Task == "a" {
				runs[place] = run
			}
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return runs
}

func (r *conflictCarryGraph) awaitPasses(runs map[record.StepPlace]record.Run, head string, positions ...int) {
	r.t.Helper()
	want := make(map[record.StepPlace]int64, len(positions))
	for _, position := range positions {
		kind := record.PlaceStep
		if position == 0 {
			kind = record.PlaceMerge
		}
		place := record.StepPlace{Task: "a", Kind: kind, Place: position}
		run := runs[place]
		if run.Mark != record.RunEnded || run.EndCommit != head {
			r.t.Fatalf("task a %s %d has run %+v, want an ended run at %s", kind, position, run, head)
		}
		want[place] = run.Ref.Starts()
	}
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, fmt.Sprintf("Dispatch's passes of task a at %s for %v", head, positions), func() bool {
		var result stepRecordsRead
		r.person(http.MethodGet, "/api/v1/issues/"+r.key+"/steps", nil, http.StatusOK, &result)
		found := 0
		for _, step := range result.records() {
			place := record.StepPlace{Task: step.Task, Kind: step.Kind, Place: step.Step}
			if want[place] == int64(step.Attempt) && step.Attempt > 0 && step.Result == "passed" && step.EndCommit != nil && *step.EndCommit == head {
				found++
			}
		}
		return found == len(want)
	})
}

func (r *conflictCarryGraph) awaitMergerPermit(merger claim.Token, head string) {
	r.t.Helper()
	topic := notify.RoleTopicPrefix + string(merger)
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the merger's instruction to merge "+head, func() bool {
		for _, notice := range r.notices.acceptedOn(topic) {
			if strings.Contains(notice.Message, head) && strings.Contains(notice.Message, "merge that head only") {
				return true
			}
		}
		return false
	})
}

func (r *conflictCarryGraph) mergeDecision(number int, head string) string {
	r.t.Helper()
	var decision string
	if err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		pr, err := r.records.PullRequestByNumber(ctx, tx, liveRepo, number)
		if pr != nil && pr.HeadSHA == head && pr.Approval != nil && strings.HasSuffix(pr.Approval.MergerTold, "@"+head) {
			decision = pr.Approval.MergerTold
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return decision
}

func (r *conflictCarryGraph) awaitMergeDecision(number int, head string) string {
	r.t.Helper()
	var decision string
	testwait.Eventually(r.t, "the daemon's merge decision at "+head, func() bool {
		decision = r.mergeDecision(number, head)
		return decision != ""
	})
	return decision
}

func (r *conflictCarryGraph) writeFile(dir, name, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *conflictCarryGraph) mergeIntoA(branch, from, other, edit, content string) string {
	t := r.t
	t.Helper()
	root := t.TempDir()
	work := filepath.Join(root, "merger")
	r.git.Run(root, "git", "clone", "--quiet", "--branch", branch, r.repo.Dir(), work)
	if checkedOut := r.git.Run(work, "git", "rev-parse", "HEAD"); checkedOut != from {
		t.Fatalf("the merger checked out %s, want the head that passed %s", checkedOut, from)
	}
	automatic, err := r.git.Try(work, "git", "merge-tree", "--write-tree", from, other)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("git merge-tree did not report the conflict in a.go: %v\n%s", err, automatic)
	}
	automaticTree, _, _ := strings.Cut(automatic, "\n")
	if out, err := r.git.Try(work, "git", "merge", "--no-ff", "--no-commit", other); err == nil || !strings.Contains(out, "CONFLICT") {
		t.Fatalf("merging %s into %s did not conflict: %v\n%s", other, from, err, out)
	}
	if conflicts := r.git.Run(work, "git", "diff", "--name-only", "--diff-filter=U"); conflicts != "a.go" {
		t.Fatalf("conflicting files = %q, want only a.go", conflicts)
	}
	r.writeFile(work, "a.go", "resolved by the merger\n")
	if edit != "" {
		r.writeFile(work, edit, content)
	}
	r.git.Run(work, "git", "add", "--all")
	r.git.Run(work, "git", "commit", "--quiet", "-m", "Resolve a.go in the merge")
	moved := r.git.Run(work, "git", "rev-parse", "HEAD")
	if parents := r.git.Run(work, "git", "show", "-s", "--format=%P", moved); parents != from+" "+other {
		t.Fatalf("merge %s has parents %s, want %s then %s", moved, parents, from, other)
	}
	if diff := r.git.Run(work, "git", "diff", "--name-only", automaticTree, moved, "--", ".", ":!a.go"); diff != edit {
		t.Fatalf("files differing from git's merge outside a.go = %q, want %q", diff, edit)
	}
	r.git.Run(work, "git", "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
	return moved
}

func (r *conflictCarryGraph) publishPull(number int, action, branch, before, head, merge string) {
	r.t.Helper()
	r.pullEvent(number, action, branch, before, head, merge, "legion-implementer[bot]")
}

func (r *conflictCarryGraph) pullEvent(number int, action, branch, before, head, merge, sender string) {
	r.t.Helper()
	fields := map[string]string{"kind": "pr", "action": action, "repo": liveRepo, "number": strconv.Itoa(number),
		"before": before, "sender": sender, "head_sha": head, "base_ref": r.pullBase(number, "main"), "head_ref": branch,
		"head_repo": liveRepo, "updated_at": time.Now().UTC().Format(time.RFC3339Nano)}
	if merge != "" {
		fields["merged"], fields["merge_commit_sha"] = "true", merge
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), number)
	r.waitProcessed(r.publish(subject, "github", "conflict-carry-"+action+"-"+head, string(payload)))
}

func (r *conflictCarryGraph) passRequiredCheck(number int, head string, attempt int) {
	r.t.Helper()
	id := number*1000 + attempt
	r.checks.Store(head, id)
	group := func(names ...string) map[string]any {
		return map[string]any{"count": len(names), "checks": append([]string{}, names...)}
	}
	payload, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": liveRepo, "number": strconv.Itoa(number), "sha": head,
		"check_runs": []map[string]any{{"name": conflictCarryRequiredCheck, "id": id}},
		"generation": 0, "snapshot": "build-" + head, "settled_at": time.Now().UnixMilli(), "failing_checks": []string{},
		"passed": group(conflictCarryRequiredCheck), "failed": group(), "cancelled": group(), "running": group(), "queued": group(), "skipped": group(),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("%s.pr.%d.checks", r.githubSubjectPrefix(), number)
	r.waitProcessed(r.publish(subject, "github", "conflict-carry-build-"+head, string(payload)))
}

func (r *conflictCarryGraph) attemptMerge(number int, head string, want int, into any) {
	r.t.Helper()
	r.hub("merger", http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge", liveRepo, number), map[string]string{"sha": head}, want, into)
}

func (r *conflictCarryGraph) serve(w http.ResponseWriter, req *http.Request) {
	path := strings.TrimPrefix(req.URL.Path, "/repos/"+liveRepo)
	switch {
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/compare/"):
		r.compare(w, req, strings.TrimPrefix(path, "/compare/"))
	case req.Method == http.MethodGet && (path == "/rules/branches/main" || path == "/rules/branches/release"):
		_ = json.NewEncoder(w).Encode([]map[string]any{{"type": "required_status_checks", "parameters": map[string]any{
			"required_status_checks": []map[string]string{{"context": conflictCarryRequiredCheck}}, "strict_required_status_checks_policy": false,
		}}})
	case req.Method == http.MethodGet && (path == "/branches/main" || path == "/branches/release"):
		_ = json.NewEncoder(w).Encode(map[string]any{"name": strings.TrimPrefix(path, "/branches/"), "protected": false})
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/commits/") && strings.HasSuffix(path, "/check-runs"):
		head := strings.TrimSuffix(strings.TrimPrefix(path, "/commits/"), "/check-runs")
		runs := []map[string]any{}
		if id, ok := r.checks.Load(head); ok {
			runs = append(runs, map[string]any{"id": id, "name": conflictCarryRequiredCheck, "head_sha": head, "status": "completed", "conclusion": "success"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
	case req.Method == http.MethodPut && strings.HasPrefix(path, "/pulls/") && strings.HasSuffix(path, "/merge"):
		r.mergePull(w, req, strings.TrimSuffix(strings.TrimPrefix(path, "/pulls/"), "/merge"))
	default:
		if req.Method == http.MethodGet && strings.HasPrefix(path, "/pulls/") {
			if r.serveApprovalCommitPull(w, req, strings.TrimPrefix(path, "/pulls/")) {
				return
			}
		}
		r.serveGitHub(w, req)
	}
}

func conflictCarryCommit(fields []string) map[string]any {
	parents := make([]map[string]string, 0, len(fields)-1)
	for _, parent := range fields[1:] {
		parents = append(parents, map[string]string{"sha": parent})
	}
	return map[string]any{"sha": fields[0], "parents": parents}
}

func (r *conflictCarryGraph) compare(w http.ResponseWriter, req *http.Request, pair string) {
	answer := httptest.NewRecorder()
	r.repo.Handler(answer, req)
	if answer.Code != http.StatusOK {
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
		return
	}
	var body map[string]any
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	base, head, _ := strings.Cut(pair, "...")
	out, err := r.git.Try(r.repo.Dir(), "git", "rev-list", "--reverse", "--parents", "--end-of-options", head, "^"+base, "--")
	if err != nil {
		http.Error(w, out, http.StatusInternalServerError)
		return
	}
	commits := make([]map[string]any, 0)
	for line := range strings.Lines(out) {
		commits = append(commits, conflictCarryCommit(strings.Fields(line)))
	}
	body["commits"] = commits
	_ = json.NewEncoder(w).Encode(body)
}

func (r *conflictCarryGraph) mergePull(w http.ResponseWriter, req *http.Request, rawNumber string) {
	if req.Header.Get("Authorization") != "Bearer agent-of-merger" {
		http.Error(w, "only the fake merger merges pull requests", http.StatusForbidden)
		return
	}
	number, err := strconv.Atoi(rawNumber)
	var body struct{ SHA string }
	if err != nil || json.NewDecoder(req.Body).Decode(&body) != nil || body.SHA == "" {
		http.Error(w, "the merger must name the pull request and its exact head", http.StatusBadRequest)
		return
	}
	for _, pull := range r.repo.PullRequests() {
		if pull.Number != number || pull.State != "open" {
			continue
		}
		if head, err := r.repo.TryHead(pull.Head); err != nil || head != body.SHA {
			http.Error(w, "the pull request is at another head", http.StatusConflict)
			return
		}
		if _, passed := r.checks.Load(body.SHA); !passed {
			http.Error(w, "required check has not passed at the requested head", http.StatusMethodNotAllowed)
			return
		}
		base := r.pullBase(number, pull.Base)
		merge := httptest.NewRecorder()
		r.repo.Handler(merge, httptest.NewRequest(http.MethodPost, "/repos/"+liveRepo+"/merges",
			strings.NewReader(fmt.Sprintf(`{"base":%q,"head":%q}`, base, body.SHA))))
		if merge.Code != http.StatusCreated {
			w.WriteHeader(merge.Code)
			_, _ = w.Write(merge.Body.Bytes())
			return
		}
		var landed struct{ SHA string }
		if json.Unmarshal(merge.Body.Bytes(), &landed) != nil || landed.SHA == "" {
			http.Error(w, "real git returned no merge commit", http.StatusInternalServerError)
			return
		}
		closed := httptest.NewRecorder()
		r.repo.Handler(closed, httptest.NewRequest(http.MethodPatch, "/repos/"+liveRepo+"/pulls/"+rawNumber, strings.NewReader(`{"state":"closed"}`)))
		if closed.Code != http.StatusOK {
			w.WriteHeader(closed.Code)
			_, _ = w.Write(closed.Body.Bytes())
			return
		}
		r.githubMu.Lock()
		r.merged[number] = landed.SHA
		r.githubMu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": landed.SHA, "merged": true})
		return
	}
	http.NotFound(w, req)
}
