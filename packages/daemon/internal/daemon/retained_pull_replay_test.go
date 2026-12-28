package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnExternallyMergedRetainedPullEntersDeliveryAfterTheChangedReceipt(t *testing.T) {
	t.Parallel()
	const pulls = "/repos/" + liveRepo + "/pulls"
	var olderNumber int
	var olderDates retainedFixturePullDates
	r, input, attempt := seedCurrentRetainedReview(t, func(r *tasksRig, branch string) string {
		input := r.repo.Commit(t, branch, map[string]string{"retained.txt": "the retained change\n"}, "The retained change")
		olderNumber, olderDates = olderRetainedPullOnGitHub(r, claim.TaskBranch(r.key, stepplan.TaskSlug("join")), input)
		return input
	})
	branch := claim.TaskBranch(r.key, stepplan.TaskSlug("join"))
	dates := &retainedPullFixtureDates{pulls: map[int]retainedFixturePullDates{olderNumber: olderDates}}
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && (req.URL.Path == pulls || strings.HasPrefix(req.URL.Path, pulls+"/")) {
			dates.serve(r, w, req)
			return
		}
		r.serveGitHub(w, req)
	}})
	r.boot()
	var reviewer *stepClaimant
	var step taskStep
	for {
		agent, prompt := r.nextPrompt("the retained reviewer's native join")
		candidate, ok := taskStepOf(prompt)
		if !ok {
			r.passOver(agent, prompt)
			continue
		}
		reviewer, step = agent, candidate
		if before, begun := reviewer.begunAt(prompt); begun {
			reviewer.awaitTurn(prompt, before)
		} else {
			reviewer.answer()
			reviewer.startTurn(prompt)
		}
		break
	}
	if reviewer.token != r.token(claim.RoleReviewer) || step.task != "join" || step.place != 2 || step.branch != branch {
		t.Fatalf("retained prompt = %+v for %s, want native join review at step 2 on %s", step, reviewer.token, branch)
	}
	var offer record.RetainedReviewTarget
	if err := json.Unmarshal([]byte(retainedInputOffer.FindString(step.text)), &offer); err != nil || offer.InputHead != input || offer.BaseRef != "main" || offer.ComparisonID == "" {
		t.Fatalf("retained comparison offer = %+v (%v), want input %s against main", offer, err, input)
	}

	pool := r.st.Pool()
	type runState struct {
		generation, place, start, entry, number, attempt int
		mark, end, repo                                  string
		started, generationStarted                       time.Time
	}
	readRun := func() runState {
		t.Helper()
		var state runState
		if err := pool.QueryRow(t.Context(), `select s.generation, s.place, s.starts, s.entry, coalesce(s.pr_number,0),
			p.join_attempt, s.run, s.end_commit, coalesce(s.pr_repo,''), s.started_at, g.started_at
			from step_starts s join plan_tasks p using (issue,generation,task) join run_retros g using (issue,generation)
			where s.issue=$1 and s.task='join' and s.kind='step' and s.role='reviewer'
			order by s.generation desc,s.place desc,s.starts desc limit 1`, r.key).Scan(&state.generation, &state.place,
			&state.start, &state.entry, &state.number, &state.attempt, &state.mark, &state.end, &state.repo, &state.started, &state.generationStarted); err != nil {
			t.Fatal(err)
		}
		return state
	}
	initial := readRun()
	if initial.generation != 1 || initial.place != 2 || initial.start != 1 || initial.entry != 1 || initial.attempt != attempt ||
		initial.mark != "open" || initial.end != "" || initial.repo != "" || initial.number != 0 ||
		!olderDates.merged.Before(initial.generationStarted.Truncate(time.Second)) {
		t.Fatalf("retained run = %+v, want the same open unbound run at join attempt %d in a generation that began after the older merge at %s",
			initial, attempt, olderDates.merged)
	}
	pullRows := func() []string {
		t.Helper()
		return textRows(t, pool, `select concat_ws(' ',repo,number,branch,base,head_sha,state,merge_sha)
			from pull_requests where issue=$1 order by number`, r.key)
	}
	passRows := func() []string {
		t.Helper()
		return textRows(t, pool, `select task from task_attestations where issue=$1 and generation=1 and verdict='pass'`, r.key)
	}
	assertHeld := func() {
		t.Helper()
		if got := readRun(); got != initial {
			t.Fatalf("external pull changed the retained run before the receipt: got %+v, want %+v", got, initial)
		}
		if rows := pullRows(); len(rows) != 0 {
			t.Fatalf("pull requests recorded before the receipt = %q, want none", rows)
		}
		if rows := passRows(); len(rows) != 0 {
			t.Fatalf("independent passes recorded before the receipt = %q, want none", rows)
		}
		if rows := textRows(t, pool, `select kind from step_starts where issue=$1 and kind='merge'`, r.key); len(rows) != 0 {
			t.Fatalf("merge starts recorded before the receipt = %q, want none", rows)
		}
	}

	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, input)
	var opened githubrest.PullRequest
	openedAt := time.Now().UTC().Truncate(time.Microsecond)
	r.hub("external-pull-caller", http.MethodPost, pulls, map[string]string{"title": "External retained pull", "head": branch, "base": "main"}, http.StatusCreated, &opened)
	if opened.Number <= olderNumber || opened.State != "open" || opened.Head.Ref != branch || opened.Head.SHA != input || openedAt.Before(initial.started) {
		t.Fatalf("GitHub opened %+v at %s, want a new pull on %s at %s after %s", opened, openedAt, branch, input, initial.started)
	}
	r.waitProcessed(fmt.Sprintf("%s-pr-%d-opened", r.cfg.Project, opened.Number))
	assertHeld()

	mainAdvance := r.repo.Commit(t, "main", map[string]string{"main-only.txt": "the base changed separately\n"}, "Advance main before the external merge")
	merge, mergedAt := mergeRetainedPullOnGitHub(r, branch, opened.Number)
	dates.mu.Lock()
	dates.pulls[opened.Number] = retainedFixturePullDates{opened: openedAt, merged: mergedAt}
	dates.mu.Unlock()
	var merged githubrest.PullRequest
	r.hub("external-pull-caller", http.MethodGet, fmt.Sprintf("%s/%d", pulls, opened.Number), nil, http.StatusOK, &merged)
	if merged.State != "closed" || !merged.Merged || merged.MergedAt == nil || !merged.MergedAt.Equal(mergedAt) || merged.MergeCommitSHA != merge ||
		r.repo.Head(t, "main") != merge || !r.ancestor(input, merge) || !r.ancestor(mainAdvance, merge) {
		t.Fatalf("the external merge on GitHub = %+v, want %s merged at %s with head %s and base %s on main", merged, merge, mergedAt, input, mainAdvance)
	}
	payload, err := json.Marshal(map[string]string{"kind": "pr", "action": "closed", "repo": liveRepo,
		"number": strconv.Itoa(opened.Number), "merged": "true", "merge_commit_sha": merge, "head_sha": input,
		"base_ref": "main", "head_ref": branch, "head_repo": liveRepo, "merged_at": mergedAt.Format(time.RFC3339Nano)})
	if err != nil {
		t.Fatal(err)
	}
	subject := fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), opened.Number)
	r.waitProcessed(r.publish(subject, "github", "external-retained-merged", string(payload)))
	if rows := textRows(t, pool, `select kind from kept_pull_request_facts where repo=$1 and number=$2`, liveRepo, opened.Number); len(rows) != 1 || rows[0] != "merged" {
		t.Fatalf("unbound pull #%d kept facts = %q, want one merge", opened.Number, rows)
	}
	assertHeld()
	handoff := api.HandoffCompleteRequest{Summary: "Reviewed the retained input.", Commit: input, Report: r.report(reviewer.session, "review")}
	var refusal struct{ Code string }
	if status, answer := r.complete(reviewer, handoff); status != http.StatusConflict || json.Unmarshal([]byte(answer), &refusal) != nil || refusal.Code != "RETAINED_REVIEW_PENDING" {
		t.Fatalf("handoff before the receipt = HTTP %d %s, want 409 RETAINED_REVIEW_PENDING", status, answer)
	}
	assertHeld()
	t.Logf("processed the opened and merged webhooks of #%d at %s, kept the merge %s, and left the reviewer unbound and open", opened.Number, input, merge)

	base := r.retainedInputBase(offer.BaseRef)
	r.inPod(r.issueDir(), "fetch", "--quiet", "--no-tags", "origin", "refs/heads/"+offer.BaseRef)
	if fetched := r.inPod(r.issueDir(), "rev-parse", "FETCH_HEAD"); fetched != base {
		t.Fatalf("worker fetched %s, want the advertised base %s", fetched, base)
	}
	inputTree := r.inPod(r.issueDir(), "rev-parse", input+"^{tree}")
	baseTree := r.inPod(r.issueDir(), "rev-parse", base+"^{tree}")
	if base != merge || inputTree == baseTree {
		t.Fatalf("Git compared %s (%s) to %s (%s), want a changed tree against the actual merged base %s", input, inputTree, base, baseTree, merge)
	}
	t.Logf("after the external merge, native join comparison %s read different trees at input %s and base %s", offer.ComparisonID, input, base)
	receipt := record.RetainedReviewReceipt{RetainedReviewTarget: offer, BaseHead: base, Result: record.RetainedReviewChanged}
	body := fmt.Sprintf(`{"grantId":%q,"comparisonId":%q,"inputHead":%q,"baseRef":%q,"baseHead":%q,"result":"changed"}`,
		reviewer.grant(), offer.ComparisonID, input, offer.BaseRef, base)
	if status, answer := r.d.request(http.MethodPost, "/legion/v1/reviews/retained-input", json.RawMessage(body), false); status != http.StatusOK {
		t.Fatalf("post the worker's changed comparison: HTTP %d %s", status, answer)
	}
	var keptReceipt record.RetainedReviewReceipt
	if err := pool.QueryRow(t.Context(), `select retained_input_review from step_starts
		where issue=$1 and generation=1 and task='join' and kind='step' and place=2 and starts=1 and entry=1`, r.key).Scan(&keptReceipt); err != nil || keptReceipt != receipt {
		t.Fatalf("kept receipt = %+v (%v), want %+v", keptReceipt, err, receipt)
	}
	want := fmt.Sprintf("%s %d %s main %s merged %s", liveRepo, opened.Number, branch, input, merge)
	var rows []string
	if !testwait.Holds(12*time.Second, 50*time.Millisecond, func() bool {
		rows = pullRows()
		return len(rows) == 1 && rows[0] == want
	}) {
		t.Fatalf("after the changed receipt the daemon recorded pull rows %q, want exactly %q, excluding earlier pull #%d", rows, want, olderNumber)
	}
	var gotMergedAt time.Time
	if err := pool.QueryRow(t.Context(), `select merged_at from pull_requests where repo=$1 and number=$2`, liveRepo, opened.Number).Scan(&gotMergedAt); err != nil || !gotMergedAt.Equal(mergedAt) {
		t.Fatalf("recorded merge time = %s (%v), want GitHub's %s", gotMergedAt, err, mergedAt)
	}
	observed := textRows(t, pool, `select concat_ws(' ',repo,number) from flow_merge_observations where issue=$1`, r.key)
	if want := fmt.Sprintf("%s %d", liveRepo, opened.Number); len(observed) != 1 || observed[0] != want {
		t.Fatalf("native delivery observed %q, want only %q", observed, want)
	}
	if rows := passRows(); len(rows) != 0 || r.taskRows()["a"].state != record.TaskPassed || r.taskRows()["join"].state == record.TaskDone {
		t.Fatalf("external merge cleared the independent evidence hold: passes %q, tasks %+v", rows, r.taskRows())
	}
	t.Logf("the changed receipt delivered exact pull #%d at %s with merge %s and excluded the older same-branch, same-head pull #%d; the independent pass remains owed",
		opened.Number, input, merge, olderNumber)
}

