package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// evidenceFailingView reports a gate answer whose task words are not the Failing view of its
// typed list, and returns the answer's typed items.
func evidenceFailingView(t *testing.T, got mergebot.IssueResults, head string) []workflowstore.MissingEvidence {
	t.Helper()
	if got.EvidenceHead != head {
		t.Errorf("the gate names the decision's head %q; want %s", got.EvidenceHead, head)
	}
	if view := workflowstore.FailingNames(got.MissingEvidence); !slices.Equal(got.Failing, view) {
		t.Errorf("the gate's Failing %v is not the view %v of its typed list %+v", got.Failing, view, got.MissingEvidence)
	}
	return got.MissingEvidence
}

func evidenceOfKind(items []workflowstore.MissingEvidence, kind string) []workflowstore.MissingEvidence {
	var of []workflowstore.MissingEvidence
	for _, item := range items {
		if item.Kind == kind {
			of = append(of, item)
		}
	}
	return of
}

// TestMergeEvidenceNamesEachMissingItemWithItsRevisions reads the merge gate's typed list for one
// joined delivery and its one review. Each item names its task and the revision the evidence must
// be for and the revision it was for, and the task words of Failing are the list's Failing view.
func TestMergeEvidenceNamesEachMissingItemWithItsRevisions(t *testing.T) {
	for _, tc := range []string{"missing_pass", "stale_standing_pass", "wrong_delivery_head", "failed_check", "unknown_binding"} {
		t.Run(tc, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
			h := mergewindowtest.NewHarness(t, f.database)
			const repo, pull = mergewindowtest.Repo, 70
			f.serveTaskPullIdentity(repo, pull)
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
			work := h.Origin.Clone(t)
			earlier := h.Origin.Commit(t, work, h.Origin.SHA("main"), "First revision of the joined work", map[string]string{"evidence.txt": "first\n"})
			current := h.Origin.Commit(t, work, earlier, "Second revision of the joined work", map[string]string{"evidence.txt": "second\n"})
			h.Origin.Push(t, work, current)
			firstHead := current
			if tc == "wrong_delivery_head" {
				firstHead = earlier
			}
			h.Open(pull, f.issue.Key, firstHead, "joined", "main")
			verifyFixturePullRepository(t, f.database, repo, pull)
			// finish binds task at commit and reports. A number of 0 binds the task to the repository
			// alone. Dispatch binds a launch to the pull request only at the pull request's head and,
			// for a check, only at the reported commit of the work it checks on that pull request.
			finish := func(task, session, commit, verdict, body string, number int) {
				t.Helper()
				attempt := f.take(t, task, f.team)
				worker := f.worker(t, session)
				binding := uuid.NewString()
				wantStatus(t, "bind "+task+" at its revision", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, map[string]any{
					"team_run": f.team, "session": session, "agent_key": session, "binding_id": binding,
					"repository": repo, "pull_request": number, "revision": commit, "readiness_revision": f.launchRevision(t, attempt),
				}), http.StatusOK)
				f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Completed " + task, Verdict: verdict, Commit: commit, Body: body})
			}
			switch tc {
			case "missing_pass":
				finish("join", "session-joiner", current, "pass", "", pull)
			case "stale_standing_pass":
				finish("join", "session-joiner", current, "pass", "", pull)
				// The review passed the earlier revision. The plan gives the review no pull request,
				// so it binds to the repository alone, as the daemon binds such a check: on the pull
				// request it could bind only at the head, current.
				finish("review", "session-reviewer", earlier, "pass", "{}", 0)
			case "wrong_delivery_head":
				finish("join", "session-joiner", earlier, "pass", "", pull)
				h.Push(pull, current)
				verifyFixturePullRepository(t, f.database, repo, pull)
			case "failed_check":
				finish("join", "session-joiner", current, "pass", "", pull)
				finish("review", "session-reviewer", current, "fail", "{}", pull)
			}
			snapshot := f.workflow(t)
			join, review := taskSlotIn(t, snapshot, "join").Key, taskSlotIn(t, snapshot, "review").Key
			deps := f.served.deps
			deps.GitHub = h.GitHubClient()
			gate := NewGateReader(deps, h.Evaluator.Worker)
			got, err := gate.ResultsAt(t.Context(), f.issue.Key, current, repo, h.Origin.SHA("main"), pull)
			if err != nil {
				t.Fatalf("the gate's answer at %s: %v", current, err)
			}
			items := evidenceFailingView(t, got, current)
			var want []workflowstore.MissingEvidence
			switch tc {
			case "missing_pass":
				want = []workflowstore.MissingEvidence{
					{Kind: workflowstore.MissingTaskCheck, Task: review, Slug: "review", Expected: current},
					{Kind: workflowstore.MissingIndependentPass, Task: join, Input: join, Slug: "join", Expected: current},
				}
			case "stale_standing_pass":
				want = []workflowstore.MissingEvidence{
					{Kind: workflowstore.MissingTaskCheck, Task: review, Slug: "review", Expected: current, Found: earlier},
					{Kind: workflowstore.MissingIndependentPass, Task: join, Input: join, Slug: "join", Expected: current, Found: earlier},
				}
			case "wrong_delivery_head":
				want = []workflowstore.MissingEvidence{{Kind: workflowstore.MissingDeliveryHead, Task: join, Expected: current, Found: earlier}}
			case "unknown_binding":
				want = []workflowstore.MissingEvidence{{Kind: workflowstore.MissingPullRequestBinding}}
			case "failed_check":
				if len(items) == 0 {
					t.Fatalf("a failed check left the typed list empty: %+v", got)
				}
				for _, item := range evidenceOfKind(items, workflowstore.MissingIndependentPass) {
					if item.Found != "" {
						t.Errorf("the failed check counts as a found independent pass: %+v", item)
					}
				}
				if r := botReadiness(f.issue.Key, current, pull, got); r.Ready {
					t.Errorf("the bot takes the head whose only check failed: %+v", got)
				}
				return
			}
			if !slices.Equal(items, want) {
				t.Fatalf("the gate's typed list at %s is %+v; want %+v", current, items, want)
			}
			if r := botReadiness(f.issue.Key, current, pull, got); r.Ready {
				t.Errorf("the bot takes the head that lacks %+v", want)
			}
			if tc != "stale_standing_pass" {
				return
			}
			if !slices.Contains(got.Failing, "independent_pass:join") {
				t.Errorf("the gate's Failing %v lacks independent_pass:join", got.Failing)
			}
			old := mergebot.IssueResults{Read: got.Read, AcceptanceRequired: got.AcceptanceRequired, AcceptancePassed: got.AcceptancePassed, Failing: got.Failing}
			if r := botReadiness(f.issue.Key, current, pull, old); r.Reason != mergebot.LeftOutIssueResultsNotPassed {
				t.Errorf("the Failing words alone read %+v; want %s", r, mergebot.LeftOutIssueResultsNotPassed)
			}
		})
	}
}

