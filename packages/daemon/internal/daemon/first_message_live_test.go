//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	testplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const firstMessagePullRequest = 86

type firstMessageRepository struct {
	name, branch, base, head string
}

var firstMessagePodRepository = firstMessageRepository{
	name: burstableLiveRepository.String(), branch: "master",
	base: "7fd1a60b01f91b314f59955a4e4d4e80d8edf11d", head: "b3cbd5bbd7e81436d2eee04537ea2b4c0cad4cdf",
}

func serveFirstMessageGitHub(t *testing.T, r *rig, issue string, repo firstMessageRepository) {
	t.Helper()
	github := &liveGitHub{t: t, base: repo.branch, sha: repo.head, key: issue,
		number: firstMessagePullRequest, also: map[string]any{}}
	handle := github.ServeHTTP
	if repo.name != liveRepo {
		handle = func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet || !answerFirstMessageRepository(t, w, req.URL.Path, issue, repo) {
				github.ServeHTTP(w, req)
			}
		}
	}
	github.url = githubtest.Server(t, githubtest.Spec{Handle: handle})
	r.githubAPI = github.url
}

func answerFirstMessageRepository(t *testing.T, w http.ResponseWriter, path, issue string, repo firstMessageRepository) bool {
	prefix := "/repos/" + repo.name
	if len(path) < len(prefix) || !strings.EqualFold(path[:len(prefix)], prefix) {
		return false
	}
	rest := path[len(prefix):]
	if rest != "" && rest[0] != '/' {
		return false
	}
	var answer any
	switch {
	case rest == "":
		answer = map[string]any{"full_name": repo.name, "default_branch": repo.branch}
	case rest == fmt.Sprintf("/pulls/%d", firstMessagePullRequest):
		answer = map[string]any{"number": firstMessagePullRequest, "state": "open", "mergeable": true,
			"base": map[string]string{"ref": repo.branch, "sha": repo.base},
			"head": map[string]string{"ref": "legion/" + issue, "sha": repo.head}}
	case strings.HasPrefix(rest, "/git/ref/heads/"):
		branch := strings.TrimPrefix(rest, "/git/ref/heads/")
		sha := repo.base
		if branch == "legion/"+issue {
			sha = repo.head
		}
		answer = map[string]any{"ref": "refs/heads/" + branch, "object": map[string]string{"sha": sha, "type": "commit"}}
	case strings.HasPrefix(rest, "/git/trees/"):
		answer = map[string]any{"sha": strings.TrimPrefix(rest, "/git/trees/"), "tree": []any{}, "truncated": false}
	case strings.HasPrefix(rest, "/contents/.legion/roles/"):
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return true
	default:
		return false
	}
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		t.Errorf("write the stand-in's answer to %s: %v", path, err)
	}
	return true
}

func seedFirstMessagePlan(t *testing.T, r *rig, issue string, owner claim.Token) {
	t.Helper()
	now := time.Now().UTC()
	roles := testplan.BuiltinRoles()
	steps := []record.PlanStep{
		{Issue: issue, Generation: 1, Task: "p", Position: 1, Role: "implementer", Type: roles["implementer"].Type, Agent: "implementer"},
		{Issue: issue, Generation: 1, Task: "p", Position: 2, Role: "tester", Type: roles["tester"].Type, Agent: "tester"},
		{Issue: issue, Generation: 1, Task: "p", Position: 3, Role: "reviewer", Type: roles["reviewer"].Type, Agent: "reviewer"},
	}
	version := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
		Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: now}
	tasks := []record.PlanTask{{Issue: issue, Generation: 1, Task: "p", PlanVersion: 1,
		BlockText: "Prove the first message.", State: record.TaskWaiting}}
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		held, err := r.records.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		if held == nil {
			return fmt.Errorf("the store holds no issue %s to give a plan", issue)
		}
		runs, err := r.records.OpenRuns(ctx, tx, []string{issue})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if _, _, err := r.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := r.records.DeletePlan(ctx, tx, issue, held.Generation); err != nil {
			return err
		}
		if err := r.records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		_, err = seedIssueAt(ctx, tx, r.records, *held, held.Phase)
		return err
	}); err != nil {
		t.Fatalf("store the task's steps: %v", err)
	}
}

func firstMessageRecordedClaim(t *testing.T, r *rig, token claim.Token) (supervise.Claim, bool) {
	t.Helper()
	c, found, err := r.st.ClaimOfProject(testwait.Context(t), r.project, token)
	if err != nil {
		t.Fatalf("read claim %s: %v", token, err)
	}
	return c, found
}

func firstMessageAwaitBlockedStart(t *testing.T, r *rig, token claim.Token) {
	t.Helper()
	r.await("taskless worker to reach its held role registration", 3*time.Minute, func() bool {
		view, found := r.heldClaim(token)
		pane := r.rt.current(token)
		if !found || pane == nil || !r.front.heldRole(token) {
			return false
		}
		if view.Pending != nil {
			t.Fatalf("%s received phase work before its first message: %+v", token, view.Pending)
		}
		return true
	})
}
