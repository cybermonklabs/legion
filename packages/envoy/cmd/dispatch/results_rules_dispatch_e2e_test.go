//go:build e2e

package main

// What a result-rule test (results_rules_*_e2e_test.go) does at Dispatch, and what it reads there:
// this checkout's dispatch command (rulesCLIRun), the architecture sources it syncs, the projects,
// issues and pull request heads it writes, a check as dispatch results and the results route read
// it (rulesCheck) and as the check states settler stores it (storedState), and what a test requires
// of a check it read (requireCI, requireDetail, requireDerived, and the ambiguous rows'
// ambiguousRequireTwoJobs and ambiguousRequireGap).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rulesCLIRun is one run of the dispatch command: its exit code and what it wrote to each stream.
type rulesCLIRun struct {
	code           int
	stdout, stderr string
}

// said is everything the run wrote, stdout then stderr.
func (r rulesCLIRun) said() string { return strings.TrimSpace(r.stdout + "\n" + r.stderr) }

// dispatch is dispatchAt the server's own process.
func (s *rulesServer) dispatch(t *testing.T, args ...string) rulesCLIRun {
	t.Helper()
	return s.dispatchAt(t, s.process, args...)
}

// dispatchAt runs this checkout's dispatch command with args against process (runDispatch), and
// logs what it said.
func (s *rulesServer) dispatchAt(t *testing.T, process *dispatchProcess, args ...string) rulesCLIRun {
	t.Helper()
	run, err := s.runDispatch(testwait.Context(t), t.TempDir(), process, args...)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("dispatch %s: exit %d:\n%s", strings.Join(args, " "), run.code, run.said())
	return run
}

