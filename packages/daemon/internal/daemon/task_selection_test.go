package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const taskSelectionHead = "0123456789abcdef0123456789abcdef01234567"

type selectionTask struct {
	id, block, role, typ string
	model, prompt        string
}

type selectionBoard struct {
	t        *testing.T
	issue    string
	project  string
	mu       sync.Mutex
	planID   string
	plan     []selectionTask
	artifact *string
	version  *int
	approval map[string]any
	revision int64
	refuse   bool
	teams    map[string]string
	takes    map[string]int
	requests []string
}

func newSelectionBoard(t *testing.T, r *busRig, issue string) *selectionBoard {
	b := &selectionBoard{t: t, issue: issue, project: r.cfg.Project, revision: 1, teams: map[string]string{}, takes: map[string]int{}}
	cutoverBoard(r, b.serve)
	return b
}

func (b *selectionBoard) attemptOf(block string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(b.issue+"/"+block)).String()
}

func (b *selectionBoard) snapshot() map[string]any {
	definitions := make([]any, 0, len(b.plan))
	slots := make([]any, 0, len(b.plan))
	attempts := make([]any, 0, len(b.plan))
	for _, task := range b.plan {
		definition := map[string]any{"id": task.id, "block_id": task.block, "role": task.role, "type": task.typ, "needs": []string{}, "merges": false}
		if task.model != "" {
			definition["model"] = task.model
		}
		if task.prompt != "" {
			definition["role_prompt"] = task.prompt
		}
		definitions = append(definitions, definition)
		slot := map[string]any{
			"id": task.id, "key": task.block, "role": task.role, "serves": nil, "merge_occurrence": nil, "child": nil,
			"readiness_revision": b.revision, "ready": true, "launch_ready": false, "cancelled": false,
		}
		if team := b.teams[task.block]; team != "" {
			attempt := b.attemptOf(task.block)
			slot["attempt"], slot["team_run"], slot["ready"], slot["launch_ready"] = attempt, team, false, true
			attempts = append(attempts, map[string]any{
				"id": attempt, "task": task.id, "task_key": task.block, "team_run": team, "team_project": b.project,
				"plan_id": b.planID, "current": true, "definition": definition,
				"inputs": []any{}, "launches": []any{}, "findings": []any{}, "independent_for": []any{},
			})
		}
		slots = append(slots, slot)
	}
	var plan any
	if b.planID != "" {
		plan = map[string]any{"id": b.planID, "issue": b.issue, "source": "owner", "plan_group": "owner", "generation": 1,
			"artifact_id": b.artifact, "version": b.version, "tasks": definitions}
	}
	answer := map[string]any{
		"issue": b.issue, "project": b.project, "revision": b.revision, "repository": liveRepo, "open": true,
		"status": "in_progress", "labeled": true,
		"admission": map[string]any{"eligible": true, "rank": nil, "blocked_by": []any{}},
		"parent":    nil, "children": []any{}, "asks": []any{}, "plan": plan,
		"tasks": slots, "attempts": attempts, "failure_rounds": []any{}, "checks": []any{},
		"pull_requests": []any{}, "defects": []any{}, "ci_failures": []any{},
	}
	if b.approval != nil {
		answer["approval"] = b.approval
	}
	return answer
}

