package daemon

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	dependencyWait          = 20 * time.Second
	dependencyTargetProgram = "dispatch"
	dependencyTargetCheck   = "target-runs-merge"
	dependencyQueuedKept    = "Leave queued entries in place."
)

// TestAChildsWaitersStartOnlyOnTheDeliveryEachNames runs real Dispatch and the daemon under the
// controlled runtime on a root issue with a child issue of two planned merges and a live check. The
// check reads the deploy record of the rig's own Dispatch program, an isolated target that is not
// production. The root holds a task bound to the child, a task that needs that bound task, a task that
// needs the child's first merge task and a task that needs the whole child, and a second issue is
// blocked by the child. While the first merge's pull request is open nothing starts. The reviewer
// passes and the merger starts with text that keeps a queued entry in place; later readiness changes
// give it no second launch. Once Dispatch finalizes the first merge as protected, the sibling starts
// alone: the second merge has no pull request yet. After the second protected merge the blocked issue
// is admitted and the whole-issue task starts, while the child is still open and its check pending;
// the task that needs the bound task still waits. A passing result recorded while the target's deploy
// record runs the first merge does not count. Once it runs the second merge, a new passing result
// counts, the daemon closes the child as verified, and only then the dependent of the bound task
// starts.
func TestAChildsWaitersStartOnlyOnTheDeliveryEachNames(t *testing.T) {
	t.Parallel()
	s := newDependencyStory(t)
	root := s.key
	child := s.issue("Deliver the two planned merges", root)
	blocked := s.issue("Start after the child's protected merges", "", child)
	s.verification(child, fmt.Sprintf(`:::check{#%s when="after_merge" subject="graph" program=%q surface="cli" run="read the revision the isolated Dispatch program runs" negative_control="Keep the earlier revision running and require a failure."}
The isolated Dispatch program runs the merged revision.
:::
`, dependencyTargetCheck, dependencyTargetProgram))
	s.plan(child, fmt.Sprintf(`:::plan_task{#m1 role="implementer" merges="true" workspace="worktree"}
Make the first change.
:::

:::plan_task{#review role="reviewer" attests=%q}
Review the first change.
:::

:::plan_task{#m2 role="implementer" merges="true" workspace="worktree"}
Make the second change.
:::
`, dependencyRef(child, "m1")))
	s.plan(root, fmt.Sprintf(`:::plan_task{#delegate role="implementer" merges="false" issue=%q}
Deliver the child.
:::

:::plan_task{#after role="implementer" merges="false" needs=%q}
Use the child's verified result.
:::

:::plan_task{#sibling role="implementer" merges="false" needs=%q}
Use the child's first merge.
:::

:::plan_task{#whole role="implementer" merges="false" needs=%q}
Use the whole child.
:::
`, "dispatch://"+child, dependencyRef(root, "delegate"), dependencyRef(child, "m1"), "dispatch://"+child))

	pull1 := s.implement(child, "m1", "main")
	s.holds("the first merge's pull request is open", root, "after", "sibling", "whole")
	s.blocked("the first merge's pull request is open", blocked)
	review := s.take(child, "review", claim.RoleReviewer, pull1.head, pull1.number)
	review.submit(t, s.client, report.Facts{Summary: "Reviewed the first change.", Commit: pull1.head, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()
	view := readTypedPlan(t, s.client, child)
	merger := s.take(child, fmt.Sprintf("generated/merger/%d/%s", view.Plan.Generation, typedPlanSlot(t, view, "m1").Key), claim.RoleMerger, pull1.head, pull1.number)
	if !strings.Contains(merger.message, dependencyQueuedKept) {
		t.Fatalf("the merger of %s#%d was not told to keep a queued entry in place: %q", liveRepo, pull1.number, merger.message)
	}
	merge1, protected := s.land(pull1, "main")
	if !protected {
		t.Fatalf("Dispatch finalized the merge of %s#%d into main as unprotected", liveRepo, pull1.number)
	}
	merger.submit(t, s.client, report.Facts{Summary: "Merged the first change.", Commit: pull1.head,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull1.number, MergeCommit: merge1}})
	merger.worker.endTurn()
	s.starts(root, "sibling")
	s.holds("the first merge is protected and the second has no pull request", root, "after", "whole")
	s.blocked("the first merge is protected and the second has no pull request", blocked)

	pull2 := s.implement(child, "m2", "main")
	s.holds("the second merge's pull request is open", root, "after", "whole")
	s.blocked("the second merge's pull request is open", blocked)
	merge2, protected := s.land(pull2, "main")
	if !protected {
		t.Fatalf("Dispatch finalized the merge of %s#%d into main as unprotected", liveRepo, pull2.number)
	}
	s.admits("both merges are protected and the child is open", blocked)
	s.starts(root, "whole")
	s.holds("both merges are protected and the child is open", root, "after")
	if state := s.closeState(child); state.State == "closed" {
		t.Fatalf("the child %s closed before its check passed: %+v", child, state)
	}
	if launches := launchesOfToken(s.rt, merger.worker.token); launches != 1 {
		t.Fatalf("readiness changes gave the merger of %s#%d %d launches, want its one submission", liveRepo, pull1.number, launches)
	}

	s.deploy(merge1)
	before := s.check(child, dependencyTargetCheck)
	s.result(child, dependencyTargetCheck, merge2)
	early := s.checkAfter(child, dependencyTargetCheck, len(before.Results))
	if early.PassStands.Answer == "yes" {
		t.Fatalf("a result recorded while %s ran %s decided the live check of %s: %+v", dependencyTargetProgram, merge1, merge2, early)
	}
	s.holds("a result was recorded while the target ran the older revision", root, "after")
	if state := s.closeState(child); state.State == "closed" {
		t.Fatalf("the child %s closed while %s ran the older revision %s: %+v", child, dependencyTargetProgram, merge1, state)
	}
	s.deploy(merge2)
	s.result(child, dependencyTargetCheck, merge2)
	s.closedAs(child, "verified")
	s.starts(root, "after")
	t.Logf("the live check held %s open while %s ran %s and counted the result once it ran %s; the dependent of the bound task started after the verified close", child, dependencyTargetProgram, merge1, merge2)
}

// TestEachWaiterStartsOnlyOnTheDeliveryItsDependencyNames runs real Dispatch and the daemon under the
// controlled runtime, one rig and NATS server for each case, on a root issue whose plan waits on
// child issues.
//
// In cancelled_close a person cancels the unfinished child with a reason. No waiter starts and the
// blocked issue stays unadmitted.
//
// In no_merge the child plans no merge. Its task writes a document that it does not merge. The named
// check passes while another agreed check is pending: the whole-issue task and the blocked issue keep
// waiting. When the last check passes the daemon closes the child as verified and both start.
//
// In unchanged_work one child settles its unchanged merge task before the changed one merges and a
// second child settles it after. Each whole-issue task starts only after both, and the unchanged task
// opens no pull request and Dispatch finalizes no merge for it.
//
// In unprotected_outcomes a merge into an intermediate branch and a merge while the default branch is
// unknown leave the tasks that need them and the blocked issue waiting. A second child's protected
// merge that a newer unprotected outcome takes back leaves its whole-issue waiter waiting.
func TestEachWaiterStartsOnlyOnTheDeliveryItsDependencyNames(t *testing.T) {
	t.Parallel()
	t.Run("cancelled_close", func(t *testing.T) {
		t.Parallel()
		s := newDependencyStory(t)
		root := s.key
		child := s.issue("Stop the unfinished child", root)
		blocked := s.issue("Start after the stopped child", "", child)
		s.plan(child, `:::plan_task{#c1 role="implementer" merges="true" workspace="worktree"}
Make the change.
:::
`)
		s.plan(root, fmt.Sprintf(`:::plan_task{#delegate role="implementer" merges="false" issue=%q}
Deliver the child.
:::

:::plan_task{#after role="implementer" merges="false" needs=%q}
Use the child's verified result.
:::

:::plan_task{#sibling role="implementer" merges="false" needs=%q}
Use the child's merge.
:::

:::plan_task{#whole role="implementer" merges="false" needs=%q}
Use the whole child.
:::
`, "dispatch://"+child, dependencyRef(root, "delegate"), dependencyRef(child, "c1"), "dispatch://"+child))
		var issue createdIssue
		s.person(http.MethodGet, "/api/v1/issues/"+child, nil, http.StatusOK, &issue)
		status, answer := s.dispatchRequest(http.MethodPost, "/api/v2/issues/"+child+"/close", map[string]any{
			"request_id": uuid.NewString(), "expected_revision": issue.LastSeq, "reason": "The owner stopped this work.",
		}, "X-Dispatch-User", "step-records")
		if status != http.StatusOK && status != http.StatusCreated {
			t.Fatalf("cancel %s = %d %s", child, status, answer)
		}
		s.closedAs(child, "cancelled")
		s.holds("the child closed cancelled", root, "after", "sibling", "whole")
		s.blocked("the child closed cancelled", blocked)
	})

	t.Run("no_merge", func(t *testing.T) {
		t.Parallel()
		s := newDependencyStory(t)
		root := s.key
		child := s.issue("Write the document with no merge", root)
		blocked := s.issue("Start after the document child", "", child)
		s.verification(child, `:::check{#named when="default_branch" surface="cli" run="read the document" negative_control="Remove the document and require a failure."}
The trunk carries the document.
:::

:::check{#agreed when="default_branch" surface="cli" run="read the index" negative_control="Remove the index entry and require a failure."}
The index names the document.
:::
`)
		s.plan(child, `:::plan_task{#n1 role="implementer" merges="false" workspace="worktree"}
Write the document.
:::
`)
		s.plan(root, fmt.Sprintf(`:::plan_task{#whole role="implementer" merges="false" needs=%q}
Use the whole child.
:::
`, "dispatch://"+child))
		work := s.take(child, "n1", claim.RoleImplementer, "")
		branch := briefBranch.FindStringSubmatch(work.message)
		if len(branch) != 2 {
			t.Fatalf("the prompt of n1 on %s names no branch: %q", child, work.message)
		}
		document := s.repo.Commit(t, branch[1], map[string]string{child + ".md": "The document.\n"}, "Write the document")
		work.submit(t, s.client, report.Facts{Summary: "Wrote the document.", Commit: document, Body: "{}"})
		work.worker.endTurn()
		trunk := s.repo.Head(t, "main")
		before := s.check(child, "named")
		s.result(child, "named", trunk)
		if named := s.checkAfter(child, "named", len(before.Results)); named.PassStands.Answer != "yes" {
			t.Fatalf("the named check of %s did not pass at %s: %+v", child, trunk, named)
		}
		s.holds("the named check passed and the agreed check is pending", root, "whole")
		s.blocked("the named check passed and the agreed check is pending", blocked)
		if state := s.closeState(child); state.State == "closed" {
			t.Fatalf("the child %s closed while its agreed check was pending: %+v", child, state)
		}
		s.result(child, "agreed", trunk)
		s.closedAs(child, "verified")
		s.starts(root, "whole")
		s.admits("the child closed verified", blocked)
	})

	t.Run("unchanged_work", func(t *testing.T) {
		t.Parallel()
		s := newDependencyStory(t)
		root := s.key
		first := s.issue("Settle the unchanged task first", root)
		last := s.issue("Settle the unchanged task last", root)
		mixed := `:::plan_task{#change role="implementer" merges="true" workspace="worktree"}
Make the change.
:::

:::plan_task{#same role="planner" merges="true" workspace="worktree"}
Confirm the rest needs no change.
:::
`
		s.plan(first, mixed)
		s.plan(last, mixed)
		s.plan(root, fmt.Sprintf(`:::plan_task{#first role="implementer" merges="false" needs=%q}
Use the first child.
:::

:::plan_task{#last role="implementer" merges="false" needs=%q}
Use the second child.
:::
`, "dispatch://"+first, "dispatch://"+last))

		s.unchanged(first, "same")
		s.holds("the unchanged task settled and the changed task has not reported", root, "first")
		pull := s.implement(first, "change", "main")
		s.holds("the unchanged task settled and the change's pull request is open", root, "first")
		if _, protected := s.land(pull, "main"); !protected {
			t.Fatalf("Dispatch finalized the merge of %s#%d into main as unprotected", liveRepo, pull.number)
		}
		s.starts(root, "first")
		s.unchangedLeftNoTrace(first, pull.number)

		pull = s.implement(last, "change", "main")
		if _, protected := s.land(pull, "main"); !protected {
			t.Fatalf("Dispatch finalized the merge of %s#%d into main as unprotected", liveRepo, pull.number)
		}
		s.holds("the change is protected and the unchanged task has not reported", root, "last")
		s.unchanged(last, "same")
		s.starts(root, "last")
		s.unchangedLeftNoTrace(last, pull.number)
	})

	t.Run("unprotected_outcomes", func(t *testing.T) {
		t.Parallel()
		s := newDependencyStory(t)
		root := s.key
		child := s.issue("Merge through every outcome", root)
		stale := s.issue("Merge and lose the protection", root)
		blocked := s.issue("Start after every outcome", "", child)
		s.plan(child, `:::plan_task{#unknown role="implementer" merges="true" workspace="worktree"}
Merge while the default branch is unknown.
:::

:::plan_task{#intermediate role="implementer" merges="true" workspace="worktree"}
Merge into the stack.
:::
`)
		s.plan(stale, `:::plan_task{#stale role="implementer" merges="true" workspace="worktree"}
Merge and lose the protection.
:::
`)
		s.plan(root, fmt.Sprintf(`:::plan_task{#gate role="planner" workspace="worktree"}
Prepare the root.
:::

:::plan_task{#on-unknown role="implementer" merges="false" needs=%q}
Use the merge made while the default branch was unknown.
:::

:::plan_task{#on-intermediate role="implementer" merges="false" needs=%q}
Use the merge into the stack.
:::

:::plan_task{#on-stale role="implementer" merges="false" needs="%s %s"}
Use the whole issue whose merge lost its protection.
:::
`, dependencyRef(child, "unknown"), dependencyRef(child, "intermediate"), "dispatch://"+stale, dependencyRef(root, "gate")))

		s.repo.Commit(t, "stack", map[string]string{"stack.txt": "stack\n"}, "Open the stack")
		pull := s.implement(child, "intermediate", "stack")
		if _, protected := s.land(pull, "stack"); protected {
			t.Fatalf("Dispatch finalized the merge of %s#%d into the intermediate branch stack as protected", liveRepo, pull.number)
		}
		s.holds("the only merge went into an intermediate branch", root, "on-intermediate")
		s.blocked("the only merge went into an intermediate branch", blocked)

		pull = s.implement(stale, "stale", "main")
		merge, protected := s.land(pull, "main")
		if !protected {
			t.Fatalf("Dispatch finalized the merge of %s#%d into main as unprotected", liveRepo, pull.number)
		}
		s.correct(pull, merge)
		gate := s.take(root, "gate", claim.RolePlanner, "")
		gate.submit(t, s.client, report.Facts{Summary: "The root needed no preparation.", Body: "{}"})
		gate.worker.endTurn()
		s.holds("a newer unprotected outcome took the protected merge back", root, "on-stale")
		s.blocked("a newer unprotected outcome took the protected merge back", blocked)

		s.exec("forget the default branch", `delete from merge_window_repositories where repo = lower($1)`, liveRepo)
		s.exec("forget the recorded default branch", `delete from repository_default_branches where repo = lower($1)`, liveRepo)
		pull = s.implement(child, "unknown", "main")
		if _, protected := s.land(pull, "main"); protected {
			t.Fatalf("Dispatch finalized the merge of %s#%d as protected while the default branch was unknown", liveRepo, pull.number)
		}
		s.holds("the merge landed while the default branch was unknown", root, "on-unknown")
		s.blocked("the merge landed while the default branch was unknown", blocked)
	})
}

// TestAnIssueWithOnlyUnchangedWorkMeetsItsWaiterOnVerifiedClose runs real Dispatch and the daemon under
// the controlled runtime on a root issue whose task needs a whole child issue, and the child holds only
// an unchanged merge task. The unchanged pass opens no pull request and does not start the waiter.
// Once the child's agreed check passes, the daemon closes the child as verified and the waiter starts.
func TestAnIssueWithOnlyUnchangedWorkMeetsItsWaiterOnVerifiedClose(t *testing.T) {
	t.Parallel()
	s := newDependencyStory(t)
	root := s.key
	only := s.issue("Hold only unchanged work", root)
	s.verification(only, `:::check{#agreed when="default_branch" surface="cli" run="read the trunk" negative_control="Break the trunk and require a failure."}
The trunk still builds.
:::
`)
	s.plan(only, `:::plan_task{#same role="planner" merges="true" workspace="worktree"}
Confirm nothing needs a change.
:::
`)
	s.plan(root, fmt.Sprintf(`:::plan_task{#only role="implementer" merges="false" needs=%q}
Use the child.
:::
`, "dispatch://"+only))
	s.unchanged(only, "same")
	s.holds("only unchanged work passed and the child is open", root, "only")
	s.unchangedLeftNoTrace(only, 0)
	if state := s.closeState(only); state.State == "closed" {
		t.Fatalf("the child %s closed while its agreed check was pending: %+v", only, state)
	}
	s.result(only, "agreed", s.repo.Head(t, "main"))
	s.closedAs(only, "verified")
	s.starts(root, "only")
}

type dependencyStory struct {
	*tasksRig
	client   *dispatch.HTTPClient
	listener *idleRigListener
	db       *pgx.Conn
}

type dependencyPull struct {
	issue, branch, head, base string
	number                    int
}

func dependencyRef(issue, task string) string {
	return "dispatch://" + issue + "/artifact/plan-md#b-" + task
}

func newDependencyStory(t *testing.T) *dependencyStory {
	t.Helper()
	nats := workflowNATS(t)
	began := time.Now()
	r, client, listener := dependencyRigOn(t, nats)
	ready := time.Now()
	s := &dependencyStory{tasksRig: r, client: client, listener: listener, db: attestationProvider(r)}
	t.Cleanup(func() {
		if t.Failed() {
			s.explain()
		}
		t.Logf("%s: the rig was ready %s after its NATS server, and the story took %s more", t.Name(),
			ready.Sub(began).Round(time.Millisecond), time.Since(ready).Round(time.Millisecond))
	})
	s.exec("turn on the planned blocker delivery rule", `create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select true $$`)
	fence := uuid.NewString()
	var known []string
	if err := s.db.QueryRow(t.Context(), `select public.begin_qualified_need_activation($1::uuid)::text[]`, fence).Scan(&known); err != nil || known == nil || len(known) != 0 {
		t.Fatalf("fence the scratch Dispatch for qualified needs: %v (%v)", known, err)
	}
	var activated bool
	if err := s.db.QueryRow(t.Context(), `select public.finish_qualified_need_activation($1::uuid, array[]::uuid[])`, fence).Scan(&activated); err != nil || !activated {
		t.Fatalf("activate qualified needs in the scratch Dispatch: %t (%v)", activated, err)
	}
	s.exec("record main as the default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, r.repo.Head(t, "main"))
	return s
}

func dependencyRigOn(t *testing.T, nats string) (*tasksRig, *dispatch.HTTPClient, *idleRigListener) {
	t.Helper()
	proof := newLiveProofWith(t, nats, false, true)
	r := newTasksPodRig(t, &proof, false)
	r.repo.Identify(attestationRepositoryID)
	repository := "/repos/" + liveRepo
	app := newRigGitHubCore(t, r.repo.Head(t, "main"))
	routes := http.NewServeMux()
	app.registerRoutes(routes, repository)
	roleContents := repository + "/contents/" + repositoryRolesDir
	routes.HandleFunc("GET "+roleContents, func(w http.ResponseWriter, req *http.Request) {
		out, err := r.git.Try(r.repo.Dir(), "git", "ls-tree", "--name-only", req.URL.Query().Get("ref")+":"+repositoryRolesDir)
		if err != nil {
			app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		var entries []map[string]string
		for name := range strings.Lines(out) {
			entries = append(entries, map[string]string{"name": strings.TrimSpace(name), "type": "file"})
		}
		app.write(w, http.StatusOK, entries)
	})
	routes.HandleFunc("GET "+roleContents+"/{name}", func(w http.ResponseWriter, req *http.Request) {
		out, err := r.git.Try(r.repo.Dir(), "git", "show", "--no-ext-diff", req.URL.Query().Get("ref")+":"+repositoryRolesDir+"/"+req.PathValue("name"))
		if err != nil {
			app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		_, _ = fmt.Fprint(w, out)
	})
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			if suffix, found := strings.CutPrefix(req.URL.Path, repository+"/pulls/"); found && !strings.Contains(suffix, "/") {
				r.pullAnswers(w, req)
				return
			}
			if suffix, found := strings.CutPrefix(req.URL.Path, repository+"/pulls/"); found && strings.HasSuffix(suffix, "/commits") {
				dependencyPullCommits(r, app, w, req, repository+"/pulls/"+strings.TrimSuffix(suffix, "/commits"))
				return
			}
		}
		if r.repo.Handler(w, req) {
			return
		}
		if ref, commit := strings.CutPrefix(req.URL.Path, repository+"/commits/"); req.Method == http.MethodGet && commit {
			out, err := r.git.Try(r.repo.Dir(), "git", "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
			if err != nil {
				http.NotFound(w, req)
				return
			}
			sha := strings.TrimSpace(out)
			if strings.Contains(req.Header.Get("Accept"), "vnd.github.sha") {
				_, _ = fmt.Fprint(w, sha)
				return
			}
			app.write(w, http.StatusOK, map[string]string{"sha": sha})
			return
		}
		routes.ServeHTTP(w, req)
	}})
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: r.githubURL, env: slices.Clone(createsStaged)})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, config.Project{}, nil)
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	listener := startIdleRigListener(t, r.cfg.NatsURLs[0], "dependency-"+strings.ToLower(randomSuffix(t)[:6]), "ENVOY_WEBHOOKS=github",
		"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
	r.cfg.EnvoyURL = listener.url
	client := typedPlanDispatchClient(t, r.cfg)
	r.boot()
	r.registerArchitects()
	return r, client, listener
}

