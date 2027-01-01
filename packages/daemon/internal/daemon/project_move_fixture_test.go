package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const moveBound = 20 * time.Second
const movePoll = 40 * time.Millisecond

const moveOlderImage = "ghcr.io/example/worker@sha256:" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// moveBackground is what the silent role's activity reports name as running, so that each release holds its pod
// until the bound.
var moveBackground = []string{"subagent"}

// moveHoldLine is the line a release logs as it holds a pod for a role in a turn or one that reports background work.
const moveHoldLine = "project release: a role of the pod is in a turn or reports background work; the release waits for it, up to the bound, before it stops the pod's roles"

type projectMove struct {
	rig                                                                          *idleWakeRig
	legion                                                                       string
	boundClock                                                                   *clocktest.Fake
	deliveryReady                                                                *atomic.Pointer[claim.Token]
	deliveryHeld                                                                 *atomic.Pointer[claim.Token]
	changed, committed, silent, clean, turn, stopped, old, unstarted, restarting idleRigIssue
	retries                                                                      map[string]chan idleRigCommand
	retryStarts                                                                  map[claim.Token]idleRigStart
	turnWork                                                                     string
}

type moveWakeClock struct {
	supervise.RealClock
	heldAt   time.Time
	released <-chan struct{}
}

func (c moveWakeClock) Now() time.Time {
	select {
	case <-c.released:
		return c.RealClock.Now()
	default:
		return c.heldAt
	}
}

func (c moveWakeClock) At(at time.Time, f func()) supervise.Cancel {
	return c.RealClock.At(at, func() {
		<-c.released
		f()
	})
}

func newProjectMove(t *testing.T) *projectMove {
	t.Helper()
	setupBegan := time.Now()
	implementer := []claim.Role{claim.RoleImplementer}
	boundClock := clocktest.New(time.Now())
	var deliveryReady, deliveryHeld atomic.Pointer[claim.Token]
	turnWork := ""
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, workspaces: true, secondCluster: true,
		podLoadSettle: idleRigFastPodLoadSettle, noWakeJitter: true, outboxSweep: movePoll,
		projectSecretsOnWrite: true, seededLaunchersOnly: true,
		unpacedKubeRequests: true,
		releaseTiming: projectReleaseTiming{
			boundClock: boundClock,
			poll:       movePoll,
			deliveryNow: func(token claim.Token) time.Time {
				at := time.Now()
				if held := deliveryHeld.Load(); held != nil && *held == token {
					return time.Time{}
				}
				if ready := deliveryReady.Load(); ready != nil && *ready == token {
					return at.Add(config.ClaimFirstTurnBound + roleTakenMargin)
				}
				return at
			},
			// The operator of a move stops the daemon as soon as the release finishes, since a
			// daemon left running starts the project's work again in the cluster being left.
			atFinish: func(ctx context.Context) { <-ctx.Done() },
		},
		orphanSweep: 250 * time.Millisecond,
		configure: func(cfg *config.Config) {
			moveConfiguration(cfg)
			cfg.PodUpdateGrace = 30 * time.Minute
		},
		// The boot launches the seeded tasks, so their briefs read the work only if it is named before the boot.
		BeforeBoot: func(r *idleWakeRig) {
			turn := r.issue("turn")
			turnWork = nameTaskWork(t, r.tasks, turn,
				"Implement "+turn.key+" across the move: the work its role is in a turn on when a release cuts that turn.")
		},
	},
		idleRigSeed{name: "changed", roles: implementer, plan: &idleRigPlan{TakeTurn: true}},
		idleRigSeed{name: "committed", roles: implementer, plan: &idleRigPlan{TakeTurn: true}},
		idleRigSeed{name: "silent", roles: implementer, plan: &idleRigPlan{Background: moveBackground}},
		idleRigSeed{name: "clean", roles: []claim.Role{claim.RoleImplementer, claim.RoleArchitect, claim.RolePlanner}},
		idleRigSeed{name: "turn", roles: implementer, plan: &idleRigPlan{StayInTurn: true}},
		idleRigSeed{name: "stopped", roles: implementer},
		idleRigSeed{name: "old", roles: implementer, plan: &idleRigPlan{TakeTurn: true}},
		idleRigSeed{name: "unstarted", roles: implementer, heldBack: true},
		idleRigSeed{name: "restarting", roles: implementer},
	)
	t.Logf("initial fixture and boot: %s", time.Since(setupBegan))
	m := &projectMove{rig: rig, legion: buildLegion(t), boundClock: boundClock, deliveryReady: &deliveryReady, deliveryHeld: &deliveryHeld,
		changed: rig.issue("changed"), committed: rig.issue("committed"), silent: rig.issue("silent"), clean: rig.issue("clean"),
		turn: rig.issue("turn"), stopped: rig.issue("stopped"), old: rig.issue("old"),
		unstarted: rig.issue("unstarted"), restarting: rig.issue("restarting"), retries: map[string]chan idleRigCommand{},
		retryStarts: map[claim.Token]idleRigStart{}, turnWork: turnWork}
	rig.launchIssues(slices.DeleteFunc(m.issues(), func(issue idleRigIssue) bool {
		return issue.heldBack != nil
	})...)
	m.awaitController(t)
	t.Logf("initial role readiness: %s", time.Since(setupBegan))

	m.leaveWork(t, "first")
	if !rig.kube.madeByAnOlderDaemon(m.old.pod, moveOlderImage) {
		t.Fatalf("the pod of %s is not in the first cluster to stand for an older daemon's", m.old.key)
	}
	controller := rig.agents.role(idleRigControllerPod, string(claim.RoleController))
	rig.controllerAsksForPodUpdate(controller.Session, controller.Secret, m.old)
	moveEventually(t, "the update round the controller asked for open over the older daemon's pod", func() bool {
		return rig.claimsByToken()[rig.token(m.old)].UpdateRound != ""
	})
	m.operator(t, "stop", m.stopped, m.stopped.role)
	moveEventually(t, "the stopped claim queued with no process", func() bool {
		c := rig.claimsByToken()[rig.token(m.stopped)]
		return c.State == string(api.ClaimQueued) && c.Locator == nil
	})
	m.operator(t, "stop", m.restarting, m.restarting.role)
	moveEventually(t, "the operator's stop of the role that starts again stored", func() bool {
		c := rig.claimsByToken()[rig.token(m.restarting)]
		return c.State == string(api.ClaimQueued) && c.Locator == nil
	})
	rig.stopLaunchers(rig.kube, m.restarting)
	m.awaitSettled(t)
	m.retryInFlight(t, m.restarting)
	m.awaitLaunchInFlight(t, m.unstarted)
	return m
}

