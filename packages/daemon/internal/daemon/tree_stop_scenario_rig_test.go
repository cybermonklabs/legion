package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type treeStopShape struct {
	foreign      bool
	outside      bool
	task         bool
	tasks        []string
	childTasks   []string
	noGrandchild bool
	conns        int
}

type treeStopTree struct {
	t          *testing.T
	r          *ownerStepsRig
	other      *ownerStepsRig
	client     *dispatch.HTTPClient
	hold       *treeStopHold
	root       string
	child      string
	childSpec  string
	grandchild string
	foreign    string
	team       string
	architect  *stepClaimant
	worker     *stepClaimant
	workers    map[string]*stepClaimant
	plan       string
	local      []*stepClaimant
	outside    []treeStopOutside
}

type treeStopOutside struct {
	source   string
	worker   *stepClaimant
	identity reportTaskIdentity
	task     string
	teamRun  string
	reported bool
}

type treeStopHold struct {
	mu     sync.Mutex
	issues map[string]chan struct{}
}

func (h *treeStopHold) wait(ctx context.Context, issue string) {
	h.mu.Lock()
	held := h.issues[issue]
	h.mu.Unlock()
	if held == nil {
		return
	}
	select {
	case <-held:
	case <-ctx.Done():
	}
}

func (h *treeStopHold) close(issue string) func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	held := make(chan struct{})
	h.issues[issue] = held
	return sync.OnceFunc(func() {
		h.mu.Lock()
		delete(h.issues, issue)
		h.mu.Unlock()
		close(held)
	})
}

func treeStopPlan(outside bool, local ...string) string {
	var b strings.Builder
	for _, id := range local {
		b.WriteString(":::plan_task{#" + id + " role=\"implementer\" merges=\"false\"}\nMake the change the issue asks for.\n:::\n\n")
	}
	if outside {
		b.WriteString(":::plan_task{#outside role=\"implementer\" merges=\"false\"}\nMake the part of the change another team takes.\n:::\n")
	}
	return b.String()
}

func (s *treeStopTree) taskWorkers(issue string, n int) []*stepClaimant {
	r := s.r
	t := s.t
	t.Helper()
	var tokens []claim.Token
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, fmt.Sprintf("%d task launches on %s", n, issue), func() bool {
		tokens = tokens[:0]
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == claim.RoleImplementer &&
				!slices.Contains(tokens, call.Spec.Claim) {
				tokens = append(tokens, call.Spec.Claim)
			}
		}
		return len(tokens) >= n
	})
	view := readTypedPlan(t, s.client, issue)
	var workers []*stepClaimant
	for _, token := range tokens {
		worker := r.launched(token, issue, claim.RoleImplementer, false)
		prompt := worker.take()
		_, raw, _ := strings.Cut(prompt.Message, "\n\nTask report identity: ")
		var identity reportTaskIdentity
		if err := json.Unmarshal([]byte(raw), &identity); err != nil || identity.Run == "" {
			t.Fatalf("the task worker %s on %s got %q, want its task identity", token, issue, prompt.Message)
		}
		attempt, found := taskAttemptOf(view, identity.Run)
		if !found {
			view = readTypedPlan(t, s.client, issue)
			attempt, found = taskAttemptOf(view, identity.Run)
		}
		if !found || attempt.Task == "" {
			t.Fatalf("Dispatch holds no task for the attempt %s of %s's worker %s", identity.Run, issue, token)
		}
		s.workers[attempt.Task] = worker
		workers = append(workers, worker)
	}
	return workers
}

