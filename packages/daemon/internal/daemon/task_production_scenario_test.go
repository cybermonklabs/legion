package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type productionStory struct {
	r        *tasksRig
	client   *dispatch.HTTPClient
	provider *pgx.Conn
	begun    time.Time
	last     time.Time
}

func (s *productionStory) stage(name string) {
	now := time.Now()
	s.r.t.Logf("stage %s: +%.2fs (%.2fs)", name, now.Sub(s.begun).Seconds(), now.Sub(s.last).Seconds())
	s.last = now
}

// TestMergedWorkClosesOnItsOwnChecksWithoutAnAddedTester follows each delivery of one project from
// its named merge task to one verified close, and counts every start the merges could have added.
func TestMergedWorkClosesOnItsOwnChecksWithoutAnAddedTester(t *testing.T) {
	t.Parallel()
	begun := time.Now()
	t.Cleanup(func() { t.Logf("cleanup ended: +%.2fs", time.Since(begun).Seconds()) })
	s := newProductionStory(t, 2)
	s.begun, s.last = begun, begun
	s.stage("boot")
	t.Cleanup(func() { t.Logf("cleanup begun: +%.2fs", time.Since(begun).Seconds()) })
	r, client := s.r, s.client
	plain, legacy := r.issues[0].key, r.issues[1].key

	r.on(plain)
	branch := claim.IssueBranch(plain)
	base := r.repo.Head(t, "main")
	head := r.repo.Commit(t, branch, map[string]string{"plain.txt": "plain change\n"}, "Implement the plain change")
	number := s.pull(branch, head, base)
	link := "dispatch://" + plain + "/artifact/plan-md#b-"
	plan := s.selectPlan(fmt.Sprintf(`:::plan_task{#work role="implementer" workspace="worktree"}
Implement the change.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q}
Review the change independently.
:::

:::plan_task{#deliver role="merger" merge_of="work" needs=%[2]q}
Merge the reviewed change.
:::

:::plan_task{#follow role="implementer" workspace="worktree" needs=%[3]q}
Build on the delivered change.
:::
`, link+"work", link+"review", link+"deliver"))
	if plan.MergeMode != dispatch.ExplicitMerges || !slices.ContainsFunc(plan.Tasks, func(task dispatch.WorkflowTask) bool {
		return task.ID == "deliver" && task.MergeOf == "work" && task.Role == string(claim.RoleMerger)
	}) {
		t.Fatalf("the selected plan does not name its delivery in a merge task: %+v", plan)
	}
	s.stage("plan")

	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number}})
	work.worker.endTurn()
	s.stage("work")
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, number)
	held := readTypedPlan(t, client, plain)
	requireTaskNotStarted(r, held, "deliver")
	requireTaskNotStarted(r, held, "follow")
	review.submit(t, client, report.Facts{Summary: "The change passes review.", Verdict: "pass", Commit: head, Body: "{}"})
	review.worker.endTurn()
	s.stage("review")
	merger := s.takeMerger("deliver", head, number)
	s.stage("merger")
	if attempt := attestationAttempt(t, readTypedPlan(t, client, plain), merger.start.Run); attempt.Definition.MergeOf != "work" {
		t.Fatalf("the started merge task names %q, want the delivery of work: %+v", attempt.Definition.MergeOf, attempt.Definition)
	}
	requireTaskNotStarted(r, readTypedPlan(t, client, plain), "follow")
	merged := s.deliver(merger, number, head, branch, work.start.Run)
	s.stage("deliver")
	follow := takeAttestationTask(r, client, "follow", claim.RoleImplementer, merged, 0)
	s.stage("follow start")
	built := s.checkout(follow, merged)
	follow.submit(t, client, report.Facts{Summary: "Built on the delivered change.", Commit: built, Body: "{}"})
	follow.worker.endTurn()
	s.stage("follow")
	s.verifiedOnce(plain)
	s.stage("close")
	s.noAddedTester(plain, plan, 0)
	s.stage("counted")

	s.replay(plain)
	s.stage("replay")
	r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleTester}
	r.d.stop()
	s.stage("stop")
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	s.stage("reboot")
	for _, c := range r.claims {
		if c.issue == legacy {
			c.reconnect()
		}
	}
	s.stage("reconnect")
	s.noAddedTester(plain, plan, 0)
	s.verifiedOnce(plain)
	s.stage("recounted")

	r.on(legacy)
	branch = claim.IssueBranch(legacy)
	base = r.repo.Head(t, "main")
	head = r.repo.Commit(t, branch, map[string]string{"legacy.txt": "legacy change\n"}, "Implement the legacy change")
	number = s.pull(branch, head, base)
	link = "dispatch://" + legacy + "/artifact/plan-md#b-"
	plan = s.selectPlan(fmt.Sprintf(`:::plan_task{#work role="implementer" workspace="worktree"}
Implement the change.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q}
Review the change independently.
:::

:::plan_task{#deliver role="merger" merge_of="work" needs=%[2]q}
Merge the reviewed change.
:::
`, link+"work", link+"review"))
	s.stage("legacy plan")
	work = takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number}})
	work.worker.endTurn()
	s.stage("legacy work")
	review = takeAttestationTask(r, client, "review", claim.RoleReviewer, head, number)
	review.submit(t, client, report.Facts{Summary: "The change passes review.", Verdict: "pass", Commit: head, Body: "{}"})
	review.worker.endTurn()
	s.stage("legacy review")
	merger = s.takeMerger("deliver", head, number)
	s.stage("legacy merger")
	s.deliver(merger, number, head, branch, work.start.Run)
	s.stage("legacy deliver")
	s.verifiedOnce(legacy)
	s.stage("legacy close")
	s.noAddedTester(legacy, plan, 0)
	s.replay(legacy)
	s.stage("legacy replay")
	s.verifiedOnce(legacy)
	s.noAddedTester(legacy, plan, 0)
	s.stage("legacy counted")
}

