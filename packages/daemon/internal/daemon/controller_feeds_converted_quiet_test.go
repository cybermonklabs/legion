package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var _ = convertedStep{order: 40, name: "daemon_notices_stay_off_the_controller", prepare: quietPrepare, run: quietStep}.add()

var quietRuntimes sync.Map

func quietPrepare(o *convertedOptions) {
	var mu sync.Mutex
	var seen []string
	ours := func(project string) bool {
		mu.Lock()
		defer mu.Unlock()
		if !slices.Contains(seen, project) {
			seen = append(seen, project)
		}
		return len(seen) > 1 && seen[1] == project
	}
	o.configuring(func(project string, cfg *config.Config) {
		if !ours(project) {
			return
		}
		cfg.LaunchFailureLimit = 1
		cfg.PodUpdateRoundsPerMinute = new(1)
		cfg.ControllerWakeInterval = 2 * time.Second
	})
	o.tuning(func(project string, over *overrides) {
		if ours(project) {
			over.controllerFirstWake = 100 * time.Millisecond
		}
	})
	o.wrapping(func(project string, inner runtime.Runtime) runtime.Runtime {
		if !ours(project) {
			return inner
		}
		program, ok := inner.(agentProgramRuntime)
		if !ok {
			program = agentProgramRuntime{Runtime: inner}
		}
		wrapped := &quietRuntime{agentProgramRuntime: program, refuse: map[claim.Token]int{}, refused: map[claim.Token]int{},
			refuseRole: map[string]int{}, refusedRole: map[string]int{}}
		quietRuntimes.Store(project, wrapped)
		return wrapped
	})
}

type quietRuntime struct {
	agentProgramRuntime
	mu          sync.Mutex
	refuse      map[claim.Token]int
	refused     map[claim.Token]int
	refuseRole  map[string]int
	refusedRole map[string]int
	waits       map[claim.Token]quietPodWait
}

type quietPodWait struct {
	issue string
	role  claim.Role
	pod   string
}

func (r *quietRuntime) awaitPod(issue string, role claim.Role, token claim.Token, pod string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waits == nil {
		r.waits = map[claim.Token]quietPodWait{}
	}
	r.waits[token] = quietPodWait{issue: issue, role: role, pod: pod}
}

func (r *quietRuntime) podsBuilt() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waits = nil
}

func (r *quietRuntime) PodLacks(issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, wait := range r.waits {
		if wait.issue != issue {
			continue
		}
		lack := runtime.PodLacks(func(name claim.Role) bool { return name == wait.role }, slot, role)
		if lack.Any() {
			return wait.pod, lack
		}
	}
	return "", runtime.PodLack{}
}

func (r *quietRuntime) refuseFirst(tokens ...claim.Token) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, token := range tokens {
		r.refuse[token] = 1
	}
}

func (r *quietRuntime) refusals(token claim.Token) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refused[token]
}

func (r *quietRuntime) refuseStarts(issue string, role claim.Role) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refuseRole[issue+"/"+string(role)] = 1 << 20
}

func (r *quietRuntime) roleRefusals(issue string, role claim.Role) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refusedRole[issue+"/"+string(role)]
}

func (r *quietRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.mu.Lock()
	if wait, waits := r.waits[spec.Claim]; waits {
		r.mu.Unlock()
		pod := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim, Incarnation: runtime.SandboxIncarnation(wait.pod, spec.Generation),
			Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-" + strings.ToLower(wait.issue), PodUID: wait.pod,
				Container: runtime.IssuePodContainer, Generation: spec.Generation}}
		return runtime.Locator{}, runtime.AwaitsPodUpdate(pod, wait.issue, string(wait.role))
	}
	if r.refuse[spec.Claim] > 0 {
		r.refuse[spec.Claim]--
		r.refused[spec.Claim]++
		r.mu.Unlock()
		return runtime.Locator{}, errors.New("the cluster refused the pod: the node pool has no room")
	}
	if role := spec.Issue + "/" + string(spec.Role); r.refuseRole[role] > 0 {
		r.refuseRole[role]--
		r.refusedRole[role]++
		r.mu.Unlock()
		return runtime.Locator{}, errors.New("the cluster refused the pod: the node pool has no room")
	}
	r.mu.Unlock()
	return r.agentProgramRuntime.Spawn(ctx, spec)
}

