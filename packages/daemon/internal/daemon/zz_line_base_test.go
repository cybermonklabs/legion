package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const lineMergeWindowEnv = "LINE_MERGE_WINDOW"

// lineBaseFacts names the commits of a scene whose branch moved after its last check.
type lineBaseFacts struct {
	Accepted, Base, Head, Merge, Branch, Bundle string
	Pull                                        int
}

func lineBaseScene(name string) (scene string, goes bool) {
	scene, goes = strings.CutSuffix(name, "goes")
	if slices.Contains([]string{"signedbase", "signedchange", "mergedbase"}, scene) {
		return scene, goes
	}
	return "", goes
}

// lineBaseRig starts the tasks rig; with a reader, its Dispatch can read Git history as a deployment's does.
func lineBaseRig(t *testing.T, proof *liveProof, project config.Project, reader bool) *tasksRig {
	t.Helper()
	two := newTasksPodRig(t, proof, false)
	options := scratchDispatchOptions{}
	if reader {
		options.github = lineAppGitHub(t, two)
		options.env = []string{"DISPATCH_MERGE_WINDOW_WORKER_URL=" + lineHistoryReader(t, two.repo.Dir())}
	}
	two.ownerStepsRig = seededOwnerStepsRig(t, *proof, startScratchDispatchOn(t, options), 1, project, nil)
	return two
}

func lineHistoryReader(t *testing.T, bare string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "acme"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bare, filepath.Join(root, "acme", "widgets.git")); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv(lineMergeWindowEnv))
	log := &syncBuffer{}
	worker := exec.Command(binary)
	worker.Env = append(os.Environ(), "MERGE_WINDOW_LISTEN="+address, "MERGE_WINDOW_GIT_DIR="+t.TempDir(), "MERGE_WINDOW_ORIGIN=file://"+root)
	worker.Stdout, worker.Stderr = log, log
	if err := worker.Start(); err != nil {
		t.Fatalf("start %s: %v", binary, err)
	}
	t.Cleanup(func() {
		_ = worker.Process.Kill()
		_ = worker.Wait()
		for line := range strings.Lines(log.String()) {
			fmt.Printf("OLD reader %.400s\n", strings.TrimRight(line, "\n"))
		}
	})
	testwait.WithinPolling(t, 30*time.Second, 100*time.Millisecond, "the reader of Git history to listen", func() bool {
		connection, err := net.Dial("tcp", address)
		if err != nil {
			return false
		}
		return connection.Close() == nil
	})
	return "http://" + address
}

func lineAppGitHub(t *testing.T, two *tasksRig) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		answer := func(status int, body any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		}
		repository := map[string]any{"id": 7001, "name": "widgets", "full_name": liveRepo, "default_branch": "main", "private": false, "owner": map[string]any{"login": "acme", "type": "Organization"}}
		installation := map[string]any{"id": 1, "app_id": 11, "account": map[string]any{"login": "acme", "type": "Organization"}, "repository_selection": "selected",
			"permissions": map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": "read", "actions": "read", "members": "read"}}
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/repos/"+liveRepo+"/installation" || r.URL.Path == "/app/installations/1"):
			answer(http.StatusOK, installation)
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			answer(http.StatusOK, []any{installation})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			var asked struct {
				Permissions map[string]string `json:"permissions"`
			}
			text, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(text, &asked)
			answer(http.StatusCreated, map[string]any{"token": "ghs_scratch", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				"permissions": asked.Permissions, "repository_selection": "selected", "repositories": []any{repository}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+liveRepo:
			answer(http.StatusOK, repository)
		default:
			two.serveGitHub(w, r)
		}
	}})
}

