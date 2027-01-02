package daemon

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const prodCovVerification = ":::check{#cov-a when=\"after_merge\"}\nExercise the first delivered change on a build that holds its merge.\n:::\n\n" +
	":::check{#cov-b when=\"after_merge\"}\nExercise the second delivered change on a build that holds its merge.\n:::\n"

type prodCovStory struct {
	*productionStory
	unread *sync.Map
	signed *provenSessionsRun
	begun  time.Time
}

type prodCovDelivery struct {
	name, task, branch, head, merge string
	pull                            int
	work                            attestationTask
}

type prodCovResult struct {
	id, check, commit, session, role string
}

type prodCovIssue struct {
	key, base, architect, unrelated string
	plan                            dispatch.WorkflowPlan
	a, b                            *prodCovDelivery
	check                           attestationTask
	results                         []prodCovResult
}

// TestTwoNamedMergesCloseOnceEachDeliveryHasItsPass delivers two named merges of one issue in each
// order, checks each delivery by its own check through the architect and through an assigned check
// task, and reads which delivery each withheld or misplaced pass leaves uncovered until one verified
// close.
func TestTwoNamedMergesCloseOnceEachDeliveryHasItsPass(t *testing.T) {
	t.Parallel()
	s := newProdCovStory(t, 2)
	r := s.r
	first := s.start(r.issues[0].key, "deliver-b")
	second := s.start(r.issues[1].key, "deliver-a")
	s.stage("plans selected")
	for _, is := range []*prodCovIssue{first, second} {
		s.work(is, is.a)
		s.work(is, is.b)
	}
	for _, is := range []*prodCovIssue{first, second} {
		s.review(is, is.a)
		s.review(is, is.b)
	}
	s.stage("work reviewed")

	s.merge(first, first.a)
	s.merge(first, first.b)
	if !r.ancestor(first.a.merge, first.b.merge) || r.ancestor(first.b.merge, first.a.merge) {
		t.Fatalf("prodcov first-ancestry: the second merge %s does not hold the first merge %s alone", first.b.merge, first.a.merge)
	}
	s.pending(first, "first-withheld", "cov-a", first.a, "cov-a", first.b, "cov-b", first.a, "cov-b", first.b)
	s.side(first, first.b.merge)
	s.stage("first merged")

	s.merge(second, second.b)
	s.merge(second, second.a)
	if !r.ancestor(second.b.merge, second.a.merge) || r.ancestor(second.a.merge, second.b.merge) {
		t.Fatalf("prodcov second-ancestry: the second merge %s does not hold the first merge %s alone", second.a.merge, second.b.merge)
	}
	s.stage("second merged")

	if r.ancestor(first.a.merge, first.base) || r.ancestor(first.a.merge, first.unrelated) || r.ancestor(first.b.merge, first.unrelated) {
		t.Fatalf("prodcov first-builds: the earlier build %s or the unrelated branch %s holds a merge of %s", first.base, first.unrelated, first.key)
	}
	s.record(first, first.architect, "cov-a", first.base)
	s.pending(first, "first-earlier-build", "cov-a", first.a, "cov-a", first.b, "cov-b", first.a, "cov-b", first.b)
	s.record(first, first.architect, "cov-a", first.unrelated)
	s.pending(first, "first-unrelated-branch", "cov-a", first.a, "cov-a", first.b, "cov-b", first.a, "cov-b", first.b)
	r.on(first.key)
	unplaced := r.repo.Commit(t, "prodcov-unplaced-"+strings.ToLower(first.key), map[string]string{"unplaced.txt": "a build whose history the provider cannot compare\n"}, "Build on main")
	if !r.ancestor(first.a.merge, unplaced) || !r.ancestor(first.b.merge, unplaced) {
		t.Fatalf("prodcov first-unknown-ancestry: the build %s does not hold both merges of %s", unplaced, first.key)
	}
	s.unread.Store(unplaced, true)
	s.record(first, first.architect, "cov-a", unplaced)
	s.pending(first, "first-unknown-ancestry", "cov-a", first.a, "cov-a", first.b, "cov-b", first.a, "cov-b", first.b)
	s.unread.Delete(unplaced)
	s.record(first, first.architect, "cov-a", first.b.merge)
	s.pending(first, "first-one-check-on-the-joint-build", "cov-b", first.a, "cov-b", first.b)
	s.assigned(first, first.b.merge)
	s.record(first, first.check.saved.Session, "cov-b", first.b.head)
	s.pending(first, "first-assigned-before-its-merge", "cov-b", first.a, "cov-b", first.b)
	if attempt := attestationAttempt(t, readTypedPlan(t, s.client, first.key), first.check.start.Run); attempt.Decision != "" || attempt.PassStands {
		t.Fatalf("prodcov first-assigned-before-its-merge: check-b settled on a build before its merge: %+v", attempt)
	}
	s.record(first, first.check.saved.Session, "cov-b", first.b.merge)
	s.settle(first)
	s.verifiedOnce(first.key)
	s.stage("first closed")

	s.pending(second, "second-withheld", "cov-a", second.a, "cov-a", second.b, "cov-b", second.a, "cov-b", second.b)
	s.side(second, second.a.merge)
	if r.ancestor(second.a.merge, second.a.head) {
		t.Fatalf("prodcov second-builds: the pull head %s holds its own merge %s", second.a.head, second.a.merge)
	}
	s.record(second, second.architect, "cov-a", second.a.head)
	s.pending(second, "second-earlier-build", "cov-a", second.a, "cov-a", second.b, "cov-b", second.a, "cov-b", second.b)
	s.record(second, second.architect, "cov-b", second.a.merge)
	s.pending(second, "second-one-check-on-the-joint-build", "cov-a", second.a, "cov-a", second.b, "cov-b", second.b)
	s.assigned(second, second.b.merge)
	s.record(second, second.check.saved.Session, "cov-b", second.b.merge)
	s.settle(second)
	s.pending(second, "second-assigned-pass-at-the-first-merge", "cov-a", second.a, "cov-a", second.b)
	s.record(second, second.architect, "cov-a", second.b.merge)
	s.pending(second, "second-pass-at-the-first-merge", "cov-a", second.a)
	s.stage("second waits on its last pass")

	closed, waiting := s.history(first), s.history(second)
	s.replayMerges(first.key)
	s.replayMerges(second.key)
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	r.workerOf(second.key, claim.RoleArchitect).reconnect()
	s.stage("restarted")
	s.sameHistory(first, "first-after-restart", closed)
	s.sameHistory(second, "second-after-restart", waiting)
	s.verifiedOnce(first.key)
	s.pending(second, "second-after-restart", "cov-a", second.a)

	s.record(second, second.architect, "cov-a", second.a.merge)
	s.verifiedOnce(second.key)
	closed = s.history(second)
	s.replayMerges(second.key)
	s.sameHistory(second, "second-after-replay", closed)
	s.verifiedOnce(second.key)
	for _, is := range []*prodCovIssue{first, second} {
		s.noAddedTester(is.key, is.plan, 1)
		s.actors(is)
	}
	s.stage("both closed")
}