func newTreeStopTree(t *testing.T, shape treeStopShape, tune ...func(*overrides)) *treeStopTree {
	t.Helper()
	natsURL := workflowNATS(t)
	hold := &treeStopHold{issues: map[string]chan struct{}{}}
	proof := newLiveProofOn(t, natsURL)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: createsStaged})
	r := newOwnerStepsRig(t, proof, board, 1, config.Project{}, func(r *ownerStepsRig) {
		r.tune = func(o *overrides) {
			o.beforeTaskSnapshot = hold.wait
			for _, f := range tune {
				f(o)
			}
		}
		if shape.conns > 0 {
			parsed, err := url.Parse(r.cfg.PostgresDSN)
			if err != nil {
				t.Fatalf("parse the daemon's DSN: %v", err)
			}
			query := parsed.Query()
			query.Set("pool_max_conns", strconv.Itoa(shape.conns))
			parsed.RawQuery = query.Encode()
			r.cfg.PostgresDSN = parsed.String()
		}
	})
	s := &treeStopTree{t: t, r: r, hold: hold, root: r.key, client: typedPlanDispatchClient(t, r.cfg), architect: r.worker(claim.RoleArchitect),
		workers: map[string]*stepClaimant{}}
	s.local = append(s.local, s.architect)

	var teamArchitect *stepClaimant
	if shape.outside {
		var team createdIssue
		r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": "An outside team in the root's project"}, http.StatusCreated, &team)
		r.person(http.MethodPatch, "/api/v1/issues/"+team.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
		s.team = team.Key
		teamArchitect = r.workerOf(team.Key, claim.RoleArchitect)
	}
	tasks := shape.tasks
	if shape.task && len(tasks) == 0 {
		tasks = []string{"a"}
	}
	if len(tasks) > 0 || shape.outside {
		s.plan = r.document("plan.md", treeStopPlan(shape.outside, tasks...))
		if status, body := r.registerPlan(s.plan, 1); status != http.StatusOK {
			t.Fatalf("register_plan of %s = %d %s, want 200", s.root, status, body)
		}
		release := hold.close(s.root)
		r.openTaskGate()
		if shape.outside {
			s.outside = append(s.outside, s.takeOutside(teamArchitect, s.root, release))
		}
		release()
		if len(tasks) > 0 {
			s.local = append(s.local, s.taskWorkers(s.root, len(tasks))...)
			s.worker = s.workers[tasks[0]]
		}
	}

	var child struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": "A child at work under the root",
		"parent": s.root, "spec": "The child's change, as its owner states it.\n"}, http.StatusCreated, &child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	s.child, s.childSpec = child.Key, child.PrimaryArtifactID
	childArchitect := r.workerOf(s.child, claim.RoleArchitect)
	s.local = append(s.local, childArchitect)
	if shape.outside || len(shape.childTasks) > 0 {
		if status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{GrantID: childArchitect.grant(), Issue: s.child,
			ArtifactID: r.documentOf(s.child, "plan.md", treeStopPlan(shape.outside, shape.childTasks...)), Version: 1}, false); status != http.StatusOK {
			t.Fatalf("register_plan of %s = %d %s, want 200", s.child, status, body)
		}
		release := hold.close(s.child)
		r.person(http.MethodPost, "/api/v1/artifacts/"+s.childSpec+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
		if shape.outside {
			s.outside = append(s.outside, s.takeOutside(teamArchitect, s.child, release))
		}
		release()
		if len(shape.childTasks) > 0 {
			s.local = append(s.local, s.taskWorkers(s.child, len(shape.childTasks))...)
		}
	}

	if !shape.noGrandchild {
		var grandchildArchitect *stepClaimant
		s.grandchild, grandchildArchitect = r.childAtWork(s.child, "A grandchild at work under the child")
		s.local = append(s.local, grandchildArchitect)
	}

	if shape.foreign {
		other := seededOwnerStepsRig(t, newLiveProofWith(t, natsURL, false, true), board, 0, config.Project{}, newStepRecordsGitHub(t))
		other.boot()
		s.other = other
		var foreign createdIssue
		other.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": other.cfg.Project, "title": "A descendant of the child in another project",
			"parent": s.child}, http.StatusCreated, &foreign)
		other.person(http.MethodPatch, "/api/v1/issues/"+foreign.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
		s.foreign = foreign.Key
		s.local = append(s.local, other.workerOf(s.foreign, claim.RoleArchitect))
	}
	return s
}