// movesTheBranch lets the one task pass its checks, moves main, and then moves the task's branch past the accepted head.
func (r *tasksRig) movesTheBranch(name, scene string) (*stepClaimant, lineBaseFacts) {
	t := r.t
	t.Helper()
	architect := r.worker(claim.RoleArchitect)
	starts := r.takeStarts("a")
	work, _ := taskStepOf(starts["a"].prompt)
	r.workStep(starts["a"].agent, work)
	r.workStep(r.stepWhere("the test of the task", func(step taskStep) bool { return step.phase == string(phase.Testing) }))
	reviewer, review := r.stepWhere("the review of the task", func(step taskStep) bool { return step.phase == string(phase.Reviewing) })
	architect.walksSteps.Store(false)
	r.workStep(reviewer, review)
	var merger *stepClaimant
	if scene == "mergedbase" {
		for looked := false; merger == nil || !looked; {
			c, step := r.nextStep("the merge and the retro")
			if step.phase == string(phase.Merging) {
				merger = c
				continue
			}
			r.workStep(c, step)
			looked = looked || step.phase == string(phase.Retro)
		}
	} else {
		r.waitPhase(phase.Accepting)
	}
	facts := lineBaseFacts{Accepted: r.repo.Head(t, work.branch), Branch: work.branch, Pull: r.openPullOf(work.branch)}
	facts.Base = r.repo.Commit(t, "main", map[string]string{"z.txt": "main moved on\n"}, "main moves on")
	r.inPod(work.dir, "fetch", "--quiet", "origin")
	parents := facts.Accepted + " " + facts.Base
	if scene == "signedchange" {
		parents = facts.Accepted
		if err := os.WriteFile(filepath.Join(r.local(r.key, work.dir), "a.txt"), []byte("the work of task a\none more line of work\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r.inPod(work.dir, "add", "--all")
		r.inPod(work.dir, "commit", "--quiet", "-m", r.key+": one more line of work")
	} else {
		r.inPod(work.dir, "merge", "--quiet", "--no-ff", "-m", "Merge main", "origin/main")
	}
	r.inPod(work.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+work.branch)
	facts.Head = r.repo.Head(t, work.branch)
	if got := strings.TrimSpace(r.git.Out(r.repo.Dir(), "git", "log", "-1", "--format=%P", facts.Head)); got != parents {
		t.Fatalf("the moved head %s has the parents %q, want %q", facts.Head, got, parents)
	}
	payload := livePullRequestEvent{action: "synchronize", number: facts.Pull, issue: r.key, head: facts.Head, before: facts.Accepted, base: "main", title: r.key + ": a", updated: time.Now().UTC()}
	r.waitProcessed(r.publishPullRequest(payload, fmt.Sprintf("pr-%d-synchronize-%.8s", facts.Pull, facts.Head)))
	testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the old daemon to read the moved head", func() bool {
		var head string
		err := r.st.Pool().QueryRow(context.Background(), `select head_sha from pull_requests where issue = $1 and number = $2`, r.key, facts.Pull).Scan(&head)
		return err == nil && head == facts.Head
	})
	if scene == "mergedbase" {
		merger.endTurn()
		tester := r.mergesAndLooks(&facts)
		fmt.Printf("OLD %s THE BRANCH %+v\n", name, facts)
		return tester, facts
	}
	architect.ownTurn()
	r.signsOff(architect)
	testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the signed acceptance to wait for a reading of the moved head", func() bool {
		return r.taskRows()["a"].wait == record.StepWaitAttestation
	})
	fmt.Printf("OLD %s THE BRANCH %+v; the tasks stand at %+v\n", name, facts, r.taskRows())
	return architect, facts
}

func (r *tasksRig) signsOff(architect *stepClaimant) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{GrantID: architect.grant(), Issue: r.key, Task: "a"}, false)
	if status != http.StatusOK {
		r.t.Fatalf("the sign-off = %d %s", status, body)
	}
}