// TestMergeEvidenceNeverAsksTheOwnerAloneGroupForAnIndependentPass reads the gate for R19's third
// group, where the architect implements and accepts alone: its work needs no independent pass.
func TestMergeEvidenceNeverAsksTheOwnerAloneGroupForAnIndependentPass(t *testing.T) {
	f := newTaskSettlementFixture(t)
	wantStatus(t, "record the owner-alone plan", f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, map[string]any{
		"source": "default", "generation": 1, "plan_group": "owner-alone", "tasks": []map[string]any{
			{"id": "implementer", "role": "implementer", "type": "implementation", "agent": "owner"},
			{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"implementer"}},
		},
	}), http.StatusOK)
	h := mergewindowtest.NewHarness(t, f.database)
	const repo, pull = mergewindowtest.Repo, 70
	f.serveTaskPullIdentity(repo, pull)
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
	work := h.Origin.Clone(t)
	head := h.Origin.Commit(t, work, h.Origin.SHA("main"), "Implement alone", map[string]string{"alone.txt": "alone\n"})
	h.Origin.Push(t, work, head)
	h.Open(pull, f.issue.Key, head, "owner-work", "main")
	verifyFixturePullRepository(t, f.database, repo, pull)
	// The owner's tasks run in the architect's session, which the daemon publishes as the issue's
	// architect. Only that session may work a task whose agent is the owner.
	worker := f.worker(t, "session-owner")
	wantStatus(t, "the daemon names the owner's session as the architect", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
		map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: worker.Token}}}), http.StatusOK)
	attempt := f.take(t, "implementer", f.team)
	binding := uuid.NewString()
	wantStatus(t, "bind the owner's work to the pull request", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, map[string]any{
		"team_run": f.team, "session": "session-owner", "agent_key": "owner", "binding_id": binding,
		"repository": repo, "pull_request": pull, "revision": head, "readiness_revision": f.launchRevision(t, attempt),
	}), http.StatusOK)
	f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Implemented alone", Commit: head, Body: "{}"})
	deps := f.served.deps
	deps.GitHub = h.GitHubClient()
	got, err := NewGateReader(deps, h.Evaluator.Worker).ResultsAt(t.Context(), f.issue.Key, head, repo, h.Origin.SHA("main"), pull)
	if err != nil {
		t.Fatalf("the gate's answer at %s: %v", head, err)
	}
	if items := evidenceFailingView(t, got, head); len(items) != 0 {
		t.Fatalf("the owner-alone delivery lacks %+v; want no item, and no independent pass above all", items)
	}
	if slices.ContainsFunc(got.Failing, func(word string) bool { return strings.HasPrefix(word, "independent_pass:") }) {
		t.Fatalf("the gate asks the owner-alone group for an independent pass: %v", got.Failing)
	}
}