func olderRetainedPullOnGitHub(r *tasksRig, branch, input string) (int, retainedFixturePullDates) {
	t := r.t
	t.Helper()
	baseBefore := r.repo.Head(t, "main")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, input)
	opened := time.Now().UTC().Truncate(time.Microsecond)
	body := fmt.Sprintf(`{"title":"An earlier attempt","head":%q,"base":"main"}`, branch)
	request := httptest.NewRequest(http.MethodPost, "/repos/"+liveRepo+"/pulls", strings.NewReader(body))
	answer := httptest.NewRecorder()
	if !r.repo.Handler(answer, request) || answer.Code != http.StatusCreated {
		t.Fatalf("open the older pull on GitHub: %d %s", answer.Code, answer.Body)
	}
	var old githubrest.PullRequest
	if err := json.Unmarshal(answer.Body.Bytes(), &old); err != nil || old.Number <= 0 || old.Head.SHA != input {
		t.Fatalf("older pull = %+v, decode error = %v, want the same task branch at %s", old, err, input)
	}
	merge, merged := mergeRetainedPullOnGitHub(r, branch, old.Number)
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/main", baseBefore, merge)
	r.git.Run(r.repo.Dir(), "git", "update-ref", "-d", "refs/heads/"+branch, input)
	testwait.Eventually(t, "the next GitHub timestamp second after the older merge", func() bool {
		return merged.Before(time.Now().Truncate(time.Second))
	})
	return old.Number, retainedFixturePullDates{opened: opened, merged: merged}
}

