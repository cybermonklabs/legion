//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const existingContributorRepo = "example-org/contributor"

const existingWait = 20 * time.Second

const existingPoll = 100 * time.Millisecond

func existingBot() map[string]any {
	return map[string]any{"login": "dependabot[bot]", "type": "Bot", "id": 49699333}
}

func existingPerson() map[string]any {
	return map[string]any{"login": "fixture-writer", "type": "User", "id": 43}
}

func existingWorker() map[string]any {
	return map[string]any{"login": "composed-worker", "type": "User", "id": 44}
}

func existingPullURL(repo string, number int) string {
	return "https://github.com/" + repo + "/pull/" + strconv.Itoa(number)
}

type existingRun struct {
	*composedOutside
	listener *statesListener
	starts   []composedWorkerStart
	reports  []report.Receipt
}

func composedExistingPullRequest(t *testing.T) {
	f := newComposedOutside(t, "existing-pr")
	r := &existingRun{composedOutside: f, listener: f.deliveryListener()}

	bump := r.botPull("deps/x")
	authored := r.issueFor(bump, "Bump x to its next release")
	bump.issue = authored.Key
	review := composedTaskAs("review", "reviewer")
	review["repository"], review["pull_request"], review["merges"] = composedSourceRepo, bump.number, true
	accept := composedTaskAs(composedReviewOwner, "acceptance", "review")
	accept["agent"], accept["attests"] = "owner", []string{"review"}
	authoredStatus, authoredAnswer := r.selectOwnerPlan("authored-plan", authored.Key, f.document(authored.Key, "review", composedReviewOwner), review, accept)

	fix := f.issue(f.home, "Fix y through the contributor repository", "backlog", "")
	person := r.openPull(f.gitHome, composedSourceRepo, "fix/y", existingPerson())
	person.issue = fix.Key
	f.home.patch(fix.Key, asPerson, map[string]any{"external_links": []map[string]string{{"url": existingPullURL(composedSourceRepo, person.number)}}})
	r.observe(f.gitHome, composedSourceRepo, 81, "opened", person, existingPerson())
	work := composedOutsideTask("work")
	work["repository"] = existingContributorRepo
	check := composedTaskAs("review", "reviewer", "work")
	check["attests"] = []string{"work"}
	owned := composedTaskAs(composedReviewOwner, "acceptance", "review")
	owned["agent"], owned["attests"] = "owner", []string{"review"}
	contributorStatus, contributorAnswer := r.selectOwnerPlan("contributor-plan", fix.Key, f.document(fix.Key, "work", "review", composedReviewOwner), work, check, owned)

	second := r.botPull("deps/y")
	delivered := r.issueFor(second, "Bump y to its next release")
	second.issue = delivered.Key
	third := r.botPull("deps/z")
	moved := r.issueFor(third, "Bump z to its next release")
	third.issue = moved.Key

	for _, key := range []string{authored.Key, delivered.Key, moved.Key} {
		f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(key), composedSourceRepo)
	}
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(fix.Key), existingContributorRepo)
	f.home.boot()
	for _, issue := range []scratchIssue{authored, fix, delivered, moved} {
		f.admitWithApprovedSpec(f.home, issue)
	}
	owners := map[string]<-chan composedOwnerAcceptance{}
	for _, key := range []string{authored.Key, delivered.Key, moved.Key} {
		owners[key] = r.ownerPrompts(key)
	}

	r.flow(t, "authored-plan", func(t *testing.T) {
		if authoredStatus != http.StatusOK {
			t.Fatalf("Dispatch refused the owner's plan of a review and an owner acceptance with no implementer: HTTP %d %s", authoredStatus, authoredAnswer)
		}
		reviewer := r.check(authored.Key, claim.RoleReviewer, "review", composedSourceRepo, bump, true)
		ownerPass := r.accept(bump, composedReviewOwner, owners[authored.Key], false)
		if ownerPass.Session == reviewer.Session {
			t.Fatalf("the owner's acceptance of %s came from the reviewer's session %s", authored.Key, reviewer.Session)
		}
		r.requireDelivery(bump, "review", reviewer, f.landDeliveryPull(r.listener, "authored-merge", bump, true), ownerPass.Run)
		r.requireNoWriter(authored.Key, claim.RolePlanner, claim.RoleImplementer)
	})

	r.flow(t, "person-pull", func(t *testing.T) {
		if contributorStatus != http.StatusOK {
			t.Fatalf("UNKNOWN: Dispatch refused the plan of an implementer, a reviewer and the owner's acceptance: HTTP %d %s", contributorStatus, contributorAnswer)
		}
		r.requireAttributed(person)
		r.requireContributorRound(fix.Key, person)
	})

	r.flow(t, "default-run", func(t *testing.T) {
		for _, pull := range []composedPull{second, third} {
			r.requireDefaultStart(pull)
		}
		var accepted []report.Receipt
		for _, pull := range []composedPull{second, third} {
			tester := r.check(pull.issue, claim.RoleTester, "tester", composedSourceRepo, pull, true)
			technical := r.check(pull.issue, claim.RoleReviewer, "reviewer", composedSourceRepo, pull, true)
			if tester.Session == technical.Session {
				t.Fatalf("the default run of %s took its test and review from one session %s", pull.issue, tester.Session)
			}
			accepted = append(accepted, r.accept(pull, "acceptance", owners[pull.issue], true))
		}
		later := r.push(third)
		f.landDeliveryPull(r.listener, "later-head-merge", later, true)
		r.requireDelivery(second, "acceptance", accepted[0], f.landDeliveryPull(r.listener, "default-merge", second, true))
		r.requireNothingDelivered(later)
		r.requireNoWriter(delivered.Key, claim.RolePlanner, claim.RoleImplementer)
		r.requireNoWriter(moved.Key, claim.RolePlanner, claim.RoleImplementer)
	})

	if !t.Failed() {
		f.finish(r.starts, r.reports)
	}
}