func newProdCovStory(t *testing.T, issues int) *prodCovStory {
	t.Helper()
	begun := time.Now()
	unread := &sync.Map{}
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
		if basehead, compare := strings.CutPrefix(req.URL.Path, repository+"/compare/"); compare && req.Method == http.MethodGet {
			for _, commit := range strings.Split(basehead, "...") {
				if _, held := unread.Load(commit); held {
					app.write(w, http.StatusServiceUnavailable, map[string]string{"message": "Service Unavailable"})
					return
				}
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
	s := &prodCovStory{productionStory: &productionStory{r: r, client: client, provider: provider}, unread: unread,
		signed: &provenSessionsRun{stepRecordsRig: r.stepRecordsRig}, begun: begun}
	s.stage("booted")
	return s
}

// replayMerges publishes each accepted report of issue again, its merges' reports among them, and
// waits until the daemon's Dispatch consumer has taken and acknowledged each copy.
func (s *prodCovStory) replayMerges(issue string) {
	r := s.r
	t := r.t
	t.Helper()
	ctx := t.Context()
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	name := "legion-go-" + r.cfg.Project + "-dispatch"
	info := func() *jetstream.ConsumerInfo {
		consumer, err := stream.Consumer(ctx, name)
		if err != nil {
			t.Fatalf("prodcov replay %s: read the consumer %s: %v", issue, name, err)
		}
		return consumer.CachedInfo()
	}
	before := info()
	events, err := s.client.EventsAfter(ctx, issue, 0)
	if err != nil {
		t.Fatal(err)
	}
	var last uint64
	var replayed int
	for _, raw := range events {
		var event struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &event); err != nil || event.ID == 0 {
			t.Fatalf("prodcov replay %s: decode a stored event: %v", issue, err)
		}
		if event.Type != "workflow.report.accepted" {
			continue
		}
		subject := "notifications.dispatch.issue." + r.cfg.Project + "." + issue + "." + event.Type
		id := intake.DispatchEventID(event.ID)
		envelope, err := json.Marshal(map[string]any{
			"event_id": id, "source": "dispatch", "source_event_id": id, "topic": subject, "dedupe_key": id,
			"issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": string(raw), "trace_id": id,
		})
		if err != nil {
			t.Fatal(err)
		}
		ack, err := r.js.Publish(ctx, subject, envelope)
		if err != nil {
			t.Fatalf("prodcov replay %s: publish %s: %v", issue, subject, err)
		}
		last, replayed = ack.Sequence, replayed+1
	}
	if replayed == 0 {
		t.Fatalf("prodcov replay %s: no accepted report to replay", issue)
	}
	deadline := time.Now().Add(20 * time.Second)
	now := info()
	for now.Delivered.Stream < last || now.NumAckPending > before.NumAckPending {
		if time.Now().After(deadline) {
			t.Errorf("prodcov replay %s: %d copies through stream message %d not acknowledged: before floor %d delivered %d ack-pending %d pending %d, now floor %d delivered %d ack-pending %d pending %d redelivered %d",
				issue, replayed, last, before.AckFloor.Stream, before.Delivered.Stream, before.NumAckPending, before.NumPending,
				now.AckFloor.Stream, now.Delivered.Stream, now.NumAckPending, now.NumPending, now.NumRedelivered)
			return
		}
		time.Sleep(50 * time.Millisecond)
		now = info()
	}
	t.Logf("prodcov replay %s: %d copies through stream message %d acknowledged (floor %d, ack-pending %d before and %d after)",
		issue, replayed, last, now.AckFloor.Stream, before.NumAckPending, now.NumAckPending)
}

func (s *prodCovStory) stage(name string) {
	s.r.t.Logf("prodcov stage %q at +%.1fs", name, time.Since(s.begun).Seconds())
}

func (s *prodCovStory) start(key, last string) *prodCovIssue {
	r := s.r
	t := r.t
	t.Helper()
	r.on(key)
	is := &prodCovIssue{key: key, base: r.repo.Head(t, "main"), architect: r.worker(claim.RoleArchitect).session,
		a: &prodCovDelivery{name: "first", task: "work-a"}, b: &prodCovDelivery{name: "second", task: "work-b"}}
	is.unrelated = r.repo.Commit(t, "prodcov-unrelated-"+strings.ToLower(key), map[string]string{"unrelated.txt": "work on another branch\n"}, "Work on another branch")
	verification := r.document("verification.md", prodCovVerification)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	link := "dispatch://" + key + "/artifact/plan-md#b-"
	is.plan = s.selectPlan(fmt.Sprintf(`:::plan_task{#work-a role="implementer" workspace="worktree"}
Implement the first change.
:::

:::plan_task{#work-b role="implementer" workspace="worktree"}
Implement the second change.
:::

:::plan_task{#review-a role="reviewer" needs=%[1]q attests=%[1]q}
Review the first change independently.
:::

:::plan_task{#review-b role="reviewer" needs=%[2]q attests=%[2]q}
Review the second change independently.
:::

:::plan_task{#deliver-a role="merger" merge_of="work-a" needs=%[6]q}
Merge the first change.
:::

:::plan_task{#deliver-b role="merger" merge_of="work-b" needs=%[7]q}
Merge the second change.
:::

:::plan_task{#check-b role="tester" needs=%[3]q check=%[4]q}
Run the approved check of the second change on its protected delivery and record its result.
:::

:::plan_task{#side role="implementer" workspace="worktree" needs=%[5]q}
Tidy a part of the project that neither check covers.
:::
`, link+"work-a", link+"work-b", link+"deliver-b", "dispatch://"+key+"/artifact/verification-md#b-cov-b", link+last, link+"review-a", link+"review-b"))
	for _, task := range is.plan.Tasks {
		if task.ID == "check-b" && (task.Check == nil || task.Check.Block != "cov-b" || task.Check.Merger != "deliver-b" || task.Role != string(claim.RoleTester)) {
			t.Fatalf("prodcov %s: the selected check task does not name cov-b at deliver-b: %+v", key, task)
		}
	}
	return is
}

func (s *prodCovStory) work(is *prodCovIssue, d *prodCovDelivery) {
	r := s.r
	t := r.t
	t.Helper()
	r.on(is.key)
	d.work = takeAttestationTask(r, s.client, d.task, claim.RoleImplementer, is.base, 0)
	named := briefBranch.FindStringSubmatch(d.work.message)
	if len(named) != 2 {
		t.Fatalf("prodcov %s: task %s did not get its own branch: %q", is.key, d.task, d.work.message)
	}
	d.branch = named[1]
	d.head = r.repo.Commit(t, d.branch, map[string]string{strings.ToLower(is.key) + "-" + d.task + ".txt": "the " + d.name + " change\n"}, "Implement the "+d.name+" change")
	d.pull = s.pull(d.branch, d.head, is.base)
	d.work.submit(t, s.client, report.Facts{Summary: "Implemented the " + d.name + " change.", Commit: d.head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: d.pull}})
	d.work.worker.endTurn()
}