// joinedEvidenceRun binds and reports one task of a joined delivery. A pull request of 0 binds
// the task to the repository alone.
type joinedEvidenceRun func(task, agent, session, commit, verdict string, pull int) string

func newJoinedEvidenceRun(t *testing.T, rig taskWorkflowRig, repo, team string) joinedEvidenceRun {
	return func(task, agent, session, commit, verdict string, pull int) string {
		t.Helper()
		attempt := rig.take(t, task, team)
		worker := rig.worker(t, session)
		binding := uuid.NewString()
		confirmation := decodeBody[report.Confirmation](t, wantStatus(t, "confirm "+task+" for durable reporting",
			rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, rig.daemon, report.Binding{
				TeamRun: team, Session: worker.Token, AgentKey: agent, BindingID: binding,
				Repository: repo, Revision: commit, PullRequest: pull, ReadinessRevision: rig.launchRevision(t, attempt),
			}), http.StatusOK))
		if place := confirmation.Placement; confirmation.ReportWriteRoute != report.DurableWriteRoute ||
			place == nil || place.Repository != repo || place.Revision != commit || place.PullRequest != pull {
			t.Fatalf("confirm %s: got route %q and placement %+v, want durable reporting in %s at %s with pull number %d",
				task, confirmation.ReportWriteRoute, place, repo, commit, pull)
		}
		body := "{}"
		if task == "joined" {
			body = ""
		}
		wantStatus(t, "report "+task, rig.submit(t, attempt, binding, worker,
			report.Facts{Summary: "Finished " + task, Commit: commit, Verdict: verdict, Body: body}), http.StatusOK)
		return attempt
	}
}