func (r *existingRun) flow(t *testing.T, name string, body func(*testing.T)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		outer := r.t
		r.t = t
		defer func() { r.t = outer }()
		body(t)
	})
}

func (r *existingRun) botPull(branch string) composedPull {
	r.t.Helper()
	pull := r.openPull(r.gitHome, composedSourceRepo, branch, existingBot())
	r.observe(r.gitHome, composedSourceRepo, 81, "opened", pull, existingBot())
	r.requireHead(composedSourceRepo, pull, "")
	return pull
}

func (r *existingRun) openPull(git *githubtest.GitRepo, repo, branch string, author map[string]any) composedPull {
	t := r.t
	t.Helper()
	head := git.Commit(t, branch, map[string]string{strings.ReplaceAll(branch, "/", "-") + ".txt": "change on " + branch + "\n"}, "Change "+branch)
	status, answer := dispatchAnswerWith(t, r.home.github, http.MethodPost, "/repos/"+repo+"/pulls", map[string]string{
		"head": branch, "base": "main", "title": "Change " + branch, "body": "Change " + branch,
	}, func(*http.Request) {})
	var object map[string]any
	if status != http.StatusCreated || json.Unmarshal(answer, &object) != nil {
		t.Fatalf("open the pull request of %s in %s: HTTP %d %s", branch, repo, status, answer)
	}
	number, _ := object["number"].(float64)
	if number < 1 {
		t.Fatalf("the Git repository opened no numbered pull request: %s", answer)
	}
	object["user"] = author
	object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	return composedPull{branch: branch, head: head, base: "main", number: int(number), object: object}
}