type quietCheck struct {
	t       *testing.T
	s       *convertedFeeds
	p       *convertedProject
	fences  int
	from    int
	allowed map[string]int
}

func quietStep(s *convertedFeeds, t *testing.T) {
	p := s.b
	held, ok := quietRuntimes.Load(p.name)
	if !ok {
		t.Fatalf("the daemon of %s runs on no runtime of this step", p.name)
	}
	rt := held.(*quietRuntime)
	q := &quietCheck{s: s, p: p}

	t.Run("a_worker's_run_of_provider_errors", func(t *testing.T) {
		q.begin(t)
		worker := q.spawnWorker(claim.RolePlanner)
		for sequence := uint64(1); sequence <= 6; sequence++ {
			q.turnOutcome(worker, sequence, 529)
		}
		q.architectGiven("provider-errors on " + p.key)
		q.quiet("a worker's run of provider errors")
	})

	var roots []string
	t.Run("two_roots_set_to_todo_whose_architects_cannot_start", func(t *testing.T) {
		q.begin(t)
		for _, title := range []string{"Move the build cache", "Move the artifact store"} {
			roots = append(roots, p.rig.create(asPerson, title, nil).Key)
		}
		rt.refuseFirst(p.rig.architectToken(roots[0]), p.rig.architectToken(roots[1]))
		for _, key := range roots {
			p.rig.addLabel(key, asPerson, "legion")
			setDispatchStatus(t, p.rig.baseURL, key, "todo")
		}
		settled(t, p.rig.d, "admit both roots", func(state api.State) bool {
			return slices.Contains(state.Admission.Active, roots[0]) && slices.Contains(state.Admission.Active, roots[1])
		})
		for _, key := range roots {
			token := p.rig.architectToken(key)
			testwait.Eventually(t, "the refused first start of the architect of "+key, func() bool { return rt.refusals(token) == 1 })
			testwait.Eventually(t, "the controller session to take worker-died on "+key, func() bool {
				return len(p.controller.eventsOf("worker-died on "+key)) >= 1
			})
			q.allow("worker-died on " + key)
		}
		q.quiet("two admitted roots whose architects could not start")
	})

	t.Run("starts_wait_on_their_pods_while_the_project's_round_limit_holds_one_back", func(t *testing.T) {
		q.begin(t)
		for i, key := range roots {
			token := p.rig.roleToken(key, claim.RoleImplementer)
			rt.awaitPod(key, claim.RoleImplementer, token, fmt.Sprintf("pod-quiet-%d", i+1))
			p.fake.ScriptPodDrift(token, runtime.DriftReason{Kind: runtime.DriftAccount, Text: "the pod runs as a retired service account"})
			p.fake.ScriptPodRepository(token, "acme/widgets")
		}
		q.spawnAwaiting(roots[0], claim.RoleImplementer)
		testwait.Eventually(t, "an update round over the pod of "+roots[0], func() bool { return q.logged(roundOpensLine, roots[0]) })
		q.spawnAwaiting(roots[1], claim.RoleImplementer)
		testwait.Eventually(t, "the daemon's line that the round limit holds back the start on "+roots[1], func() bool {
			return q.logged(limitHeldWaitLine, roots[1], string(limitPodUpdateRoundsPerMinute))
		})
		rt.podsBuilt()
		q.quiet("starts that wait on their pods under the project's round limit")
	})

	t.Run("a_person_closes_both_roots_and_their_slots_come_free", func(t *testing.T) {
		q.begin(t)
		for _, key := range roots {
			setDispatchStatus(t, p.rig.baseURL, key, "done")
		}
		settled(t, p.rig.d, "release the slots of both closed roots", func(state api.State) bool {
			return !slices.Contains(state.Admission.Active, roots[0]) && !slices.Contains(state.Admission.Active, roots[1])
		})
		for _, key := range roots {
			testwait.Eventually(t, "the daemon's line for the freed slot of "+key, func() bool {
				return q.logged("admission: slot released", key)
			})
		}
		q.quiet("two closed roots and their freed slots")
	})

	t.Run("a_person_approves_a_root_whose_planner_task_cannot_start", func(t *testing.T) {
		q.begin(t)
		created := p.rig.create(asSession, "Rotate the signing keys", map[string]any{"labels": []string{"legion"}})
		key := created.Key
		rt.refuseStarts(key, claim.RolePlanner)
		p.rig.admit(key)
		architect := s.session(p.rig.architects[key].session, string(p.rig.architectToken(key)), nil)
		var review struct {
			Version int    `json:"version"`
			State   string `json:"state"`
		}
		dispatchCallAs(t, p.rig.baseURL, http.MethodPost, "/api/v1/artifacts/"+created.PrimaryArtifactID+"/reviews",
			map[string]any{"state": "approved"}, &review, asPerson)
		if review.State != "approved" {
			t.Fatalf("the person's review of the spec of %s = %+v, want approved", key, review)
		}
		testwait.Eventually(t, "the refused start of the planner task of "+key, func() bool { return rt.roleRefusals(key, claim.RolePlanner) >= 1 })
		testwait.Eventually(t, "the architect session of "+key+" to take worker-died on "+key, func() bool {
			return len(architect.eventsOf("worker-died on "+key)) >= 1
		})
		q.quiet("a root whose planner task could not start")
		q.begin(t)
		setDispatchStatus(t, p.rig.baseURL, key, "done")
		settled(t, p.rig.d, "release the slot of "+key, func(state api.State) bool { return !slices.Contains(state.Admission.Active, key) })
		q.quiet("the close of a root whose planner task could not start")
	})

	t.Run("an_operator_pauses_and_resumes_the_project", func(t *testing.T) {
		q.begin(t)
		if status, body := p.rig.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "the cluster moves"}, true); status != http.StatusOK {
			t.Fatalf("pause %s = %d %s", p.name, status, body)
		}
		settled(t, p.rig.d, "hold the project paused", func(state api.State) bool { return state.Paused != nil })
		if status, body := p.rig.d.request(http.MethodPost, "/legion/v1/operator/project/resume", map[string]string{}, true); status != http.StatusOK {
			t.Fatalf("resume %s = %d %s", p.name, status, body)
		}
		settled(t, p.rig.d, "run the project again", func(state api.State) bool { return state.Paused == nil })
		q.quiet("a pause and its resume")
	})

	t.Run("the_periodic_controller_wake_runs_twice", func(t *testing.T) {
		q.begin(t)
		before := q.ticks()
		testwait.Eventually(t, "two more periodic wakes of the daemon of "+p.name, func() bool { return q.ticks() >= before+2 })
		q.quiet("two periodic wakes")
	})

	t.Run("an_architect's_stall_watch_stops_and_the_daemon_raises_an_alert", func(t *testing.T) {
		q.begin(t)
		architect := p.rig.architects[p.key]
		grant := sessionGrants(t, p.rig.d, architect.session, architect.secret, p.key)()
		if status, body := p.rig.d.request(http.MethodPost, "/legion/v1/stall/stopped", api.StallStoppedRequest{
			GrantID: grant, ToolCallID: "call-quiet-1", Tool: "bash", Stop: "evidence-unwritten",
		}, false); status != http.StatusOK {
			t.Fatalf("report the stopped stall watch = %d %s", status, body)
		}
		testwait.Eventually(t, "the alert line for the stopped stall watch of "+p.key, func() bool {
			return q.logged("legion alert", p.key, string(record.StallStoppedNotice))
		})
		q.quiet("an alert for the people who run the deployment")
	})
}

