package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestScriptedAgentsOnDispatchResolveTheBranchesOfTheirTaskIds runs one issue K on a real scratch
// Dispatch, the daemon on the fake runtime, a real repository and its GitHub stand-in, each run on
// fresh state. Dispatch selects the plan of K, whose implementer tasks a and b do not need each
// other. The scripted agents read only the brief the daemon delivers: each takes the stable
// identity of its task and the branch the brief names, pushes to that branch and opens a pull
// request on it. The first run starts a before b and the second b before a: the daemon reaches
// Dispatch through the test, which answers the daemon's take of the second task as unavailable
// until the first task's agent holds its brief and the daemon holds that agent's started process,
// and the test requires the successful process start of the first task to come before any start
// of the second. The third run starts a; while a runs with its pull request open, the owner
// registers a later version of the plan that adds c, the test reads that version back from
// Dispatch, c starts from it while a's launch, session and pull request stay live, and then a's
// process ends and a starts again. Before each run the test writes down the branch that the id of
// each task gives, legion/<K>.<id>, and it requires each agent to resolve, push and open its pull
// request on that branch, the confirmed placement of each launch to name no branch, the names to
// be the same in both orders, and a's branch, its pushed commit and its pull request to stay as
// they were across the later version until a's next start.
func TestScriptedAgentsOnDispatchResolveTheBranchesOfTheirTaskIds(t *testing.T) {
	if os.Getenv("LEGION_TEST_TASK_BRANCH_DISPATCH") == "" {
		t.Skip("runs in //packages/daemon/internal/daemon:task_branch_dispatch_test")
	}
	t.Parallel()
	project := "OS" + randomSuffix(t)[:6]
	issue := project + "-1"
	byOrder := map[string]map[string]string{}
	for _, order := range [][]string{{"a", "b"}, {"b", "a"}} {
		name := order[0] + " starts before " + order[1]
		t.Run(name, func(t *testing.T) {
			s := newTaskBranchScene(t, project, issue)
			s.register("a", "b")
			want := s.writeDown("a", "b")
			s.holdTake(order[1])
			s.approve()
			got := map[string]string{}
			works := map[string]taskBranchWork{}
			tasks := map[string]attestationTask{}
			for i, id := range order {
				task := s.take(id)
				if i == 0 {
					s.letTakes()
				}
				work := s.work(task, id)
				s.requireOnBranch(id, task, work, want[id])
				got[id], works[id], tasks[id] = work.branch, work, task
			}
			s.requireStartOrder(order, tasks)
			s.requirePulls(works)
			byOrder[name] = got
		})
	}
	if first, second := byOrder["a starts before b"], byOrder["b starts before a"]; first != nil && second != nil && !maps.Equal(first, second) {
		t.Errorf("the branches depend on the start order: %v with a first, %v with b first", first, second)
	}
	t.Run("a later version adds c while a runs", func(t *testing.T) {
		s := newTaskBranchScene(t, project, issue)
		artifact := s.register("a", "b")
		want := s.writeDown("a", "b", "c")
		s.approve()
		aTask := s.take("a")
		a := s.work(aTask, "a")
		s.requireOnBranch("a", aTask, a, want["a"])
		s.requireRunningWithPull("a", aTask, a, "before the later version")
		refs, pulls := s.originBranches(), s.r.repo.PullRequests()

		updateTypedPlan(s.r, artifact, 2, taskBranchPlan("a", "b", "c"), http.StatusOK)
		later := readTypedPlan(t, s.client, issue)
		if later.Plan == nil || later.Plan.Version == nil || *later.Plan.Version != 2 || !slices.Equal(planTaskIDs(later), []string{"a", "b", "c"}) {
			t.Fatalf("Dispatch selects %+v after the owner's version 2, want version 2 with the tasks a, b and c", later.Plan)
		}
		if slot := typedPlanSlot(t, later, "a"); slot.Key != s.keys["a"] || slot.Attempt != aTask.start.Run {
			t.Fatalf("version 2 gives a the slot %+v, want its key %s and its running attempt %s", slot, s.keys["a"], aTask.start.Run)
		}
		s.keys["c"] = typedPlanSlot(t, later, "c").Key
		cTask := s.take("c")
		s.requireRunningWithPull("a", aTask, a, "after c started")
		if attempt := attestationAttempt(t, readTypedPlan(t, s.client, issue), cTask.start.Run); attempt.PlanVersion != 2 {
			t.Errorf("c started from version %d of the plan, want the owner's version 2", attempt.PlanVersion)
		}
		c := s.work(cTask, "c")
		s.requireOnBranch("c", cTask, c, want["c"])
		if refs[a.branch] != a.pushed {
			t.Fatalf("before the later version, the branch %s of task a is at %q, want %s, its agent's push", a.branch, refs[a.branch], a.pushed)
		}
		s.requireKept(refs, pulls, "after c worked")

		again := s.restart(aTask, "a", a.pull)
		work := s.work(again, "a")
		if work.branch != a.branch || work.pull != a.pull {
			t.Errorf("after c started, a's next start worked on %s with pull request #%d; want %s and #%d, as a's first start",
				work.branch, work.pull, a.branch, a.pull)
		}
		s.requireOnBranch("a", again, work, want["a"])
		kept := maps.Clone(refs)
		kept[a.branch], kept[c.branch] = work.pushed, c.pushed
		s.requireKept(kept, pulls, "after a started again")
		s.requirePulls(map[string]taskBranchWork{"a": work, "c": c})
	})
}