// runDispatch runs this checkout's dispatch command with args against process, as rulesSession
// on the shared agent token, in home, which keeps no transpiler cache. It touches no test, so a
// goroutine may call it.
func (s *rulesServer) runDispatch(ctx context.Context, home string, process *dispatchProcess, args ...string) (rulesCLIRun, error) {
	cmd := exec.CommandContext(ctx, s.bun, append([]string{s.cli}, args...)...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
		"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + rulesSession,
		"DISPATCH_URL=" + process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if cmd.ProcessState == nil {
		return rulesCLIRun{}, fmt.Errorf("dispatch %s did not run: %w", strings.Join(args, " "), err)
	}
	return rulesCLIRun{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}, nil
}

// sync is syncRepo of rulesRepo's main.
func (s *rulesServer) sync(t *testing.T, project, commit string) {
	t.Helper()
	s.syncRepo(t, project, rulesRepo, "main", commit)
}

// syncRepo runs `dispatch architecture-sync` of project, whose one source imports repo's branch,
// and fails the test unless it synced commit.
func (s *rulesServer) syncRepo(t *testing.T, project, repo, branch, commit string) {
	t.Helper()
	run := s.dispatch(t, "architecture-sync", "--project", project)
	if want := fmt.Sprintf("Synced %s architecture from %s@%s: commit %s", project, repo, branch, commit); run.code != 0 || !strings.Contains(run.stdout, want) {
		t.Fatalf("dispatch architecture-sync exited %d, want 0 and %q:\n%s", run.code, want, run.said())
	}
}

// importFrom is importRepo of rulesRepo's main.
func (s *rulesServer) importFrom(t *testing.T, project string) {
	t.Helper()
	s.importRepo(t, project, rulesRepo, "main")
}

// importRepo makes repo's branch an architecture source of project. The test points that branch at
// a commit first (rulesGitHub.setBranchOf), since the save reads it.
func (s *rulesServer) importRepo(t *testing.T, project, repo, branch string) {
	t.Helper()
	s.process.call(t, http.MethodPut, "/api/v1/projects/"+project+"/architecture-sources/"+repo, `{"branch":"`+branch+`"}`, http.StatusOK)
}

// rulesResult is one result of a check as these tests read it.
type rulesResult struct {
	ID              string `json:"id"`
	IssueKey        string `json:"issue_key"`
	Verdict         string `json:"verdict"`
	NegativeControl string `json:"negative_control"`
	Actor           struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
}

// rulesCheck is one check of a results answer as these tests read it: its block id, its repo
// (nil where the answer carries none), its ci member, its results, and the subjects of its
// pass_stands, one for each head it is read at (rulesSubjectState).
type rulesCheck struct {
	BlockID    string         `json:"block_id"`
	Repo       *string        `json:"repo"`
	CI         *model.CheckCI `json:"ci"`
	Results    []rulesResult  `json:"results"`
	PassStands struct {
		Subjects []model.PassStandsSubject `json:"subjects"`
	} `json:"pass_stands"`
}

// rulesCheckState is a check's state at one head: its answer, the reason, the roles whose results
// count there and its ci case, as the check states settler stores it (storedState) and as the
// subject of a results answer's pass_stands at that head gives it (rulesSubjectState).
type rulesCheckState struct {
	Answer, Reason, CICase string
	Roles                  []string
}

// equal says whether s and other name one state, their roles in any order.
func (s rulesCheckState) equal(other rulesCheckState) bool {
	sorted := func(roles []string) []string { return slices.Sorted(slices.Values(roles)) }
	return s.Answer == other.Answer && s.Reason == other.Reason && s.CICase == other.CICase &&
		slices.Equal(sorted(s.Roles), sorted(other.Roles))
}

// rulesSubjectState is the state of check at head, the subject of its pass_stands whose basis
// names that commit, and false where none does.
func rulesSubjectState(check rulesCheck, head string) (rulesCheckState, bool) {
	for _, subject := range check.PassStands.Subjects {
		if subject.Basis.Commit != head {
			continue
		}
		state := rulesCheckState{Answer: subject.Answer, Reason: subject.Reason, Roles: subject.Roles}
		if subject.CI != nil {
			state.CICase = subject.CI.Case
		}
		return state, true
	}
	return rulesCheckState{}, false
}

// storedState is the state of check of issue at head of repo, whose name it compares without
// case, as the check states settler last stored it, and false where it stored none.
func (s *rulesServer) storedState(t *testing.T, issue, repo, head, check string) (rulesCheckState, bool) {
	t.Helper()
	var state rulesCheckState
	err := s.database.Pool.QueryRow(t.Context(), `select state, reason, ci_case, roles from check_states
		where issue_key = $1 and lower(repo) = lower($2) and head_sha = $3 and check_block_id = $4`,
		issue, repo, head, check).Scan(&state.Answer, &state.Reason, &state.CICase, &state.Roles)
	if errors.Is(err, pgx.ErrNoRows) {
		return rulesCheckState{}, false
	}
	if err != nil {
		t.Fatalf("read the stored state of %s of %s at %s: %v", check, issue, head, err)
	}
	return state, true
}

// rulesStateWant is the state Want the check states settler is to store for Check of Issue at Head
// of Repo.
type rulesStateWant struct {
	Issue, Repo, Head, Check string
	Want                     rulesCheckState
}

// requireStoredStates waits, until testwait's give-up at the test binary's deadline, for the
// settler to store each of wants, and fails the test naming each it has not, with what it stored.
func (s *rulesServer) requireStoredStates(t *testing.T, wants ...rulesStateWant) {
	t.Helper()
	unmet := testwait.Until(t, "the check states settler to store each state the test wants", func() ([]string, bool) {
		var unmet []string
		for _, want := range wants {
			stored, found := s.storedState(t, want.Issue, want.Repo, want.Head, want.Check)
			if !found || !stored.equal(want.Want) {
				unmet = append(unmet, fmt.Sprintf("%s of %s at %s: stored %+v (found %t), want %+v", want.Check, want.Issue, want.Head, stored, found, want.Want))
			}
		}
		return unmet, len(unmet) == 0
	})
	for _, line := range unmet {
		t.Errorf("the stored state of %s", line)
	}
}

// rulesReadWant is the state the check states settler is to store for read, a check of issue as a
// results answer gave it, at head of repo: the state of its pass_stands subject there
// (rulesSubjectState). It fails the test where read names no subject at head.
func rulesReadWant(t *testing.T, issue, repo, head string, read rulesCheck) rulesStateWant {
	t.Helper()
	state, found := rulesSubjectState(read, head)
	if !found {
		t.Errorf("check %s of %s names no pass_stands subject at %s: %+v", read.BlockID, issue, head, read.PassStands.Subjects)
	}
	return rulesStateWant{Issue: issue, Repo: repo, Head: head, Check: read.BlockID, Want: state}
}

// requireStoredAsRead fails the test unless the check states settler stores for check of issue at
// head of repo the state dispatch results reads it at there (rulesReadWant).
func (s *rulesServer) requireStoredAsRead(t *testing.T, issue, repo, head, check string) {
	t.Helper()
	s.requireStoredStates(t, rulesReadWant(t, issue, repo, head, s.results(t, issue, check, "")))
}

// rulesChecks decodes the checks of a results answer, body, which holds them under list, and
// answers the one whose block id is id, failing the test where it holds none.
func rulesChecks(t *testing.T, body, list, id string) rulesCheck {
	t.Helper()
	var answer map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the results answer: %v:\n%s", err, body)
	}
	var checks []rulesCheck
	if err := json.Unmarshal(answer[list], &checks); err != nil {
		t.Fatalf("decode the %s of the results answer: %v:\n%s", list, err, body)
	}
	for _, check := range checks {
		if check.BlockID == id {
			return check
		}
	}
	t.Fatalf("the results answer holds no check %s:\n%s", id, body)
	return rulesCheck{}
}

