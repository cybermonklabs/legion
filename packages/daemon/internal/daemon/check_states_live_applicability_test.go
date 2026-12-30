//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const statesApplicabilityGroup = "applicability"

func init() {
	var issues []statesIssueSpec
	for _, row := range []string{"named", "no-branch", "merge-order-first", "merge-order-reverse", "no-interim"} {
		issues = append(issues, statesIssueSpec{row: row, title: "Check applicability " + row, verification: statesApplicabilityVerification})
	}
	registerStatesCase(statesCase{Name: statesApplicabilityGroup, Order: 20, Stack: []string{statesMergeWindowStack, statesLandStack, statesTesterPaneStack},
		Project: "ACME", Repo: "acme/legion", Issues: issues, Pane: (*statesProof).appPaneTarget, Run: (*statesProof).applicability})
}

func (r *statesProof) appPaneTarget() statesPaneTarget {
	issue := r.issues["named"][0]
	number, err := statesAppNumber(issue, 1)
	if err != nil {
		r.t.Fatal(err)
	}
	w := r.windows["acme/legion"]
	head := w.commit(w.base, fmt.Sprintf("%s .a", issue.key), map[string]string{fmt.Sprintf("%s-.a.txt", issue.key): "change\n"})
	return statesPaneTarget{issue: issue, pull: statesPull{id: statesAppPullID(number), number: number, repo: "acme/legion", head: head,
		branch: "legion/" + issue.key + ".a", title: issue.key + ": " + issue.title, body: statesClaim(issue.key), updatedAt: time.Now()}}
}

func statesApplicabilityVerification(issue *statesIssue) string {
	return fmt.Sprintf(`:::check{#k6 when="before_merge" surface="cli" run="check k6" negative_control="The part fails." branches="legion/%s.a"}
The first part passes.
:::

:::check{#k7 when="before_merge" surface="cli" run="check k7" negative_control="The part fails." branches="acme/infra:legion/%s.b"}
The second part passes.
:::

:::check{#k1 when="before_merge" surface="cli" run="check k1" negative_control="The check fails."}
The remaining branches pass.
:::
`, issue.key, issue.key)
}

type statesApplicablePull struct {
	repo   string
	pull   statesPull
	closed bool
}

func (r *statesProof) applicability() {
	started := time.Now()
	defer r.appClose(&statesApplicablePull{repo: r.pane.target.pull.repo, pull: r.pane.target.pull}, false)
	fmt.Printf("== %s\n", statesApplicabilityGroup)
	failed := len(r.failed)
	for _, row := range []struct {
		name string
		run  func()
	}{
		{"named", r.appNamed},
		{"no-branch", r.appNoBranch},
		{"merge-order", r.appMergeOrder},
		{"one-function", r.appOneFunction},
		{"no-interim", r.appNoInterim},
		{"unnamed-gates", r.appUnnamedGates},
	} {
		r.row(row.name, row.run)
	}
	r.current = "tester-completion"
	func() {
		defer func() {
			if failure := recover(); failure != nil {
				if _, ended := failure.(statesRowFailed); !ended {
					panic(failure)
				}
			}
		}()
		r.finishStatesTesterPane()
	}()
	if len(r.failed) != failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesApplicabilityGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesApplicabilityGroup, int(time.Since(started).Seconds()))
}

func statesAppNumber(issue *statesIssue, index int) (int, error) {
	_, number, _ := strings.Cut(issue.key, "-")
	sequence, err := strconv.Atoi(number)
	if err != nil {
		return 0, fmt.Errorf("invalid issue key %q: %w", issue.key, err)
	}
	return 60 + sequence*10 + index - 1, nil
}

func statesAppPullID(number int) int64 { return int64(number) + 20_000_000 }

func (r *statesProof) appFile(row string) *statesIssue {
	issue := &statesIssue{title: "Check applicability " + row, row: row}
	issue.key = r.fileIssue(issue.title, "acme/legion")
	r.startIssue(issue.key, statesApplicabilityVerification(issue))
	return issue
}