func (s *treeStopTree) takeOutside(architect *stepClaimant, source string, release func()) treeStopOutside {
	r := s.r
	t := s.t
	t.Helper()
	from := len(r.rt.Calls())
	status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/take", api.TaskTakeRequest{GrantID: architect.grant(), Issue: source, Task: "outside"}, false)
	release()
	var taken api.TaskTakeResponse
	if status != http.StatusOK || json.Unmarshal(body, &taken) != nil || taken.Issue != source || taken.Attempt == "" {
		t.Fatalf("the outside team's take of %s's task = %d %s, want 200 with an attempt", source, status, body)
	}
	worker := r.launched(r.taskLaunchOf(s.team, claim.RoleImplementer, from), s.team, claim.RoleImplementer, false)
	prompt := worker.take()
	_, raw, ok := strings.Cut(prompt.Message, "\n\nTask report identity: ")
	var identity reportTaskIdentity
	if !ok || json.Unmarshal([]byte(raw), &identity) != nil || identity.Run != taken.Attempt {
		t.Fatalf("the outside team's worker on %s got %q, want the task of attempt %s", source, prompt.Message, taken.Attempt)
	}
	attempt, found := taskAttemptOf(readTypedPlan(t, s.client, source), taken.Attempt)
	if !found || attempt.TeamIssue != s.team || attempt.TeamRun == "" {
		t.Fatalf("Dispatch holds attempt %s of %s as %+v, want it held by the team %s", taken.Attempt, source, attempt, s.team)
	}
	return treeStopOutside{source: source, worker: worker, identity: identity, task: taken.Task, teamRun: attempt.TeamRun}
}

func (s *treeStopTree) status(rig *ownerStepsRig, issue, status string) {
	s.t.Helper()
	rig.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": status}, http.StatusOK, nil)
}

type treeStopMarks map[claim.Token]int

func (s *treeStopTree) marks() treeStopMarks {
	marks := treeStopMarks{}
	for _, agent := range s.local {
		marks[agent.token] = len(agent.r.rt.Calls())
	}
	for _, o := range s.outside {
		marks[o.worker.token] = len(o.worker.r.rt.Calls())
	}
	return marks
}

func callsSince(rt *fake.Runtime, from int) []fake.Call {
	calls := rt.Calls()
	if from > len(calls) {
		return calls
	}
	return calls[from:]
}

func (s *treeStopTree) released(agent *stepClaimant, from int) bool {
	for _, call := range callsSince(agent.r.rt, from) {
		if call.Method == "Release" && call.Released.Claim == agent.token {
			return true
		}
	}
	return false
}

func (s *treeStopTree) started(agent *stepClaimant, from int) []fake.Call {
	var launches []fake.Call
	for _, call := range callsSince(agent.r.rt, from) {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == agent.token {
			launches = append(launches, call)
		}
	}
	return launches
}

func (s *treeStopTree) requireLocalReleases(cause string, agents []*stepClaimant, from treeStopMarks) {
	s.t.Helper()
	for _, agent := range agents {
		testwait.Eventually(s.t, "the release of "+string(agent.token)+" ("+agent.issue+") after "+cause, func() bool {
			return s.released(agent, from[agent.token])
		})
	}
}