func (s *prodCovStory) review(is *prodCovIssue, d *prodCovDelivery) {
	r := s.r
	t := r.t
	t.Helper()
	r.on(is.key)
	review := takeAttestationTask(r, s.client, "review-"+strings.TrimPrefix(d.task, "work-"), claim.RoleReviewer, d.head, d.pull)
	review.submit(t, s.client, report.Facts{Summary: "The " + d.name + " change passes review.", Verdict: "pass", Commit: d.head, Body: "{}"})
	review.worker.endTurn()
}

func (s *prodCovStory) merge(is *prodCovIssue, d *prodCovDelivery) {
	r := s.r
	r.t.Helper()
	r.on(is.key)
	merger := s.takeMerger("deliver-"+strings.TrimPrefix(d.task, "work-"), d.head, d.pull)
	d.merge = s.deliver(merger, d.pull, d.head, d.branch, d.work.start.Run)
}

func (s *prodCovStory) side(is *prodCovIssue, revision string) {
	r := s.r
	t := r.t
	t.Helper()
	r.on(is.key)
	side := takeAttestationTask(r, s.client, "side", claim.RoleImplementer, revision, 0)
	built := s.checkout(side, revision)
	side.submit(t, s.client, report.Facts{Summary: "Tidied an unrelated part.", Commit: built, Body: "{}"})
	side.worker.endTurn()
}