func mergeRetainedPullOnGitHub(r *tasksRig, branch string, number int) (string, time.Time) {
	r.t.Helper()
	var merge struct{ SHA string }
	r.hub("external-merge-caller", http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{
		"base": "main", "head": branch, "commit_message": fmt.Sprintf("Merge retained pull #%d", number),
	}, http.StatusCreated, &merge)
	r.hub("external-merge-caller", http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merge.SHA
	r.githubMu.Unlock()
	return merge.SHA, time.Now().UTC().Truncate(time.Microsecond)
}

type retainedFixturePullDates struct {
	opened, merged time.Time
}

type retainedPullFixtureDates struct {
	mu    sync.Mutex
	pulls map[int]retainedFixturePullDates
}

func (d *retainedPullFixtureDates) serve(r *tasksRig, w http.ResponseWriter, req *http.Request) {
	answer := httptest.NewRecorder()
	r.serveGitHub(answer, req)
	if answer.Code != http.StatusOK {
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
		return
	}
	var value any
	if err := json.Unmarshal(answer.Body.Bytes(), &value); err != nil {
		r.t.Errorf("read fake GitHub pull response: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	pulls, list := value.([]any)
	if !list {
		pulls = []any{value}
	}
	d.mu.Lock()
	for _, each := range pulls {
		if pull, ok := each.(map[string]any); ok {
			number, _ := pull["number"].(float64)
			if at, found := d.pulls[int(number)]; found {
				pull["created_at"], pull["updated_at"] = at.opened, at.merged
				pull["closed_at"], pull["merged_at"] = at.merged, at.merged
			}
		}
	}
	d.mu.Unlock()
	if err := json.NewEncoder(w).Encode(value); err != nil {
		r.t.Errorf("write fake GitHub pull response: %v", err)
	}
}