type taskBranchScene struct {
	t      *testing.T
	r      *tasksRig
	client *dispatch.HTTPClient
	takes  *taskTakeGate
	keys   map[string]string
	tokens map[string]claim.Token
	works  int
}

type taskBranchWork struct {
	branch, pushed string
	pull           int
}

func newTaskBranchScene(t *testing.T, project, issue string) *taskBranchScene {
	t.Helper()
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	r := newTasksPodRig(t, &proof, false)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: r.githubURL, env: createsStaged})
	r.ownerStepsRig = seededTaskBranchRig(t, proof, board, project)
	if r.key != issue {
		t.Fatalf("the run's issue is %s, want %s, the issue K of every run", r.key, issue)
	}
	takes := newTaskTakeGate(t, board.base)
	board.acceptProofsAt(takes.url)
	r.cfg.DispatchURL = takes.url
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	client := typedPlanDispatchClient(t, r.cfg)
	r.boot()
	r.registerArchitects()
	return &taskBranchScene{t: t, r: r, client: client, takes: takes, keys: map[string]string{}, tokens: map[string]claim.Token{}}
}

type taskTakeGate struct {
	url  string
	mu   sync.Mutex
	held string
}

func newTaskTakeGate(t *testing.T, dispatchURL string) *taskTakeGate {
	t.Helper()
	target, err := url.Parse(dispatchURL)
	if err != nil {
		t.Fatalf("parse the Dispatch address %q: %v", dispatchURL, err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	g := &taskTakeGate{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		g.mu.Lock()
		held := g.held
		g.mu.Unlock()
		if held != "" && strings.HasSuffix(req.URL.Path, "/tasks/"+held+"/take") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"the test holds this take until the first task's agent has its brief"}`))
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	g.url = server.URL
	return g
}

func (s *taskBranchScene) holdTake(id string) {
	s.takes.mu.Lock()
	defer s.takes.mu.Unlock()
	s.takes.held = s.keys[id]
}

func (s *taskBranchScene) letTakes() {
	s.takes.mu.Lock()
	defer s.takes.mu.Unlock()
	s.takes.held = ""
}

func seededTaskBranchRig(t *testing.T, proof liveProof, board *scratchDispatch, project string) *ownerStepsRig {
	t.Helper()
	proof.cfg.Project = project
	proof.cfg.Projects = map[string]config.Project{project: {}}
	proof.cfg.AdmissionCap = 8
	var err error
	if proof.project, err = claim.ProjectToken(project); err != nil {
		t.Fatal(err)
	}
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: board,
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}, specs: map[string]string{}}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.person(http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "Task branches"}, http.StatusCreated, nil)
	r.person(http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"default_repository": liveRepo}, http.StatusOK, nil)
	var spec struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	title := ownerStepsTitle(t, 0)
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": title,
		"spec": "The issue's change, as its owner states it.\n"}, http.StatusCreated, &spec)
	if spec.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch created %s with no primary document", spec.Key)
	}
	created := spec.createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &created)
	r.specs[created.Key] = spec.PrimaryArtifactID
	r.issues = append(r.issues, walkIssue{key: created.Key, title: title, number: int(number) + 1})
	r.on(created.Key)
	r.seedAdmitted(created.Rank, created.LastSeq)
	return r
}

func taskBranchPlan(ids ...string) string {
	var text strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&text, ":::plan_task{#%s role=\"implementer\"}\nWrite %s.txt, the work of task %s.\n:::\n\n", id, id, id)
	}
	return text.String()
}

func planTaskIDs(view dispatch.WorkflowSnapshot) []string {
	var ids []string
	if view.Plan != nil {
		for _, task := range view.Plan.Tasks {
			ids = append(ids, task.ID)
		}
	}
	return ids
}

func (s *taskBranchScene) register(ids ...string) string {
	t, r := s.t, s.r
	t.Helper()
	artifact := r.document("plan.md", taskBranchPlan(ids...))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the plan of %s = %d %s, want 200", r.key, status, body)
	}
	view := readTypedPlan(t, s.client, r.key)
	if !slices.Equal(planTaskIDs(view), ids) {
		t.Fatalf("Dispatch selects the tasks %v for %s, want %v", planTaskIDs(view), r.key, ids)
	}
	for _, task := range view.Plan.Tasks {
		slot := typedPlanSlot(t, view, task.ID)
		if len(task.Needs) != 0 || len(task.QualifiedNeeds) != 0 || slot.Key == "" || slices.Contains(slices.Collect(maps.Values(s.keys)), slot.Key) {
			t.Fatalf("the selected task %s needs %v %v and has the key %q beside %v, want no prerequisite and a key of its own", task.ID, task.Needs, task.QualifiedNeeds, slot.Key, s.keys)
		}
		s.keys[task.ID] = slot.Key
	}
	return artifact
}

func (s *taskBranchScene) writeDown(ids ...string) map[string]string {
	s.t.Helper()
	want := map[string]string{}
	for _, id := range ids {
		want[id] = "legion/" + s.r.key + "." + id
	}
	if names := slices.Compact(slices.Sorted(maps.Values(want))); len(names) != len(ids) || slices.Contains(names, "legion/"+s.r.key) {
		s.t.Fatalf("the ids give the branches %v, want one of its own for each task and none the issue's branch", want)
	}
	return want
}

func (s *taskBranchScene) approve() {
	s.t.Helper()
	approveTypedPlan(s.r)
}

func (s *taskBranchScene) take(id string) attestationTask {
	t := s.t
	t.Helper()
	task := s.brief(id, 0)
	if attempt := attestationAttempt(t, readTypedPlan(t, s.client, s.r.key), task.start.Run); attempt.TaskKey != s.keys[id] || attempt.Definition.ID != id {
		t.Fatalf("the brief of task %s binds the attempt of task %s with the key %s, want the key %s that Dispatch selected for %s",
			id, attempt.Definition.ID, attempt.TaskKey, s.keys[id], id)
	}
	for other, token := range s.tokens {
		if other != id && token == task.worker.token {
			t.Fatalf("the tasks %s and %s share the agent %s, want one for each", id, other, token)
		}
	}
	s.tokens[id] = task.worker.token
	return task
}

func (s *taskBranchScene) brief(id string, pulls ...int) attestationTask {
	t, r := s.t, s.r
	t.Helper()
	role := taskRuntimeRole(string(claim.RoleImplementer))
	var task attestationTask
	var received shimwire.Prompt
	testwait.WithinPolling(t, testwait.Bounded(t, stepRecordsWait, testwait.Margin()), testwait.Poll, "the brief of task "+id, func() bool {
		r.attach(role)
		for _, c := range r.claims {
			if c.issue != r.key || c.role != role {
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
				body, _, _ = strings.Cut(body, "\n")
				var identity reportTaskIdentity
				if err := json.Unmarshal([]byte(body), &identity); err != nil || identity.Run == "" || identity.Launch == 0 || identity.BindingID != p.DeliveryID {
					t.Fatalf("the brief %+v lacks its launch identity (%v)", p, err)
				}
				view := readTypedPlan(t, s.client, r.key)
				attempt := attestationAttempt(t, view, identity.Run)
				if attempt.Definition.ID != id {
					c.prompts <- p
					continue
				}
				slot := typedPlanSlot(t, view, id)
				if !attempt.Current || slot.Attempt != identity.Run || attempt.Definition.Role != string(claim.RoleImplementer) {
					t.Fatalf("the brief of task %s names another selected attempt: %+v, slot %+v", id, attempt, slot)
				}
				i := slices.IndexFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Number == identity.Launch })
				if i < 0 {
					t.Fatalf("the brief of task %s names launch %d, which Dispatch does not hold: %+v", id, identity.Launch, attempt)
				}
				launch := attempt.Launches[i]
				if launch.Retired || launch.BindingID != "" || launch.Session != c.session || launch.ReportWriteRoute != report.DurableWriteRoute ||
					launch.Placement == nil || !strings.EqualFold(launch.Placement.Repository, liveRepo) || !slices.Contains(pulls, launch.Placement.PullRequest) {
					t.Fatalf("the brief of task %s lacks its confirmed durable launch on %s with a pull request in %v: %+v, placement %+v", id, liveRepo, pulls, launch, launch.Placement)
				}
				requireAttestationDispatchBinding(r, identity, c.session)
				saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, identity.Run)
				if err != nil || !found || saved.Launch != identity.Launch || saved.BindingID != identity.BindingID ||
					saved.Claim != c.token || saved.Session != c.session || saved.ProcessLocator == nil || saved.ProcessGeneration == 0 {
					t.Fatalf("the brief of task %s lacks its saved process: %+v (%v)", id, saved, err)
				}
				task = attestationTask{worker: c, start: identity, saved: saved, placement: *launch.Placement, message: p.Message}
				received = p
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

func (s *taskBranchScene) requireStartOrder(order []string, tasks map[string]attestationTask) {
	t := s.t
	t.Helper()
	calls := s.r.rt.Calls()
	start := func(id string, generation bool) int {
		task := tasks[id]
		return slices.IndexFunc(calls, func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == task.worker.token &&
				(!generation || call.Spec.Generation == task.saved.ProcessGeneration)
		})
	}
	for _, id := range order {
		if start(id, true) < 0 {
			t.Fatalf("the runtime saw no start of the process of task %s at generation %d, the generation its launch holds", id, tasks[id].saved.ProcessGeneration)
		}
	}
	first, second := order[0], order[1]
	if started, tried := start(first, true), start(second, false); tried < started {
		t.Fatalf("the daemon asked for the process of task %s (call %d) before the process of task %s started (call %d), want %s to start first",
			second, tried, first, started, first)
	}
}

func (s *taskBranchScene) restart(task attestationTask, id string, pull int) attestationTask {
	t, r := s.t, s.r
	t.Helper()
	c := task.worker
	r.ended[c.token] = true
	r.rt.ScriptProbeOf(c.token, fake.ProbeResult{Kind: runtime.Gone})
	c.closeConn()
	again := s.brief(id, 0, pull)
	if again.start.Run != task.start.Run || again.start.Launch <= task.start.Launch {
		t.Fatalf("after its process ended, task %s started attempt %s launch %d, want attempt %s past launch %d",
			id, again.start.Run, again.start.Launch, task.start.Run, task.start.Launch)
	}
	return again
}

func (s *taskBranchScene) work(task attestationTask, id string) taskBranchWork {
	t, r := s.t, s.r
	t.Helper()
	brief := task.message
	opening, _, _ := strings.Cut(brief, "\n")
	key, found := strings.CutPrefix(opening, "Work on task ")
	key, rest, of := strings.Cut(key, " of ")
	_, named, _ := strings.Cut(key, "#")
	named, _, _ = strings.Cut(named, "@")
	if !found || !of || rest != r.key+" as implementer." || key != s.keys[id] || named != id {
		t.Fatalf("the brief of task %s opens %q, want the task's stable identity %s, which names the id %s, on %s:\n%s", id, opening, s.keys[id], id, r.key, brief)
	}
	var branch string
	if found := briefBranch.FindStringSubmatch(brief); found != nil {
		branch = found[1]
		if command := briefCopy.FindStringSubmatch(brief); command == nil || command[1] != branch {
			t.Errorf("the brief of task %s names the branch %s and the working-copy command %q", id, branch, command)
		}
	} else if found := briefPull.FindStringSubmatch(brief); found != nil {
		number, _ := strconv.Atoi(found[2])
		if found[1] != liveRepo {
			t.Fatalf("the brief of task %s names a pull request of %s, want %s", id, found[1], liveRepo)
		}
		for _, pull := range r.repo.PullRequests() {
			if pull.Number == number {
				branch = pull.Head
			}
		}
	} else {
		t.Fatalf("the brief of task %s names no branch:\n%s", id, brief)
	}
	if task.start.Branch != "" && task.start.Branch != branch {
		t.Errorf("the brief of task %s names the branch %s, and its report identity the branch %s", id, branch, task.start.Branch)
	}
	s.works++
	clone := t.TempDir()
	r.git.Run(clone, "git", "clone", "--quiet", r.repo.Dir(), ".")
	if r.git.Run(clone, "git", "ls-remote", "--heads", "origin", branch) == "" {
		r.git.Run(clone, "git", "switch", "--quiet", "-c", branch)
	} else {
		r.git.Run(clone, "git", "switch", "--quiet", branch)
	}
	if err := os.WriteFile(clone+"/"+id+".txt", fmt.Appendf(nil, "work %d of task %s\n", s.works, id), 0o600); err != nil {
		t.Fatal(err)
	}
	r.git.Run(clone, "git", "add", "--all")
	r.git.Run(clone, "git", "commit", "--quiet", "-m", "Work of task "+id)
	r.git.Run(clone, "git", "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
	work := taskBranchWork{branch: branch, pushed: r.git.Run(clone, "git", "rev-parse", "HEAD"), pull: r.openPullOf(branch)}
	if work.pull == 0 {
		var opened struct {
			Number int `json:"number"`
		}
		r.hub("worker-"+id, http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
			"title": "Work of task " + id, "head": branch, "base": "main",
		}, http.StatusCreated, &opened)
		work.pull = opened.Number
	}
	return work
}

func (s *taskBranchScene) requireOnBranch(id string, task attestationTask, work taskBranchWork, want string) {
	t, r := s.t, s.r
	t.Helper()
	if work.branch != want {
		t.Errorf("the agent of task %s resolved the branch %s, want %s, the branch of its id", id, work.branch, want)
	}
	if strings.HasPrefix(task.placement.PlaceKey, "legion/") || task.placement.PullRequest != 0 {
		t.Errorf("Dispatch placed launch %d of task %s on %q with pull request %d, want a placement that names no branch",
			task.start.Launch, id, task.placement.PlaceKey, task.placement.PullRequest)
	}
	if head := r.repo.Head(t, want); head != work.pushed {
		t.Errorf("the branch %s is at %q, want %s, the push of task %s's agent", want, head, work.pushed, id)
	}
	var head, state string
	for _, pull := range r.repo.PullRequests() {
		if pull.Number == work.pull {
			head, state = pull.Head, pull.State
		}
	}
	if head != want || state != "open" {
		t.Errorf("the pull request #%d of task %s is %q on %q, want open on %s", work.pull, id, state, head, want)
	}
	recorded, err := r.st.TaskLaunchBranches(t.Context(), r.key)
	if err != nil {
		t.Fatalf("read the branches the briefs of %s named: %v", r.key, err)
	}
	seen := false
	for _, launch := range recorded {
		if launch.TaskKey != s.keys[id] || launch.Attempt != task.start.Run {
			continue
		}
		seen = true
		if launch.Branch == nil {
			t.Errorf("the daemon records no launch branch for task %s, want %s", id, want)
		} else if *launch.Branch != want {
			t.Errorf("the daemon records launch branch %s for task %s, want %s", *launch.Branch, id, want)
		}
	}
	if !seen {
		t.Errorf("the daemon records no launch of attempt %s of task %s, want one on %s", task.start.Run, id, want)
	}
}

func (s *taskBranchScene) requireRunningWithPull(id string, task attestationTask, work taskBranchWork, when string) {
	t, r := s.t, s.r
	t.Helper()
	view := readTypedPlan(t, s.client, r.key)
	attempt := attestationAttempt(t, view, task.start.Run)
	running := false
	for _, launch := range attempt.Launches {
		if launch.Number == task.start.Launch {
			running = !launch.Retired && launch.EndedAt == nil && launch.Session == task.saved.Session
		}
	}
	if slot := typedPlanSlot(t, view, id); !running || slot.Attempt != task.start.Run || attempt.Report != nil {
		t.Fatalf("%s, Dispatch does not hold launch %d of attempt %s of task %s running in session %s without a report: %+v, slot %+v",
			when, task.start.Launch, task.start.Run, id, task.saved.Session, attempt, slot)
	}
	saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, s.keys[id], task.start.Run)
	if err != nil || !found || saved.Launch != task.start.Launch || saved.Session != task.saved.Session ||
		saved.ProcessGeneration != task.saved.ProcessGeneration || saved.EndedAt != nil {
		t.Fatalf("%s, the daemon holds launch %+v of task %s (%v), want launch %d in session %s at process generation %d, not ended",
			when, saved, id, err, task.start.Launch, task.saved.Session, task.saved.ProcessGeneration)
	}
	var head, state string
	for _, pull := range r.repo.PullRequests() {
		if pull.Number == work.pull {
			head, state = pull.Head, pull.State
		}
	}
	if head != work.branch || state != "open" {
		t.Fatalf("%s, the pull request #%d of task %s is %q on %q, want open on %s", when, work.pull, id, state, head, work.branch)
	}
}

func (s *taskBranchScene) originBranches() map[string]string {
	t, r := s.t, s.r
	t.Helper()
	refs := map[string]string{}
	for line := range strings.SplitSeq(r.git.Run(r.root, "git", "ls-remote", "--heads", r.repo.Dir()), "\n") {
		commit, ref, found := strings.Cut(line, "\t")
		if found {
			refs[strings.TrimPrefix(ref, "refs/heads/")] = commit
		}
	}
	return refs
}

func (s *taskBranchScene) requireKept(refs map[string]string, pulls []githubtest.PullRequest, when string) {
	t := s.t
	t.Helper()
	now := s.originBranches()
	for name, commit := range refs {
		if name != "main" && now[name] != commit {
			t.Errorf("%s the branch %s is at %q, want %s", when, name, now[name], commit)
		}
	}
	after := s.r.repo.PullRequests()
	for _, before := range pulls {
		i := slices.IndexFunc(after, func(p githubtest.PullRequest) bool { return p.Number == before.Number })
		if i < 0 || after[i].Head != before.Head || after[i].State != before.State {
			t.Errorf("%s the pull request #%d on %s (%s) is %+v", when, before.Number, before.Head, before.State, after)
		}
	}
}

func (s *taskBranchScene) requirePulls(works map[string]taskBranchWork) {
	t, r := s.t, s.r
	t.Helper()
	var want []string
	for _, work := range works {
		want = append(want, work.branch)
	}
	slices.Sort(want)
	var heads []string
	for _, pull := range r.repo.PullRequests() {
		if pull.State == "open" {
			heads = append(heads, pull.Head)
		}
	}
	if slices.Sort(heads); !slices.Equal(heads, want) {
		t.Errorf("the GitHub stand-in holds open pull requests on %v, want one on each task's branch %v", heads, want)
	}
	refs := s.originBranches()
	delete(refs, "main")
	if names := slices.Sorted(maps.Keys(refs)); !slices.Equal(names, want) {
		t.Errorf("the repository holds the branches %v beside main, want %v", names, want)
	}
	for id, work := range works {
		if refs[work.branch] != work.pushed {
			t.Errorf("the branch %s of task %s is at %s, want %s, its agent's last push", work.branch, id, refs[work.branch], work.pushed)
		}
	}
}