func (r *tasksRig) mergesAndLooks(facts *lineBaseFacts) *stepClaimant {
	t := r.t
	t.Helper()
	var merge struct {
		SHA string `json:"sha"`
	}
	r.hub("a", http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{"base": "main", "head": facts.Branch,
		"commit_message": fmt.Sprintf("Merge pull request #%d from %s", facts.Pull, facts.Branch)}, http.StatusCreated, &merge)
	r.hub("a", http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, facts.Pull), map[string]string{"state": "closed"}, http.StatusOK, nil)
	facts.Merge = merge.SHA
	r.githubMu.Lock()
	r.merged[facts.Pull] = merge.SHA
	r.githubMu.Unlock()
	payload, err := json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(facts.Pull), "merged": "true",
		"merge_commit_sha": merge.SHA, "head_sha": facts.Head, "base_ref": "main", "head_ref": facts.Branch, "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.publish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), facts.Pull), "github", fmt.Sprintf("pr-%d-merged", facts.Pull), string(payload))
	r.waitPhaseOf(r.key, phase.Verifying)
	var tester *stepClaimant
	var look shimwire.Prompt
	for !strings.Contains(look.Message, "Production check of "+r.key+":") {
		if tester != nil {
			r.passOver(tester, look)
		}
		tester, look = r.nextPrompt("the first look of the production check")
	}
	if before, begun := tester.begunAt(look); begun {
		tester.awaitTurn(look, before)
	} else {
		tester.answer()
		tester.startTurn(look)
	}
	opened, err := checkOpenedAt(look.Message)
	if err != nil {
		t.Fatal(err)
	}
	id, err := lookIDOf(look.Message)
	if err != nil {
		t.Fatal(err)
	}
	wake := time.Now().Add(lineLookWaits)
	if status, body := r.complete(tester, api.HandoffCompleteRequest{Summary: "production does not carry the merge yet", Verdict: "pending",
		CheckOpenedAt: &opened, LookID: id, WakeAt: &wake}); status != http.StatusOK {
		t.Fatalf("the first look's report = %d %s", status, body)
	}
	tester.endTurn()
	return tester
}

// goesOn lets the old daemon run on after a scene, with agents that do each step they are given, and prints what starts.
func (r *tasksRig) goesOn(name string) {
	t := r.t
	t.Helper()
	began := time.Now()
	say := func(format string, args ...any) {
		fmt.Printf("OLD %s GOES +%.1fs %s\n", name, time.Since(began).Seconds(), fmt.Sprintf(format, args...))
	}
	lines := func(query string) []string {
		rows, err := r.st.Pool().Query(context.Background(), query, r.key)
		if err != nil {
			t.Fatal(err)
		}
		read, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return read
	}
	r.worker(claim.RoleArchitect).walksSteps.Store(true)
	last := ""
	for time.Since(began) < 3*time.Minute {
		state := fmt.Sprintf("phase %s; tasks %q; runs %q; questions %q", r.d.state().Issues[r.key].Phase,
			lines(`select task || ' ' || state || ' at ' || position || ' waits ' || coalesce(nullif(step_wait, ''), '-') from plan_tasks where issue = $1 order by task`),
			lines(`select task || ' ' || kind || ' ' || role || ' ' || run || ' ' || right(coalesce(nullif(end_commit, ''), '-'), 8) from step_starts where issue = $1 order by started_at`),
			lines(`select payload::text from outbox where issue = $1 and kind = 'forward_merge_read' order by id`))
		if state != last {
			say("%s", state)
			last = state
		}
		r.attach()
		for _, token := range slices.Sorted(maps.Keys(r.claims)) {
			c := r.claims[token]
			var prompt shimwire.Prompt
			select {
			case prompt = <-c.prompts:
			default:
				continue
			}
			step, ok := taskStepOf(prompt)
			say("PROMPT to %s: task %s, %s at place %d, the branch stands at %s: %.160q", token, step.task, step.phase, step.place, r.repo.Head(t, claim.IssueBranch(r.key)), prompt.Message)
			if !ok {
				r.passOver(c, prompt)
				continue
			}
			r.take(c, prompt, step)
			switch phase.Phase(step.phase) {
			case phase.Implementing:
				head := r.repo.Head(t, step.branch)
				req := api.HandoffCompleteRequest{Summary: "the branch already holds the work", Commit: head, Report: r.report(c.session, "implement")}
				status, body := r.complete(c, req)
				say("REPORT of the implementer of %s at %s = %d %.200s", step.task, head, status, body)
				c.endTurn()
			case phase.Accepting:
				r.signsOff(c)
				say("SIGN-OFF of %s", step.task)
				c.endTurn()
			case phase.Merging:
				c.endTurn()
			default:
				r.workStep(c, step)
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	say("END %s", last)
}