func (b *selectionBoard) serve(w http.ResponseWriter, req *http.Request) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.requests = append(b.requests, req.Method+" "+req.URL.Path)
	path := "/api/v2/issues/" + b.issue
	var answer any
	switch {
	case documentRead(req.Method + " " + req.URL.Path):
		answer = map[string]any{"version": 1, "markdown": "", "blocks": []any{}}
	case cutoverSnapshot(req, b.issue):
		answer = b.snapshot()
	case req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, path+"/plans/"):
		var written struct {
			ArtifactID *string `json:"artifact_id"`
			Version    *int    `json:"version"`
			Group      string  `json:"plan_group"`
			Tasks      []struct {
				ID   string `json:"id"`
				Role string `json:"role"`
				Type string `json:"type"`
			} `json:"tasks"`
		}
		if err := json.NewDecoder(req.Body).Decode(&written); err != nil {
			b.t.Errorf("decode the plan write for %s: %v", b.issue, err)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		b.planID = strings.TrimPrefix(req.URL.Path, path+"/plans/")
		b.artifact, b.version, b.plan = written.ArtifactID, written.Version, nil
		tasks := make([]any, 0, len(written.Tasks))
		for _, task := range written.Tasks {
			selected := selectionTask{id: task.ID, block: "block-" + task.ID, role: task.Role, typ: task.Type}
			b.plan = append(b.plan, selected)
			tasks = append(tasks, map[string]any{"id": task.ID, "block_id": selected.block, "role": task.Role, "type": task.Type, "needs": []string{}})
		}
		b.revision++
		answer = map[string]any{"id": b.planID, "issue": b.issue, "source": "owner", "plan_group": written.Group, "generation": 1,
			"artifact_id": written.ArtifactID, "version": written.Version, "tasks": tasks}
	case req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, path+"/tasks/") && strings.HasSuffix(req.URL.Path, "/take"):
		block := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, path+"/tasks/"), "/take")
		var take struct {
			Team string `json:"team_run"`
		}
		if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.Team == "" {
			b.t.Errorf("take of %s carried %+v, decode error %v", block, take, err)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		b.takes[block]++
		if b.refuse {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"RUN_REPORT_CONFLICT","error":"the task's readiness moved"}`))
			return true
		}
		b.teams[block] = take.Team
		b.revision++
		answer = map[string]any{"task": block, "attempt": b.attemptOf(block), "team_run": take.Team}
	case req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, path+"/runs/") && strings.HasSuffix(req.URL.Path, "/launches/1"):
		answer = map[string]any{"placement": map[string]any{
			"workspace": "issue", "place_key": b.issue, "repository": liveRepo, "revision": taskSelectionHead,
		}}
	default:
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		b.t.Errorf("write %s: %v", req.URL.Path, err)
	}
	return true
}

func (b *selectionBoard) took(block string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.takes[block]
}

func (b *selectionBoard) set(change func()) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	change()
	b.revision++
	return b.revision
}

func documentRead(request string) bool {
	method, path, _ := strings.Cut(request, " ")
	if method != http.MethodGet {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) < 3 || parts[0] != "api" || (parts[1] != "v1" && parts[1] != "v2") {
		return false
	}
	switch {
	case parts[2] == "artifacts":
		return true
	case (parts[2] == "issues" || parts[2] == "projects") && len(parts) >= 5:
		return parts[4] == "artifacts" || parts[4] == "documents"
	}
	return false
}

func (b *selectionBoard) documentReads() (reads []string, seen int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, request := range b.requests {
		if documentRead(request) {
			reads = append(reads, request)
		}
	}
	return reads, len(b.requests)
}

func seedSelectionIssue(r *busRig, issue string) {
	r.seedRoot(r.rootAt(issue, phase.Implementing))
	r.seed("the issue's booked admission slot", func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutSlot(ctx, tx, record.Slot{Issue: issue, AdmittedAt: time.Now().UTC()})
	})
}

func TestTaskImplementationWaitsForDispatchsApprovalFact(t *testing.T) {
	t.Parallel()
	const spec = "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b"
	r := newBusRig(t)
	issue := r.key(3)
	seedSelectionIssue(r, issue)
	board := newSelectionBoard(t, r, issue)
	build := selectionTask{id: "build", block: "block-build", role: "implementer", typ: "implementation"}
	port := selectionTask{id: "port", block: "block-port", role: "porter", typ: "implementation"}
	plan := selectionTask{id: "plan", block: "block-plan", role: "planner", typ: "planning"}
	revision := board.set(func() {
		board.planID = uuid.NewSHA1(uuid.NameSpaceOID, []byte(issue)).String()
		board.plan = []selectionTask{build, port, plan}
		board.refuse = true
	})
	r.boot()
	implementationTakes := func() string {
		return fmt.Sprintf("%s took %d, %s took %d", build.id, board.took(build.block), port.id, board.took(port.block))
	}

	r.handled(r.publish(r.issueUpdated(issue, "in_progress", revision)))
	if board.took(plan.block) == 0 {
		t.Fatal("the snapshot that holds no approval fact: the planning task was never taken, so the engine never decided this snapshot")
	}
	if board.took(build.block) != 0 || board.took(port.block) != 0 {
		t.Fatalf("the snapshot holds no approval fact, and an implementation task started: %s", implementationTakes())
	}

	revision = board.set(func() {
		board.approval = map[string]any{"required": true, "approved": false, "revision": 4,
			"cited": []any{map[string]any{"artifact_id": spec, "name": "spec.md", "version": 2, "approved": false}}}
	})
	r.handled(r.publish(r.issueUpdated(issue, "in_progress", revision)))
	if board.took(build.block) != 0 || board.took(port.block) != 0 {
		t.Fatalf("Dispatch says approval is required and not given, and an implementation task started: %s", implementationTakes())
	}
	if testwait.Holds(5*time.Second, 100*time.Millisecond, func() bool { return len(spawnsOf(r, issue, claim.RoleImplementer)) > 0 }) {
		t.Fatalf("Dispatch withholds approval, and the daemon started %d implementer processes for %s outside the task engine's take", len(spawnsOf(r, issue, claim.RoleImplementer)), issue)
	}

	revision = board.set(func() {
		board.refuse = false
		board.approval = map[string]any{"required": true, "approved": true, "revision": 6,
			"cited": []any{map[string]any{"artifact_id": spec, "name": "spec.md", "version": 2, "approved": true}}}
	})
	r.handled(r.publish(r.approval(issue, spec, 2, revision, busPerson)))
	if board.took(build.block) == 0 || board.took(port.block) == 0 {
		t.Fatalf("Dispatch's approval fact arrived with its artifact.approved event, and an implementation task did not start: %s", implementationTakes())
	}
	testwait.Eventually(t, "control: an implementer process of "+issue+" once Dispatch's approval fact says approved", func() bool {
		return len(spawnsOf(r, issue, claim.RoleImplementer)) > 0
	})
}

func TestAnApprovedPlanAndItsRevisionRunWithNoDispatchDocumentRead(t *testing.T) {
	t.Parallel()
	artifact := uuid.NewSHA1(uuid.NameSpaceOID, []byte("plan.md")).String()
	r := newBusRig(t)
	issue := r.key(4)
	seedSelectionIssue(r, issue)
	board := newSelectionBoard(t, r, issue)
	board.set(func() {
		board.planID = uuid.NewSHA1(uuid.NameSpaceOID, []byte(issue)).String()
		board.plan = []selectionTask{{id: "own", block: "block-own", role: "architect", typ: "planning"}}
		board.approval = map[string]any{"required": true, "approved": true, "revision": 1,
			"cited": []any{map[string]any{"artifact_id": artifact, "name": "spec.md", "version": 1, "approved": true}}}
	})
	r.boot()
	r.publish(r.issueUpdated(issue, "in_progress", board.set(func() {})))
	architect := r.registerArchitect(issue)
	own := map[string]any{"id": "own", "role": "architect", "needs": []string{}}
	register := func(version int, tasks ...map[string]any) []string {
		t.Helper()
		status, answer := r.d.request(http.MethodPost, "/legion/v1/grants",
			api.GrantRequest{SessionID: architect.session, Secret: architect.secret, Tree: issue, Issue: issue}, false)
		if status != http.StatusOK {
			t.Fatalf("the architect's grant on %s = %d %s, want 200", issue, status, answer)
		}
		var granted api.GrantResponse
		if err := json.Unmarshal(answer, &granted); err != nil {
			t.Fatal(err)
		}
		status, answer = r.d.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
			"grantId": granted.GrantID, "issue": issue, "artifactId": artifact, "version": version, "tasks": tasks,
		}, false)
		if status != http.StatusOK {
			t.Fatalf("register_plan version %d = %d %s, want 200", version, status, answer)
		}
		var taken api.PlanRegisterResponse
		if err := json.Unmarshal(answer, &taken); err != nil || taken.Plan.Added == nil {
			t.Fatalf("decode register_plan's answer %s: %v", answer, err)
		}
		return *taken.Plan.Added
	}
	spawned := func(count int) bool {
		var implementers int
		for _, call := range r.rt.Calls() {
			if call.Method == "Spawn" && call.Spec.Issue == issue && call.Spec.Role == claim.RoleImplementer {
				implementers++
			}
		}
		return implementers >= count
	}

	if added := register(1, own, map[string]any{"id": "build", "role": "implementer", "needs": []string{}}); !slices.Equal(added, []string{"build"}) {
		t.Fatalf("version 1 added %v, want [build]", added)
	}
	r.handled(r.publish(r.issueUpdated(issue, "in_progress", board.set(func() {}))))
	testwait.Eventually(t, "the approved plan's implementer to start", func() bool { return board.took("block-build") > 0 && spawned(1) })

	if added := register(2, own, map[string]any{"id": "build", "role": "implementer", "needs": []string{}},
		map[string]any{"id": "docs", "role": "implementer", "needs": []string{}}); !slices.Equal(added, []string{"docs"}) {
		t.Fatalf("version 2 added %v, want [docs]", added)
	}
	r.handled(r.publish(r.issueUpdated(issue, "in_progress", board.set(func() {}))))
	testwait.Eventually(t, "the revision's new task to start", func() bool { return board.took("block-docs") > 0 && spawned(2) })

	reads, seen := board.documentReads()
	if seen == 0 {
		t.Fatal("UNKNOWN: the Dispatch fake recorded no request of the daemon, so a count of its document reads would prove nothing")
	}
	if len(reads) != 0 {
		t.Fatalf("the daemon read %d Dispatch documents while it took and ran an approved plan and its revision: %v", len(reads), reads)
	}
	plant, err := http.NewRequestWithContext(t.Context(), http.MethodGet, r.cfg.DispatchURL+"/api/v1/artifacts/"+artifact+"/versions/1?blocks=true", nil)
	if err != nil {
		t.Fatal(err)
	}
	if response, err := http.DefaultClient.Do(plant); err == nil {
		_ = response.Body.Close()
	}
	if planted, _ := board.documentReads(); len(planted) != 1 {
		t.Fatalf("control: one planted document read counted %d (%v), want 1, so the recorder cannot see a document read", len(planted), planted)
	}
	if calls := r.rt.CallsOf("Spawn"); !slices.ContainsFunc(calls, func(call fake.Call) bool { return call.Spec.Role == claim.RoleImplementer }) {
		t.Fatal("no implementer process started")
	}
}

func approvedSelection(t *testing.T, r *busRig, issue string, tasks ...selectionTask) (*selectionBoard, int64) {
	t.Helper()
	board := newSelectionBoard(t, r, issue)
	revision := board.set(func() {
		board.planID = uuid.NewSHA1(uuid.NameSpaceOID, []byte(issue)).String()
		board.plan = tasks
		board.approval = map[string]any{"required": false, "approved": true, "revision": 1, "cited": []any{}}
	})
	return board, revision
}

func spawnsOf(r *busRig, issue string, role claim.Role) []fake.Call {
	var calls []fake.Call
	for _, call := range r.rt.CallsOf("Spawn") {
		if call.Spec.Issue == issue && call.Spec.Role == role {
			calls = append(calls, call)
		}
	}
	return calls
}

func TestATaskOfARoleThePlanDefinesLaunchesWithThePlansPromptAndModel(t *testing.T) {
	t.Parallel()
	const prompt = "Probe the change with the fuzz corpus and report each input that breaks it."
	r := newBusRig(t)
	r.cfg.Models = []string{"prober-model"}
	issue := r.key(5)
	seedSelectionIssue(r, issue)
	probe := selectionTask{id: "probe", block: "block-probe", role: "prober", typ: "testing", model: "prober-model", prompt: prompt}
	_, revision := approvedSelection(t, r, issue, probe)
	r.boot()
	r.publish(r.issueUpdated(issue, "in_progress", revision))
	testwait.Eventually(t, "the prober's launch", func() bool { return len(spawnsOf(r, issue, "prober")) > 0 })
	spec := spawnsOf(r, issue, "prober")[0].Spec
	if spec.Model != "prober-model" || !spec.PlanRole {
		t.Fatalf("the prober launched on model %q as a plan role %t, want prober-model as a plan role", spec.Model, spec.PlanRole)
	}
	var held []string
	for _, path := range spec.Prompt.RolePromptPaths {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read the prober's role prompt part %s: %v", path, err)
		}
		if strings.Contains(string(text), prompt) {
			held = append(held, path)
		}
	}
	if len(held) == 0 {
		t.Fatalf("no role prompt part of the prober's launch %v holds the plan's prompt", spec.Prompt.RolePromptPaths)
	}
}

func TestATaskWhoseRoleNothingDefinesFailsOnlyItsLaunchAndTheArchitectIsTold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		role   string
		prompt string
		model  string
		reason string
	}{
		{name: "a role nothing defines", role: "ghost", reason: `task role "ghost" is undefined for `},
		{name: "a role the plan defines on a model the deployment does not list", role: "prober", prompt: "Probe the change.",
			model: "unlisted-model", reason: `task role "prober" uses unavailable model "unlisted-model"`},
		{name: "control: the plan defines the role", role: "prober", prompt: "Probe the change."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBusRig(t)
			r.cfg.LaunchFailureLimit = 1
			issue := r.key(6)
			seedSelectionIssue(r, issue)
			build := selectionTask{id: "build", block: "block-build", role: "implementer", typ: "implementation"}
			probe := selectionTask{id: "probe", block: "block-probe", role: row.role, typ: "testing", prompt: row.prompt, model: row.model}
			board, revision := approvedSelection(t, r, issue, build, probe)
			r.boot()
			r.publish(r.issueUpdated(issue, "in_progress", revision))
			testwait.Eventually(t, "both tasks taken and the implementer launched", func() bool {
				return board.took(build.block) > 0 && board.took(probe.block) > 0 && len(spawnsOf(r, issue, claim.RoleImplementer)) > 0
			})
			architect, err := claim.NewToken(r.project, issue, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			told := func() []record.Notice {
				var notices []record.Notice
				for _, published := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(architect)) {
					var notice record.Notice
					if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
						t.Fatalf("decode the notice %q on the architect's topic: %v", published.Payload, err)
					}
					if notice.Kind == "worker-died" && notice.Role == claim.Role(row.role) {
						notices = append(notices, notice)
					}
				}
				return notices
			}
			if row.reason == "" {
				testwait.Eventually(t, "the defined role's launch", func() bool { return len(spawnsOf(r, issue, claim.Role(row.role))) > 0 })
				if notices := told(); len(notices) != 0 {
					t.Fatalf("a launch of a role the plan defines told the architect %+v, want nothing", notices)
				}
				return
			}
			var notices []record.Notice
			testwait.Eventually(t, "the architect's notice of the failed launch", func() bool {
				r.publish(r.issueUpdated(issue, "in_progress", board.set(func() {})))
				notices = told()
				return len(notices) > 0
			})
			notice := notices[0]
			if notice.Failure == nil || !strings.Contains(notice.Failure.Detail, row.reason) || !strings.HasPrefix(notice.Reason, "Task "+probe.block+",") {
				t.Fatalf("the architect was told %+v with failure %+v, want task %s's failed launch naming %q", notice, notice.Failure, probe.block, row.reason)
			}
			if spawned := spawnsOf(r, issue, claim.Role(row.role)); len(spawned) != 0 {
				t.Fatalf("a task whose launch fails on its role started %d processes", len(spawned))
			}
		})
	}
}

func TestTheTaskQueueStartsNoImplementationUntilDispatchsApprovalFact(t *testing.T) {
	t.Parallel()
	const spec = "8d2e3c4b-5a6f-4071-9b8c-0d1e2f3a4b5c"
	r := newBusRig(t)
	issue := r.key(7)
	seedSelectionIssue(r, issue)
	board := newSelectionBoard(t, r, issue)
	build := selectionTask{id: "build", block: "block-build", role: "implementer", typ: "implementation"}
	port := selectionTask{id: "port", block: "block-port", role: "porter", typ: "implementation"}
	check := selectionTask{id: "check", block: "block-check", role: "checker"}
	fuzz := selectionTask{id: "fuzz", block: "block-fuzz", role: "fuzzer", prompt: "Fuzz the parser."}
	plan := selectionTask{id: "plan", block: "block-plan", role: "planner", typ: "planning"}
	revision := board.set(func() {
		board.planID = uuid.NewSHA1(uuid.NameSpaceOID, []byte(issue)).String()
		board.plan = []selectionTask{build, port, check, fuzz, plan}
		board.refuse = true
	})
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	w := &workflowRuntime{pool: r.st.Pool(), bootStore: r.st, records: r.records, dispatch: client,
		dispatchProject: r.cfg.Project, projectID: r.project, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		return w.applyTaskSnapshot(ctx, snapshot, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	consumers := startTaskQueueReceiver(t, ctx, r, client, func(ctx context.Context, hint intake.IssueHint, done func(error)) bool {
		go func() { done(queue.reconcile(ctx, hint)) }()
		return true
	})
	defer consumers.Close()
	implementationTakes := func() string {
		return fmt.Sprintf("%s took %d, %s took %d, %s took %d", build.id, board.took(build.block), port.id, board.took(port.block),
			check.id, board.took(check.block))
	}
	held := func() bool {
		return board.took(build.block) != 0 || board.took(port.block) != 0 || board.took(check.block) != 0
	}

	r.handled(r.publish(r.issueUpdated(issue, "in_progress", revision)))
	if board.took(plan.block) == 0 {
		t.Fatal("the snapshot that holds no approval fact: the planning task was never taken, so the queue never decided this snapshot")
	}
	if board.took(fuzz.block) == 0 {
		t.Fatal("control: the snapshot that holds no approval fact: a role the plan defines with no type was never taken, want it taken as no implementation")
	}
	if held() {
		t.Fatalf("the snapshot holds no approval fact, and an implementation task, or one whose role nothing defines and whose type nothing states, started: %s", implementationTakes())
	}

	revision = board.set(func() {
		board.approval = map[string]any{"required": true, "approved": false, "revision": 4,
			"cited": []any{map[string]any{"artifact_id": spec, "name": "spec.md", "version": 2, "approved": false}}}
	})
	r.handled(r.publish(r.issueUpdated(issue, "in_progress", revision)))
	if held() {
		t.Fatalf("Dispatch says approval is required and not given, and an implementation task, or one whose role nothing defines and whose type nothing states, started: %s", implementationTakes())
	}

	revision = board.set(func() {
		board.approval = map[string]any{"required": true, "approved": true, "revision": 6,
			"cited": []any{map[string]any{"artifact_id": spec, "name": "spec.md", "version": 2, "approved": true}}}
	})
	r.handled(r.publish(r.approval(issue, spec, 2, revision, busPerson)))
	if board.took(build.block) == 0 || board.took(port.block) == 0 || board.took(check.block) == 0 {
		t.Fatalf("Dispatch's approval fact arrived with its artifact.approved event, and a task it held did not start: %s", implementationTakes())
	}
}

func TestATaskLaunchResolvesItsRoleFromTheTaskForm(t *testing.T) {
	t.Parallel()
	const prompt = "Probe the change with the fuzz corpus."
	widgets := ghrepo.MustParse("acme/widgets")
	checker := stepplan.PlanRole{Name: "checker", Type: stepplan.TypeReview, Prompt: "Check the change."}
	s := specs{models: []string{"prober-model"}, repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
		return []stepplan.PlanRole{checker}, nil
	}}
	launch := func(role claim.Role, definition dispatch.WorkflowTask) (claimRole, error) {
		return s.resolveTaskRole(t.Context(), supervise.Claim{Issue: "LEGION-209", Role: role}, taskLaunchSpec{Definition: definition}, widgets, "main")
	}
	text := prompt
	planned, err := launch("prober", dispatch.WorkflowTask{Role: "prober", Type: "testing", Model: "prober-model", RolePrompt: &text})
	if err != nil || planned.source != stepplan.SourcePlan || planned.prompt != prompt || planned.def.Model != "prober-model" || planned.def.Type != stepplan.TypeTesting {
		t.Fatalf("a role the plan defines resolved to %+v, %v; want the plan's prompt, its model prober-model and its type testing", planned, err)
	}
	if _, err := launch("prober", dispatch.WorkflowTask{Role: "prober", Type: "testing", Model: "other-model", RolePrompt: &text}); err == nil || !strings.Contains(err.Error(), "other-model") {
		t.Fatalf("a model the deployment does not list = %v, want the launch refused naming other-model", err)
	}
	if _, err := launch("ghost", dispatch.WorkflowTask{Role: "ghost", Type: "testing"}); err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("a role nothing defines = %v, want the launch refused naming ghost", err)
	}
	stated, err := launch("checker", dispatch.WorkflowTask{Role: "checker", Type: "testing"})
	if err != nil || stated.source != stepplan.SourcePlan || stated.def.Type != stepplan.TypeTesting || stated.prompt != checker.Prompt {
		t.Fatalf("a repository role with a type the task form states resolved to %+v, %v; want the file's prompt and the stated type testing", stated, err)
	}
	unstated, err := launch("checker", dispatch.WorkflowTask{Role: "checker"})
	if err != nil || unstated.def.Type != stepplan.TypeReview {
		t.Fatalf("control: a repository role the task form gives no type resolved to %+v, %v; want the file's type review", unstated, err)
	}
	builtin, err := launch(claim.RoleImplementer, dispatch.WorkflowTask{Role: "implementer", Type: "implementation"})
	if err != nil || builtin.source != stepplan.SourceLegion {
		t.Fatalf("control: Legion's implementer resolved to %+v, %v; want Legion's own role", builtin, err)
	}
}