func (s *treeStopTree) requireOutsideWork(when string) {
	t := s.t
	t.Helper()
	for _, o := range s.outside {
		if stops, releases := processEnds(s.r.rt, o.worker.token); stops+releases != 0 {
			t.Errorf("%s the outside team's worker on %s's task took %d stops and %d releases, want its original process running", when, o.source, stops, releases)
		}
		view := readTypedPlan(t, s.client, o.source)
		slot := typedPlanSlot(t, view, "outside")
		attempt, found := taskAttemptOf(view, o.identity.Run)
		if slot.Attempt != o.identity.Run || !found || attempt.TeamIssue != s.team || attempt.TeamRun != o.teamRun {
			t.Errorf("%s %s's outside task stands at attempt %q (%+v), want the team's original attempt %s", when, o.source, slot.Attempt, attempt, o.identity.Run)
		}
		eligible, err := s.client.TaskLaunchEligible(t.Context(), claim.TaskLaunch{Issue: o.source, Task: o.task, Attempt: o.identity.Run, Launch: o.identity.Launch},
			o.worker.session, claim.TaskLaunchProof{TeamRun: o.teamRun, BindingID: o.identity.BindingID})
		if !o.reported && (err != nil || !eligible) {
			t.Errorf("%s Dispatch's word on the outside launch %d of %s attempt %s = %t, %v; want it eligible", when, o.identity.Launch, o.source, o.identity.Run, eligible, err)
		}
	}
}

func (s *treeStopTree) report(o treeStopOutside) report.Receipt {
	t := s.t
	t.Helper()
	receipt, err := s.client.SubmitRunReport(t.Context(), o.source, o.identity.Run, report.Submission{
		Launch: o.identity.Launch, BindingID: o.identity.BindingID, Session: o.worker.session,
		Facts: report.Facts{Summary: "The outside part is done.", Commit: stepRecordsHead, Body: `{"note":"The outside part is ready."}`}})
	if err != nil || !receipt.ForLaunch(o.source, o.identity.Run, o.identity.Launch, o.worker.session) {
		t.Fatalf("the outside worker's report on %s attempt %s launch %d = %+v, %v; want a receipt for that launch",
			o.source, o.identity.Run, o.identity.Launch, receipt, err)
	}
	return receipt
}

func (s *treeStopTree) requireReceipt(o treeStopOutside, receipt report.Receipt, when string) {
	t := s.t
	t.Helper()
	attempt, found := taskAttemptOf(readTypedPlan(t, s.client, o.source), o.identity.Run)
	if !found || attempt.Report == nil || attempt.Report.ID != receipt.ID {
		t.Errorf("%s the outside attempt %s of %s holds report %+v, want the receipt %s", when, o.identity.Run, o.source, attempt.Report, receipt.ID)
	}
}

type treeStopCaller struct {
	client *http.Client
	token  string
}

func treeStopSession(t *testing.T, session, project string, status bool) treeStopCaller {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return treeStopCaller{client: &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)},
		token: sharedScratchBroker().mint(session, project, status, keyThumbprint(t, key))}
}

func (c treeStopCaller) call(t *testing.T, base, method, path string, body any) (int, []byte) {
	t.Helper()
	return dispatchAnswerWithClient(t, c.client, base, method, path, body, func(request *http.Request) {
		request.Header.Set("Authorization", "DPoP "+c.token)
	})
}

func (s *treeStopTree) publishController(project, session string) {
	t := s.t
	t.Helper()
	daemon := treeStopSession(t, dispatch.DaemonSession(project), project, true)
	status, body := daemon.call(t, s.r.dispatch.base, http.MethodPut, "/api/internal/projects/"+project+"/controller",
		map[string]any{"session": session, "status_session": session, "revision": 1})
	if status != http.StatusOK {
		t.Fatalf("publish %s as the controller of %s = %d %s, want 200", session, project, status, body)
	}
}

func (s *treeStopTree) labels(issue string) []string {
	s.t.Helper()
	var read struct {
		Labels []string `json:"labels"`
	}
	if err := s.r.personRead("/api/v1/issues/"+issue, &read); err != nil {
		s.t.Fatalf("read %s: %v", issue, err)
	}
	return read.Labels
}

func carriesLegion(labels []string) bool {
	return slices.ContainsFunc(labels, func(label string) bool { return strings.EqualFold(label, "legion") })
}
