//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	testplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestFirstMessageStartsFutureRolesLive drives a real daemon, listener, Dispatch and OMP sessions.
func TestFirstMessageStartsFutureRolesLive(t *testing.T) {
	// Not parallel: startRig restores the operator's environment for this run.
	issuer, identity := firstMessageIdentity(t)
	listener := testbuild.EnvoyBinary(t, "./cmd/listener")
	r := startRig(t, rigOptions{
		script: "scripts/e2e/first-message-receipt.sh", model: rigModelStandin, dispatch: true,
		listenerBinary: listener, dispatchTokenFile: identity,
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal},
	})
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": r.cfg.Project, "name": "First-message proof"}, nil)
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": r.cfg.Project, "title": "First-message proof", "labels": []string{"legion"}}, &created)
	if created.Key == "" || !claim.KeyOfProject(r.cfg.Project, created.Key) {
		t.Fatalf("scratch issue %q is not in daemon project %s", created.Key, r.cfg.Project)
	}
	issue := created.Key
	implementer := r.token(issue, claim.RoleImplementer)
	tester := r.token(issue, claim.RoleTester)
	reviewer := r.token(issue, claim.RoleReviewer)
	r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."})
	seedFirstMessagePlan(t, r, issue, implementer)
	assertFirstMessageClaimVisible(t, r, implementer)
	assertNoFirstMessageClaim(t, r, tester)
	serveFirstMessageGitHub(t, r, issue, firstMessageLiveRepository)
	assertNoFirstMessageClaim(t, r, reviewer)
	r.boot()
	r.awaitReady(implementer)
	assertFirstMessageClaimVisible(t, r, implementer)
	r.await("the seeded implementer to hold its Envoy role", 3*time.Minute, func() bool {
		holder, _, err := r.roleHolder(implementer)
		if err != nil {
			t.Fatalf("control: read the implementer's role holder: %v", err)
		}
		return holder != "" && holder == r.claim(implementer).Session
	})
	assertNoFirstMessageClaim(t, r, tester)
	assertNoFirstMessageClaim(t, r, reviewer)

	r.step("a-retained-envoy-message-starts-the-future-tester", func() {
		r.front.blockRole(tester)
		text := "FIRST-ENVOY-INPUT-" + issue
		for range 2 {
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "first-envoy-"+issue, rigLaunchSession); err != nil {
				t.Fatal(err)
			}
		}
		firstMessageAwaitBlockedStart(t, r, tester)
		r.front.unblockRole(tester)
		firstMessageAwaitInput(t, r, tester, text)
		waitFirstMessageStartSettled(t, r, issue, tester)
		assertOneFirstMessageProcess(t, r, tester)
	})
	r.step("a-real-dispatch-mention-starts-the-future-reviewer", func() {
		// A reviewer reviews only a recorded pull request, and waits for one (INFRA-8837 R1);
		// TestAReviewerFirstMessageWaitsForItsPullRequest proves the wait.
		recordFirstMessagePullRequest(t, r, issue, firstMessageLiveRepository)
		r.front.blockRole(reviewer)
		text := "FIRST-DISPATCH-INPUT-" + issue
		postFirstMessageComment(t, r.scratch.base, issue, reviewer, text)
		firstMessageAwaitBlockedStart(t, r, reviewer)
		r.front.unblockRole(reviewer)
		firstMessageAwaitInput(t, r, reviewer, text)
		waitFirstMessageStartSettled(t, r, issue, reviewer)
		assertOneFirstMessageProcess(t, r, reviewer)
	})
}

// firstMessagePullRequest is the number of the pull request a first-message proof records for its
// issue, so that its reviewer, which reviews only recorded commits (INFRA-8837 R1), can start.
const firstMessagePullRequest = 86

// firstMessageRepository is the repository a first-message proof's issue is on, as its GitHub
// stand-in answers it: its default branch, the commit that branch and the pull request's base
// stand at, and the pull request's head.
type firstMessageRepository struct {
	name, branch, base, head string
}

// firstMessageLiveRepository is liveGitHub's repository, whose commits no pane fetches.
var firstMessageLiveRepository = firstMessageRepository{
	name: liveRepo, branch: "main", base: liveBaseSHA, head: "1111111111111111111111111111111111111111",
}

// firstMessagePodRepository is the issue-pod proof's repository as GitHub holds it: the pod clones
// it and fetches the recorded review commits from it, so the base and head are commits it has,
// its master and test branches'.
var firstMessagePodRepository = firstMessageRepository{
	name: burstableLiveRepository.String(), branch: "master",
	base: "7fd1a60b01f91b314f59955a4e4d4e80d8edf11d", head: "b3cbd5bbd7e81436d2eee04537ea2b4c0cad4cdf",
}

// serveFirstMessageGitHub points the rig's daemon at a GitHub stand-in for issue's repository
// repo: it answers the repository-role reads every launch makes (the branch's commit, no role file)
// and GET /pulls/86 for issue's pull request, which a reviewer's launch reads for its base.
// liveRepo is liveGitHub's; another repository, the issue-pod proof's, is answered the same way
// here. Call it before the daemon boots.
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