func dependencyPullCommits(r *tasksRig, app *rigGitHubCore, w http.ResponseWriter, req *http.Request, path string) {
	read := req.Clone(req.Context())
	read.URL.Path, read.URL.RawQuery = path, ""
	recorded := httptest.NewRecorder()
	if !r.repo.Handler(recorded, read) || recorded.Code != http.StatusOK {
		app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	var pull struct {
		Base struct {
			SHA string `json:"sha"`
		} `json:"base"`
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := json.Unmarshal(recorded.Body.Bytes(), &pull); err != nil {
		app.write(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
		return
	}
	commits, err := r.repo.PullCommits(pull.Base.SHA, pull.Head.SHA)
	if err != nil {
		app.write(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
		return
	}
	if req.URL.Query().Get("page") != "" && req.URL.Query().Get("page") != "1" {
		commits = []map[string]any{}
	}
	app.write(w, http.StatusOK, commits)
}

func (s *dependencyStory) explain() {
	t := s.t
	for _, issue := range s.issues {
		view, err := s.client.WorkflowSnapshot(testwait.Context(t), issue.key)
		if err != nil {
			t.Logf("explain: read %s: %v", issue.key, err)
			continue
		}
		t.Logf("explain %s: status %s open %t admission %+v", issue.key, view.Status, view.Open, view.Admission)
		for _, slot := range view.Tasks {
			t.Logf("explain %s slot %s role %s ready %t launch_ready %t attempt %q cancelled %t delivery_ready %v inputs %+v",
				issue.key, slot.ID, slot.Role, slot.Ready, slot.LaunchReady, slot.Attempt, slot.Cancelled, slot.DeliveryReady, slot.DependencyInputs)
		}
		for _, attempt := range view.Attempts {
			t.Logf("explain %s attempt %s of %s role %s current %t decision %q pass %t delivered %t report %v",
				issue.key, attempt.ID, attempt.Definition.ID, attempt.Definition.Role, attempt.Current, attempt.Decision, attempt.PassStands, attempt.Delivered, attempt.Report != nil)
		}
		for _, pull := range view.PullRequests {
			t.Logf("explain %s pull %+v", issue.key, pull)
		}
		for _, set := range view.Checks {
			t.Logf("explain %s checks %+v", issue.key, set)
		}
		var results struct {
			Checks []dependencyCheckRead `json:"checks"`
		}
		if status, answer := s.dispatchRequest(http.MethodGet, "/api/v1/issues/"+issue.key+"/results", nil, "X-Dispatch-User", "step-records"); status != http.StatusOK || json.Unmarshal(answer, &results) != nil {
			t.Logf("explain: read the results of %s = %d %s", issue.key, status, answer)
		}
		for _, check := range results.Checks {
			t.Logf("explain %s check %s: %d results, pass_stands %+v", issue.key, check.BlockID, len(check.Results), check.PassStands)
		}
		state, err := s.client.ReadCloseState(testwait.Context(t), issue.key)
		t.Logf("explain %s close: %+v (%v)", issue.key, state, err)
	}
	rows, err := s.db.Query(testwait.Context(t), `select format('%s#%s %s state %s base %s merge %s attributed %s', repo, number, coalesce(issue_key, ''), state, base_ref,
		coalesce(merge_commit_sha, ''), attribution_complete) from pull_request_heads order by number`)
	if err != nil {
		t.Logf("explain: read the pull requests: %v", err)
		return
	}
	heads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	t.Logf("explain pull_request_heads: %q (%v)", heads, err)
}

func (s *dependencyStory) exec(what, query string, args ...any) {
	s.t.Helper()
	if _, err := s.db.Exec(s.t.Context(), query, args...); err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
}

func (s *dependencyStory) issue(title, parent string, blockedBy ...string) string {
	s.t.Helper()
	body := map[string]any{"project": s.cfg.Project, "title": title, "spec": title + ".\n"}
	if parent != "" {
		body["parent"] = parent
	}
	if len(blockedBy) != 0 {
		body["blocked_by"] = blockedBy
	}
	var created struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	s.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &created)
	s.specs[created.Key] = created.PrimaryArtifactID
	s.issues = append(s.issues, walkIssue{key: created.Key, title: title})
	s.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	return created.Key
}

func (s *dependencyStory) plan(issue, markdown string) {
	s.t.Helper()
	s.on(issue)
	artifact := s.document("plan.md", markdown)
	if status, body := s.registerPlan(artifact, 1); status != http.StatusOK {
		s.t.Fatalf("register the plan of %s = %d %s", issue, status, body)
	}
	approveTypedPlan(s.tasksRig)
}

func (s *dependencyStory) verification(issue, markdown string) {
	s.t.Helper()
	s.on(issue)
	id := s.document("verification.md", markdown)
	s.person(http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
}

func (s *dependencyStory) take(issue, id string, role claim.Role, head string, pulls ...int) attestationTask {
	s.t.Helper()
	s.on(issue)
	if len(pulls) == 0 {
		pulls = []int{0}
	}
	return takeAttestationTask(s.tasksRig, s.client, id, role, head, pulls...)
}

func (s *dependencyStory) starts(issue, id string) attestationTask {
	t := s.t
	t.Helper()
	var slot dispatch.WorkflowTaskSlot
	if !testwait.Holds(dependencyWait, testwait.Poll, func() bool {
		slot = typedPlanSlot(t, readTypedPlan(t, s.client, issue), id)
		return slot.Ready || slot.LaunchReady || slot.Attempt != ""
	}) {
		t.Fatalf("%s of %s did not start within %s: %+v", id, issue, dependencyWait, slot)
	}
	return s.take(issue, id, claim.RoleImplementer, "")
}

func (s *dependencyStory) implement(issue, id, base string) dependencyPull {
	t := s.t
	t.Helper()
	task := s.take(issue, id, claim.RoleImplementer, "")
	match := briefBranch.FindStringSubmatch(task.message)
	if len(match) != 2 {
		t.Fatalf("the prompt of %s on %s names no branch: %q", id, issue, task.message)
	}
	pull := dependencyPull{issue: issue, branch: match[1], base: base}
	start := s.repo.Head(t, base)
	pull.head = s.repo.Commit(t, pull.branch, map[string]string{issue + "-" + id + ".txt": id + "\n"}, "Implement "+id)
	var opened attestationPullObservation
	title := issue + " " + id
	s.hub("join", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"head": pull.branch, "base": base, "title": title}, http.StatusCreated, &opened)
	if opened.Number == 0 || opened.ID <= 0 || opened.Head.SHA != pull.head {
		t.Fatalf("the pull request of %s on %s does not identify its head %s: %+v", id, issue, pull.head, opened)
	}
	pull.number = opened.Number
	s.exec("record the pull request's provider head", `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, base_sha, state, issue_key, title, url,
		 attribution_source, attribution_complete, event_at, checked_at,
		 verified_head_repository, verified_repository_head_sha, verified_repository_event_at, pull_repository_id, pull_request_id,
		 verified_repository_pull_repository_id, verified_repository_pull_request_id)
		values ($1, $2, $3, $4, $5, $6, 'open', $7, $8, $9, 'title_body', true, $12, now(), $1, $3, $12, $10, $11, $10, $11)`,
		liveRepo, pull.number, pull.head, pull.branch, base, start, issue, title, fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull.number),
		attestationRepositoryID, opened.ID, opened.UpdatedAt)
	task.submit(t, s.client, report.Facts{Summary: "Implemented " + id + ".", Commit: pull.head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull.number}})
	task.worker.endTurn()
	return pull
}

func (s *dependencyStory) unchanged(issue, id string) {
	s.t.Helper()
	task := s.take(issue, id, claim.RolePlanner, "")
	task.submit(s.t, s.client, report.Facts{Summary: "The work needed no change.", Body: "{}"})
	task.worker.endTurn()
}

func (s *dependencyStory) land(pull dependencyPull, target string) (string, bool) {
	t := s.t
	t.Helper()
	path := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, pull.number)
	var object map[string]any
	s.hub("merge", http.MethodGet, path, nil, http.StatusOK, &object)
	merged := mergeAttestationInput(s.tasksRig, target, pull.branch)
	s.hub("merge", http.MethodPatch, path, map[string]string{"state": "closed"}, http.StatusOK, nil)
	s.githubMu.Lock()
	s.merged[pull.number] = merged
	s.githubMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	object["state"], object["merged"], object["merge_commit_sha"] = "closed", true, merged
	object["merged_at"], object["closed_at"], object["updated_at"] = now, now, now
	object["user"] = map[string]any{"login": "fixture-worker", "type": "User"}
	payload, err := json.Marshal(map[string]any{
		"action": "closed", "number": pull.number, "pull_request": object,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker", "type": "User"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(findingWebhookSecret))
	mac.Write(payload)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.listener.url+"/webhook/github", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", "land-"+pull.issue+"-"+strconv.Itoa(pull.number))
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("Envoy webhook of merged %s#%d = %d %s", liveRepo, pull.number, response.StatusCode, body)
	}
	var protected bool
	testwait.WithinPolling(t, dependencyWait, testwait.Poll, fmt.Sprintf("Dispatch to finalize %s#%d", liveRepo, pull.number), func() bool {
		final, found := s.finalized(pull.issue, pull.number, merged)
		protected = final.Protected
		return found
	})
	t.Logf("Dispatch finalized %s#%d of %s into %s at %s with protected=%t", liveRepo, pull.number, pull.issue, target, merged, protected)
	return merged, protected
}

type dependencyFinalization struct {
	Number    int    `json:"number"`
	Head      string `json:"head"`
	Merge     string `json:"merge"`
	Base      string `json:"base"`
	State     string `json:"state"`
	Protected bool   `json:"protected"`
}

func (s *dependencyStory) finalized(issue string, number int, merge string) (dependencyFinalization, bool) {
	s.t.Helper()
	var newest dependencyFinalization
	found := false
	for _, event := range scratchEventsOf(s.t, s.dispatch.base, issue) {
		if event.Type != "pull_request.finalized" {
			continue
		}
		var final dependencyFinalization
		if err := json.Unmarshal(event.Payload, &final); err != nil {
			s.t.Fatal(err)
		}
		if final.Number == number && (merge == "" || final.Merge == merge) {
			newest, found = final, true
		}
	}
	return newest, found
}

func (s *dependencyStory) correct(pull dependencyPull, merge string) {
	t := s.t
	t.Helper()
	var id int64
	if err := s.db.QueryRow(t.Context(), `with next as (
			update issues set last_seq = last_seq + 1 where key = $1 returning last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, last_seq, 'pull_request.finalized', '{"kind":"system","id":"pull-request-finalized"}',
			jsonb_build_object('repository', $2::text, 'number', $3::int, 'head', $4::text, 'merge', $5::text,
				'base', 'main', 'state', 'merged', 'protected', false), false from next
		returning id`, pull.issue, liveRepo, pull.number, pull.head, merge).Scan(&id); err != nil {
		t.Fatalf("record the newer unprotected outcome of %s#%d: %v", liveRepo, pull.number, err)
	}
	if final, found := s.finalized(pull.issue, pull.number, merge); !found || final.Protected {
		t.Fatalf("the newest outcome of %s#%d is %+v, want the unprotected correction %d", liveRepo, pull.number, final, id)
	}
}

func (s *dependencyStory) holds(stage, issue string, ids ...string) {
	t := s.t
	t.Helper()
	view := readTypedPlan(t, s.client, issue)
	for _, id := range ids {
		slot := typedPlanSlot(t, view, id)
		if slot.Ready || slot.LaunchReady || slot.Attempt != "" || len(taskAttempts(view, id)) != 0 {
			t.Fatalf("%s: %s of %s started: %+v", stage, id, issue, slot)
		}
	}
}

func (s *dependencyStory) blocked(stage, issue string) {
	t := s.t
	t.Helper()
	if admission := readTypedPlan(t, s.client, issue).Admission; admission.Eligible {
		t.Fatalf("%s: the blocked issue %s is eligible: %+v", stage, issue, admission)
	}
	if launches := launchesOfToken(s.rt, s.tokenOf(issue, claim.RoleArchitect)); launches != 0 {
		t.Fatalf("%s: the daemon started %d architects of the blocked issue %s", stage, launches, issue)
	}
}

func (s *dependencyStory) admits(stage, issue string) {
	t := s.t
	t.Helper()
	architect := s.tokenOf(issue, claim.RoleArchitect)
	if testwait.Holds(dependencyWait, testwait.Poll, func() bool { return launchesOfToken(s.rt, architect) > 0 }) {
		return
	}
	t.Fatalf("%s: the daemon did not start the blocked issue %s within %s; admission %+v", stage, issue, dependencyWait,
		readTypedPlan(t, s.client, issue).Admission)
}

func (s *dependencyStory) closeState(issue string) dispatch.CloseState {
	s.t.Helper()
	state, err := s.client.ReadCloseState(s.t.Context(), issue)
	if err != nil {
		s.t.Fatalf("read the close of %s: %v", issue, err)
	}
	return state
}

func (s *dependencyStory) closedAs(issue, disposition string) {
	t := s.t
	t.Helper()
	var state dispatch.CloseState
	if !testwait.Holds(dependencyWait, testwait.Poll, func() bool {
		state = s.closeState(issue)
		return state.State == "closed"
	}) {
		t.Fatalf("%s did not close within %s: %+v", issue, dependencyWait, state)
	}
	if state.Disposition != disposition {
		t.Fatalf("%s closed %s, want %s: %+v", issue, state.Disposition, disposition, state)
	}
}

func (s *dependencyStory) result(issue, check, commit string) {
	s.t.Helper()
	s.person(http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]string{
		"check": check, "verdict": "pass", "commit": commit, "surface": "cli", "run": "check " + check,
		"observed": "The check passed at " + commit + ".", "negative_control": "Break " + check + " and require a failure.",
	}, http.StatusCreated, nil)
}