func (m *projectMove) retryInFlight(t *testing.T, issue idleRigIssue) {
	t.Helper()
	r := m.rig
	token := r.token(issue)
	starts := r.watchStarts()
	args := append([]string{"claims", "retry", "--claim", string(token), "--wait", testwait.Remaining(t).Round(time.Second).String()}, r.operatorFlags()...)
	answered := make(chan idleRigCommand, 1)
	m.retries[issue.name] = answered
	go func() { answered <- legionRun(m.legion, args...) }()
	m.awaitLaunchInFlight(t, issue)
	seen, err := starts.seen()
	if err != nil {
		t.Fatalf("read the outbox's start rows after the retry of %s: %v", token, err)
	}
	launched, err := starts.launched()
	if err != nil {
		t.Fatalf("read the task launches after the retry of %s: %v", token, err)
	}
	key := idleRigKey(issue.key, string(issue.role))
	written, launches := seen[key], launched[key]
	one := append(append([]idleRigStart{}, written...), launches...)
	if len(one) != 1 {
		t.Fatalf("the retry of %s wrote the start rows %+v and the task launches %+v, want the one start of its phase",
			token, written, launches)
	}
	m.retryStarts[token] = one[0]
}

func (m *projectMove) awaitLaunchInFlight(t *testing.T, issue idleRigIssue) {
	t.Helper()
	r := m.rig
	token := r.token(issue)
	moveEventually(t, "the pod of "+issue.name+" standing with its claim's launch in flight", func() bool {
		return r.kube.pod(issue.pod) && r.claimsByToken()[token].State == string(api.ClaimStarting)
	})
}

func moveConfiguration(cfg *config.Config) {
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 1200, 1
}

const moveBackTask = "implement"
const moveBackTaskKey = "default/" + moveBackTask

type moveBackTaskWorkflow struct {
	team, attempt, importID string
	agentKey                string
	role                    claim.Role
	snapshot                dispatch.WorkflowSnapshot
	take                    dispatch.TaskTake
	reportsRead             map[string]int
}

type moveBackTasks struct {
	rig       *idleWakeRig
	mu        sync.Mutex
	workflows map[string]*moveBackTaskWorkflow
}