func (r *statesProof) appOpen(issue *statesIssue, repo, suffix string, index int) *statesApplicablePull {
	w := r.windows[repo]
	number, err := statesAppNumber(issue, index)
	if err != nil {
		r.fail("issue-number", "%v", err)
	}
	var pull statesPull
	if target := r.pane.target; target.issue == issue && target.pull.repo == repo && target.pull.branch == "legion/"+issue.key+suffix {
		pull = target.pull
	} else {
		head := w.commit(w.base, fmt.Sprintf("%s %s", issue.key, suffix), map[string]string{fmt.Sprintf("%s-%s.txt", issue.key, suffix): "change\n"})
		pull = statesPull{id: statesAppPullID(number), number: number, repo: repo, head: head, branch: "legion/" + issue.key + suffix,
			title: issue.key + ": " + issue.title, body: statesClaim(issue.key), updatedAt: time.Now()}
	}
	w.github.put(rankWindowPull{ID: pull.id, Number: pull.number, Head: pull.head, HeadRef: pull.branch, BaseRef: "main", Title: pull.title, Body: pull.body, ApprovedAt: pull.updatedAt})
	r.github.pull(pull)
	if repo == "acme/infra" {
		link := fmt.Sprintf("https://github.com/%s/pull/%d", repo, pull.number)
		links := make([]map[string]string, 0, len(issue.links)+1)
		for _, existing := range issue.links {
			links = append(links, map[string]string{"url": existing})
		}
		links = append(links, map[string]string{"url": link})
		r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+issue.key, map[string]any{"external_links": links}, http.StatusOK, nil)
		issue.links = append(issue.links, link)
	}
	p := &statesApplicablePull{repo: repo, pull: pull}
	r.appPullEvent("opened", p, false)
	r.listener.post("pull_request_review", map[string]any{
		"action": "submitted", "repository": statesRepository(repo), "pull_request": statesPullObject(pull),
		"review": map[string]any{"id": 100*pull.number + 1, "state": "approved", "commit_id": pull.head,
			"submitted_at": pull.updatedAt.UTC().Format(time.RFC3339Nano), "user": map[string]any{"login": "alice", "type": "User"}},
		"sender": map[string]any{"login": "alice", "type": "User"},
	})
	// An Actions check is not complete evidence without its workflow attempt and completed suite.
	now := time.Now()
	run := statesRun{id: int64(pull.number)*100 + 1, name: statesWindowCIJob, status: "completed", conclusion: "success", startedAt: now, completedAt: now}
	r.github.holds(pull.head, run)
	repository := statesRepository(repo)
	check := checkRunHook("completed", pull, pull.head, run)
	check["repository"] = repository
	jobURL := fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", repo, run.workflowRunID(), run.id)
	check["check_run"].(map[string]any)["html_url"] = jobURL
	check["check_run"].(map[string]any)["details_url"] = jobURL
	r.listener.post("check_run", check)

	workflow := workflowRunHook(pull, pull.head, run)
	workflow["repository"] = repository
	workflowRun := workflow["workflow_run"].(map[string]any)
	workflowRun["repository"] = repository
	workflowRun["head_repository"] = repository
	workflowRun["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, run.workflowRunID())
	r.listener.post("workflow_run", workflow)
	suite := checkSuiteHook(pull, pull.head, run)
	suite["repository"] = repository
	suite["check_suite"].(map[string]any)["repository"] = repository
	r.listener.post("check_suite", suite)
	return p
}