func (q *quietCheck) begin(t *testing.T) {
	q.t = t
	q.from = len(q.p.controller.frames())
	q.allowed = map[string]int{}
}

func (q *quietCheck) allow(summary string) { q.allowed[summary]++ }

func (q *quietCheck) quiet(what string) {
	t := q.t
	t.Helper()
	var left int
	var last string
	testwait.Eventually(t, "the daemon of "+q.p.name+" to settle every controller notice row after "+what, func() bool {
		if err := q.p.rig.pool.QueryRow(t.Context(), `select count(*), coalesce(max(last_error), '') from outbox where kind = $1 and project = $2`,
			string(record.OutboxKindControllerNotice), q.p.name).Scan(&left, &last); err != nil {
			t.Fatalf("count the controller notice rows: %v", err)
		}
		return left == 0
	})
	q.fences++
	fence := fmt.Sprintf("quiet fence %d of %s", q.fences, q.p.name)
	if status, body := q.s.listener.send(map[string]any{"target_session": q.p.controller.session, "message": fence,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": fmt.Sprintf("quiet-fence-%s-%d", q.p.name, q.fences)}); status/100 != 2 {
		t.Fatalf("send the controller of %s the %s = %d %s", q.p.name, fence, status, body)
	}
	testwait.Eventually(t, "the controller of "+q.p.name+" to take the "+fence, func() bool {
		return len(q.p.controller.eventsOf(fence)) == 1
	})
	var unwanted []string
	seen := map[string]int{}
	for _, frame := range q.p.controller.frames()[q.from:] {
		var marked struct {
			Origin string `json:"origin"`
		}
		if json.Unmarshal([]byte(frame.Payload), &marked) != nil || marked.Origin != noticeOrigin {
			continue
		}
		seen[frame.PayloadSummary]++
		if seen[frame.PayloadSummary] > q.allowed[frame.PayloadSummary] {
			unwanted = append(unwanted, frame.PayloadSummary)
		}
	}
	if len(unwanted) != 0 {
		t.Errorf("after %s the controller session took the daemon notices %q, want none beyond %v; all it took: %s",
			what, unwanted, q.allowed, q.p.controller.summaries())
	}
	for summary, want := range q.allowed {
		if seen[summary] != want {
			t.Errorf("after %s the controller session took %q %d times, want %d; all it took: %s", what, summary, seen[summary], want, q.p.controller.summaries())
		}
	}
}

func (q *quietCheck) architectGiven(summary string) {
	q.t.Helper()
	testwait.Eventually(q.t, "the architect session of "+q.p.key+" to take "+summary, func() bool {
		return len(q.p.architect.eventsOf(summary)) >= 1
	})
}

type quietWorker struct {
	launch  runtime.SpawnSpec
	session string
	secret  string
}

func (q *quietCheck) spawnWorker(role claim.Role) quietWorker {
	t := q.t
	t.Helper()
	if status, body := q.p.rig.d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{
		Tree: q.p.key, Issue: q.p.key, Role: role, OldPrompt: "Work on it.",
	}, true); status/100 != 2 {
		t.Fatalf("spawn the %s of %s = %d %s", role, q.p.key, status, body)
	}
	launch := lastLaunch(t, q.p.fake, q.p.rig.roleToken(q.p.key, role))
	session, secret := registerLaunch(t, q.p.rig.d, launch)
	if status, body := q.p.rig.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: launch.Claim, SessionID: session, Secret: secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("the ready of the %s of %s = %d %s", role, q.p.key, status, body)
	}
	return quietWorker{launch: launch, session: session, secret: secret}
}