func newProductionStory(t *testing.T, issues int) *productionStory {
	t.Helper()
	begun := time.Now()
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	t.Logf("rig: nats and proof +%.2fs", time.Since(begun).Seconds())
	r := newTasksPodRig(t, &proof, false)
	t.Logf("rig: pod rig +%.2fs", time.Since(begun).Seconds())
	r.repo.Identify(attestationRepositoryID)
	repository := "/repos/" + liveRepo
	app := newRigGitHubCore(t, r.repo.Head(t, "main"))
	routes := http.NewServeMux()
	app.registerRoutes(routes, repository)
	routes.HandleFunc("GET "+repository+"/contents/"+repositoryRolePath(claim.RolePlanner), func(w http.ResponseWriter, _ *http.Request) {
		app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	})
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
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
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: r.githubURL, env: createsStaged})
	t.Logf("rig: dispatch +%.2fs", time.Since(begun).Seconds())
	provider, err := pgx.Connect(t.Context(), board.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	t.Cleanup(func() { _ = provider.Close(testwait.Context(t)) })
	fence := uuid.NewString()
	var known []string
	if err := provider.QueryRow(t.Context(), `select public.begin_named_merge_activation($1)::text[]`, fence).Scan(&known); err != nil || len(known) != 0 {
		t.Fatalf("fence the named-merge rollout of the scratch Dispatch: %v, %v", known, err)
	}
	var activated bool
	if err := provider.QueryRow(t.Context(), `select public.finish_named_merge_activation($1, array[]::uuid[])`, fence).Scan(&activated); err != nil || !activated {
		t.Fatalf("activate named merges on the scratch Dispatch: %t, %v", activated, err)
	}
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, issues, config.Project{}, nil)
	t.Logf("rig: seeded +%.2fs", time.Since(begun).Seconds())
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	client := typedPlanDispatchClient(t, r.cfg)
	r.boot()
	t.Logf("rig: booted +%.2fs", time.Since(begun).Seconds())
	r.registerArchitects()
	return &productionStory{r: r, client: client, provider: provider}
}

