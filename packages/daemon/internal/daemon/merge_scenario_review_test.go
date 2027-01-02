package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const missingReviewReason = "At least 1 approving review is required by reviewers with write access."

// repositoryReview is the GitHub rule of the merge scenario's default branch that asks for one
// approving review at the pull request's head. An agent approves on its own route, in the agent's
// name; the protected stand-in refuses a merge while no approval stands at the head it merges.
type repositoryReview struct {
	s         *mergeScenario
	url       string
	mu        sync.Mutex
	approvals map[int][]gitHubApproval
}

type gitHubApproval struct {
	agent, head string
}

func requireRepositoryReview(s *mergeScenario) *repositoryReview {
	t := s.t
	t.Helper()
	g := &repositoryReview{s: s, approvals: map[int][]gitHubApproval{}}
	route := regexp.MustCompile("^/repos/" + regexp.QuoteMeta(liveRepo) + "/pulls/([0-9]+)/reviews$")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		matched := route.FindStringSubmatch(req.URL.Path)
		var body struct {
			CommitID string `json:"commit_id"`
			Event    string `json:"event"`
		}
		if req.Method != http.MethodPost || matched == nil || json.NewDecoder(req.Body).Decode(&body) != nil || body.Event != "APPROVE" || body.CommitID == "" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		number, _ := strconv.Atoi(matched[1])
		agent := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer agent-of-")
		g.mu.Lock()
		g.approvals[number] = append(g.approvals[number], gitHubApproval{agent: agent, head: body.CommitID})
		g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "APPROVED", "commit_id": body.CommitID, "user": map[string]string{"login": agent}})
	}))
	t.Cleanup(server.Close)
	g.url = server.URL
	s.github.refuse = func(number int, head string) (int, string) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if slices.ContainsFunc(g.approvals[number], func(a gitHubApproval) bool { return a.head == head }) {
			return 0, ""
		}
		return http.StatusMethodNotAllowed, missingReviewReason
	}
	return g
}

func (g *repositoryReview) approve(agent string, number int, head string) {
	t := g.s.t
	t.Helper()
	encoded, err := json.Marshal(map[string]string{"commit_id": head, "event": "APPROVE", "body": "Approved."})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fmt.Sprintf("%s/repos/%s/pulls/%d/reviews", g.url, liveRepo, number), strings.NewReader(string(encoded)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer agent-of-"+agent)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("%s's approval of #%d at %s = %d, want 200", agent, number, head, response.StatusCode)
	}
}

// readiness records what GitHub says of the pull request's review at its head, as the provider's
// mirror that Dispatch reads: review is REVIEW_REQUIRED or APPROVED.
func (g *repositoryReview) readiness(number int, head, review string) {
	t := g.s.t
	t.Helper()
	db := g.s.provider
	var repositoryID, pullID int64
	if err := db.QueryRow(t.Context(), `select pull_repository_id, pull_request_id from pull_request_heads where repo = $1 and number = $2`,
		liveRepo, number).Scan(&repositoryID, &pullID); err != nil {
		t.Fatalf("read the provider ids of #%d: %v", number, err)
	}
	base := g.s.r.repo.Head(t, "main")
	for _, statement := range []string{
		`insert into workflow_task_readiness_repositories (repo) values ($1) on conflict do nothing`,
		`insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values ($1, 'main', $2, now())
			on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at`,
	} {
		args := []any{liveRepo}
		if strings.Contains(statement, "$2") {
			args = append(args, base)
		}
		if _, err := db.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("record the readiness of %s: %v", liveRepo, err)
		}
	}
	facts := `jsonb_build_object('head', $3::text, 'base_ref', 'main', 'base', $4::text, 'conflict', 'MERGEABLE', 'review', $5::text,
		'open_review_requests', 0, 'read_at', clock_timestamp(), 'repository_id', $6::bigint, 'pull_id', $7::bigint)`
	if review == "APPROVED" {
		facts += ` || jsonb_build_object('head_approvals', 1, 'all_approvals_current', true, 'rules', jsonb_build_object('ref', 'main',
			'required', '[]'::jsonb, 'checks', jsonb_build_object('read', true), 'reviews', jsonb_build_object('approvals', 1)))`
	}
	if _, err := db.Exec(t.Context(), `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		values ($1, $2, $3, `+facts+`) on conflict (repo, number) do update set head_sha = excluded.head_sha, github_readiness = excluded.github_readiness`,
		liveRepo, number, head, base, review, repositoryID, pullID); err != nil {
		t.Fatalf("record GitHub's review %s of #%d at %s: %v", review, number, head, err)
	}
	want := report.GitHubReadinessNo
	if review == "APPROVED" {
		want = report.GitHubReadinessYes
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to read GitHub's review %s of #%d", review, number), func() bool {
		return slices.ContainsFunc(g.s.view().PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Number == number && p.GitHubReadiness != nil && p.GitHubReadiness.State == want && p.GitHubReadiness.Head == head
		})
	})
}