func (s *dependencyStory) deploy(commit string) {
	s.t.Helper()
	var deployed struct {
		Program string `json:"program"`
		Commit  string `json:"commit"`
	}
	s.person(http.MethodPost, "/api/v2/deploys", map[string]string{"repo": liveRepo, "program": dependencyTargetProgram, "commit": commit}, http.StatusCreated, &deployed)
	if deployed.Program != dependencyTargetProgram || deployed.Commit != commit {
		s.t.Fatalf("Dispatch recorded %+v, want %s at %s", deployed, dependencyTargetProgram, commit)
	}
}

type dependencyCheckRead struct {
	BlockID    string            `json:"block_id"`
	Results    []json.RawMessage `json:"results"`
	PassStands struct {
		Answer string `json:"answer"`
		Reason string `json:"reason"`
		Commit string `json:"commit"`
	} `json:"pass_stands"`
}

func (s *dependencyStory) check(issue, id string) dependencyCheckRead {
	s.t.Helper()
	var read struct {
		Checks []dependencyCheckRead `json:"checks"`
	}
	s.person(http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, http.StatusOK, &read)
	for _, check := range read.Checks {
		if check.BlockID == id {
			return check
		}
	}
	s.t.Fatalf("the results of %s hold no check %s: %+v", issue, id, read.Checks)
	return dependencyCheckRead{}
}

func (s *dependencyStory) checkAfter(issue, id string, results int) dependencyCheckRead {
	t := s.t
	t.Helper()
	var found dependencyCheckRead
	if !testwait.Holds(dependencyWait, testwait.Poll, func() bool {
		found = s.check(issue, id)
		return len(found.Results) > results
	}) {
		t.Fatalf("the check %s of %s did not read the new result within %s: %+v", id, issue, dependencyWait, found)
	}
	return found
}

func (s *dependencyStory) unchangedLeftNoTrace(issue string, changed int) {
	t := s.t
	t.Helper()
	view := readTypedPlan(t, s.client, issue)
	if slices.ContainsFunc(view.PullRequests, func(pull dispatch.WorkflowPull) bool { return pull.Number != changed }) {
		t.Fatalf("the unchanged task of %s opened a pull request: %+v", issue, view.PullRequests)
	}
	for _, event := range scratchEventsOf(t, s.dispatch.base, issue) {
		var final dependencyFinalization
		if event.Type == "pull_request.finalized" && json.Unmarshal(event.Payload, &final) == nil && final.Number != changed {
			t.Fatalf("Dispatch finalized a merge for the unchanged task of %s: %s", issue, event.Payload)
		}
	}
}