func (s *productionStory) takeMerger(id, head string, pull int) attestationTask {
	r := s.r
	t := r.t
	t.Helper()
	var task attestationTask
	var received shimwire.Prompt
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the native "+id+" prompt", func() bool {
		r.attach()
		for _, c := range r.claims {
			if c.issue != r.key || c.role != claim.RoleMerger {
				continue
			}
			select {
			case p := <-c.prompts:
				text, body, ok := strings.Cut(p.Message, "\n\nTask report identity: ")
				if !ok || !strings.HasPrefix(text, "Work on task ") {
					if before, begun := c.begunAt(p); begun {
						c.awaitTurn(p, before)
					} else {
						c.startTurn(p)
					}
					c.endTurn()
					continue
				}
				var identity reportTaskIdentity
				if err := json.NewDecoder(strings.NewReader(body)).Decode(&identity); err != nil || identity.Run == "" ||
					identity.Launch == 0 || identity.BindingID != p.DeliveryID {
					t.Fatalf("the %s prompt lacks its launch identity: %+v (%v)", id, p, err)
				}
				view := readTypedPlan(t, s.client, r.key)
				attempt := attestationAttempt(t, view, identity.Run)
				if attempt.Definition.ID != id {
					c.prompts <- p
					continue
				}
				slot := typedPlanSlot(t, view, id)
				if !attempt.Current || slot.Attempt != identity.Run || attempt.Definition.Role != string(claim.RoleMerger) {
					t.Fatalf("the %s prompt names a different selected attempt: %+v, slot %+v", id, attempt, slot)
				}
				for _, launch := range attempt.Launches {
					if launch.Number == identity.Launch && launch.Placement != nil && !launch.Retired && launch.Session == c.session &&
						strings.EqualFold(launch.Placement.Repository, liveRepo) && launch.Placement.Revision == head && launch.Placement.PullRequest == pull {
						task.placement = *launch.Placement
					}
				}
				if task.placement.Repository == "" {
					t.Fatalf("the %s prompt has no confirmed launch for %s#%d at %s: %+v", id, liveRepo, pull, head, attempt)
				}
				saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, identity.Run)
				if err != nil || !found || saved.Launch != identity.Launch || saved.Claim != c.token || saved.Session != c.session {
					t.Fatalf("the %s prompt lacks its saved process: %+v (%v)", id, saved, err)
				}
				task.worker, task.start, task.saved, task.message, received = c, identity, saved, p.Message, p
				return true
			default:
			}
		}
		return false
	})
	if before, begun := task.worker.begunAt(received); begun {
		task.worker.awaitTurn(received, before)
	} else {
		task.worker.startTurn(received)
	}
	return task
}

func (s *productionStory) pull(branch, head, base string) int {
	r := s.r
	r.t.Helper()
	var pull struct {
		Number int   `json:"number"`
		ID     int64 `json:"id"`
	}
	title := r.key + " change"
	r.hub("join", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"head": branch, "base": "main", "title": title}, http.StatusCreated, &pull)
	if pull.Number == 0 || pull.ID <= 0 {
		r.t.Fatalf("the pull of %s has no provider identity: %+v", branch, pull)
	}
	attestationProvider(r)
	recordAttestationPull(r, s.provider, pull.Number, pull.ID, title, branch, head, base)
	return pull.Number
}

func (s *productionStory) selectPlan(markdown string) dispatch.WorkflowPlan {
	r := s.r
	r.t.Helper()
	artifact := r.document("plan.md", markdown)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("select the plan of %s = %d %s", r.key, status, body)
	}
	approveTypedPlan(r)
	view := readTypedPlan(r.t, s.client, r.key)
	if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != artifact {
		r.t.Fatalf("the plan of %s did not take effect: %+v", r.key, view.Plan)
	}
	return *view.Plan
}