func (r *existingRun) observe(git *githubtest.GitRepo, repo string, id int, action string, pull composedPull, sender map[string]any) {
	t := r.t
	t.Helper()
	base, _ := pull.object["base"].(map[string]any)
	revision, _ := base["sha"].(string)
	commits, err := git.PullCommits(revision, pull.head)
	if err != nil || len(commits) == 0 {
		t.Fatalf("read the commits of %s#%d at %s..%s: %v, %v", repo, pull.number, revision, pull.head, commits, err)
	}
	path := "/repos/" + repo + "/pulls/" + strconv.Itoa(pull.number)
	r.pullObservations.Store(path+"/commits", commits)
	r.pullObservations.Store(path, maps.Clone(pull.object))
	owner, name, _ := strings.Cut(repo, "/")
	r.listener.post("pull_request", map[string]any{
		"action": action, "number": pull.number, "pull_request": pull.object,
		"repository":   map[string]any{"id": id, "full_name": repo, "name": name, "default_branch": "main", "owner": map[string]string{"login": owner}},
		"installation": map[string]int{"id": 1}, "sender": sender,
	})
}

func (r *existingRun) push(pull composedPull) composedPull {
	t := r.t
	t.Helper()
	moved := pull
	moved.head = r.gitHome.Commit(t, pull.branch, map[string]string{"later.txt": "a later change on " + pull.branch + "\n"}, "Move "+pull.branch)
	moved.object = maps.Clone(pull.object)
	head, _ := pull.object["head"].(map[string]any)
	revised := maps.Clone(head)
	revised["sha"] = moved.head
	moved.object["head"], moved.object["updated_at"] = revised, time.Now().UTC().Format(time.RFC3339Nano)
	r.observe(r.gitHome, composedSourceRepo, 81, "synchronize", moved, existingBot())
	if !testwait.Holds(existingWait, existingPoll, func() bool {
		return slices.ContainsFunc(r.snapshot("moved-head", pull.issue).PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Number == pull.number && p.Head == moved.head
		})
	}) {
		t.Fatalf("UNKNOWN: Dispatch did not record the later head %s of %s#%d", moved.head, composedSourceRepo, pull.number)
	}
	return moved
}

func (r *existingRun) issueFor(pull composedPull, title string) scratchIssue {
	t := r.t
	t.Helper()
	issue := r.home.create(asPerson, title, map[string]any{"force": true, "external": existingPullURL(composedSourceRepo, pull.number)})
	if issue.Status != "backlog" {
		issue = r.home.setStatus(issue.Key, "backlog")
	}
	view := r.snapshot("opened-"+issue.Key, issue.Key)
	if opening := view.OpeningPullRequest; opening == nil || !strings.EqualFold(opening.Repository, composedSourceRepo) || opening.Number != pull.number {
		t.Fatalf("Dispatch did not open %s for the pull request %s#%d: %+v", issue.Key, composedSourceRepo, pull.number, view.OpeningPullRequest)
	}
	return issue
}