// results is check id of issue as `dispatch results --issue <issue> --json` reads it, with --at
// at where at is not empty.
func (s *rulesServer) results(t *testing.T, issue, id, at string) rulesCheck {
	t.Helper()
	args := []string{"results", "--issue", issue, "--json"}
	if at != "" {
		args = append(args, "--at", at)
	}
	run := s.dispatch(t, args...)
	if run.code != 0 {
		t.Fatalf("dispatch %s exited %d:\n%s", strings.Join(args, " "), run.code, run.said())
	}
	return rulesChecks(t, run.stdout, "checks", id)
}

// storedResults is check id of issue as GET /api/v1/issues/{issue}/results answers the test's
// person, for a step that reads what a write stored.
func (s *rulesServer) storedResults(t *testing.T, issue, id string) rulesCheck {
	t.Helper()
	return rulesChecks(t, string(s.process.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", "", http.StatusOK)), "checks", id)
}

// project creates project key and, where repo is not empty, names repo its default repository.
func (s *rulesServer) project(t *testing.T, key, repo string) {
	t.Helper()
	s.process.createProject(t, key, "Results rules "+key)
	if repo != "" {
		s.process.call(t, http.MethodPut, "/api/v1/projects/"+key+"/default-repository", encodedBody(t, map[string]string{"repo": repo}), http.StatusOK)
	}
}

// issue is issueUnder with no parent.
func (s *rulesServer) issue(t *testing.T, project, title, repo, verification string) string {
	t.Helper()
	return s.issueUnder(t, project, title, repo, "", verification)
}

// issueUnder creates an issue of project titled title, whose own repository is repo where repo is
// not empty, under parent where parent is not empty, with verification as its Verification
// document, and answers its key.
func (s *rulesServer) issueUnder(t *testing.T, project, title, repo, parent, verification string) string {
	t.Helper()
	fields := map[string]any{"project": project, "title": title, "spec": "A spec of " + title + ".\n", "force": true}
	if repo != "" {
		fields["repo"] = repo
	}
	if parent != "" {
		fields["parent"] = parent
	}
	var created struct {
		Key string `json:"key"`
	}
	answer := s.process.call(t, http.MethodPost, "/api/v1/issues", encodedBody(t, fields), http.StatusCreated)
	if err := json.Unmarshal(answer, &created); err != nil || created.Key == "" {
		t.Fatalf("create issue %q: %v: %s", title, err, answer)
	}
	s.process.call(t, http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts",
		encodedBody(t, map[string]string{"name": "verification.md", "content": verification}), http.StatusCreated)
	return created.Key
}

// rulesCheckBlock is check block id with words and attributes, each attribute followed by a
// space, as markdown writes it, naming rulesNegativeControl.
func rulesCheckBlock(id, attributes, words string) string {
	return fmt.Sprintf(":::check{#%s %snegative_control=%q}\n%s\n:::\n\n", id, attributes, rulesNegativeControl, words)
}

// openPullRequest is openPullRequestAt now.
func (s *rulesServer) openPullRequest(t *testing.T, issue, repo string, number int, head string) {
	t.Helper()
	s.openPullRequestAt(t, issue, repo, number, head, time.Now())
}

// openPullRequestAt hands the server the event the Envoy listener publishes for a webhook of pull
// request number of repo, opened at head, titled after issue and updated at updatedAt
// (publishGitHubEvent), once Dispatch's delivery intake holds its durable, and waits for the head
// row the intake writes from it, attributed to issue, whose event_at is updatedAt to the second.
// Dispatch serves no webhook route of its own: a pull request's head reaches it as this event,
// through NATS. A test whose CI reconcile pass takes the head up dates it back past
// cireconcile.UnreadGrace.
func (s *rulesServer) openPullRequestAt(t *testing.T, issue, repo string, number int, head string, updatedAt time.Time) {
	t.Helper()
	s.publishPullRequest(t, issue, repo, number, head, updatedAt, map[string]string{"action": "opened", "merged": "false", "state": "open"})
	s.waitForHead(t, issue, repo, number, head, "open", updatedAt)
}

// mergedPullRequest hands the server the event the Envoy listener publishes for a webhook of pull
// request number of repo, closed and merged at head, its final head, and waits for the head row
// the intake writes from it in the state merged, attributed to issue. The event's id is its
// subject's (publishGitHubEvent), so NATS drops it where the test published an event of the
// same pull request before.
func (s *rulesServer) mergedPullRequest(t *testing.T, issue, repo string, number int, head string) {
	t.Helper()
	updatedAt := time.Now()
	s.publishPullRequest(t, issue, repo, number, head, updatedAt, map[string]string{
		"action": "closed", "merged": "true", "state": "closed", "merge_commit_sha": rulesObjectID("merge of " + head),
	})
	s.waitForHead(t, issue, repo, number, head, "merged", updatedAt)
}

// publishPullRequest publishes the event of pull request number of repo at head, titled after
// issue and updated at updatedAt, with fields, once Dispatch's delivery intake holds its durable.
func (s *rulesServer) publishPullRequest(t *testing.T, issue, repo string, number int, head string, updatedAt time.Time, fields map[string]string) {
	t.Helper()
	testwait.Eventually(t, "Dispatch's delivery intake to hold its durable", func() bool {
		info, err := s.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound
	})
	owner, name, _ := strings.Cut(repo, "/")
	payload := map[string]string{
		"kind": "pr", "repo": repo,
		"number": strconv.Itoa(number), "title": issue + " the results rules e2e run", "body": "",
		"head_ref": "legion/" + strings.ToLower(issue), "head_repo": repo, "head_sha": head, "base_ref": "main",
		"url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), "updated_at": updatedAt.UTC().Format(time.RFC3339),
	}
	maps.Copy(payload, fields)
	publishGitHubEvent(t, s.publisher, contracts.GithubResourceSubject(owner, name, "pr", strconv.Itoa(number)), payload)
}

// waitForHead waits for the head row of pull request number of repo at head, in state, attributed
// to issue, whose event_at is eventAt to the second.
func (s *rulesServer) waitForHead(t *testing.T, issue, repo string, number int, head, state string, eventAt time.Time) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the %s head row of %s#%d at %s, attributed to %s", state, repo, number, head, issue), func() bool {
		var held bool
		err := s.database.Pool.QueryRow(t.Context(),
			`select exists (select 1 from pull_request_heads where repo = $1 and number = $2 and issue_key = $3 and state = $4
				and head_sha = $5 and event_at = $6)`,
			repo, number, issue, state, head, eventAt.UTC().Truncate(time.Second)).Scan(&held)
		return err == nil && held
	})
}