func (s *mergeScenario) selectMarkdown(markdown string) string {
	t := s.t
	t.Helper()
	artifact := s.r.document("plan.md", markdown)
	if status, body := s.r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("select the scenario plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(s.r)
	return artifact
}

func (s *mergeScenario) selectVersion(artifact string, version int, markdown string) {
	t := s.t
	t.Helper()
	var published struct {
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	s.r.person(http.MethodPost, "/api/v1/issues/"+s.r.key+"/artifacts", map[string]any{"name": "plan.md", "content": markdown,
		"precondition": map[string]string{"document": s.r.live(artifact).Token}}, http.StatusCreated, &published)
	if published.Version.Number != version {
		t.Fatalf("the plan's new text is version %d, want %d", published.Version.Number, version)
	}
	if status, body := s.r.registerPlan(artifact, version); status != http.StatusOK {
		t.Fatalf("select version %d of the scenario plan = %d %s, want 200", version, status, body)
	}
	if selected := s.view().Plan; selected == nil || selected.Version == nil || *selected.Version != version {
		t.Fatalf("version %d of the plan did not take effect: %+v", version, selected)
	}
}

// TestTheMergeScenarioHoldsAMissingRepositoryReviewForAnAddedReviewer runs work and its independent
// test under a repository rule that asks for an approving GitHub review, which no task of the plan
// gives. The protected stand-in refuses the merger's write for the missing review, Dispatch refuses
// the merger's return of the work, and the merger's reason reaches the architect's role. The next
// plan version adds a reviewer, which reviews the same pull request at its head and approves it on
// GitHub; the same merger launch then merges it, and neither the work nor its test runs again.
func TestTheMergeScenarioHoldsAMissingRepositoryReviewForAnAddedReviewer(t *testing.T) {
	t.Parallel()
	s := newMergeScenario(t)
	rule := requireRepositoryReview(s)
	work := fmt.Sprintf(":::plan_task{#work role=\"implementer\" merges=\"true\" workspace=\"worktree\"}\nMake the change of task work.\n:::\n\n"+
		":::plan_task{#test role=\"tester\" attests=%q}\nTest task work on its own.\n:::\n\n", s.refs("work"))
	artifact := s.selectMarkdown(work)

	implementer := s.take("work", claim.RoleImplementer, "")
	head := s.produce("work", implementer, "work.txt")
	pull := s.openPull(s.branchOf(implementer), head)
	reported := s.finish(implementer, head, pull)
	tester := s.take("test", claim.RoleTester, head, pull)
	if tester.placement.Revision != head || tester.placement.PullRequest != pull {
		t.Fatalf("the test first received %s on #%d, want the reported %s on #%d", tester.placement.Revision, tester.placement.PullRequest, head, pull)
	}
	tested := tester.submit(t, s.client, report.Facts{Summary: "The change behaves as the issue asks.", Verdict: "pass", Commit: head, Body: "{}"})
	tester.worker.endTurn()
	requireAttestationResult(t, s.view(), "test", tested)

	rule.readiness(pull, head, "REVIEW_REQUIRED")
	merger := s.mergerOf(implementer, head, pull)
	mergerID := fmt.Sprintf("generated/%s/1/%s", claim.RoleMerger, implementer.saved.Task)
	if status, reason := s.github.write(merger.saved.Session, pull, head); status != http.StatusMethodNotAllowed || reason != missingReviewReason {
		t.Fatalf("the merger's protected write of #%d without a review = %d %s, want 405 %q", pull, status, reason, missingReviewReason)
	}
	unchanged := func(label string) {
		t.Helper()
		view := s.view()
		for task, run := range map[string]string{"work": reported.Run, "test": tested.Run} {
			if slot := typedPlanSlot(t, view, task); slot.Ready || slot.Attempt != run || len(taskAttempts(view, task)) != 1 {
				t.Fatalf("%s: %s runs again or lost its attempt %s: slot %+v, %d attempts", label, task, run, slot, len(taskAttempts(view, task)))
			}
		}
		if !attestationAttempt(t, view, reported.Run).Current || len(view.FailureRounds) != 0 || len(view.CIFailures) != 0 || len(view.Defects) != 0 {
			t.Fatalf("%s: the work was returned: rounds %+v, CI failures %+v, defects %+v", label, view.FailureRounds, view.CIFailures, view.Defects)
		}
		slot, held := typedPlanSlot(t, view, mergerID), attestationAttempt(t, view, merger.start.Run)
		if slot.Attempt != merger.start.Run || held.Report != nil || len(held.Launches) != 1 || held.Launches[0].Retired {
			t.Fatalf("%s: the launched merger did not keep its one launch: slot %+v, attempt %+v", label, slot, held)
		}
		for role, want := range map[claim.Role]int{claim.RoleImplementer: 1, claim.RoleTester: 1, claim.RoleMerger: 1} {
			if got := taskRoleRuntimeStarts(s.r, role); got != want {
				t.Fatalf("%s: the daemon started the %s %d times, want %d", label, role, got, want)
			}
		}
	}

	_, err := merger.send(t, s.client, report.Facts{Summary: "GitHub requires an approving review that no task gives.", Commit: head,
		Verdict: "fail", FailedTasks: []string{"work"}})
	var refused *dispatch.Error
	if !errors.As(err, &refused) || refused.Status != http.StatusConflict || refused.Code != "RUN_REPORT_CONFLICT" || !strings.Contains(refused.Message, "without returning work") {
		t.Fatalf("the merger's return of the work for the missing review = %v, want HTTP 409 RUN_REPORT_CONFLICT without returning work", err)
	}
	unchanged("after the refused return")

	architect := notify.RoleTopicPrefix + string(s.r.worker(claim.RoleArchitect).token)
	told := fmt.Sprintf("GitHub refused the merge of #%d at %s: %s", pull, head, missingReviewReason)
	if status, answer := s.listener.publish(map[string]any{"topic": architect, "message": told, "source": "agent",
		"source_session": merger.saved.Session, "idempotency_key": "missing-review-" + merger.start.Run}); status/100 != 2 {
		t.Fatalf("the merger's message to the architect answered %d %s, want 2xx", status, answer)
	}
	if received := s.listener.publishesTo(architect); !slices.ContainsFunc(received, func(line string) bool { return strings.Contains(line, missingReviewReason) }) {
		t.Fatalf("the architect's role received no reason of the held merge: %q", received)
	}

	s.selectVersion(artifact, 2, work+fmt.Sprintf(":::plan_task{#review role=\"reviewer\" attests=%q}\nReview task work on its own.\n:::\n", s.refs("work")))
	unchanged("after the plan added the reviewer")
	reviewer := s.take("review", claim.RoleReviewer, head, pull)
	if reviewer.placement.Revision != head || reviewer.placement.PullRequest != pull {
		t.Fatalf("the added reviewer received %s on #%d, want the original #%d at %s", reviewer.placement.Revision, reviewer.placement.PullRequest, pull, head)
	}
	rule.approve(reviewer.saved.Session, pull, head)
	rule.readiness(pull, head, "APPROVED")
	reviewed := reviewer.submit(t, s.client, report.Facts{Summary: "Approved the change on GitHub.", Verdict: "pass", Commit: head, Body: "{}"})
	reviewer.worker.endTurn()
	view := s.view()
	requireAttestationResult(t, view, "review", reviewed)
	if !attestationAttempt(t, view, reviewed.Run).PassStands {
		t.Fatalf("the added reviewer's pass does not stand: %+v", attestationAttempt(t, view, reviewed.Run))
	}
	unchanged("after the added reviewer approved")

	merge, _ := s.protectedMerge(merger, head, pull)
	writes := s.github.written()
	if len(writes) != 2 || writes[0].status != http.StatusMethodNotAllowed || writes[1].status != http.StatusOK ||
		writes[0].agent != merger.saved.Session || writes[1].agent != merger.saved.Session || writes[1].number != pull || writes[1].head != head {
		t.Fatalf("the protected writes are %+v, want the one merger's refused write and then its merge of #%d at %s", writes, pull, head)
	}
	view = s.view()
	if !attestationAttempt(t, view, reported.Run).Delivered {
		t.Fatalf("the protected merge %s of the reviewed pull request does not deliver the work: %+v", merge, attestationAttempt(t, view, reported.Run))
	}
	for role, want := range map[claim.Role]int{claim.RoleImplementer: 1, claim.RoleTester: 1, claim.RoleMerger: 1, claim.RoleReviewer: 1} {
		if got := taskRoleRuntimeStarts(s.r, role); got != want {
			t.Fatalf("after the merge the daemon started the %s %d times, want %d", role, got, want)
		}
	}
}