func (r *existingRun) selectOwnerPlan(label, issue, artifact string, tasks ...map[string]any) (int, []byte) {
	t := r.t
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"source": "owner", "generation": 1, "artifact_id": artifact, "version": 1, "tasks": tasks,
		"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(r.home.cfg.Project)},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPut, r.origin+"/api/v2/issues/"+issue+"/plans/"+uuid.NewString(), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := r.clients[r.home].Do(request)
	if err != nil {
		t.Fatalf("select the plan of %s: %v", issue, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	composedCapture(t, r.name+"-"+label+".json", map[string]any{"status": response.StatusCode, "body": string(answer)})
	return response.StatusCode, answer
}

func (r *existingRun) snapshot(label, issue string) dispatch.WorkflowSnapshot {
	r.t.Helper()
	answer := r.call(label, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	var view dispatch.WorkflowSnapshot
	if err := json.Unmarshal(answer, &view); err != nil || view.Issue != issue || view.Tasks == nil || view.Attempts == nil {
		r.t.Fatalf("UNKNOWN: the workflow read of %s enumerated no tasks and attempts: %s (%v)", issue, answer, err)
	}
	return view
}

func existingSlot(view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowTaskSlot {
	for _, slot := range view.Tasks {
		if slot.ID == id || strings.HasSuffix(slot.Key, "/"+id) {
			return slot
		}
	}
	return dispatch.WorkflowTaskSlot{}
}

func existingAttempt(view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowAttempt {
	for _, attempt := range view.Attempts {
		if attempt.ID == id {
			return attempt
		}
	}
	return dispatch.WorkflowAttempt{}
}

func existingPlacement(attempt dispatch.WorkflowAttempt, launch uint64, session string) *report.Placement {
	for _, held := range attempt.Launches {
		if held.Number == launch && held.Session == session {
			return held.Placement
		}
	}
	return nil
}

func existingPlacedOn(p *report.Placement, repo string, pull composedPull, named bool) bool {
	return p != nil && strings.EqualFold(p.Repository, repo) && p.Revision == pull.head &&
		(p.PullRequest == pull.number || !named && p.PullRequest == 0)
}

func (r *existingRun) requireDefaultStart(pull composedPull) {
	t := r.t
	t.Helper()
	var started []claim.Role
	if !testwait.Holds(existingWait, existingPoll, func() bool {
		started = started[:0]
		for _, launch := range r.workerRuntimes[r.home].launchesFor(pull.issue) {
			if launch.spec.Role != claim.RoleArchitect {
				started = append(started, launch.spec.Role)
			}
		}
		return len(started) > 0
	}) {
		t.Fatalf("UNKNOWN: the default run of %s started no task", pull.issue)
	}
	if slices.Contains(started, claim.RolePlanner) {
		t.Fatalf("the default run of %s, opened for %s#%d, started a planner: %v", pull.issue, composedSourceRepo, pull.number, started)
	}
	if slices.Contains(started, claim.RoleImplementer) {
		t.Fatalf("the default run of %s, opened for %s#%d, started an implementer: %v", pull.issue, composedSourceRepo, pull.number, started)
	}
	view := r.snapshot("default-plan-"+pull.issue, pull.issue)
	if view.Plan == nil || view.Plan.Source != "default" {
		t.Fatalf("the daemon did not select the default of %s: %+v", pull.issue, view.Plan)
	}
	var roles []string
	var merges []dispatch.WorkflowTask
	for _, task := range view.Plan.Tasks {
		roles = append(roles, task.Role)
		if task.Merges != nil && *task.Merges {
			merges = append(merges, task)
		}
	}
	if !slices.Equal(roles, []string{"tester", "reviewer", "acceptance"}) {
		t.Fatalf("the default of %s has the tasks %v, want a test, a review and the owner's acceptance", pull.issue, roles)
	}
	if len(merges) != 1 || merges[0].Role != "acceptance" || !strings.EqualFold(merges[0].Repository, composedSourceRepo) || merges[0].PullRequest != pull.number {
		t.Fatalf("the default of %s merges %+v, want one merge task on %s#%d", pull.issue, merges, composedSourceRepo, pull.number)
	}
}

func (r *existingRun) check(issue string, role claim.Role, task, repo string, pull composedPull, named bool) report.Receipt {
	t := r.t
	t.Helper()
	w := r.worker(r.home, issue, role)
	view := r.snapshot("start-"+issue+"-"+task, issue)
	slot := existingSlot(view, task)
	if w.start.Task != slot.Key || w.start.Attempt != slot.Attempt {
		t.Fatalf("the %s of %s received %+v, want the task %s attempt %s", role, issue, w.start, slot.Key, slot.Attempt)
	}
	if placed := existingPlacement(existingAttempt(view, w.start.Attempt), w.start.Launch, w.start.Session); !existingPlacedOn(placed, repo, pull, named) {
		t.Fatalf("the %s of %s started on %+v, want %s#%d at %s", role, issue, placed, repo, pull.number, pull.head)
	}
	r.starts = append(r.starts, w.start)
	receipt := r.report(w, report.Facts{Summary: "The " + task + " passes at the pull request's head", Verdict: "pass", Commit: pull.head, Body: `{}`})
	r.reports = append(r.reports, receipt)
	return receipt
}

func (r *existingRun) requireAttributed(pull composedPull) {
	r.t.Helper()
	r.requireHead(composedSourceRepo, pull, pull.issue)
}

func (r *existingRun) requireHead(repo string, pull composedPull, issue string) {
	t := r.t
	t.Helper()
	conn, err := pgx.Connect(t.Context(), r.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	if !testwait.Holds(existingWait, existingPoll, func() bool {
		var attributed bool
		if err := conn.QueryRow(t.Context(), `select exists(select from pull_request_heads
			where lower(repo) = $1 and number = $2 and head_sha = $3 and pull_repository_id > 0 and pull_request_id > 0
				and ($4 = '' or issue_key = $4 and attribution_complete))`,
			repo, pull.number, pull.head, issue).Scan(&attributed); err != nil {
			t.Fatal(err)
		}
		return attributed
	}) {
		t.Fatalf("UNKNOWN: Dispatch did not record %s#%d at %s with its identity, attributed to %q", repo, pull.number, pull.head, issue)
	}
}

func (r *existingRun) requireContributorRound(issue string, person composedPull) {
	t := r.t
	t.Helper()
	implementer := r.worker(r.home, issue, claim.RoleImplementer)
	r.starts = append(r.starts, implementer.start)
	if placed := existingPlacement(existingAttempt(r.snapshot("implementer-"+issue, issue), implementer.start.Attempt),
		implementer.start.Launch, implementer.start.Session); placed != nil && strings.EqualFold(placed.Repository, composedSourceRepo) && placed.PullRequest == person.number {
		t.Fatalf("the implementer of %s started on the person's pull request: %+v", issue, placed)
	}
	reported := r.openPull(r.gitOther, existingContributorRepo, "contrib/y", existingWorker())
	reported.issue = issue
	r.observe(r.gitOther, existingContributorRepo, 82, "opened", reported, existingWorker())
	r.requireHead(existingContributorRepo, reported, "")
	built := r.submitWorkerReport(implementer, composedWorkerReportInput{AwaitNextTask: true, Facts: report.Facts{
		Summary: "The change is ready in the contributor repository", Commit: reported.head, Body: `{}`,
		PullRequest: &report.ResultPullRequest{Repository: existingContributorRepo, Number: reported.number}}})
	r.reports = append(r.reports, built)
	var round []dispatch.WorkflowPull
	if !testwait.Holds(existingWait, existingPoll, func() bool {
		round = r.snapshot("round-"+issue, issue).PullRequests
		return slices.ContainsFunc(round, func(p dispatch.WorkflowPull) bool {
			return strings.EqualFold(p.Repository, existingContributorRepo) && p.Number == reported.number && p.Head == reported.head
		})
	}) {
		t.Fatalf("the round of %s does not read the reported pull %s#%d at %s: %+v", issue, existingContributorRepo, reported.number, reported.head, round)
	}
	if len(round) != 1 {
		t.Fatalf("the round of %s reads pull requests beside the reported one %s#%d: %+v", issue, existingContributorRepo, reported.number, round)
	}
	review := r.check(issue, claim.RoleReviewer, "review", existingContributorRepo, reported, false)
	if review.Session == built.Session {
		t.Fatalf("the review of %s came from its implementer's session %s", issue, built.Session)
	}
	view := r.snapshot("contributor-reviewed-"+issue, issue)
	reviewed := existingAttempt(view, review.Run)
	if !slices.ContainsFunc(reviewed.Inputs, func(input dispatch.WorkflowInput) bool { return input.Attempt == built.Run }) {
		t.Fatalf("the review of %s did not take the implementer's report %s as its input: %+v", issue, built.ID, reviewed.Inputs)
	}
	for _, attempt := range view.Attempts {
		for _, launch := range attempt.Launches {
			if p := launch.Placement; p != nil && strings.EqualFold(p.Repository, composedSourceRepo) && p.PullRequest == person.number {
				t.Fatalf("the task %s of %s ran on the person's pull request %s#%d", attempt.TaskKey, issue, composedSourceRepo, person.number)
			}
		}
	}
}

func (r *existingRun) ownerPrompts(issue string) <-chan composedOwnerAcceptance {
	t := r.t
	t.Helper()
	owner := r.home.architects[issue]
	if owner.session == "" {
		t.Fatalf("UNKNOWN: the owner of %s has no registered session", issue)
	}
	built := r.streams[r.home]
	built.mu.Lock()
	address := built.address
	built.mu.Unlock()
	stream := dialShim(t, address, owner.launch.BootToken)
	acceptance := make(chan composedOwnerAcceptance, 1)
	stream.serve(func() {
		for {
			line, err := stream.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			message, err := shimwire.Decode(line)
			if err != nil {
				t.Errorf("decode the owner's frame: %v", err)
				return
			}
			switch frame := message.(type) {
			case shimwire.NegotiateProtocol:
				stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				stream.answerState(frame.ID, stream.inTurn.Load())
			case shimwire.Prompt:
				stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
				stream.send(shimwire.AgentStart{DeliveryID: frame.DeliveryID})
				if launch := frame.TaskLaunch; launch != nil && launch.Issue == issue {
					select {
					case acceptance <- composedOwnerAcceptance{Prompt: frame, stream: stream}:
					case <-t.Context().Done():
						return
					}
				} else {
					stream.send(shimwire.AgentEnd{})
					stream.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: "completed"})
				}
			}
		}
	})
	return acceptance
}

func (r *existingRun) accept(pull composedPull, task string, prompts <-chan composedOwnerAcceptance, named bool) report.Receipt {
	t := r.t
	t.Helper()
	owner := r.home.architects[pull.issue]
	var frame composedOwnerAcceptance
	if !testwait.Holds(existingWait, existingPoll, func() bool {
		select {
		case frame = <-prompts:
			return true
		default:
			return false
		}
	}) {
		t.Fatalf("the owner of %s did not start the acceptance at %s", pull.issue, pull.head)
	}
	launch := frame.TaskLaunch
	view := r.snapshot("acceptance-"+pull.issue, pull.issue)
	slot := existingSlot(view, task)
	if launch.Task != slot.Key || launch.Attempt != slot.Attempt {
		t.Fatalf("the owner of %s received the task %s attempt %s, want the acceptance %s attempt %s", pull.issue, launch.Task, launch.Attempt, slot.Key, slot.Attempt)
	}
	if placed := existingPlacement(existingAttempt(view, launch.Attempt), launch.Launch, owner.session); !existingPlacedOn(placed, composedSourceRepo, pull, named) {
		t.Fatalf("the owner's acceptance of %s started on %+v, want %s#%d at %s", pull.issue, placed, composedSourceRepo, pull.number, pull.head)
	}
	status, body := r.home.d.request(http.MethodPost, "/legion/v1/claims/task", claim.TaskDeliveryRequest{
		BootCaller: claim.BootCaller{BootToken: owner.launch.BootToken}, Generation: owner.launch.Generation,
		DeliveryID: frame.DeliveryID, TaskLaunch: *launch,
	}, false)
	var received api.ClaimTaskResponse
	if status != http.StatusOK || json.Unmarshal(body, &received) != nil || received.DeliveryID != frame.DeliveryID {
		t.Fatalf("the owner of %s could not read the acceptance delivery: HTTP %d %s", pull.issue, status, body)
	}
	client, session := r.architectClient(composedTeam{rig: r.home, issue: pull.issue})
	binding, err := composedReportBinding(frame.Message, composedWorkerStart{Attempt: launch.Attempt, Launch: launch.Launch})
	if err != nil {
		t.Fatal(err)
	}
	write := report.Submission{Launch: launch.Launch, BindingID: binding,
		Facts: report.Facts{Summary: "Accept the change at its checked head", Commit: pull.head, Verdict: "pass"}}
	key, err := dispatch.ForwardReportKey(pull.issue, launch.Attempt, write)
	if err != nil {
		t.Fatal(err)
	}
	answer := r.callKeyedWith(client, "acceptance-report-"+pull.issue, http.MethodPut,
		"/api/v2/issues/"+pull.issue+"/runs/"+launch.Attempt+"/reports", key, write, http.StatusOK)
	var receipt report.Receipt
	if err := json.Unmarshal(answer, &receipt); err != nil || !receipt.ForLaunch(pull.issue, launch.Attempt, launch.Launch, session) ||
		receipt.Commit != pull.head || receipt.Verdict != "pass" || receipt.Status != report.Accepted {
		t.Fatalf("Dispatch did not record the owner's acceptance of %s at %s: %s (%v)", pull.issue, pull.head, answer, err)
	}
	frame.stream.send(shimwire.AgentEnd{})
	frame.stream.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: "completed"})
	return receipt
}

func (r *existingRun) requireDelivery(pull composedPull, task string, accepted report.Receipt, merged composedFinalization, alongside ...string) {
	t := r.t
	t.Helper()
	var view dispatch.WorkflowSnapshot
	if !testwait.Holds(existingWait, existingPoll, func() bool {
		view = r.snapshot("delivered-"+pull.issue, pull.issue)
		slot := existingSlot(view, task)
		return existingAttempt(view, accepted.Run).Delivered && slot.DeliveryReady != nil && *slot.DeliveryReady
	}) {
		t.Fatalf("the merge of %s#%d at the accepted head %s did not deliver the task %s attempt %s of %s", composedSourceRepo, pull.number, pull.head, task, accepted.Run, pull.issue)
	}
	for _, attempt := range view.Attempts {
		if attempt.Delivered && attempt.ID != accepted.Run && !slices.Contains(alongside, attempt.ID) {
			t.Fatalf("the merge of %s#%d also delivered the attempt %s of %s", composedSourceRepo, pull.number, attempt.ID, attempt.TaskKey)
		}
	}
	for _, slot := range view.Tasks {
		if slot.ID != task && !slices.Contains(alongside, slot.Attempt) && slot.DeliveryReady != nil && *slot.DeliveryReady {
			t.Fatalf("the merge of %s#%d made the task %s of %s delivery ready", composedSourceRepo, pull.number, slot.ID, pull.issue)
		}
	}
	if held := existingAttempt(view, accepted.Run).Report; held == nil || held.ID != accepted.ID || held.Commit != pull.head {
		t.Fatalf("the delivered task %s of %s holds the report %+v, want %s at %s", task, pull.issue, held, accepted.ID, pull.head)
	}
	if len(view.PullRequests) != 1 || view.PullRequests[0].Number != pull.number || view.PullRequests[0].Head != pull.head ||
		view.PullRequests[0].Merge != merged.Merge || view.PullRequests[0].State != "merged" || !view.PullRequests[0].Protected {
		t.Fatalf("the delivery of %s reads the pull requests %+v, want %s#%d merged at %s as %s", pull.issue, view.PullRequests,
			composedSourceRepo, pull.number, pull.head, merged.Merge)
	}
}

func (r *existingRun) requireNothingDelivered(pull composedPull) {
	t := r.t
	t.Helper()
	view := r.snapshot("later-head-"+pull.issue, pull.issue)
	for _, attempt := range view.Attempts {
		if attempt.Delivered {
			t.Fatalf("the merge of %s#%d at a later head %s delivered the attempt %s of %s", composedSourceRepo, pull.number, pull.head, attempt.ID, attempt.TaskKey)
		}
	}
	for _, slot := range view.Tasks {
		if slot.DeliveryReady != nil && *slot.DeliveryReady {
			t.Fatalf("the merge of %s#%d at a later head %s made the task %s delivery ready", composedSourceRepo, pull.number, pull.head, slot.ID)
		}
	}
}

func (r *existingRun) requireNoWriter(issue string, roles ...claim.Role) {
	r.t.Helper()
	for _, launch := range r.workerRuntimes[r.home].launchesFor(issue) {
		if slices.Contains(roles, launch.spec.Role) {
			r.t.Fatalf("the daemon started a %s for %s, whose work is an existing pull request", launch.spec.Role, issue)
		}
	}
}