// requireCI fails the test unless check's ci member reads state for the case ciCase at commit,
// naming the derived result result ("" for none).
func requireCI(t *testing.T, check rulesCheck, state, ciCase, commit, result string) {
	t.Helper()
	if check.CI == nil {
		t.Fatalf("check %s carries no ci member, want %s (%s) at %s", check.BlockID, state, ciCase, commit)
	}
	t.Logf("check %s: ci %s (%s) at %s, result %q: %s", check.BlockID, check.CI.State, check.CI.Case, check.CI.Commit, check.CI.Result, check.CI.Detail)
	if check.CI.State != state || check.CI.Case != ciCase || check.CI.Commit != commit || check.CI.Result != result {
		t.Errorf("check %s reads ci %s (%s) at %s with result %q, want %s (%s) at %s with result %q",
			check.BlockID, check.CI.State, check.CI.Case, check.CI.Commit, check.CI.Result, state, ciCase, commit, result)
	}
}

// requireDetail fails the test unless check's ci detail holds each of parts.
func requireDetail(t *testing.T, check rulesCheck, parts ...string) {
	t.Helper()
	if check.CI == nil {
		return
	}
	for _, part := range parts {
		if !strings.Contains(check.CI.Detail, part) {
			t.Errorf("check %s's detail %q does not name %q", check.BlockID, check.CI.Detail, part)
		}
	}
}