func (s *prodCovStory) assigned(is *prodCovIssue, merge string) {
	r := s.r
	t := r.t
	t.Helper()
	r.on(is.key)
	is.check = takeAttestationTask(r, s.client, "check-b", claim.RoleTester, merge, 0)
	attempt := attestationAttempt(t, readTypedPlan(t, s.client, is.key), is.check.start.Run)
	if attempt.Definition.Check == nil || attempt.Definition.Check.Block != "cov-b" || attempt.Definition.Check.Merger != "deliver-b" {
		t.Fatalf("prodcov %s: the started check task is not bound to cov-b at deliver-b: %+v", is.key, attempt.Definition)
	}
}

func (s *prodCovStory) settle(is *prodCovIssue) {
	r := s.r
	t := r.t
	t.Helper()
	r.on(is.key)
	is.check.submit(t, s.client, report.Facts{Summary: "Ran cov-b on the protected delivery.", Commit: is.b.merge, Verdict: "pass", Body: "{}"})
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "prodcov "+is.key+": Dispatch to settle check-b on its pass", func() bool {
		return attestationAttempt(t, readTypedPlan(t, s.client, is.key), is.check.start.Run).Decision == string(report.TaskPass)
	})
	is.check.worker.endTurn()
}

func (s *prodCovStory) record(is *prodCovIssue, session, check, commit string) {
	t := s.r.t
	t.Helper()
	status, answer := s.signed.provenAs(session, http.MethodPost, "/api/v2/issues/"+is.key+"/results", map[string]any{
		"check": check, "verdict": "pass", "commit": commit, "observed": "The approved procedure ran on the named build.",
		"negative_control": "Revert the delivered change and see the check fail."})
	var recorded struct {
		Result struct {
			ID   string `json:"id"`
			Role string `json:"role"`
		} `json:"result"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &recorded) != nil || recorded.Result.ID == "" {
		t.Fatalf("prodcov %s: the pass of %s at %s by %s answered %d %s", is.key, check, commit, session, status, answer)
	}
	role := string(claim.RoleArchitect)
	if session != is.architect {
		role = string(claim.RoleTester)
	}
	is.results = append(is.results, prodCovResult{id: recorded.Result.ID, check: check, commit: commit, session: session, role: role})
}

type prodCovCloseState struct {
	State    string `json:"state"`
	Blockers []struct {
		Rule   string `json:"rule"`
		Keys   []string
		Checks []struct {
			Check       string `json:"check"`
			Repository  string `json:"repository"`
			PullRequest int    `json:"pull_request"`
			MergeCommit string `json:"merge_commit"`
		} `json:"checks"`
	} `json:"blockers"`
}

func (s *prodCovStory) pending(is *prodCovIssue, stage string, owed ...any) {
	r := s.r
	t := r.t
	t.Helper()
	var want []string
	for i := 0; i+1 < len(owed); i += 2 {
		d := owed[i+1].(*prodCovDelivery)
		want = append(want, fmt.Sprintf("%s for %s#%d at %s", owed[i], liveRepo, d.pull, d.merge))
	}
	var state prodCovCloseState
	if err := r.personRead("/api/v2/issues/"+is.key+"/close", &state); err != nil || state.State == "" {
		t.Fatalf("prodcov %s: read the close state of %s: %+v (%v)", stage, is.key, state, err)
	}
	var got []string
	for _, blocker := range state.Blockers {
		if blocker.Rule == "CLOSE_CHECK_FAILED" {
			t.Fatalf("prodcov %s: %s holds a failed check: %+v", stage, is.key, state.Blockers)
		}
		if blocker.Rule != "CLOSE_CHECK_PENDING" {
			continue
		}
		for _, check := range blocker.Checks {
			got = append(got, fmt.Sprintf("%s for %s#%d at %s", check.Check, strings.ToLower(check.Repository), check.PullRequest, check.MergeCommit))
		}
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("prodcov %s: %s holds %q by CLOSE_CHECK_PENDING, want %q (state %s)", stage, is.key, got, want, state.State)
	}
	var closes int
	for _, event := range scratchEventsOf(t, r.dispatch.base, is.key) {
		if event.Type == "issue.closed" {
			closes++
		}
	}
	if state.State != "open" || closes != 0 {
		t.Fatalf("prodcov %s: %s is %s with %d closes while %q still lack a pass", stage, is.key, state.State, closes, want)
	}
}

type prodCovResults struct {
	Checks []struct {
		BlockID string `json:"block_id"`
		Results []struct {
			ID           string `json:"id"`
			CheckBlockID string `json:"check_block_id"`
			CommitSHA    string `json:"commit_sha"`
			Session      string `json:"session"`
			Role         string `json:"role"`
			Verdict      string `json:"verdict"`
		} `json:"results"`
	} `json:"checks"`
}

func (s *prodCovStory) readResults(key string) []prodCovResult {
	t := s.r.t
	t.Helper()
	var read prodCovResults
	if err := s.r.personRead("/api/v1/issues/"+key+"/results", &read); err != nil {
		t.Fatalf("prodcov: read the results of %s: %v", key, err)
	}
	var results []prodCovResult
	for _, check := range read.Checks {
		for _, result := range check.Results {
			results = append(results, prodCovResult{id: result.ID, check: cmp.Or(result.CheckBlockID, check.BlockID), commit: result.CommitSHA,
				session: result.Session, role: result.Role + "/" + result.Verdict})
		}
	}
	return results
}

func (s *prodCovStory) actors(is *prodCovIssue) {
	t := s.r.t
	t.Helper()
	read := s.readResults(is.key)
	if len(read) != len(is.results) {
		t.Errorf("prodcov actors: %s holds %d results, want the %d recorded: %+v", is.key, len(read), len(is.results), read)
	}
	for _, want := range is.results {
		i := slices.IndexFunc(read, func(result prodCovResult) bool { return result.id == want.id })
		if i < 0 {
			t.Errorf("prodcov actors: %s lost result %s of %s at %s", is.key, want.id, want.check, want.commit)
			continue
		}
		if got := read[i]; got.check != want.check || got.commit != want.commit || got.session != want.session || got.role != want.role+"/pass" {
			t.Errorf("prodcov actors: %s recorded %s as %+v, want %s at %s by %s as %s", is.key, want.id, got, want.check, want.commit, want.session, want.role)
		}
	}
}

func (s *prodCovStory) history(is *prodCovIssue) []string {
	r := s.r
	t := r.t
	t.Helper()
	view := readTypedPlan(t, s.client, is.key)
	if view.Plan == nil || view.Plan.Version == nil {
		t.Fatalf("prodcov: %s has no selected plan", is.key)
	}
	lines := []string{fmt.Sprintf("plan %s generation %d version %d", view.Plan.ID, view.Plan.Generation, *view.Plan.Version)}
	for _, task := range view.Plan.Tasks {
		check := ""
		if task.Check != nil {
			check = fmt.Sprintf("%s v%d at %s", task.Check.Block, task.Check.BlockVersion, task.Check.Merger)
		}
		lines = append(lines, fmt.Sprintf("task %s %s merge_of %q check %q needs %v", task.ID, task.Role, task.MergeOf, check, task.Needs))
	}
	for _, attempt := range view.Attempts {
		if strings.HasPrefix(attempt.Definition.ID, "generated/retro/") {
			continue
		}
		received := ""
		if attempt.Report != nil {
			received = attempt.Report.ID + " at " + attempt.Report.Facts.Commit
		}
		lines = append(lines, fmt.Sprintf("attempt %s of %s decision %q report %q delivered %t", attempt.ID, attempt.Definition.ID, attempt.Decision, received, attempt.Delivered))
		for _, launch := range attempt.Launches {
			at := ""
			if launch.Placement != nil {
				at = fmt.Sprintf("%s#%d at %s", launch.Placement.Repository, launch.Placement.PullRequest, launch.Placement.Revision)
			}
			lines = append(lines, fmt.Sprintf("launch %s/%d by %s at %s", attempt.ID, launch.Number, launch.Session, at))
		}
	}
	for _, pull := range view.PullRequests {
		lines = append(lines, fmt.Sprintf("pull %s#%d head %s merge %s %s protected %t", pull.Repository, pull.Number, pull.Head, pull.Merge, pull.State, pull.Protected))
	}
	for _, result := range s.readResults(is.key) {
		lines = append(lines, fmt.Sprintf("result %s of %s at %s by %s as %s", result.id, result.check, result.commit, result.session, result.role))
	}
	var closes int
	for _, event := range scratchEventsOf(t, r.dispatch.base, is.key) {
		if event.Type == "issue.closed" {
			closes++
		}
	}
	lines = append(lines, fmt.Sprintf("closes %d", closes))
	slices.Sort(lines)
	return lines
}

func (s *prodCovStory) sameHistory(is *prodCovIssue, stage string, before []string) {
	t := s.r.t
	t.Helper()
	if after := s.history(is); !slices.Equal(after, before) {
		t.Errorf("prodcov %s: the history of %s changed:\nbefore %q\nafter  %q", stage, is.key, before, after)
	}
}

// TestAJointPassNeedsTheCaseOfEachSubjectBeforeItCovers keeps one joint build of two named merges,
// runs the case of only one subject at a time, and requires the partial run to publish no pass
// before the run of both subjects publishes one pass and one verified close follows.
func TestAJointPassNeedsTheCaseOfEachSubjectBeforeItCovers(t *testing.T) {
	t.Parallel()
	s := newProdCovStory(t, 1)
	r := s.r
	key := r.issues[0].key
	r.on(key)
	is := &prodCovIssue{key: key, base: r.repo.Head(t, "main"), architect: r.worker(claim.RoleArchitect).session,
		a: &prodCovDelivery{name: "first", task: "work-a"}, b: &prodCovDelivery{name: "second", task: "work-b"}}
	subjects := map[*prodCovDelivery]string{is.a: "example.com/delivery:TestProtected/a", is.b: "example.com/delivery:TestProtected/b"}
	verification := r.document("verification.md", fmt.Sprintf(":::check{#cov-joint when=\"after_merge\"}\n"+
		"At one built revision each delivered change passes its own case.\n\n"+
		"Joint delivery case %[1]s#1 %[2]s\n\nJoint delivery case %[1]s#2 %[3]s\n:::\n", liveRepo, subjects[is.a], subjects[is.b]))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	link := "dispatch://" + key + "/artifact/plan-md#b-"
	is.plan = s.selectPlan(fmt.Sprintf(`:::plan_task{#work-a role="implementer" workspace="worktree"}
Implement the first change.
:::

:::plan_task{#work-b role="implementer" workspace="worktree"}
Implement the second change.
:::

:::plan_task{#review-a role="reviewer" needs=%[1]q attests=%[1]q}
Review the first change independently.
:::

:::plan_task{#review-b role="reviewer" needs=%[2]q attests=%[2]q}
Review the second change independently.
:::

:::plan_task{#deliver-a role="merger" merge_of="work-a" needs=%[3]q}
Merge the first change.
:::

:::plan_task{#deliver-b role="merger" merge_of="work-b" needs=%[4]q}
Merge the second change.
:::
`, link+"work-a", link+"work-b", link+"review-a", link+"review-b"))
	s.work(is, is.a)
	s.work(is, is.b)
	s.review(is, is.a)
	s.review(is, is.b)
	if is.a.pull != 1 || is.b.pull != 2 {
		t.Fatalf("prodcov joint: the pulls are #%d and #%d, want #1 and #2, which the approved verification names", is.a.pull, is.b.pull)
	}
	s.merge(is, is.a)
	s.merge(is, is.b)
	joint := is.b.merge
	if !r.ancestor(is.a.merge, joint) || !r.ancestor(is.b.merge, joint) {
		t.Fatalf("prodcov joint: the joint build %s does not hold both merges", joint)
	}
	delivery := func(d *prodCovDelivery) map[string]any {
		return map[string]any{"repository": liveRepo, "pull_request": d.pull, "merge_commit": d.merge}
	}
	run := func(portion []*prodCovDelivery) []map[string]any {
		t.Helper()
		var receipts []map[string]any
		for _, d := range portion {
			file := strings.ToLower(key) + "-" + d.task + ".txt"
			if got := r.git.Run(r.repo.Dir(), "git", "show", joint+":"+file); !strings.Contains(got, "the "+d.name+" change") {
				t.Fatalf("prodcov joint: the case of %s found %q in %s at %s", subjects[d], got, file, joint)
			}
			receipts = append(receipts, map[string]any{"delivery": delivery(d), "case": subjects[d], "commit": joint, "verdict": "pass"})
		}
		return receipts
	}
	publish := func(receipts []map[string]any) (int, []byte) {
		t.Helper()
		return s.signed.provenAs(is.architect, http.MethodPost, "/api/v2/issues/"+key+"/results", map[string]any{
			"check": "cov-joint", "verdict": "pass", "commit": joint, "observed": "Each subject's case ran on the joint build.",
			"negative_control": "Revert either delivered change and see its case fail.",
			"deliveries":       []map[string]any{delivery(is.a), delivery(is.b)}, "case_receipts": receipts})
	}
	for _, portion := range [][]*prodCovDelivery{{is.a}, {is.b}} {
		stage := "joint-only-" + portion[0].name
		status, answer := publish(run(portion))
		if status != http.StatusBadRequest || refusalCode(answer) != "RESULT_INPUT" {
			t.Fatalf("prodcov %s: the pass with only the %s subject's case answered %d %s, want the joint pass withheld by 400 RESULT_INPUT", stage, portion[0].name, status, answer)
		}
		if got := s.readResults(key); len(got) != 0 {
			t.Fatalf("prodcov %s: the withheld joint pass reached Dispatch: %+v", stage, got)
		}
		s.pending(is, stage, "cov-joint", is.a, "cov-joint", is.b)
	}
	status, answer := publish(run([]*prodCovDelivery{is.a, is.b}))
	if status != http.StatusCreated {
		t.Fatalf("prodcov joint-both: the pass with both subjects' cases answered %d %s, want 201", status, answer)
	}
	var read struct {
		Checks []struct {
			Results []struct {
				CommitSHA    string `json:"commit_sha"`
				Verdict      string `json:"verdict"`
				CaseReceipts []struct {
					Case   string `json:"case"`
					Commit string `json:"commit"`
				} `json:"case_receipts"`
			} `json:"results"`
		} `json:"checks"`
	}
	if err := r.personRead("/api/v1/issues/"+key+"/results", &read); err != nil || len(read.Checks) != 1 || len(read.Checks[0].Results) != 1 {
		t.Fatalf("prodcov joint-both: want one published joint pass, read %+v (%v)", read, err)
	}
	published := read.Checks[0].Results[0]
	var cases []string
	for _, receipt := range published.CaseReceipts {
		if receipt.Commit == joint {
			cases = append(cases, receipt.Case)
		}
	}
	slices.Sort(cases)
	if published.CommitSHA != joint || published.Verdict != "pass" || !slices.Equal(cases, []string{subjects[is.a], subjects[is.b]}) {
		t.Fatalf("prodcov joint-both: the published pass %+v lacks the case of each subject at %s", published, joint)
	}
	s.verifiedOnce(key)
}