// answerFirstMessageRepository answers a GET of path in repo as liveGitHub answers liveRepo's:
// the repository with its default branch, every branch at repo.base but issue's at repo.head, no
// role file and an empty tree at any commit, and pull request 86 from issue's branch onto the
// default branch. It says whether path was one of these.
func answerFirstMessageRepository(t *testing.T, w http.ResponseWriter, path, issue string, repo firstMessageRepository) bool {
	rest, ours := strings.CutPrefix(path, "/repos/"+repo.name)
	if !ours {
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

// recordFirstMessagePullRequest records issue's open pull request in repo at repo.head, the one
// serveFirstMessageGitHub answers.
func recordFirstMessagePullRequest(t *testing.T, r *rig, issue string, repo firstMessageRepository) {
	t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue, Repo: repo.name,
			Number: firstMessagePullRequest, Branch: "legion/" + issue, HeadSHA: repo.head,
			State: record.PullRequestOpen, Failing: []string{}})
	}); err != nil {
		t.Fatalf("record %s's pull request: %v", issue, err)
	}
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
		BlockText: "Prove the first message.", State: record.TaskRunning,
		Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}}
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPlan(ctx, tx, version, tasks, steps)
	}); err != nil {
		t.Fatalf("store the task's steps: %v", err)
	}
}

func assertNoFirstMessageClaim(t *testing.T, r *rig, token claim.Token) {
	t.Helper()
	if _, found := firstMessageRecordedClaim(t, r, token); found {
		t.Fatalf("claim %s exists, want none", token)
	}
	holder, _, err := r.roleHolder(token)
	if err != nil || holder != "" {
		t.Fatalf("role holder %s: holder=%q error=%v, want none", token, holder, err)
	}
	if pane := r.rt.current(token); pane != nil {
		t.Fatalf("process for %s: pid %d, want none", token, pane.pid)
	}
}

func assertFirstMessageClaimVisible(t *testing.T, r *rig, token claim.Token) {
	t.Helper()
	if _, found := firstMessageRecordedClaim(t, r, token); !found {
		t.Fatalf("control: seeded claim %s not found, want present", token)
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

func firstMessageAwaitInput(t *testing.T, r *rig, token claim.Token, text string) {
	t.Helper()
	r.await("the original first message in the worker's transcript", 3*time.Minute, func() bool {
		view, found := r.heldClaim(token)
		if !found || view.SessionFile == "" {
			return false
		}
		body, err := os.ReadFile(view.SessionFile)
		if err != nil {
			return false
		}
		first, found := firstMessageWorkInput(body)
		if !found {
			return false
		}
		if !strings.Contains(first, text) {
			t.Fatalf("the first work input of %s was %q, want the message %q", token, first, text)
		}
		return true
	})
}

// firstMessageInputCount is how many of the inputs in token's transcript carry text: the Envoy
// messages and user turns firstMessageWorkInput reads, every one of them, not only the first.
func firstMessageInputCount(t *testing.T, r *rig, token claim.Token, text string) int {
	t.Helper()
	view, found := r.heldClaim(token)
	if !found || view.SessionFile == "" {
		t.Fatalf("read %s's transcript: no claim with a session file", token)
	}
	body, err := os.ReadFile(view.SessionFile)
	if err != nil {
		t.Fatalf("read %s's transcript: %v", token, err)
	}
	count := 0
	for _, line := range bytes.Split(body, []byte("\n")) {
		if input, found := firstMessageWorkInput(line); found && strings.Contains(input, text) {
			count++
		}
	}
	return count
}

func firstMessageWorkInput(body []byte) (string, bool) {
	for _, line := range bytes.Split(body, []byte("\n")) {
		var entry struct {
			Type       string          `json:"type"`
			CustomType string          `json:"customType"`
			Content    json.RawMessage `json:"content"`
			Message    *struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		if entry.Type == "custom_message" && entry.CustomType == "envoy-message" {
			return sessionsText(entry.Content), true
		}
		if entry.Type == "message" && entry.Message != nil && entry.Message.Role == "user" {
			return sessionsText(entry.Message.Content), true
		}
	}
	return "", false
}

func waitFirstMessageStartSettled(t *testing.T, r *rig, issue string, token claim.Token) {
	t.Helper()
	r.await("the first-message start and its replays to finish", 3*time.Minute, func() bool {
		var count int
		err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
			and payload->>'wakeKind' = 'role_message' and payload->>'wakeDetail' = $2`,
			issue, string(token)).Scan(&count)
		if err != nil {
			t.Fatalf("read the first-message starts: %v", err)
		}
		return count == 0
	})
}

func assertOneFirstMessageProcess(t *testing.T, r *rig, token claim.Token) {
	t.Helper()
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	count := 0
	for _, pane := range r.rt.started {
		if pane.spec.Claim == token {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%s started %d processes, want one", token, count)
	}
}

func postFirstMessageComment(t *testing.T, base, issue string, role claim.Token, text string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"body": text, "mentions": []map[string]any{{"target": "role:" + string(role)}}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, base+"/api/v1/issues/"+issue+"/comments", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", "smoke")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post the role mention: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		data, _ := io.ReadAll(res.Body)
		t.Fatalf("post the role mention = %d %s, want 201", res.StatusCode, data)
	}
}