func (s *productionStory) deliver(merger attestationTask, number int, head, branch, work string) string {
	r := s.r
	t := r.t
	t.Helper()
	merged := mergeAttestationInput(r, "main", branch)
	if !r.ancestor(head, merged) {
		t.Fatalf("main at %s does not contain the delivered head %s", merged, head)
	}
	if _, err := s.provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now()) on conflict (repo) do update set base_sha = excluded.base_sha, read_at = excluded.read_at`,
		liveRepo, merged); err != nil {
		t.Fatalf("record the protected tip %s: %v", merged, err)
	}
	if tag, err := s.provider.Exec(t.Context(), `update pull_request_heads
		set state = 'merged', merge_commit_sha = $4, merged_at = now(), event_at = now(), checked_at = now(),
		    verified_repository_event_at = now()
		where repo = $1 and number = $2 and head_sha = $3 and base_ref = 'main'`, liveRepo, number, head, merged); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the protected merge of #%d at %s: %v", number, merged, err)
	}
	if _, err := s.provider.Exec(t.Context(), `with next as (
			update issues set last_seq = last_seq + 1 where key = $1 returning last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, last_seq, 'pull_request.finalized', '{"kind":"system","id":"pull-request-finalized"}',
			jsonb_build_object('repository', $2::text, 'number', $3::int, 'head', $4::text, 'merge', $5::text,
				'state', 'merged', 'base', 'main', 'protected', true), false from next`,
		r.key, liveRepo, number, head, merged); err != nil {
		t.Fatalf("record the protected finalization of #%d at %s: %v", number, merged, err)
	}
	merger.submit(t, s.client, report.Facts{Summary: "Merged the reviewed change.", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number, MergeCommit: merged}})
	merger.worker.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to confirm the protected delivery of "+r.key, func() bool {
		view := readTypedPlan(t, s.client, r.key)
		return attestationAttempt(t, view, work).Delivered && slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Number == number && p.Protected && p.Merge == merged && p.State == "merged"
		})
	})
	return merged
}

func (s *productionStory) replay(issue string) {
	r := s.r
	t := r.t
	t.Helper()
	events, err := s.client.EventsAfter(t.Context(), issue, 0)
	if err != nil {
		t.Fatal(err)
	}
	var last uint64
	for _, raw := range events {
		var event struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &event); err != nil || event.ID == 0 {
			t.Fatalf("decode a stored event of %s: %v", issue, err)
		}
		if event.Type != "workflow.report.accepted" {
			continue
		}
		subject := "notifications.dispatch.issue." + r.cfg.Project + "." + issue + "." + event.Type
		if err := r.putEnvelope(subject, "dispatch", intake.DispatchEventID(event.ID), string(raw)); err != nil {
			t.Fatal(err)
		}
		stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
		if err != nil {
			t.Fatal(err)
		}
		message, err := stream.GetLastMsgForSubject(t.Context(), subject)
		if err != nil {
			t.Fatal(err)
		}
		last = max(last, message.Sequence)
	}
	dispatchHandled(t, r.js, r.cfg.Project, last)
}

func (s *productionStory) checkout(task attestationTask, revision string) string {
	r := s.r
	t := r.t
	t.Helper()
	name := briefBranch.FindStringSubmatch(task.message)
	if len(name) != 2 {
		t.Fatalf("task %s did not get its own branch: %q", task.start.Run, task.message)
	}
	branch := name[1]
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, task.placement.Revision)
	if err := r.pod.runWorkingCopy(task.worker.token, branch, false); err != nil {
		t.Fatal(err)
	}
	dir := r.taskDir(branch)
	if got := r.inPod(dir, "rev-parse", "HEAD"); got != revision {
		t.Fatalf("task %s checked out %s, want the protected revision %s", task.start.Run, got, revision)
	}
	if err := os.WriteFile(filepath.Join(r.local(r.key, dir), task.start.Run+".txt"), []byte("built on the delivery\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(dir, "add", ".")
	r.inPod(dir, "commit", "--quiet", "-m", "Build on the delivered change")
	r.inPod(dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
	return r.inPod(dir, "rev-parse", "HEAD")
}

func (s *productionStory) verifiedOnce(issue string) {
	r := s.r
	t := r.t
	t.Helper()
	var state dispatch.CloseState
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to record the verified close of "+issue, func() bool {
		var err error
		if state, err = s.client.ReadCloseState(t.Context(), issue); err != nil {
			t.Fatal(err)
		}
		return state.State == "closed"
	})
	var closes int
	for _, event := range scratchEventsOf(t, r.dispatch.base, issue) {
		if event.Type == "issue.closed" {
			closes++
		}
	}
	if state.Disposition != "verified" || closes != 1 {
		t.Errorf("%s closed %d times with disposition %q, want one verified close: %+v", issue, closes, state.Disposition, state)
	}
}

func (s *productionStory) noAddedTester(issue string, plan dispatch.WorkflowPlan, planned int) {
	r := s.r
	t := r.t
	t.Helper()
	view := readTypedPlan(t, s.client, issue)
	var ids []string
	for _, task := range plan.Tasks {
		ids = append(ids, task.ID)
	}
	if view.Plan == nil || view.Plan.ID != plan.ID || *view.Plan.Version != *plan.Version || len(view.Plan.Tasks) != len(ids) {
		t.Errorf("the selected plan of %s changed after its merge: %+v, was %+v", issue, view.Plan, plan)
	}
	for _, slot := range view.Tasks {
		if !slot.Cancelled && (strings.HasPrefix(slot.ID, "generated/production/") || slot.Role == string(claim.RoleTester) && !slices.Contains(ids, slot.ID)) {
			t.Errorf("the merge of %s exposed tester slot %s: %+v", issue, slot.ID, slot)
		}
	}
	assigned, unassigned := s.starts(issue, claim.RoleTester)
	if assigned != planned || unassigned != 0 {
		t.Errorf("%s started %d planned and %d unassigned testers, want %d planned and none unassigned", issue, assigned, unassigned, planned)
	}
}

func (s *productionStory) starts(issue string, role claim.Role) (assigned, unassigned int) {
	r := s.r
	t := r.t
	t.Helper()
	for _, call := range r.rt.Calls() {
		if call.Method != "Spawn" && call.Method != "Resume" || call.Spec.Issue != issue || call.Spec.Role != role {
			continue
		}
		var launches int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from task_agent_launches
			where issue = $1 and claim_token = $2`, issue, string(call.Spec.Claim)).Scan(&launches); err != nil {
			t.Fatal(err)
		}
		if launches == 0 {
			unassigned++
		} else {
			assigned++
		}
	}
	return assigned, unassigned
}