func (q *quietCheck) spawnAwaiting(issue string, role claim.Role) {
	t := q.t
	t.Helper()
	status, body := q.p.rig.d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{
		Tree: issue, Issue: issue, Role: role, OldPrompt: "Work on it.",
	}, true)
	if status/100 == 4 {
		t.Fatalf("spawn the %s of %s = %d %s", role, issue, status, body)
	}
	t.Logf("the spawn of the %s of %s, whose pod lacks it, answered %d %s", role, issue, status, body)
}

func (q *quietCheck) turnOutcome(w quietWorker, sequence uint64, status int) {
	q.t.Helper()
	if code, body := q.p.rig.d.request(http.MethodPost, "/legion/v1/claims/turn-outcome", claim.TurnOutcomeRequest{
		AgentCaller: claim.AgentCaller{ClaimToken: w.launch.Claim, SessionID: w.session, Secret: w.secret},
		Generation:  w.launch.Generation, Sequence: sequence, Outcome: claim.TurnRefused,
		Message: "the provider refused the turn", HTTPStatus: status, Unprompted: true,
	}, false); code != http.StatusOK {
		q.t.Fatalf("turn outcome %d of %s = %d %s", sequence, w.launch.Claim, code, body)
	}
}

func (q *quietCheck) ticks() int {
	q.t.Helper()
	var n int
	if err := q.p.rig.pool.QueryRow(q.t.Context(), `select count(*) from processed_events where event_id like $1`,
		"controller-tick:"+q.p.name+":%").Scan(&n); err != nil {
		q.t.Fatalf("count the periodic wakes: %v", err)
	}
	return n
}

func (q *quietCheck) logged(message string, words ...string) bool {
	for line := range strings.SplitSeq(q.p.rig.logs.String(), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != message {
			continue
		}
		fields := fmt.Sprint(entry)
		if !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(fields, word) }) {
			return true
		}
	}
	return false
}
