package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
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
	s := newProductionStory(t, 2)
	r, client := s.r, s.client
	plain, legacy := r.issues[0].key, r.issues[1].key

	r.on(plain)
	branch := claim.IssueBranch(plain)
	base := r.repo.Head(t, "main")
	head := r.repo.Commit(t, branch, map[string]string{"plain.txt": "plain change\n"}, "Implement the plain change")
	number := s.pull(branch, head, base)
	link := "dispatch://" + plain + "/artifact/plan-md#b-"
	plainPlan := s.selectPlan(fmt.Sprintf(`:::plan_task{#work role="implementer" workspace="worktree"}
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
	if plainPlan.MergeMode != dispatch.ExplicitMerges || !slices.ContainsFunc(plainPlan.Tasks, func(task dispatch.WorkflowTask) bool {
		return task.ID == "deliver" && task.MergeOf == "work" && task.Role == string(claim.RoleMerger)
	}) {
		t.Fatalf("the selected plan does not name its delivery in a merge task: %+v", plainPlan)
	}
	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number}})
	work.worker.endTurn()
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, number)
	held := readTypedPlan(t, client, plain)
	requireTaskNotStarted(r, held, "deliver")
	requireTaskNotStarted(r, held, "follow")
	review.submit(t, client, report.Facts{Summary: "The change passes review.", Verdict: "pass", Commit: head, Body: "{}"})
	review.worker.endTurn()
	merger := s.takeMerger("deliver", head, number)
	if attempt := attestationAttempt(t, readTypedPlan(t, client, plain), merger.start.Run); attempt.Definition.MergeOf != "work" {
		t.Fatalf("the started merge task names %q, want the delivery of work: %+v", attempt.Definition.MergeOf, attempt.Definition)
	}
	requireTaskNotStarted(r, readTypedPlan(t, client, plain), "follow")
	merged := s.deliver(merger, number, head, branch, work.start.Run)
	follow := takeAttestationTask(r, client, "follow", claim.RoleImplementer, merged, 0)
	built := s.checkout(follow, merged)
	follow.submit(t, client, report.Facts{Summary: "Built on the delivered change.", Commit: built, Body: "{}"})
	follow.worker.endTurn()
	s.noAddedTester(plain, plainPlan, 0)
	s.verifiedOnce(plain)
	s.stage("plain closed")

	r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleTester}
	s.reboot(legacy)
	s.noAddedTester(plain, plainPlan, 0)
	s.verifiedOnce(plain)

	r.on(legacy)
	branch = claim.IssueBranch(legacy)
	base = r.repo.Head(t, "main")
	head = r.repo.Commit(t, branch, map[string]string{"legacy.txt": "legacy change\n"}, "Implement the legacy change")
	number = s.pull(branch, head, base)
	link = "dispatch://" + legacy + "/artifact/plan-md#b-"
	legacyPlan := s.selectPlan(fmt.Sprintf(`:::plan_task{#work role="implementer" workspace="worktree"}
Implement the change.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q}
Review the change independently.
:::

:::plan_task{#deliver role="merger" merge_of="work" needs=%[2]q}
Merge the reviewed change.
:::
`, link+"work", link+"review"))
	work = takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number}})
	work.worker.endTurn()
	review = takeAttestationTask(r, client, "review", claim.RoleReviewer, head, number)
	review.submit(t, client, report.Facts{Summary: "The change passes review.", Verdict: "pass", Commit: head, Body: "{}"})
	review.worker.endTurn()
	merger = s.takeMerger("deliver", head, number)
	s.deliver(merger, number, head, branch, work.start.Run)
	s.noAddedTester(legacy, legacyPlan, 0)
	s.closesUnderRetiredSetting(legacy)
	s.verifiedOnce(legacy)
	s.stage("legacy closed")

	s.replay(plain, legacy)
	s.verifiedOnce(plain)
	s.noAddedTester(plain, plainPlan, 0)
	s.verifiedOnce(legacy)
	s.noAddedTester(legacy, legacyPlan, 0)
	s.stage("replayed")
}

// TestTheArchitectAndTheAssignedCheckerSignTheChecksOfMergedWork delivers work that a pre-merge tester
// attests. The architect records one post-merge check itself, and a planned check step assigned to the
// pre-merge tester's agent records the other. Each pass carries its own signed actor, the plan stays as
// selected, and no start beyond the assigned agent follows the merge, a replay or a restart.
func TestTheArchitectAndTheAssignedCheckerSignTheChecksOfMergedWork(t *testing.T) {
	t.Parallel()
	s := newProductionStory(t, 1)
	r, client := s.r, s.client
	key := r.issues[0].key
	r.on(key)
	s.approveVerification(`:::check{#merge-ready when="before_merge" surface="cli" run="check the tested head" negative_control="Revert the change and observe a failed check."}
The tested head passes before it merges.
:::

:::check{#merge-smoke when="after_merge"}
Verify merge-smoke on the protected merge.
:::

:::check{#merge-verify when="after_merge"}
Verify merge-verify on the protected merge.
:::
`)
	branch := claim.IssueBranch(key)
	base := r.repo.Head(t, "main")
	head := r.repo.Commit(t, branch, map[string]string{"checked.txt": "checked change\n"}, "Implement the checked change")
	number := s.pull(branch, head, base)
	link := "dispatch://" + key + "/artifact/"
	plan := s.selectPlan(fmt.Sprintf(`:::plan_task{#work role="implementer" workspace="worktree"}
Implement the change.
:::

:::plan_task{#test role="tester" agent="qa" needs=%[1]q attests=%[1]q pull_request=%[5]q}
Test the change before it merges.
:::

:::plan_task{#deliver role="merger" merge_of="work" needs=%[2]q}
Merge the tested change.
:::

:::plan_task{#verify role="tester" agent="qa" needs=%[3]q check=%[4]q}
Check the protected delivery.
:::
`, link+"plan-md#b-work", link+"plan-md#b-test", link+"plan-md#b-deliver", link+"verification-md#b-merge-verify",
		fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number)))
	if !slices.ContainsFunc(plan.Tasks, func(task dispatch.WorkflowTask) bool {
		return task.ID == "verify" && task.Check != nil && task.Agent == "qa" && task.Role == string(claim.RoleTester)
	}) {
		t.Fatalf("the selected plan does not assign its check step to the tester's agent: %+v", plan.Tasks)
	}
	s.stage("plan")

	work := s.take("work", claim.RoleImplementer, base, 0)
	work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number}})
	work.worker.endTurn()
	test := s.take("test", claim.RoleTester, head, number)
	t.Run("assigned_pull_confirmed_before_the_launch_is_saved", func(t *testing.T) {
		t.Skip("switched on at the head that joins the check-task change with the signed assigned-pull change")
		s.signedPullBeforeLaunch(t, test, number, head)
	})
	s.signedPass(test.saved.Session, "merge-ready", head, "cli")
	tested := test.submit(t, client, report.Facts{Summary: "The change passes its tests.", Commit: head, Body: "{}"})
	test.worker.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the pre-merge tester's pass", func() bool {
		return attestationAttempt(t, readTypedPlan(t, client, key), tested.Run).PassStands
	})
	merger := s.takeMerger("deliver", head, number)
	merged := s.deliver(merger, number, head, branch, work.start.Run)
	s.stage("delivered")

	before := readTypedPlan(t, client, key)
	smoke := s.signedPass(r.worker(claim.RoleArchitect).session, "merge-smoke", merged, "")
	if smoke.Role != string(claim.RoleArchitect) {
		t.Errorf("the architect's own pass of merge-smoke was recorded for role %q, want architect: %+v", smoke.Role, smoke)
	}
	s.requireSignedActor("merge-smoke", smoke.ID, r.worker(claim.RoleArchitect).session)
	s.requireUnchangedSelection(before, readTypedPlan(t, client, key), work.start.Run, test, tested)
	s.stage("architect pass")

	verify := s.take("verify", claim.RoleTester, merged, 0)
	if verify.worker.token != test.worker.token || verify.saved.Session != test.saved.Session {
		t.Errorf("the check step verify runs as claim %s session %s, want the agent its task assigns: claim %s session %s of the pre-merge tester",
			verify.worker.token, verify.saved.Session, test.worker.token, test.saved.Session)
	}
	if agents := s.testerAgents(key); len(agents) != 1 {
		t.Errorf("%s started %d tester agents %v, want the one agent the plan assigns", key, len(agents), agents)
	}
	checked := s.signedPass(verify.saved.Session, "merge-verify", merged, "")
	s.requireSignedActor("merge-verify", checked.ID, test.saved.Session)
	verify.submit(t, client, report.Facts{Summary: "Checked the protected delivery.", Verdict: "pass", Commit: merged, Body: "{}"})
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to settle the check step on its assigned pass", func() bool {
		return attestationAttempt(t, readTypedPlan(t, client, key), verify.start.Run).Decision == string(report.TaskPass)
	})
	verify.worker.endTurn()
	s.requireOneLaunch(verify)
	s.stage("assigned pass")
	s.verifiedOnce(key)
	s.requireOneAssignedTester(key, plan, test)
	s.stage("closed")

	s.replay(key)
	r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleTester}
	s.reboot()
	s.verifiedOnce(key)
	s.requireOneAssignedTester(key, plan, test)
	s.requireSignedActor("merge-smoke", smoke.ID, r.worker(claim.RoleArchitect).session)
	s.requireSignedActor("merge-verify", checked.ID, test.saved.Session)
	s.requireUnchangedSelection(before, readTypedPlan(t, client, key), work.start.Run, test, tested)
	s.requireOneLaunch(verify)
	s.stage("replayed and rebooted")
}

func newProductionStory(t *testing.T, issues int) *productionStory {
	t.Helper()
	begun := time.Now()
	t.Cleanup(func() { t.Logf("cleanup ended: +%.2fs", time.Since(begun).Seconds()) })
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	r := newTasksPodRig(t, &proof, false)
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
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	client := typedPlanDispatchClient(t, r.cfg)
	r.boot()
	r.registerArchitects()
	s := &productionStory{r: r, client: client, provider: provider, begun: begun, last: begun}
	s.stage("boot")
	t.Cleanup(func() { t.Logf("cleanup begun: +%.2fs", time.Since(begun).Seconds()) })
	return s
}

func (s *productionStory) reboot(open ...string) {
	r := s.r
	r.t.Helper()
	r.d.stop()
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	for _, c := range r.claims {
		if slices.Contains(open, c.issue) {
			c.reconnect()
		}
	}
	s.stage("reboot")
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

func (s *productionStory) replay(issues ...string) {
	r := s.r
	t := r.t
	t.Helper()
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	conn := r.js.Conn()
	acks := make(chan *nats.Msg, 1024)
	watch, err := conn.ChanSubscribe("$JS.ACK.>", acks)
	if err != nil {
		t.Fatalf("watch the daemon's acknowledgements: %v", err)
	}
	defer func() { _ = watch.Unsubscribe() }()
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	consumer := "legion-go-" + r.cfg.Project + "-dispatch"
	deadline := time.NewTimer(stepRecordsWait)
	defer deadline.Stop()
	acknowledged := func(seq uint64, event string) {
		for {
			select {
			case ack := <-acks:
				tokens := strings.Split(ack.Subject, ".")
				at := slices.Index(tokens, consumer)
				if at < 0 || at+2 >= len(tokens) {
					continue
				}
				got, err := strconv.ParseUint(tokens[at+2], 10, 64)
				if body := string(ack.Data); err == nil && got == seq && (body == "" || strings.HasPrefix(body, "+ACK") || strings.HasPrefix(body, "+TERM")) {
					return
				}
			case <-deadline.C:
				t.Fatalf("the daemon acknowledged no replay of the stored report %s at stream message %d within %s", event, seq, stepRecordsWait)
			}
		}
	}
	replayed := 0
	for _, issue := range issues {
		events, err := s.client.EventsAfter(t.Context(), issue, 0)
		if err != nil {
			t.Fatal(err)
		}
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
			message, err := stream.GetLastMsgForSubject(t.Context(), subject)
			if err != nil {
				t.Fatal(err)
			}
			acknowledged(message.Sequence, intake.DispatchEventID(event.ID))
			replayed++
		}
	}
	s.stage(fmt.Sprintf("replay of %d reports", replayed))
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
	testwait.WithinPolling(t, productionCloseWait, testwait.Poll, "Dispatch to record the verified close of "+issue, func() bool {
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
	var after int
	if err := s.provider.QueryRow(t.Context(), `select count(*) from issue_close_requests
		where issue_key = $1 and outcome = 'already_closed'`, issue).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if state.Disposition != "verified" || closes != 1 || after != 0 {
		t.Errorf("%s closed %d times with disposition %q and %d close requests after it closed, want one verified close: %+v",
			issue, closes, state.Disposition, after, state)
	}
}

const productionCloseWait = 20 * time.Second

func (s *productionStory) closesUnderRetiredSetting(issue string) {
	t := s.r.t
	t.Helper()
	if !testwait.Holds(productionCloseWait, testwait.Poll, func() bool {
		state, err := s.client.ReadCloseState(t.Context(), issue)
		if err != nil {
			t.Fatal(err)
		}
		return state.State == "closed"
	}) {
		t.Fatalf("the delivery of %s, whose plan names no check, stayed open %s under the retired production setting, want it closed", issue, productionCloseWait)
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
		if slot.Cancelled {
			continue
		}
		if strings.HasPrefix(slot.ID, "generated/production/") {
			t.Errorf("the merge of %s exposed the generated check step %s for role %s: %+v", issue, slot.ID, slot.Role, slot)
		}
		if slot.Role == string(claim.RoleTester) && !slices.Contains(ids, slot.ID) {
			t.Errorf("the merge of %s exposed unplanned tester slot %s: %+v", issue, slot.ID, slot)
		}
	}
	assigned, unassigned := s.starts(issue, claim.RoleTester)
	if planned >= 0 && assigned != planned || unassigned != 0 {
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

const productionStartWait = 30 * time.Second

func (s *productionStory) take(id string, role claim.Role, head string, pull int) attestationTask {
	r := s.r
	t := r.t
	t.Helper()
	var slot dispatch.WorkflowTaskSlot
	if !testwait.Holds(productionStartWait, testwait.Poll, func() bool {
		view := readTypedPlan(t, s.client, r.key)
		slot = typedPlanSlot(t, view, id)
		attempt, found := taskAttemptOf(view, slot.Attempt)
		return found && slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return !launch.Retired && launch.Placement != nil
		})
	}) {
		t.Fatalf("the planned task %s started no launch within %s, want one start of its assigned agent: %+v", id, productionStartWait, slot)
	}
	return takeAttestationTask(r, s.client, id, role, head, pull)
}

func (s *productionStory) requireOneLaunch(task attestationTask) {
	t := s.r.t
	t.Helper()
	if attempt := attestationAttempt(t, readTypedPlan(t, s.client, s.r.key), task.start.Run); len(attempt.Launches) != 1 {
		t.Errorf("the check step %s started %d launches, want its assigned agent once: %+v", attempt.Definition.ID, len(attempt.Launches), attempt.Launches)
	}
}

type productionResult struct {
	ID      string `json:"id"`
	Role    string `json:"role"`
	Session string `json:"session"`
}

func (s *productionStory) approveVerification(markdown string) {
	r := s.r
	r.t.Helper()
	artifact := r.document("verification.md", markdown)
	r.person(http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
}

func (s *productionStory) signedPass(session, check, commit, surface string) productionResult {
	r := s.r
	t := r.t
	t.Helper()
	body := map[string]any{"check": check, "verdict": "pass", "commit": commit,
		"observed":         "The approved procedure of " + check + " passed at " + commit + ".",
		"negative_control": "Revert the change and observe the check fail."}
	if surface != "" {
		body["surface"], body["run"] = surface, "check the tested head"
	}
	signer := &provenSessionsRun{stepRecordsRig: r.stepRecordsRig}
	status, answer := signer.provenAs(session, http.MethodPost, "/api/v2/issues/"+r.key+"/results", body)
	var recorded struct {
		Result productionResult `json:"result"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &recorded) != nil || recorded.Result.ID == "" {
		t.Fatalf("the signed pass of %s by session %s at %s answered %d %s, want 201", check, session, commit, status, answer)
	}
	return recorded.Result
}

func (s *productionStory) requireSignedActor(check, result, session string) {
	r := s.r
	t := r.t
	t.Helper()
	events, err := s.client.EventsAfter(t.Context(), r.key, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range events {
		var event dispatch.Event
		var payload struct {
			Result string `json:"result_id"`
		}
		if json.Unmarshal(raw, &event) != nil || event.Type != "result.recorded" ||
			json.Unmarshal(event.Payload, &payload) != nil || payload.Result != result {
			continue
		}
		if event.Actor.ID != session || !event.Actor.Proven {
			t.Errorf("the pass of %s was recorded by %s (proven %t), want the signed session %s", check, event.Actor.ID, event.Actor.Proven, session)
		}
		return
	}
	t.Errorf("Dispatch holds no recorded event of the %s pass %s", check, result)
}

func (s *productionStory) requireUnchangedSelection(before, after dispatch.WorkflowSnapshot, work string, test attestationTask, tested report.Receipt) {
	t := s.r.t
	t.Helper()
	if before.Plan == nil || after.Plan == nil || after.Plan.ID != before.Plan.ID || *after.Plan.Version != *before.Plan.Version ||
		len(after.Plan.Tasks) != len(before.Plan.Tasks) {
		t.Errorf("the selected plan changed around the architect's own pass: %+v, was %+v", after.Plan, before.Plan)
		return
	}
	if delivered := attestationAttempt(t, after, work); !delivered.Delivered || delivered.PlanID != before.Plan.ID ||
		delivered.PlanVersion != *before.Plan.Version {
		t.Errorf("the delivered attempt %s is not the delivery of the selected plan %s v%d: %+v", work, before.Plan.ID, *before.Plan.Version, delivered)
	}
	if attested := attestationAttempt(t, after, tested.Run); attested.Report == nil || attested.Report.ID != tested.ID ||
		attested.Report.Session != test.saved.Session || !slices.Contains(attested.Inputs, dispatch.WorkflowInput{Attempt: work, Attests: true}) {
		t.Errorf("the pre-merge tester's attestation of %s no longer names receipt %s of session %s: %+v", work, tested.ID, test.saved.Session, attested)
	}
}

func (s *productionStory) testerAgents(issue string) []claim.Token {
	var agents []claim.Token
	for _, call := range s.r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == claim.RoleTester &&
			!slices.Contains(agents, call.Spec.Claim) {
			agents = append(agents, call.Spec.Claim)
		}
	}
	return agents
}

func (s *productionStory) requireOneAssignedTester(issue string, plan dispatch.WorkflowPlan, test attestationTask) {
	t := s.r.t
	t.Helper()
	s.noAddedTester(issue, plan, -1)
	if agents := s.testerAgents(issue); len(agents) != 1 || agents[0] != test.worker.token {
		t.Errorf("%s started %d tester agents %v, want the one agent the plan assigns", issue, len(agents), agents)
	}
}

func (s *productionStory) signedPullBeforeLaunch(t *testing.T, task attestationTask, number int, head string) {
	t.Helper()
	var signed bool
	var repository, pull int64
	if err := s.provider.QueryRow(t.Context(), `select signed_launch_observation is not null, coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
		from pull_request_heads where repo = $1 and number = $2 and head_sha = $3 and base_ref = 'main'`, liveRepo, number, head).Scan(&signed, &repository, &pull); err != nil {
		t.Fatalf("read the provider observation of #%d at %s: %v", number, head, err)
	}
	if !signed || task.placement.PullRequest != number || task.placement.RepositoryID != repository || task.placement.PullID != pull {
		t.Fatalf("task %s saved its launch on #%d without a signed observation of its current head and base: signed %t, placement %+v, provider ids %d/%d",
			task.start.Run, number, signed, task.placement, repository, pull)
	}
}