func (r *statesProof) appPullEvent(action string, p *statesApplicablePull, merged bool) {
	pull := statesPullObject(p.pull)
	pull["html_url"] = fmt.Sprintf("https://github.com/%s/pull/%d", p.repo, p.pull.number)
	pull["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	pull["base"] = map[string]any{"ref": "main", "repo": statesRepository(p.repo)}
	pull["head"] = map[string]any{"ref": p.pull.branch, "sha": p.pull.head, "repo": statesRepository(p.repo)}
	if action == "closed" {
		pull["state"], pull["merged"] = "closed", merged
		if merged {
			pull["merged_at"] = time.Now().UTC().Format(time.RFC3339Nano)
			pull["merge_commit_sha"] = p.pull.head
		}
	}
	r.listener.post("pull_request", map[string]any{"action": action, "number": p.pull.number, "pull_request": pull,
		"repository": statesRepository(p.repo), "sender": map[string]any{"login": "check-states-author", "type": "User"}})
}

func (r *statesProof) appLandedEvent(repo string, merge statesLandMerge) {
	p := merge.pull
	stored := statesPull{id: p.ID, number: p.Number, repo: repo, head: p.Head, branch: p.HeadRef, title: p.Title, body: p.Body,
		updatedAt: merge.at, state: "closed", merged: true, mergedAt: merge.at, mergeCommit: merge.commit}
	r.github.pull(stored)
	pull := statesPullObject(stored)
	pull["base"] = map[string]any{"ref": "main", "repo": statesRepository(repo)}
	pull["head"] = map[string]any{"ref": p.HeadRef, "sha": p.Head, "repo": statesRepository(repo)}
	r.listener.post("pull_request", map[string]any{"action": "closed", "number": p.Number, "pull_request": pull,
		"repository": statesRepository(repo), "sender": map[string]any{"login": "check-states-author", "type": "User"}})
}

func (r *statesProof) appClose(p *statesApplicablePull, merged bool) {
	if p.closed {
		return
	}
	if r.land != nil {
		if _, landed := r.land.mergedPull(p.repo, p.pull.number); landed {
			p.closed = true
			return
		}
	}
	w := r.windows[p.repo]
	if merged {
		w.git.Run(w.work, "git", "push", "--quiet", "origin", p.pull.head+":refs/heads/main")
		w.base = p.pull.head
		w.github.mu.Lock()
		w.github.base = p.pull.head
		w.github.mu.Unlock()
	}
	w.github.mu.Lock()
	delete(w.github.pulls, p.pull.number)
	w.github.mu.Unlock()
	p.pull.state, p.pull.merged, p.pull.updatedAt = "closed", merged, time.Now()
	if merged {
		p.pull.mergedAt, p.pull.mergeCommit = p.pull.updatedAt, p.pull.head
	}
	r.github.pull(p.pull)
	p.closed = true
	r.appPullEvent("closed", p, merged)
}

func (r *statesProof) appPair(issue *statesIssue) (*statesApplicablePull, *statesApplicablePull) {
	return r.appOpen(issue, "acme/legion", ".a", 1), r.appOpen(issue, "acme/infra", ".b", 2)
}

func (r *statesProof) appWait(assertion string, read func() (bool, string), onTimeout ...func()) {
	var detail string
	if testwait.Holds(statesWait, 200*time.Millisecond, func() bool {
		var ok bool
		ok, detail = read()
		return ok
	}) {
		return
	}
	for _, diagnostic := range onTimeout {
		defer diagnostic()
	}
	r.fail(assertion, "within %s: %s", statesWait, detail)
}

func (r *statesProof) appRequireSet(issue *statesIssue, p *statesApplicablePull, want ...string) {
	r.appWait("stored-set", func() (bool, string) {
		var checks []string
		err := r.dispatchDB.QueryRow(context.Background(), `select checks from check_state_sets where issue_key=$1 and repo=$2 and head_sha=$3`, issue.key, p.repo, p.pull.head).Scan(&checks)
		return err == nil && slices.Equal(checks, want),
			fmt.Sprintf("%s#%d at %s: Dispatch %v (%v), want %v", p.repo, p.pull.number, p.pull.head, checks, err, want)
	})
}

func (r *statesProof) appNoState(issue *statesIssue, p *statesApplicablePull, check string) {
	var exists bool
	err := r.dispatchDB.QueryRow(context.Background(), `select exists(select 1 from check_states where issue_key=$1 and repo=$2 and head_sha=$3 and check_block_id=$4)`, issue.key, p.repo, p.pull.head, check).Scan(&exists)
	if err != nil || exists {
		r.fail("no-foreign-state", "%s#%d has %s: Dispatch %t (%v)", p.repo, p.pull.number, check, exists, err)
	}
}

func (r *statesProof) appResults(issue *statesIssue) dispatch.IssueResults {
	var results dispatch.IssueResults
	r.dispatch.agentGet("/api/v1/issues/"+issue.key+"/results", &results)
	return results
}

func statesAppCheck(results dispatch.IssueResults, id string) (dispatch.CheckBlock, bool) {
	for _, check := range results.Checks {
		if check.BlockID == id {
			return check, true
		}
	}
	return dispatch.CheckBlock{}, false
}

func statesAppHeads(check dispatch.CheckBlock) []string {
	var heads []string
	for _, basis := range check.ComparedWith {
		if basis.Kind == dispatch.CheckBasisPullRequest {
			heads = append(heads, basis.Commit)
		}
	}
	slices.Sort(heads)
	return heads
}

func (r *statesProof) appRequireCompared(issue *statesIssue, id string, want ...string) {
	slices.Sort(want)
	r.appWait("results-compared-heads", func() (bool, string) {
		results := r.appResults(issue)
		check, ok := statesAppCheck(results, id)
		got := statesAppHeads(check)
		if len(want) == 0 {
			return ok && len(got) == 0 && check.PassStands.Reason == dispatch.PassStandsReasonNoPullRequestOnBranches,
				fmt.Sprintf("%s compared %v, reason %q, want no applicable pull requests", id, got, check.PassStands.Reason)
		}
		return ok && slices.Equal(got, want), fmt.Sprintf("%s compared %v, want %v", id, got, want)
	})
}

func (r *statesProof) appRequireAnswers(issue *statesIssue, want map[string]string) {
	r.appWait("named-answers", func() (bool, string) {
		results := r.appResults(issue)
		got := map[string]string{}
		for id := range want {
			check, _ := statesAppCheck(results, id)
			got[id] = check.PassStands.Answer
		}
		return maps.Equal(got, want), fmt.Sprintf("answers %v, want %v", got, want)
	})
}

func (r *statesProof) appRequireMerged(issue *statesIssue, id string, p *statesApplicablePull) {
	r.appWait("merged-head", func() (bool, string) {
		check, found := statesAppCheck(r.appResults(issue), id)
		for _, basis := range check.ComparedWith {
			if found && basis.Commit == p.pull.head && basis.Merged {
				return true, "merged head"
			}
		}
		return false, fmt.Sprintf("%s of %s lacks merged head %s: %+v", id, issue.key, p.pull.head, check.ComparedWith)
	})
}

func (r *statesProof) appResult(issue *statesIssue, check, verdict, head string) string {
	output := r.statesTesterCLI("result", "--issue", issue.key, "--check", check, "--verdict", verdict,
		"--commit", head, "--surface", "cli", "--run", "check "+check, "--observed", "observed "+verdict,
		"--negative-control", "the broken check fails")
	_, after, found := strings.Cut(output, "Result ")
	id, _, _ := strings.Cut(after, ".")
	if !found || len(id) != 36 {
		r.fail("record-result", "dispatch result did not print its result id: %s", output)
	}
	return id
}

func (r *statesProof) appRetract(id string) {
	r.statesTesterCLI("result", "--retract", id, "--reason", "The check is rerun.")
}

func (r *statesProof) appRequireAnswer(issue *statesIssue, id, answer string) {
	r.appWait("result-answer", func() (bool, string) {
		check, found := statesAppCheck(r.appResults(issue), id)
		return found && check.PassStands.Answer == answer && check.PassStands.Reason == "",
			fmt.Sprintf("%s = %+v, want answer %q with no aggregate reason", id, check.PassStands, answer)
	})
}

type statesAppGroup struct {
	ID      string    `json:"id"`
	PassAt  time.Time `json:"pass_at"`
	Mode    string    `json:"mode"`
	BaseSHA string    `json:"base_sha"`
	Waits   string    `json:"waits"`
	Members []struct {
		Number int    `json:"number"`
		Head   string `json:"head"`
	} `json:"members"`
	LeftOut []struct {
		Number int    `json:"number"`
		Head   string `json:"head"`
		Reason string `json:"reason"`
		Check  string `json:"check"`
		Fact   string `json:"fact"`
	} `json:"left_out"`
}

func (r *statesProof) appGroups(repo string) []statesAppGroup {
	var answer struct {
		Groups []statesAppGroup `json:"groups"`
	}
	query := url.Values{"repo": {repo}, "day": {time.Now().UTC().Format("2006-01-02")}}
	r.dispatch.agentGet("/api/v2/merge-bot/groups?"+query.Encode(), &answer)
	return answer.Groups
}

func (r *statesProof) appGroupIDs(repo string) map[string]bool {
	ids := map[string]bool{}
	for _, group := range r.appGroups(repo) {
		ids[group.ID] = true
	}
	return ids
}

func statesAppLeftOutForResults(groups []statesAppGroup, p *statesApplicablePull, since time.Time) bool {
	for _, group := range groups {
		if group.Mode != "land" || group.PassAt.Before(since) {
			continue
		}
		for _, left := range group.LeftOut {
			if left.Number == p.pull.number && left.Head == p.pull.head && left.Reason == "issue_results_not_passed" {
				return true
			}
		}
	}
	return false
}

func (r *statesProof) appRequireGroup(p *statesApplicablePull, before map[string]bool, failing bool) {
	r.appWait("merge-bot-group", func() (bool, string) {
		groups := r.appGroups(p.repo)
		for i := len(groups) - 1; i >= 0; i-- {
			group := groups[i]
			if before[group.ID] {
				continue
			}
			for _, member := range group.Members {
				if member.Number == p.pull.number && member.Head == p.pull.head && !failing {
					return true, "member"
				}
			}
			for _, left := range group.LeftOut {
				if left.Number == p.pull.number && left.Head == p.pull.head && failing && left.Reason == "issue_results_not_passed" {
					return true, left.Reason
				}
			}
		}
		return false, fmt.Sprintf("%s#%d, failing=%t, groups=%+v", p.repo, p.pull.number, failing, groups)
	})
}

func (r *statesProof) appNamed() {
	r.checkStandInPullLifecycle()
	issue := r.issues["named"][0]
	a, b := r.appPair(issue)
	defer r.appClose(b, false)
	c := r.appOpen(issue, "acme/legion", ".b", 3)
	defer r.appClose(c, false)
	r.appRequireSet(issue, a, "k6")
	r.appRequireSet(issue, b, "k7")
	r.appNoState(issue, a, "k7")
	r.appNoState(issue, b, "k6")
	r.appRequireSet(issue, c, "k1")
	r.appNoState(issue, c, "k7")
	r.appRequireCompared(issue, "k6", a.pull.head)
	r.appRequireCompared(issue, "k7", b.pull.head)
}

func (r *statesProof) appNoBranch() {
	issue := r.issues["no-branch"][0]
	a, b := r.appPair(issue)
	defer r.appClose(a, false)
	defer r.appClose(b, false)
	r.appRequireSet(issue, a, "k6")
	r.appRequireSet(issue, b, "k7")
	r.appRequireCompared(issue, "k1")
	r.appResult(issue, "k6", "pass", a.pull.head)
	answers := map[string]string{"k6": dispatch.PassStandsYes, "k7": dispatch.PassStandsNo}
	r.appRequireAnswers(issue, answers)
	c := r.appOpen(issue, "acme/legion", ".other", 3)
	defer r.appClose(c, false)
	r.appRequireSet(issue, c, "k1")
	r.appRequireCompared(issue, "k1", c.pull.head)
	r.appRequireSet(issue, a, "k6")
	r.appRequireSet(issue, b, "k7")
	r.appRequireCompared(issue, "k6", a.pull.head)
	r.appRequireCompared(issue, "k7", b.pull.head)
	r.appRequireAnswers(issue, answers)
	r.appClose(c, false)
	r.appRequireCompared(issue, "k1")
	r.appRequireSet(issue, a, "k6")
	r.appRequireSet(issue, b, "k7")
	r.appRequireCompared(issue, "k6", a.pull.head)
	r.appRequireCompared(issue, "k7", b.pull.head)
	r.appRequireAnswers(issue, answers)
}

func (r *statesProof) appMergeOrder() {
	for _, row := range []struct {
		name    string
		reverse bool
	}{{"merge-order-first", false}, {"merge-order-reverse", true}} {
		issue := r.issues[row.name][0]
		a, b := r.appPair(issue)
		defer r.appClose(a, false)
		defer r.appClose(b, false)
		c := r.appOpen(issue, "acme/legion", ".other", 3)
		defer r.appClose(c, false)
		r.appRequireSet(issue, a, "k6")
		r.appRequireSet(issue, b, "k7")
		r.appRequireSet(issue, c, "k1")
		r.appResult(issue, "k6", "pass", a.pull.head)
		r.appResult(issue, "k7", "pass", b.pull.head)
		r.appResult(issue, "k1", "pass", c.pull.head)
		r.appRequireAnswer(issue, "k6", dispatch.PassStandsYes)
		r.appRequireAnswer(issue, "k7", dispatch.PassStandsYes)
		r.appRequireCompared(issue, "k1", c.pull.head)
		r.appRequireAnswer(issue, "k1", dispatch.PassStandsYes)
		first, second := a, b
		if row.reverse {
			first, second = b, a
		}
		for _, pull := range []*statesApplicablePull{first, second} {
			r.appClose(pull, true)
			id := "k6"
			if pull == b {
				id = "k7"
			}
			r.appRequireMerged(issue, id, pull)
			r.appRequireCompared(issue, "k6", a.pull.head)
			r.appRequireCompared(issue, "k7", b.pull.head)
			r.appRequireAnswer(issue, "k6", dispatch.PassStandsYes)
			r.appRequireAnswer(issue, "k7", dispatch.PassStandsYes)
			r.appRequireCompared(issue, "k1", c.pull.head)
			r.appRequireAnswer(issue, "k1", dispatch.PassStandsYes)
		}
	}
}

func (r *statesProof) statesDaemonClient(assertion string) *dispatch.HTTPClient {
	cfg := config.Config{Project: r.cfg.Project, DispatchURL: r.dispatch.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(r.t.Context(), cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		r.fail(assertion, "authenticate the daemon to scratch Dispatch: %v", err)
	}
	return daemonDispatchClient(cfg, transport, "", quietLogger())
}

func (r *statesProof) appAccept(issue *statesIssue, pulls ...*statesApplicablePull) {
	c := &statesPublishedRun{statesProof: r, client: r.statesDaemonClient("acceptance-fixture")}
	team := uuid.NewString()
	var tasks []dispatch.WorkflowTask
	for i, pull := range pulls {
		work, review := statesAppTasks(i)
		// A plan binds a pull request only in the issue's own repository, so each report names its own instead.
		tasks = append(tasks,
			dispatch.WorkflowTask{ID: work, Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{},
				Merges: new(true), Repository: pull.repo},
			dispatch.WorkflowTask{ID: review, Role: "reviewer", Type: "review", Agent: "reviewer", Needs: []string{work},
				Attests: []string{work}, Merges: new(false), Repository: pull.repo})
	}
	if _, err := c.client.PutTaskPlan(r.t.Context(), issue.key, workflow.PlanID(issue.key, 1),
		dispatch.TaskPlanWrite{Generation: 1, Source: "default", Group: "owner", Tasks: tasks}); err != nil {
		r.fail("acceptance-fixture", "write the plan of %s: %v", issue.key, err)
	}
	if err := c.client.PutDesignGates(r.t.Context(), issue.key, nil, new(true)); err != nil {
		r.fail("acceptance-fixture", "open the design gate of %s: %v", issue.key, err)
	}
	for i, pull := range pulls {
		work, review := statesAppTasks(i)
		c.complete(&statesPublishedIssue{statesIssue: issue, team: team, pull: pull.pull}, work, review)
	}
}

func statesAppTasks(index int) (work, review string) {
	return fmt.Sprintf("work-%d", index+1), fmt.Sprintf("review-%d", index+1)
}

func (r *statesProof) appOneFunction() {
	issue := r.appFile("one-function")
	a, b := r.appPair(issue)
	defer r.appClose(a, false)
	defer r.appClose(b, false)
	c := r.appOpen(issue, "acme/legion", ".other", 3)
	defer r.appClose(c, false)
	r.appRequireSet(issue, a, "k6")
	r.appRequireSet(issue, b, "k7")
	r.appRequireSet(issue, c, "k1")
	r.appRequireCompared(issue, "k6", a.pull.head)
	r.appRequireCompared(issue, "k7", b.pull.head)
	r.appRequireCompared(issue, "k1", c.pull.head)
	r.appAccept(issue, a, b, c)
	before := map[string]map[string]bool{a.repo: r.appGroupIDs(a.repo), b.repo: r.appGroupIDs(b.repo)}
	aID := r.appResult(issue, "k6", "pass", a.pull.head)
	bID := r.appResult(issue, "k7", "pass", b.pull.head)
	r.appResult(issue, "k1", "pass", c.pull.head)
	r.appRequireGroup(a, before[a.repo], false)
	r.appRequireGroup(b, before[b.repo], false)
	r.appRequireGroup(c, before[c.repo], false)
	for _, item := range []struct {
		pull *statesApplicablePull
		id   string
	}{{a, aID}, {b, bID}} {
		prior := r.appGroupIDs(item.pull.repo)
		r.appRetract(item.id)
		r.appRequireGroup(item.pull, prior, true)
	}
}

func (r *statesProof) appNoInterim() {
	issue := r.issues["no-interim"][0]
	a, b := r.appPair(issue)
	defer r.appClose(a, false)
	defer r.appClose(b, false)
	c := r.appOpen(issue, "acme/legion", ".other", 3)
	defer r.appClose(c, false)
	r.appRequireSet(issue, c, "k1")
	r.appRequireCompared(issue, "k1", c.pull.head)
	r.appRequireAnswer(issue, "k1", dispatch.PassStandsNo)
	check, ok := statesAppCheck(r.appResults(issue), "k1")
	if !ok || len(check.PassStands.Subjects) != 1 ||
		check.PassStands.Subjects[0].Basis.Commit != c.pull.head ||
		check.PassStands.Subjects[0].Answer != dispatch.PassStandsNo ||
		check.PassStands.Subjects[0].Reason != dispatch.PassStandsReasonNoResult {
		r.fail("no-result", "k1 at %s = %+v, want its subject to be no for no_result", c.pull.head, check.PassStands)
	}
}

func (r *statesProof) appUnnamedGates() {
	issue := r.appFile("unnamed-gates")
	a, b := r.appPair(issue)
	c := r.appOpen(issue, "acme/legion", ".other", 3)
	d := r.appOpen(issue, "acme/infra", ".other", 4)
	defer r.appClose(a, false)
	defer r.appClose(b, false)
	defer r.appClose(c, false)
	defer r.appClose(d, false)
	r.appRequireSet(issue, a, "k6")
	r.appRequireSet(issue, b, "k7")
	r.appAccept(issue, a, b, c, d)
	before := map[string]map[string]bool{a.repo: r.appGroupIDs(a.repo), b.repo: r.appGroupIDs(b.repo)}
	r.appResult(issue, "k6", "pass", a.pull.head)
	r.appResult(issue, "k7", "pass", b.pull.head)
	var passes []string
	for _, pull := range []*statesApplicablePull{c, d} {
		passes = append(passes, r.appResult(issue, "k1", "pass", pull.pull.head))
	}
	// Missing task evidence leaves a pull request out for the same reason as a failed check, so each is ready first.
	r.appRequireGroup(c, before[c.repo], false)
	r.appRequireGroup(d, before[d.repo], false)
	for _, pass := range passes {
		r.appRetract(pass)
	}
	r.appResult(issue, "k1", "fail", c.pull.head)
	r.appResult(issue, "k1", "fail", d.pull.head)
	r.appRequireGroup(a, before[a.repo], false)
	r.appRequireGroup(b, before[b.repo], false)
	r.appStartLand()
	afterNamed := map[string]time.Time{}
	r.appWait("named-merged", func() (bool, string) {
		for _, pull := range []*statesApplicablePull{c, d} {
			if merge, landed := r.land.mergedPull(pull.repo, pull.pull.number); landed {
				r.fail("unnamed-merged", "%s#%d merged as %s despite its failing k1", pull.repo, pull.pull.number, merge.commit)
			}
		}
		ma, landedA := r.land.mergedPull(a.repo, a.pull.number)
		mb, landedB := r.land.mergedPull(b.repo, b.pull.number)
		if landedA && landedB {
			afterNamed[a.repo], afterNamed[b.repo] = ma.at, mb.at
		}
		return landedA && landedB, fmt.Sprintf("named pull requests: %s#%d=%+v, %s#%d=%+v", a.repo, a.pull.number, ma, b.repo, b.pull.number, mb)
	}, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var open *bool
		var present bool
		err := r.dispatchDB.QueryRow(ctx, `select open, open_present from design_gate_publications where issue=$1`, issue.key).Scan(&open, &present)
		if err != nil {
			fmt.Printf("   %s design gate unread: %v\n", issue.key, err)
		} else {
			value := "null"
			if open != nil {
				value = strconv.FormatBool(*open)
			}
			fmt.Printf("   %s design gate: open=%s open_present=%t\n", issue.key, value, present)
		}
		fmt.Printf("   %s groups: %+v\n", a.repo, r.appGroups(a.repo))
		fmt.Printf("   %s groups: %+v\n", b.repo, r.appGroups(b.repo))
	})
	r.appWait("unnamed-held-after-merges", func() (bool, string) {
		for _, pull := range []*statesApplicablePull{c, d} {
			if merge, landed := r.land.mergedPull(pull.repo, pull.pull.number); landed {
				r.fail("unnamed-merged", "%s#%d merged as %s despite its failing k1", pull.repo, pull.pull.number, merge.commit)
			}
		}
		first, second := r.appGroups(c.repo), r.appGroups(d.repo)
		return statesAppLeftOutForResults(first, c, afterNamed[c.repo]) && statesAppLeftOutForResults(second, d, afterNamed[d.repo]),
			fmt.Sprintf("after the named merges: %s groups %+v; %s groups %+v", c.repo, first, d.repo, second)
	})
}