// TestMergeEvidenceFollowsTheAuthorRule reads the gate for a joined delivery as its checks report.
// The pass of an input's own author never satisfies that input, a pass from the author alone is
// refused, and a joiner who wrote none of the inputs may attest all of them. Each joined input
// that lacks its pass is named with the delivery task, the input and the input's revision.
func TestMergeEvidenceFollowsTheAuthorRule(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const repo, pull = mergewindowtest.Repo, 70
	rig.serveTaskPullIdentity(repo, pull)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	h := mergewindowtest.NewHarness(t, rig.database)
	work := h.Origin.Clone(t)
	base := h.Origin.SHA("main")
	a := h.Origin.Commit(t, work, base, "Contribute a", map[string]string{"a.txt": "a\n"})
	b := h.Origin.Commit(t, work, base, "Contribute b", map[string]string{"b.txt": "b\n"})
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", a)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "-m", "Join the two contributions", b)
	head := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Git(t, work, "push", "--quiet", "origin", head+":refs/heads/joined")
	h.Open(pull, rig.issue.Key, head, "joined", "main")
	verifyFixturePullRepository(t, rig.database, repo, pull)
	transport := &joinedContentGitTransport{dir: work, env: h.Origin.Environment(), compared: make(map[[2]string]int)}
	deps := rig.served.deps
	deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	owner, repository, _ := strings.Cut(repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, repository)
	if err != nil {
		t.Fatal(err)
	}
	transport.contentsToken = token
	check := func(id string, targets ...string) map[string]any {
		return map[string]any{"id": id, "role": "reviewer", "needs": []string{"joined"}, "attests": targets}
	}
	rig.setPlan(t, map[string]any{"id": "a", "role": "implementer"}, map[string]any{"id": "b", "role": "implementer"},
		map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a", "b"}, "merges": true},
		check("a-own", "a"), check("by-joiner", "a", "b"), check("joined-reviewed", "joined"))
	run := newJoinedEvidenceRun(t, rig, repo, uuid.NewString())
	run("a", "owner", "session-a", a, "", 0)
	run("b", "author-b", "session-b", b, "", 0)
	run("joined", "author-j", "session-j", head, "pass", pull)
	run("joined-reviewed", "reviewer-j", "session-review-j", head, "pass", pull)
	own := run("a-own", "owner", "session-a-again", head, "pass", 0)
	snapshot := decodeBody[workflowstore.TaskWorkflow](t, wantStatus(t, "read the joined workflow",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if got := taskAttemptIn(t, snapshot, own); !got.PassStands || got.Report == nil || got.Report.Commit != head {
		t.Fatalf("the author's attempt = %+v, want a standing pass at %s", got, head)
	}
	keyA, keyB, keyJoined := taskSlotIn(t, snapshot, "a").Key, taskSlotIn(t, snapshot, "b").Key, taskSlotIn(t, snapshot, "joined").Key
	gate := NewGateReader(deps, h.Evaluator.Worker)
	before, err := gate.ResultsAt(t.Context(), rig.issue.Key, head, repo, base, pull)
	if err != nil {
		t.Fatalf("the gate's answer before the joiner's check: %v", err)
	}
	wantPasses := []workflowstore.MissingEvidence{
		{Kind: workflowstore.MissingIndependentPass, Task: keyJoined, Input: keyA, Slug: "a", Expected: a},
		{Kind: workflowstore.MissingIndependentPass, Task: keyJoined, Input: keyB, Slug: "b", Expected: b},
	}
	if got := evidenceOfKind(evidenceFailingView(t, before, head), workflowstore.MissingIndependentPass); !slices.Equal(got, wantPasses) {
		t.Fatalf("with A's pass from its own author alone the gate names the missing passes %+v; want %+v", got, wantPasses)
	}
	run("by-joiner", "author-j", "session-j-review", head, "pass", 0)
	after, err := gate.ResultsAt(t.Context(), rig.issue.Key, head, repo, base, pull)
	if err != nil {
		t.Fatalf("the gate's answer after the joiner's check: %v", err)
	}
	if items := evidenceFailingView(t, after, head); len(items) != 0 || !after.Read {
		t.Fatalf("the joiner who wrote neither input attested both, yet the gate answers %+v", after)
	}
}

// TestMergeEvidenceNamesAJoinedInputPassedAtAnEarlierRevision reads the gate for a joined delivery
// whose input A has a standing independent pass for an earlier revision of A's work. The typed
// item names the delivery task, the input, A's current revision and the revision that passed;
// the Failing word stays independent_pass:a.
func TestMergeEvidenceNamesAJoinedInputPassedAtAnEarlierRevision(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const repo, pull = mergewindowtest.Repo, 70
	rig.serveTaskPullIdentity(repo, pull)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	h := mergewindowtest.NewHarness(t, rig.database)
	work := h.Origin.Clone(t)
	base := h.Origin.SHA("main")
	passedA := h.Origin.Commit(t, work, base, "First revision of a", map[string]string{"a.txt": "first a\n"})
	currentA := h.Origin.Commit(t, work, passedA, "Second revision of a", map[string]string{"a.txt": "second a\n"})
	b := h.Origin.Commit(t, work, base, "Contribute b", map[string]string{"b.txt": "b\n"})
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", currentA)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "-m", "Join the two contributions", b)
	head := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Git(t, work, "push", "--quiet", "origin", head+":refs/heads/joined")
	h.Open(pull, rig.issue.Key, head, "joined", "main")
	verifyFixturePullRepository(t, rig.database, repo, pull)
	transport := &joinedContentGitTransport{dir: work, env: h.Origin.Environment(), compared: make(map[[2]string]int)}
	deps := rig.served.deps
	deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	owner, repository, _ := strings.Cut(repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, repository)
	if err != nil {
		t.Fatal(err)
	}
	transport.contentsToken = token
	check := func(id string, targets ...string) map[string]any {
		return map[string]any{"id": id, "role": "reviewer", "needs": []string{"joined"}, "attests": targets}
	}
	rig.setPlan(t, map[string]any{"id": "a", "role": "implementer"}, map[string]any{"id": "b", "role": "implementer"},
		map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a", "b"}, "merges": true},
		check("a-review", "a"), check("b-joined-review", "b", "joined"))
	run := newJoinedEvidenceRun(t, rig, repo, uuid.NewString())
	run("a", "owner", "session-a", currentA, "", 0)
	run("b", "author-b", "session-b", b, "", 0)
	run("joined", "author-j", "session-j", head, "pass", pull)
	run("b-joined-review", "reviewer-b", "session-review-b", head, "pass", pull)
	// a-review passed A's earlier revision. The plan gives it no pull request, so it binds to the
	// repository alone, as the daemon binds such a check: on the pull request it could bind only at
	// the head.
	run("a-review", "reviewer-a", "session-review-a", passedA, "pass", 0)
	snapshot := decodeBody[workflowstore.TaskWorkflow](t, wantStatus(t, "read the joined workflow",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	keyA, keyJoined, keyReview := taskSlotIn(t, snapshot, "a").Key, taskSlotIn(t, snapshot, "joined").Key, taskSlotIn(t, snapshot, "a-review").Key
	got, err := NewGateReader(deps, h.Evaluator.Worker).ResultsAt(t.Context(), rig.issue.Key, head, repo, base, pull)
	if err != nil {
		t.Fatalf("the gate's answer at %s: %v", head, err)
	}
	want := []workflowstore.MissingEvidence{
		{Kind: workflowstore.MissingTaskCheck, Task: keyReview, Slug: "a-review", Expected: head, Found: passedA},
		{Kind: workflowstore.MissingIndependentPass, Task: keyJoined, Input: keyA, Slug: "a", Expected: currentA, Found: passedA},
	}
	if items := evidenceFailingView(t, got, head); !slices.Equal(items, want) {
		t.Fatalf("the gate's typed list is %+v; want %+v", items, want)
	}
	if !slices.Equal(got.Failing, []string{"task_check:a-review", "independent_pass:a"}) {
		t.Fatalf("the gate's Failing is %v; want the unchanged words task_check:a-review and independent_pass:a", got.Failing)
	}
}