// requireDerived fails the test unless check holds id, the result derived from a run or runs at a
// head, with verdict, named after the App whose slug is app. A check read at two heads holds the
// result derived at each of them.
func requireDerived(t *testing.T, check rulesCheck, id, verdict, app string) {
	t.Helper()
	for _, result := range check.Results {
		if result.ID != id {
			continue
		}
		if result.Verdict != verdict || result.Actor.ID != app {
			t.Errorf("check %s's result %s is a %s by %s %s, want a %s by %s", check.BlockID, id, result.Verdict,
				result.Actor.Kind, result.Actor.ID, verdict, app)
		}
		return
	}
	t.Errorf("check %s holds %+v, want among them the result %s", check.BlockID, check.Results, id)
}

// ambiguousResultOf is the id of the result run derives where it decides a check.
func ambiguousResultOf(run map[string]any) string {
	return "ci-run:" + fmt.Sprint(run["id"])
}

// ambiguousID is run's id, as a detail names it.
func ambiguousID(run map[string]any) string {
	return fmt.Sprint(run["id"])
}

// ambiguousURLs is the URL of each of runs, as a detail names a run.
func ambiguousURLs(runs ...map[string]any) []string {
	urls := make([]string, len(runs))
	for index, run := range runs {
		urls[index] = fmt.Sprint(run["html_url"])
	}
	return urls
}

// ambiguousRequireOffer fails the test unless check's detail says that the repository's
// .dispatch/ci-checks.yaml can name the workflow where offered, and holds no such offer where not:
// runs that stand in one suite are of one workflow, which no workflows entry chooses between.
func ambiguousRequireOffer(t *testing.T, check rulesCheck, offered bool) {
	t.Helper()
	if check.CI == nil {
		return
	}
	if holds := strings.Contains(check.CI.Detail, "ci-checks.yaml"); holds != offered {
		t.Errorf("check %s's detail %q offers a workflows entry of ci-checks.yaml: %t, want %t", check.BlockID, check.CI.Detail, holds, offered)
	}
}

// ambiguousRequireTwoJobs fails the test unless check reads ambiguous at head with a detail that
// names each of runs, the runs of a suite that holds two jobs of the name, and each of attempts,
// the attempts they belong to, says how to recover (give the jobs distinct names, or push a new
// head), and offers no workflows entry.
func ambiguousRequireTwoJobs(t *testing.T, check rulesCheck, head string, attempts []int, runs ...map[string]any) {
	t.Helper()
	requireCI(t, check, "no_result", "ambiguous", head, "")
	requireDetail(t, check, ambiguousURLs(runs...)...)
	for _, attempt := range attempts {
		requireDetail(t, check, fmt.Sprintf("attempt %d", attempt))
	}
	requireDetail(t, check, "distinct names", "new head")
	ambiguousRequireOffer(t, check, false)
}

// ambiguousRequireNone fails the test unless check holds no result.
func ambiguousRequireNone(t *testing.T, check rulesCheck) {
	t.Helper()
	if len(check.Results) != 0 {
		t.Errorf("check %s holds %+v, want no result", check.BlockID, check.Results)
	}
}

// ambiguousRequireGap fails the test unless check reads unread for read_failed at head, with no
// result, and a detail that names suite, the check suite a gap of Dispatch's CI record is of, and
// holds words, the gap's own words (cievents.Gap's words).
func ambiguousRequireGap(t *testing.T, check rulesCheck, head string, suite int64, words string) {
	t.Helper()
	requireCI(t, check, "unread", "read_failed", head, "")
	requireDetail(t, check, strconv.FormatInt(suite, 10), words)
	ambiguousRequireNone(t, check)
}

// The words of the record's gaps these rows read (cievents.Gap's words).
const (
	ambiguousSuiteRunning = "has not completed"
	ambiguousNoWorkflow   = "no workflow run"
	ambiguousAttemptHole  = "lacks an attempt"
	ambiguousSuiteShort   = "counts more runs"
)