func seedMoveBackWorkflows(r *idleWakeRig) *moveBackTasks {
	t := r.t
	t.Helper()
	ctx := t.Context()
	st := openOutboxStore(t, r.pool)
	seeded := &moveBackTasks{rig: r, workflows: make(map[string]*moveBackTaskWorkflow, len(r.issues))}
	for _, issue := range r.issues {
		key, worker := issue.key, r.token(issue)
		r.board.feed(key, 1)
		r.board.mu.Lock()
		body := r.board.issueBody(key)
		r.board.mu.Unlock()
		r.board.storeNext(map[string]any{"issue_key": key, "project": r.cfg.Project, "seq": 1, "type": "issue.created",
			"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true, "created_at": time.Now().UTC(), "payload": body})

		brief := "Implement " + key + "."
		const generation = 1
		version := record.PlanVersion{Issue: key, Generation: generation, Source: record.PlanSourceDefault, GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: key, Generation: generation, Task: moveBackTask, BlockText: brief, State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Merges: true}
		agentKey, agent, bindingAgent := string(claim.RoleImplementer), claim.Agent(claim.RoleImplementer), string(claim.RoleImplementer)
		if claim.IsTreeArchitect(issue.role, issue.key, issue.tree) {
			agentKey, agent, bindingAgent = "owner", "", string(claim.RoleArchitect)
		}
		step := record.PlanStep{Issue: key, Generation: generation, Task: task.Task, Position: 1, Role: string(claim.RoleImplementer),
			Type: stepplan.TypeImplementation, AgentKey: agentKey, Agent: agent}
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return seedRunningPlan(ctx, tx, r.records, version, []record.PlanTask{task}, []record.PlanStep{step},
				map[string]record.RunEntry{task.Task: {Entry: 1, Task: brief}}, map[string]claim.Token{task.Task: worker})
		}); err != nil {
			t.Fatalf("seed the retained V34 implementation of %s: %v", key, err)
		}
		run := roleEntryRun(t, r.pool, key, record.PlaceRole(task.Place.Kind, step))
		if run.Mark != record.RunOpen || run.Claim != worker || run.Kept.ID == "" {
			t.Fatalf("retained implementation of %s = %+v, want an open V34 run of %s", key, run, worker)
		}
		tasks, err := json.Marshal([]legacyTaskDefinition{{
			WorkflowTask: dispatch.WorkflowTask{ID: task.Task, Role: step.Role, Type: string(step.Type),
				Agent: step.AgentKey, Needs: []string{}, Merges: new(true)},
			Generation: generation, LegacyTask: task.Task, Place: step.Position, Body: brief,
		}})
		if err != nil {
			t.Fatal(err)
		}
		fixture := &moveBackTaskWorkflow{attempt: run.Kept.ID, agentKey: bindingAgent, role: issue.role}
		if err := r.pool.QueryRow(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
			values ($1, $2, gen_random_uuid(), $3, $4, '{}') returning import_id::text`,
			key, r.cfg.Project, generation, tasks).Scan(&fixture.importID); err != nil {
			t.Fatalf("stage the V34 import of %s: %v", key, err)
		}
		legacy, err := store.ReadTaskImportPreparedBasis(ctx, r.pool, key, generation)
		if err != nil {
			t.Fatalf("read the retained V34 rows of %s: %v", key, err)
		}
		if _, err := r.pool.Exec(ctx, `update task_workflow_imports set legacy = $3 where issue = $1 and import_id = $2::uuid`,
			key, fixture.importID, legacy); err != nil {
			t.Fatalf("stage the retained V34 rows of %s in its import: %v", key, err)
		}
		fixture.team, err = st.EnsureAdmittedTaskTeamRun(ctx, r.cfg.Project, key)
		if err != nil || fixture.team == "" {
			t.Fatalf("seed native custody for admitted issue %s: team=%q, error=%v", key, fixture.team, err)
		}
		seeded.workflows[key] = fixture
	}
	server := httptest.NewServer(sharedScratchBroker().answersWhoami(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key := issueOfDispatchPath(req.URL.Path)
		if task := seeded.workflows[key]; task != nil {
			seeded.mu.Lock()
			served := task.serve(w, req, r.board, key)
			seeded.mu.Unlock()
			if served {
				return
			}
		}
		r.board.ServeHTTP(w, req)
	})))
	t.Cleanup(server.Close)
	r.cfg.DispatchURL = server.URL
	return seeded
}

func (f *moveBackTaskWorkflow) serve(w http.ResponseWriter, req *http.Request, board *liveDispatch, issue string) bool {
	path := req.URL.Path
	workflow := "/api/v2/issues/" + issue + "/workflow"
	task := "/api/v2/issues/" + issue + "/tasks/" + moveBackTaskKey
	launch, execution := strings.CutSuffix(path, "/execution")
	run, number, launchPath := runLaunchOf(launch, issue)
	refuse := func(why string) bool {
		board.t.Errorf("move-back Dispatch fixture refused %s %s: %s", req.Method, path, why)
		answerRefusal(w, http.StatusConflict, "RUN_REPORT_CONFLICT", why)
		return true
	}
	changed := func() {
		board.mu.Lock()
		defer board.mu.Unlock()
		board.appendEvent(issue, report.TaskChangedEvent, map[string]string{"kind": "daemon", "id": board.project},
			func() map[string]any { return map[string]any{"task": moveBackTask} })
	}
	if req.Method == http.MethodPut && path == workflow+"/import" {
		var input dispatch.TaskWorkflowImport
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.ID != f.importID || input.TeamRun != f.team ||
			input.Plan == nil || len(input.Plan.Tasks) != 1 || input.Plan.Tasks[0].ID != moveBackTask ||
			len(input.Attempts) != 1 || input.Attempts[0].ID != f.attempt || !input.Attempts[0].Current ||
			input.Attempts[0].TeamRun != f.team || len(input.Attempts[0].Launches) != 0 {
			board.t.Errorf("V34 import of %s = %+v, error=%v, want the current run %s of team %s without a process yet", issue, input, err, f.attempt, f.team)
			return refuse("the import does not match the retained run")
		}
		if f.snapshot.Plan == nil {
			f.snapshot = importedWorkflowReadback(issue, board.project, input)
			attempt := &f.snapshot.Attempts[0]
			attempt.TaskKey, attempt.TeamProject = moveBackTaskKey, board.project
			f.snapshot.Tasks = []dispatch.WorkflowTaskSlot{{ID: moveBackTask, Key: moveBackTaskKey, Role: string(claim.RoleImplementer),
				TeamRun: f.team, Attempt: attempt.ID, ReadinessRevision: 1, LaunchReady: true}}
		}
		writeIdleRigJSON(w, dispatch.TaskWorkflowImportReceipt{ID: f.importID, Plan: f.snapshot.Plan.ID})
		return true
	}
	if f.snapshot.Plan == nil {
		return false
	}
	slot := &f.snapshot.Tasks[0]
	attempt := &f.snapshot.Attempts[len(f.snapshot.Attempts)-1]
	launchIndex := slices.IndexFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return strconv.FormatUint(launch.Number, 10) == number
	})
	switch {
	case req.Method == http.MethodGet && path == workflow:
		board.mu.Lock()
		view := board.rootWorkflow(issue)
		board.mu.Unlock()
		view.Repository, view.Plan, view.Tasks, view.Attempts = new(liveRepo), f.snapshot.Plan, f.snapshot.Tasks, f.snapshot.Attempts
		writeIdleRigJSON(w, view)
		if attempt.Current && attempt.Report != nil {
			f.reportsRead[attempt.ID]++
		}
	case req.Method == http.MethodPost && path == task+"/take":
		var input dispatch.TaskTake
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.TeamRun != f.team ||
			!liveUUID(input.RequestID) || len(input.DependencyInputs) != 0 {
			return refuse("the take does not match the implementation")
		}
		if slot.Ready && input.ReadinessRevision == slot.ReadinessRevision {
			next := dispatch.WorkflowAttempt{ID: importUUID(f.importID, input.RequestID), Task: attempt.Task, TaskKey: slot.Key,
				PlanID: attempt.PlanID, Definition: attempt.Definition, TeamRun: f.team, TeamProject: board.project,
				Previous: attempt.ID, Current: true}
			f.snapshot.Attempts = append(f.snapshot.Attempts, next)
			slot.Attempt, slot.TeamRun, slot.Ready, slot.LaunchReady = next.ID, f.team, false, true
			slot.ReadinessRevision++
			f.take = input
			changed()
		} else if slot.ClosedAt != nil || input.RequestID != f.take.RequestID || input.ReadinessRevision != f.take.ReadinessRevision {
			return refuse("the take does not match the current readiness")
		}
		writeIdleRigJSON(w, dispatch.TaskGrant{Task: slot.Key, Attempt: slot.Attempt, TeamRun: f.team})
	case req.Method == http.MethodPost && path == task+"/release/close":
		var input dispatch.TaskReleaseClose
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.Attempt != slot.Attempt || input.TeamRun != f.team ||
			!liveUUID(input.ReleaseID) {
			return refuse("the close does not match the held implementation")
		}
		ends := []dispatch.TaskLaunchEnd{}
		for _, launch := range attempt.Launches {
			if !launch.Retired {
				ends = append(ends, dispatch.TaskLaunchEnd{Attempt: attempt.ID, Number: launch.Number})
			}
		}
		if slot.ReleaseID != input.ReleaseID && slot.ClosedAt == nil {
			slot.ReleaseID, slot.ClosedAt, slot.LaunchReady = input.ReleaseID, new(time.Now().UTC()), false
			slot.ReadinessRevision++
			changed()
		}
		writeIdleRigJSON(w, dispatch.TaskRelease{Task: slot.Key, ReleaseID: slot.ReleaseID, ClosedAt: slot.ClosedAt, Launches: ends, ScopeEndCensus: true})
	case req.Method == http.MethodPost && path == task+"/release/open":
		var input dispatch.TaskReleaseOpen
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.TeamRun != f.team || input.ReleaseID != slot.ReleaseID ||
			slot.ReleaseID == "" {
			return refuse("the open does not match the held release")
		}
		if slot.ClosedAt != nil {
			ends := []dispatch.TaskLaunchEnd{}
			for _, launch := range attempt.Launches {
				if !launch.Retired {
					ends = append(ends, dispatch.TaskLaunchEnd{Attempt: attempt.ID, Number: launch.Number, BindingID: launch.BindingID})
				}
			}
			if input.Ended == nil || !slices.Equal(input.Ended, ends) {
				return refuse("the open does not prove the exact launch ended")
			}
			for i := range attempt.Launches {
				attempt.Launches[i].Retired = true
			}
			attempt.Current = false
			slot.ClosedAt, slot.Attempt, slot.TeamRun, slot.Ready = nil, "", "", true
			slot.ReadinessRevision++
			changed()
		}
		writeIdleRigJSON(w, dispatch.TaskRelease{Task: slot.Key, ReleaseID: slot.ReleaseID, Launches: []dispatch.TaskLaunchEnd{}})
	case launchPath && execution && req.Method == http.MethodPut:
		var input report.LaunchExecution
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.TeamRun != f.team {
			return refuse("the execution does not match the implementation's team")
		}
		at := slices.IndexFunc(f.snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == run })
		if at < 0 || !slices.ContainsFunc(f.snapshot.Attempts[at].Launches, func(bound dispatch.WorkflowLaunch) bool {
			return strconv.FormatUint(bound.Number, 10) == number && bound.BindingID == input.BindingID
		}) {
			return refuse("the execution does not name a bound implementation launch")
		}
		if input.ScopeEnd == nil {
			w.WriteHeader(http.StatusNoContent)
		} else {
			writeIdleRigJSON(w, report.LaunchExecutionReceipt{ScopeEnd: input.ScopeEnd})
		}
	case launchPath && !execution && req.Method == http.MethodPut && req.URL.Query().Get("report_write_route") == report.DurableWriteRoute:
		var body bytes.Buffer
		var input report.Binding
		if err := json.NewDecoder(io.TeeReader(req.Body, &body)).Decode(&input); err != nil {
			return refuse("the launch binding is malformed")
		}
		if input.TeamRun == "" {
			req.Body = io.NopCloser(&body)
			return false
		}
		if !slot.LaunchReady || run != slot.Attempt || input.TeamRun != f.team || !liveUUID(input.BindingID) ||
			input.ReadinessRevision != slot.ReadinessRevision || input.AgentKey != f.agentKey ||
			input.Repository != liveRepo || input.PullRequest != 0 || input.Revision != "" {
			return refuse("the launch does not match the current implementation")
		}
		placement := &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: liveRepo}
		if launchIndex < 0 && number == "1" && len(attempt.Launches) == 0 {
			attempt.Launches = append(attempt.Launches, dispatch.WorkflowLaunch{Number: 1, BindingID: input.BindingID,
				Agent: input.AgentKey, Placement: placement, ReportWriteRoute: report.DurableWriteRoute})
			launchIndex = 0
		}
		if launchIndex < 0 || attempt.Launches[launchIndex].BindingID != input.BindingID ||
			attempt.Launches[launchIndex].Retired || input.Session != "" &&
			attempt.Launches[launchIndex].Session != "" && attempt.Launches[launchIndex].Session != input.Session {
			return refuse("the confirmation does not match the recorded launch")
		}
		if input.Session != "" {
			attempt.Launches[launchIndex].Session = input.Session
		}
		writeIdleRigJSON(w, report.Confirmation{Placement: placement, ReportWriteRoute: report.DurableWriteRoute})
	case launchPath && !execution && req.Method == http.MethodGet && req.URL.Query().Get("task") == slot.Key:
		eligible := slot.LaunchReady && run == slot.Attempt && launchIndex >= 0 &&
			req.Header.Get("X-Dispatch-Task-Team") == f.team &&
			req.Header.Get("X-Dispatch-Task-Binding") == attempt.Launches[launchIndex].BindingID &&
			attempt.Launches[launchIndex].Session != "" && req.Header.Get("X-Dispatch-Task-Session") == attempt.Launches[launchIndex].Session
		if !eligible {
			answerRefusal(w, http.StatusConflict, "RUN_REPORT_CONFLICT", "the launch is no longer eligible")
			return true
		}
		writeIdleRigJSON(w, report.TaskLaunchEligibility{Eligible: true})
	default:
		return false
	}
	return true
}

func (b *moveBackTasks) reportOnceRecorded(previous int64, ended func() bool, recorded func(), leave ...idleRigIssue) {
	r := b.rig
	r.t.Helper()
	held := false
	idleRigEventually(r.t, "the release recorded, or the release command's end", func() bool {
		release, ok := r.releaseNow()
		held = ok && release.ID != previous && !release.DryRun && release.FinishedAt == nil && release.EndedAt == nil
		return held || ended()
	})
	if held {
		recorded()
		b.reportRunningTasks(leave...)
	}
}

func (b *moveBackTasks) reportRunningTasks(leave ...idleRigIssue) {
	r := b.rig
	r.t.Helper()
	claims := r.claimsByToken()
	for _, issue := range r.issues {
		if slices.ContainsFunc(leave, func(left idleRigIssue) bool { return left.key == issue.key }) {
			continue
		}
		for _, role := range issue.roles {
			if c, ok := claims[r.roleToken(issue, role)]; !ok || !idleRigRunningWord(c.State) {
				continue
			}
			if none := b.reportRoleTask(issue, role); none != "" {
				r.t.Logf("no report of the %s task of %s: %s", role, issue.key, none)
			}
		}
	}
}

func (b *moveBackTasks) reportRoleTask(issue idleRigIssue, role claim.Role) string {
	r := b.rig
	r.t.Helper()
	attempt, none := b.reportTask(issue.key, role)
	if none != "" {
		return none
	}
	idleRigEventually(r.t, "the daemon's read of the report of the "+string(role)+" task of "+issue.key, func() bool {
		return b.reportReadsOf(issue.key, attempt) > 0
	})
	return ""
}

func (b *moveBackTasks) reportTask(issue string, role claim.Role) (attempt, none string) {
	r := b.rig
	b.mu.Lock()
	f := b.workflows[issue]
	if f == nil || f.role != role || len(f.snapshot.Attempts) == 0 || !f.snapshot.Attempts[len(f.snapshot.Attempts)-1].Current {
		b.mu.Unlock()
		return "", fmt.Sprintf("the move-back Dispatch holds no current attempt of the %s task of %s", role, issue)
	}
	current := &f.snapshot.Attempts[len(f.snapshot.Attempts)-1]
	attempt = current.ID
	if len(current.Launches) == 0 {
		b.mu.Unlock()
		return "", fmt.Sprintf("the daemon bound no launch of attempt %s of the %s task of %s", attempt, role, issue)
	}
	last := current.Launches[len(current.Launches)-1]
	current.Report = &report.Receipt{ID: "report-" + attempt, Issue: issue, Run: attempt, Launch: last.Number,
		Session: last.Session, Status: report.Accepted}
	if f.reportsRead == nil {
		f.reportsRead = map[string]int{}
	}
	_, stored, eventID := r.board.storeNextOf(issue, func(seq int64) map[string]any {
		return idleRigTaskChanged(r.cfg.Project, issue, seq, moveBackTask)
	})
	b.mu.Unlock()
	r.tasks.publishChanged(issue, eventID, stored)
	return attempt, ""
}

func (b *moveBackTasks) reportReadsOf(issue, attempt string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if f := b.workflows[issue]; f != nil {
		return f.reportsRead[attempt]
	}
	return 0
}

func (b *moveBackTasks) projectRelease(binary string, recorded func(), leave ...idleRigIssue) (idleRigCommand, api.ProjectReleaseResponse) {
	r := b.rig
	r.t.Helper()
	r.awaitReportsSinceLastTurn()
	args := r.releaseArgs()
	before, _ := r.releaseNow()
	done := make(chan idleRigCommand, 1)
	go func() { done <- legionRun(binary, args...) }()
	b.reportOnceRecorded(before.ID, func() bool { return len(done) > 0 }, recorded, leave...)
	ran := <-done
	if ran.err != nil {
		r.t.Fatalf("run legion %s: %v", strings.Join(args, " "), ran.err)
	}
	var release api.ProjectReleaseResponse
	if err := json.Unmarshal([]byte(ran.stdout), &release); err != nil {
		r.t.Fatalf("legion project release exited %d printing %q (stderr %q), which is no release: %v", ran.code, ran.stdout, ran.stderr, err)
	}
	return ran, release
}

func (m *projectMove) leaveWork(t *testing.T, move string) {
	t.Helper()
	work := m.rig.work
	var changedErr, committedErr error
	func() {
		var edits sync.WaitGroup
		defer edits.Wait()
		edits.Go(func() {
			changedErr = work.work(t.Context(), m.changed.pod, []string{"changed-one-" + move + ".txt", "changed-two-" + move + ".txt"}, "changed-change-"+move+".txt")
		})
		edits.Go(func() {
			committedErr = work.work(t.Context(), m.committed.pod, []string{"committed-" + move + ".txt"}, "")
		})
		if err := work.work(t.Context(), m.silent.pod, []string{"silent-" + move + ".txt"}, ""); err != nil {
			t.Fatal(err)
		}
		work.leaveLocalTag(t, m.silent.pod, "silent-"+move, "legion/"+m.silent.key+"@origin")
	}()
	if err := errors.Join(changedErr, committedErr); err != nil {
		t.Fatal(err)
	}
}

type moveWork struct {
	issue idleRigIssue
	file  string
}

// unpushed is the work leaveWork left in the workspaces for the move, none of which any role pushes: a release reads
// no workspace and asks no role to push.
func (m *projectMove) unpushed(move string) []moveWork {
	return []moveWork{
		{m.changed, "changed-one-" + move + ".txt"}, {m.changed, "changed-two-" + move + ".txt"}, {m.changed, "changed-change-" + move + ".txt"},
		{m.committed, "committed-" + move + ".txt"}, {m.silent, "silent-" + move + ".txt"},
	}
}

func (m *projectMove) operator(t *testing.T, act string, issue idleRigIssue, role claim.Role) {
	t.Helper()
	token := m.rig.roleToken(issue, role)
	if status, body := m.rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+act, nil, true); status/100 != 2 {
		t.Fatalf("%s %s = %d; body %s", act, token, status, body)
	}
}

func (m *projectMove) controllerToken() claim.Token { return claim.ControllerToken(m.rig.project) }

func (m *projectMove) resumeTask(t *testing.T, issue string) string {
	t.Helper()
	ctx := t.Context()
	tx, err := m.rig.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the read of the resume task of %s: %v", issue, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	records := record.NewStore()
	stored, err := records.Issue(ctx, tx, issue)
	if err != nil || stored == nil {
		t.Fatalf("read the record of %s: %+v, %v", issue, stored, err)
	}
	engine := workflow.New(records, engineConfig(m.rig.cfg, "", nil), quietLogger(), workflowtest.Core)
	s, err := engine.PromotedScope(ctx, tx, *stored, stored.RunWorkerAt(nil, "", stored.Phase))
	if err != nil {
		t.Fatalf("read the scope of %s for its resume task: %v", issue, err)
	}
	task, err := engine.ResumeTask(ctx, tx, s)
	if err != nil {
		t.Fatalf("compose the resume task of %s: %v", issue, err)
	}
	return task
}

func (m *projectMove) awaitController(t *testing.T) {
	t.Helper()
	r := m.rig
	moveEventually(t, "the daemon's controller running, registered and ready", func() bool {
		c, ok := r.claimsByToken()[m.controllerToken()]
		return ok && idleRigWorking(c) && r.agents.role(idleRigControllerPod, string(claim.RoleController)).Registered > 0
	})
}

func (m *projectMove) awaitSettled(t *testing.T) {
	t.Helper()
	r := m.rig
	turn, unstarted := r.token(m.turn), r.token(m.unstarted)
	unsettled := ""
	defer func() {
		if t.Failed() && unsettled != "" {
			t.Logf("the setup's wakes left %s", unsettled)
		}
	}()
	moveEventually(t, "the setup's wakes all run: none waiting, no start queued, and no delivery held but the turn's, "+
		"the held-back pod's and the task launch a working role took", func() bool {
		if unsettled = m.unsettledStarts(t, m.unstarted); unsettled != "" {
			return false
		}
		took := r.tookItsDelivery()
		for token, c := range r.claimsByToken() {
			if token == turn || token == unstarted || took(c) {
				continue
			}
			unsettled = fmt.Sprintf("the claim %s, %s, holding the delivery %s of %q", token, c.State, c.Pending.ID, c.Pending.Task)
			return false
		}
		return true
	})
}

func moveEventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	idleRigWaiting(t, what, movePoll, condition)
}

func (m *projectMove) startsSettled(t *testing.T, held ...idleRigIssue) bool {
	t.Helper()
	return m.unsettledStarts(t, held...) == ""
}

func (m *projectMove) unheldProcesses(t *testing.T, tokens []claim.Token) string {
	t.Helper()
	now := m.claimsNow()
	behind := []string{}
	for _, token := range tokens {
		if token == m.controllerToken() {
			continue
		}
		c := now[token]
		if c.generation == 0 || c.session == "" {
			behind = append(behind, fmt.Sprintf("%s runs generation %d in session %q", token, c.generation, c.session))
			continue
		}
		var held int
		if err := m.rig.pool.QueryRow(t.Context(), `select count(*) from task_agent_launches
			where claim_token = $1 and process_generation = $2 and ended_at is null and session in ('', $3)`,
			string(token), int64(c.generation), c.session).Scan(&held); err != nil {
			t.Fatalf("read the task launch holding the process of %s: %v", token, err)
		}
		if held == 0 {
			behind = append(behind, fmt.Sprintf("%s at generation %d in session %s holds %s",
				token, c.generation, c.session, m.taskLaunchRows(t, token)))
		}
	}
	return strings.Join(behind, "; ")
}

func (m *projectMove) taskLaunchRows(t *testing.T, token claim.Token) string {
	t.Helper()
	rows, err := m.rig.pool.Query(t.Context(), `select issue, task_key, attempt::text, launch, session, process_generation,
		ended_at is null, process_locator is not null, coalesce(recovery_notice, '')
		from task_agent_launches where claim_token = $1 order by launch desc limit 4`, string(token))
	if err != nil {
		t.Fatalf("read the task launches of %s: %v", token, err)
	}
	defer rows.Close()
	read := []string{}
	for rows.Next() {
		var issue, task, attempt, session, notice string
		var launch, generation int64
		var open, located bool
		if err := rows.Scan(&issue, &task, &attempt, &launch, &session, &generation, &open, &located, &notice); err != nil {
			t.Fatalf("read a task launch of %s: %v", token, err)
		}
		read = append(read, fmt.Sprintf("%s/%s attempt %s launch %d session %q process generation %d open %t located %t recovery notice %q, %d workflow reads of that attempt",
			issue, task, attempt, launch, session, generation, open, located, notice, m.rig.tasks.foldsOf(issue, attempt)))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the task launches of %s: %v", token, err)
	}
	if len(read) == 0 {
		return "no task launch"
	}
	return strings.Join(read, ", ")
}

func (m *projectMove) unsettledStarts(t *testing.T, held ...idleRigIssue) string {
	t.Helper()
	heldBack := func(key string) bool {
		return slices.ContainsFunc(held, func(issue idleRigIssue) bool { return issue.key == key })
	}
	for _, waiting := range m.rig.api.state().WakesWaiting {
		if !slices.ContainsFunc(held, func(issue idleRigIssue) bool { return waiting.Claim == m.rig.token(issue) }) {
			return fmt.Sprintf("the wake of %s waiting", waiting.Claim)
		}
	}
	keys := make([]string, 0, len(m.issues()))
	for _, issue := range m.issues() {
		if !heldBack(issue.key) {
			keys = append(keys, issue.key)
		}
	}
	var row int64
	var issue, op string
	err := m.rig.pool.QueryRow(t.Context(), `select id, issue, coalesce(payload->>'op', '')
		from outbox where kind = $1 and issue = any($2::text[]) order by id limit 1`,
		string(record.OutboxKindSupervise), keys).Scan(&row, &issue, &op)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read the move's queued lifecycle rows: %v", err)
	}
	return fmt.Sprintf("the outbox row %d, the %s of %s, queued", row, op, issue)
}

func (m *projectMove) issues() []idleRigIssue {
	return []idleRigIssue{m.changed, m.committed, m.silent, m.clean, m.turn, m.stopped, m.old, m.unstarted, m.restarting}
}

func (m *projectMove) askCounts() map[string]int {
	counts := map[string]int{}
	for _, issue := range m.issues() {
		for _, role := range issue.roles {
			counts[idleRigKey(issue.key, string(role))] = len(m.rig.releaseAsks(issue.key, role))
		}
	}
	counts[idleRigControllerPod] = len(m.rig.releaseAsks(idleRigControllerPod, claim.RoleController))
	return counts
}

type moveClaim struct {
	issue, state, session, pod, pending, pendingTask string
	generation                                       uint64
	releaseStopped                                   bool
	launchFailures, deaths                           int
	registered, prompts                              int
	registeredAt                                     time.Time
}

func (m *projectMove) claimsNow() map[claim.Token]moveClaim {
	r := m.rig
	now := map[claim.Token]moveClaim{}
	marked := map[claim.Token]bool{}
	rows, err := r.pool.Query(context.Background(), `select token, release_stopped from claims where project = $1`, r.project)
	if err != nil {
		r.t.Fatalf("read the release marks of the claims: %v", err)
	}
	for rows.Next() {
		var token string
		var stopped bool
		if err := rows.Scan(&token, &stopped); err != nil {
			rows.Close()
			r.t.Fatalf("read the release mark of a claim: %v", err)
		}
		marked[claim.Token(token)] = stopped
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the release marks of the claims: %v", err)
	}
	for token, c := range r.claimsByToken() {
		role := r.agents.role(agentKey(c), string(c.Role))
		pending, pendingTask := "", ""
		if c.Pending != nil {
			pending, pendingTask = c.Pending.ID, c.Pending.Task
		}
		now[token] = moveClaim{issue: c.Issue, state: c.State, releaseStopped: marked[token], session: c.Session, pod: podOf(c.Locator),
			pending: pending, pendingTask: pendingTask, generation: c.Generation, launchFailures: c.Budgets.LaunchFailures, deaths: c.Budgets.Deaths,
			registered: role.Registered, prompts: len(role.Prompts), registeredAt: role.RegisteredAt}
	}
	return now
}

func agentKey(c api.OperatorClaim) string {
	if c.Issue == "" {
		return idleRigControllerPod
	}
	return c.Issue
}

func (m *projectMove) runningRoles(issue idleRigIssue, claims map[claim.Token]moveClaim) []claim.Role {
	var running []claim.Role
	for _, role := range issue.roles {
		if c := claims[m.rig.roleToken(issue, role)]; idleRigRunningWord(c.state) {
			running = append(running, role)
		}
	}
	return running
}

func (m *projectMove) raiseEntry(t *testing.T, issue idleRigIssue) {
	t.Helper()
	r := m.rig
	ctx := context.Background()
	task := "Implement " + issue.key + " again: the reviewer asked for a change after the release began."
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := r.records.EntryRuns(ctx, tx, []string{issue.key})
		if err != nil {
			return err
		}
		held, _ := record.RoleEntryRun(runs, issue.key, issue.role)
		_, err = recordtest.SeedEntry(ctx, tx, r.records, issue.key, issue.role,
			record.RunEntry{Entry: held.Entry.Entry + 1, Task: task}, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatalf("raise the entry of %s's %s: %v", issue.key, issue.role, err)
	}
	agent := r.agents.role(issue.key, string(issue.role))
	status, body := r.api.request(http.MethodPost, "/legion/v1/claims/task",
		api.ClaimTaskRequest{ClaimToken: claim.Token(agent.Claim), SessionID: agent.Session, Secret: agent.Secret}, false)
	if status != http.StatusOK {
		t.Fatalf("%s's %s asking claims/task after its entry was raised = %d %s, want 200", issue.key, issue.role, status, body)
	}
}

func (m *projectMove) giveTaskWork(t *testing.T, issue idleRigIssue) (string, string) {
	t.Helper()
	r := m.rig
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	text := "Implement " + issue.key + " once more: the work Dispatch gave its task while the release was open."
	return r.tasks.renew(ctx, st, issue.key, issue.role, text), text
}

type moveRelease struct {
	name        string
	command     idleRigCommand
	release     api.ProjectReleaseResponse
	before      map[claim.Token]moveClaim
	running     map[string][]claim.Role
	stopped     []claim.Token
	asksBefore  map[string]int
	asksAfter   map[string]int
	created     int
	starts      *startWatcher
	restarted   time.Time
	arrived     string
	arrivedText string
	heldThrough int64
	turnAttempt string
	retried     map[claim.Token]idleRigStart
	waited      map[claim.Token]idleRigStart
}

func (m *projectMove) beginRelease(t *testing.T, name string) *moveRelease {
	t.Helper()
	r := m.rig
	r.awaitReportsSinceLastTurn()
	rd := &moveRelease{name: name, before: m.claimsNow(), running: map[string][]claim.Role{}, asksBefore: m.askCounts(),
		created: len(r.aimed().createdNames()), starts: r.watchStarts(), retried: m.retryStarts, waited: map[claim.Token]idleRigStart{}}
	m.retryStarts = map[claim.Token]idleRigStart{}
	for _, issue := range m.issues() {
		rd.running[issue.key] = m.runningRoles(issue, rd.before)
	}
	for token, c := range rd.before {
		if idleRigRunningWord(c.state) || moveStarting(c.state) {
			rd.stopped = append(rd.stopped, token)
		}
	}
	rd.turnAttempt = m.openTaskAttempt(t, r.token(m.turn))
	slices.Sort(rd.stopped)
	return rd
}

func (m *projectMove) openTaskAttempt(t *testing.T, token claim.Token) string {
	t.Helper()
	attempt := ""
	err := m.rig.pool.QueryRow(t.Context(), `select attempt::text from task_agent_launches
		where claim_token = $1 and ended_at is null order by launch desc limit 1`, string(token)).Scan(&attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read the open task launch of %s: %v", token, err)
	}
	return attempt
}

func nameTaskWork(t *testing.T, tasks *idleRigTaskWork, issue idleRigIssue, text string) string {
	t.Helper()
	tasks.mu.Lock()
	defer tasks.mu.Unlock()
	for i, given := range tasks.held[issue.key] {
		if given.key == string(issue.role) {
			tasks.held[issue.key][i].definition.Text = text
			return text
		}
	}
	t.Fatalf("name the work of the %s task of %s, which the rig never gave it", issue.role, issue.key)
	return ""
}

func moveStarting(state string) bool { return state == string(api.ClaimStarting) }

// release runs a release whose bound the test reaches once the pods of atBound alone wait. During runs
// while it waits; given names the issues whose task Dispatch gives new work in it (giveTaskWork).
func (m *projectMove) release(t *testing.T, name string, atBound, given []idleRigIssue, during func(rd *moveRelease)) *moveRelease {
	t.Helper()
	r := m.rig
	rd := m.beginRelease(t, name)
	previous, _ := r.releaseNow()
	done := m.runRelease(moveBound)
	// A started agent's task with no report holds its pod with no bound, so each running role reports its task
	// once the release is recorded: the release then weighs only turns and background work, and its bound cuts
	// a turn. Reported before the release, a task would free an open update round's pod to its replacement.
	// A task Dispatch gives new work stays unreported: its new attempt, not a report, ends its hold.
	r.reportOnceRecorded(previous.ID, func() bool { return len(done) > 0 }, given...)
	if during != nil {
		m.awaitLine(t, m.clean.pod, api.ReleaseDeleted)
		during(rd)
	}
	m.advanceReleaseToBound(t, name, previous.ID, atBound)
	ran := testwait.Receive(t, "the end of the "+name+" run of legion project release", done)
	rd.command, rd.release = ran.command, ran.release
	t.Logf("the %s release exited %d; stdout %s; stderr %q", name, rd.command.code, rd.command.stdout, rd.command.stderr)
	rd.asksAfter = m.askCounts()
	if got := len(r.aimed().createdNames()); got != rd.created {
		t.Errorf("the cluster's Sandboxes were made %d times by the end of the %s release, want the %d before it: the released daemon made a pod",
			got, name, rd.created)
	}
	return rd
}

func (m *projectMove) advanceReleaseToBound(t *testing.T, name string, previous int64, atBound []idleRigIssue) {
	t.Helper()
	waiting := make(map[string]idleRigIssue, len(atBound))
	for _, issue := range atBound {
		waiting[issue.pod] = issue
	}
	var bound time.Time
	var why string
	defer func() {
		if t.Failed() && why != "" {
			t.Logf("the %s release's last reading: %s", name, why)
		}
	}()
	moveEventually(t, "the "+name+" release waiting only for its bound", func() bool {
		running, ok := m.rig.releaseNow()
		if !ok || running.ID == previous {
			why = fmt.Sprintf("no release after %d: read %t", previous, ok)
			return false
		}
		if got := running.BoundAt.Sub(running.StartedAt); got != moveBound {
			t.Fatalf("release %d records a bound of %s; want %s", running.ID, got, moveBound)
		}
		if running.FinishedAt != nil {
			t.Fatalf("release %d finished before its bound clock advanced", running.ID)
		}
		seen := 0
		read := []string{}
		for _, line := range running.Result.Sandboxes {
			if line.Kind != runtime.ProjectSandboxIssue {
				continue
			}
			if _, held := waiting[line.Name]; !held {
				read = append(read, fmt.Sprintf("%s=%s", line.Name, line.Outcome))
				if line.Outcome == api.ReleaseWaiting {
					why = fmt.Sprintf("release %d: %s waits and was not held to", running.ID, line.Name)
					return false
				}
				continue
			}
			logged := m.rig.logged(moveHoldLine, map[string]string{"release": strconv.FormatInt(running.ID, 10), "sandbox": line.Name})
			read = append(read, fmt.Sprintf("%s=%s held=%d", line.Name, line.Outcome, logged))
			if line.Outcome != api.ReleaseWaiting || logged != 1 {
				why = fmt.Sprintf("release %d: %s", running.ID, strings.Join(read, ", "))
				return false
			}
			seen++
		}
		armed := 0
		for _, when := range m.boundClock.Armed() {
			if when.Equal(running.BoundAt) {
				armed++
			}
		}
		bound = running.BoundAt
		why = fmt.Sprintf("release %d: seen %d of %d, armed %d of %d at %s, lines %s", running.ID, seen, len(waiting),
			armed, len(waiting), running.BoundAt.Format(time.RFC3339Nano), strings.Join(read, ", "))
		return seen == len(waiting) && armed == len(waiting)
	})
	m.boundClock.Set(bound)
}

type moveCommand struct {
	command idleRigCommand
	release api.ProjectReleaseResponse
}

func (m *projectMove) runRelease(bound time.Duration) <-chan moveCommand {
	if now := time.Now(); now.After(m.boundClock.Now()) {
		m.boundClock.Set(now)
	}
	args := m.rig.releaseArgs("--bound", bound.String())
	done := make(chan moveCommand, 1)
	go func() {
		command := legionRun(m.legion, args...)
		var release api.ProjectReleaseResponse
		_ = json.Unmarshal([]byte(command.stdout), &release)
		done <- moveCommand{command, release}
	}()
	return done
}

func (m *projectMove) awaitLine(t *testing.T, name string, outcome api.ReleaseOutcome) {
	t.Helper()
	r := m.rig
	moveEventually(t, "the running release's line of "+name+" reading "+string(outcome), func() bool {
		status, body := r.api.request(http.MethodGet, api.ProjectReleaseRoute, nil, true)
		if status != http.StatusOK {
			return false
		}
		var running api.ProjectReleaseResponse
		if json.Unmarshal(body, &running) != nil {
			return false
		}
		line, ok := releaseLineNow(running, name)
		if !ok {
			return false
		}
		return line.Outcome == outcome || outcome == api.ReleaseDeleted && line.Deleted()
	})
}

func lineJSON(line api.ReleasedSandbox) string {
	encoded, err := json.Marshal(line)
	if err != nil {
		return fmt.Sprintf("%+v", line)
	}
	return string(encoded)
}
