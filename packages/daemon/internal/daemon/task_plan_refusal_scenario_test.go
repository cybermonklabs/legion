package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestPlanRefusalsNameTheirCauseAndKeepTheSelectedPlanOnBothRoutes follows one issue through the real
// daemon, the scratch Dispatch and a controlled runtime. Each refused plan goes to Dispatch directly
// as the plan holder's architect and then through the daemon's plan relay, each route with its own
// document version. Before any selection, incomplete plans are refused. A checked plan is then
// selected before any pass, its work starts and a pull request of the issue is known; amendments that
// add unchecked work, share an agent key across two models, drop the last check, or close a cycle
// are refused while that work runs, a worker's plan write is refused, and a report for a missing
// attempt is refused at both report addresses. After each refusal the selected version, the
// attempts, the pull requests, the plan records, the role file reads and the process starts are
// unchanged. Each correction selects its version once across a retry through the other route, and
// the daemon then starts exactly the selected work.
func TestPlanRefusalsNameTheirCauseAndKeepTheSelectedPlanOnBothRoutes(t *testing.T) {
	t.Parallel()
	const modelA, modelB = "test-provider/model-a", "test-provider/model-b"
	var reads atomic.Int32
	r, client := newObservedAttestationRig(t, func(r *tasksRig) {
		r.cfg.Models = []string{modelA, modelB}
		r.cfg.Projects[r.cfg.Project] = config.Project{DefaultSteps: []planwords.Step{{Role: "implementer"}}}
	}, func(req *http.Request) {
		if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/repos/"+liveRepo+"/contents/"+repositoryRolesDir) {
			reads.Add(1)
		}
	})
	takeRefusalPlanGrant(r, client)
	s := newPlanRefusals(r, client, &reads)
	testwait.Eventually(t, "the daemon to refuse its unchecked default plan for the issue", func() bool {
		var refused int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events
			where source = 'task-default-plan-refused' and event_id like $1`, r.key+" %").Scan(&refused); err != nil {
			t.Fatal(err)
		}
		return refused == 1
	})
	if empty := s.state(t); empty.view.Plan != nil || len(empty.starts) != 0 || empty.records != 0 {
		t.Fatalf("the issue already holds a plan, a task start or a plan record: %s", empty)
	}

	work := refusalTask{id: "work", role: "implementer", agent: "writer", merges: "false", workspace: "worktree"}
	delivered := work
	delivered.merges = "true"
	follow := refusalTask{id: "follow", role: "implementer", merges: "false", workspace: "worktree"}
	needsOnly := refusalTask{id: "review", role: "reviewer", agent: "auditor", model: modelA, needs: []string{"work"}, merges: "false"}
	review := needsOnly
	review.attests = []string{"work"}
	for _, row := range []struct {
		name, unchecked string
		tasks           []refusalTask
	}{
		{"before selection an implementation alone", "work", []refusalTask{work}},
		{"before selection a planned delivery without a check", "work", []refusalTask{delivered}},
		{"before selection a dependency without an assignment", "work", []refusalTask{work, needsOnly}},
		{"before selection architect acceptance without an assignment", "work", []refusalTask{work,
			{id: "accept", role: "acceptance", agent: "owner", needs: []string{"work"}}}},
		{"before selection a delivering join with one unchecked input", "follow", []refusalTask{work, follow,
			{id: "join", role: "joiner", needs: []string{"work", "follow"}, merges: "true"},
			{id: "review", role: "reviewer", needs: []string{"work", "join"}, attests: []string{"work", "join"}, merges: "false"}}},
	} {
		s.refuse(t, row.name, row.tasks, uncheckedCause(row.unchecked))
	}
	if after := s.state(t); after.view.Plan != nil || len(after.starts) != 0 {
		t.Fatalf("a refused plan was selected or started work before any checked selection: %s", after)
	}

	checked := []refusalTask{work, review}
	original := s.upload("", checked...)
	t.Run("a checked plan is selected before any pass and once across both routes", func(t *testing.T) {
		before := s.state(t)
		if status, body := s.put("direct", original, checked); status != http.StatusOK {
			t.Fatalf("select the checked plan before any pass: HTTP %d %s", status, body)
		}
		selected := s.state(t)
		if selected.version() != original || selected.records != before.records+1 || slices.ContainsFunc(selected.view.Attempts,
			func(attempt dispatch.WorkflowAttempt) bool { return attempt.Report != nil }) {
			t.Fatalf("the checked plan was not selected as version %d with one plan record and no pass: %s", original, selected)
		}
		if status, body := s.put("relay", original, checked); status != http.StatusOK {
			t.Fatalf("retry the selected version through the relay: HTTP %d %s", status, body)
		}
		s.requireKept(t, "the relay's retry of the selected version", selected)
	})
	if t.Failed() {
		t.FailNow()
	}
	approveTypedPlan(r)
	base := r.repo.Head(t, "main")
	running := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	const branch = "refused-plans-work"
	head := r.repo.Commit(t, branch, map[string]string{"work.txt": "work the plans check\n"}, "Build the work")
	_, pull := attestationPull(r, branch, head, base)
	if bound := attestationAttempt(t, s.state(t).view, running.start.Run); len(bound.Launches) != 1 ||
		bound.Launches[0].Number != running.start.Launch || bound.Launches[0].Session != running.worker.session {
		t.Fatalf("the running work holds launches %+v, want its one launch %d to session %s", bound.Launches, running.start.Launch, running.worker.session)
	}

	extra := refusalTask{id: "extra", role: "implementer", merges: "false", workspace: "worktree"}
	s.refuse(t, "an added implementation without a check", []refusalTask{work, review, extra}, uncheckedCause("extra"))
	sharedKey := refusalTask{id: "second-review", role: "reviewer", agent: "auditor", model: modelB, attests: []string{"extra"}, merges: "false"}
	s.refuse(t, "one agent key on two models", []refusalTask{work, review, extra, sharedKey}, "auditor", modelA, modelB)
	secondReview := sharedKey
	secondReview.agent = "second-auditor"
	corrected := []refusalTask{work, review, extra, secondReview}
	amendment := s.upload("", corrected...)
	worker := planWriterAs(r, running.worker.session)
	t.Run("a worker cannot write the plan its architect can", func(t *testing.T) {
		before := s.state(t)
		status, body := worker(http.MethodPut, s.planPath(), s.body(amendment, corrected))
		var refusal api.Failure
		if status != http.StatusForbidden || json.Unmarshal(body, &refusal) != nil || refusal.Code != "RUN_REPORT_FORBIDDEN" ||
			!strings.Contains(refusal.Error, "only the plan holder's current architect can write the plan") {
			t.Errorf("the worker's write of version %d answered HTTP %d with code %q, want 403 RUN_REPORT_FORBIDDEN naming the plan holder's architect; the answer: %s", amendment, status, refusal.Code, bytes.TrimSpace(body))
		}
		s.requireKept(t, "the worker's plan write", before)
	})
	t.Run("a new reviewer with a fresh key corrects the amendment once across both routes", func(t *testing.T) {
		before := s.state(t)
		if status, body := s.put("relay", amendment, corrected); status != http.StatusOK {
			t.Fatalf("select the amendment with a new reviewer under a fresh key: HTTP %d %s", status, body)
		}
		selected := s.state(t)
		added := selectedTask(selected.view, "second-review")
		if selected.version() != amendment || selected.records != before.records+1 || added == nil || added.Agent != "second-auditor" ||
			added.Model != modelB || !slices.Equal(added.Attests, []string{"extra"}) ||
			!reflect.DeepEqual(attestationAttempt(t, before.view, running.start.Run), attestationAttempt(t, selected.view, running.start.Run)) ||
			!reflect.DeepEqual(before.view.PullRequests, selected.view.PullRequests) {
			t.Fatalf("the correction did not select version %d once with its new reviewer while keeping the running work: %s", amendment, selected)
		}
		if status, body := s.put("direct", amendment, corrected); status != http.StatusOK {
			t.Fatalf("retry the corrected version directly: HTTP %d %s", status, body)
		}
		if retried := s.state(t); !reflect.DeepEqual(retried.view.Plan, selected.view.Plan) || retried.records != selected.records {
			t.Fatalf("the direct retry changed the selected version or added a plan record: before %s, after %s", selected, retried)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	takeAttestationTask(r, client, "extra", claim.RoleImplementer, base, 0)
	if started := s.state(t).starts; !maps.Equal(started, map[claim.Role]int{claim.RoleImplementer: 2}) {
		t.Fatalf("after the refusals the daemon started %v, want the running work and the added implementation alone", started)
	}

	s.refuse(t, "dropping the last check of running work", []refusalTask{work, needsOnly, extra, secondReview}, uncheckedCause("work"))
	s.refuse(t, "an explicit cycle", []refusalTask{work, review, extra, secondReview,
		{id: "x", role: "implementer", needs: []string{"y"}, merges: "false"},
		{id: "y", role: "reviewer", needs: []string{"x"}, attests: []string{"x"}, merges: "false"}},
		"task x is in a cycle of dependencies")
	producerA := refusalTask{id: "a", role: "implementer", merges: "false"}
	producerB := refusalTask{id: "b", role: "implementer", merges: "false"}
	mergeA := refusalTask{id: "ma", role: "merger", needs: []string{"a"}, merges: "true"}
	mergeB := refusalTask{id: "mb", role: "merger", needs: []string{"b"}, merges: "true"}
	s.refuse(t, "a check that waits on the delivery it checks", []refusalTask{work, review, extra, secondReview, producerA, mergeA,
		{id: "u", role: "planner", needs: []string{"ma"}},
		{id: "t", role: "reviewer", needs: []string{"a", "u"}, attests: []string{"a"}}},
		"cycle of task dependencies through merge delivery: u (ready) needs ma (delivered) needs t (ready) needs u (ready)")
	s.refuse(t, "two checks that wait on the delivery of each other", []refusalTask{work, review, extra, secondReview,
		producerA, mergeA, {id: "ua", role: "planner", needs: []string{"ma"}}, {id: "ta", role: "reviewer", needs: []string{"ub"}, attests: []string{"a"}},
		producerB, mergeB, {id: "ub", role: "planner", needs: []string{"mb"}}, {id: "tb", role: "reviewer", needs: []string{"ua"}, attests: []string{"b"}}},
		"cycle of task dependencies through merge delivery: ua (ready) needs ma (delivered) needs ta (ready) needs ub (ready) needs mb (delivered) needs tb (ready) needs ua (ready)")
	t.Run("a report for a missing attempt is refused at both report addresses", func(t *testing.T) {
		missing := uuid.NewString()
		submission := report.Submission{Launch: running.start.Launch, BindingID: running.start.BindingID, Session: running.saved.Session,
			Facts: report.Facts{Summary: "Built the work", Commit: head}}
		before := s.state(t)
		keys := []string{uuid.NewString(), uuid.NewString()}
		answers := [][]byte{}
		for i, address := range []struct{ method, path string }{
			{http.MethodPut, "/api/v2/issues/" + r.key + "/runs/" + missing + "/reports"},
			{http.MethodPost, "/api/internal/issues/" + r.key + "/runs/" + missing + "/reports"},
		} {
			status, body := s.daemonCall(t, address.method, address.path, keys[i], submission)
			var refusal api.Failure
			if status != http.StatusNotFound || json.Unmarshal(body, &refusal) != nil || refusal.Code != "RUN_REPORT_NOT_FOUND" ||
				!strings.Contains(refusal.Error, missing) {
				t.Errorf("%s %s answered HTTP %d with code %q, want 404 RUN_REPORT_NOT_FOUND naming the missing attempt %s; the answer: %s", address.method, address.path, status, refusal.Code, missing, bytes.TrimSpace(body))
			}
			answers = append(answers, body)
		}
		if !bytes.Equal(answers[0], answers[1]) {
			t.Errorf("the two report addresses refused the missing attempt differently: %s and %s", answers[0], answers[1])
		}
		s.requireKept(t, "the refused reports", before)
		if receipts, stored := s.count(t, `select count(*) from workflow_run_reports where issue_key = $1`, r.key),
			s.count(t, `select count(*) from request_keys where idempotency_key = any($1)`, keys); receipts != 0 || stored != 0 {
			t.Errorf("the refused reports left %d receipts and %d request keys, want none", receipts, stored)
		}
	})
	shared := secondReview
	shared.attests = []string{"extra", "work"}
	restored := []refusalTask{work, needsOnly, extra, shared}
	restoration := s.upload("", restored...)
	t.Run("the missing target added to an assigned reviewer is selected once across both routes", func(t *testing.T) {
		before := s.state(t)
		if status, body := s.put("direct", restoration, restored); status != http.StatusOK {
			t.Fatalf("select the amendment whose assigned reviewer also checks the work: HTTP %d %s", status, body)
		}
		selected := s.state(t)
		reviewer := selectedTask(selected.view, "second-review")
		if selected.version() != restoration || selected.records != before.records+1 || reviewer == nil ||
			!slices.Equal(reviewer.Attests, []string{"extra", "work"}) || slices.ContainsFunc(selected.view.Attempts,
			func(attempt dispatch.WorkflowAttempt) bool { return attempt.Report != nil }) {
			t.Fatalf("the shared reviewer was not selected as version %d once and before any report: %s", restoration, selected)
		}
		if status, body := s.put("relay", restoration, restored); status != http.StatusOK {
			t.Fatalf("retry the restored version through the relay: HTTP %d %s", status, body)
		}
		s.requireKept(t, "the relay's retry of the restored version", selected)
	})
	if t.Failed() {
		t.FailNow()
	}

	receipt := running.submit(t, client, report.Facts{
		Summary: "Built the work", Commit: head, Body: handoffReport(r.key, running.worker.session, "implement"),
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull},
	})
	running.worker.endTurn()
	contextReview := takeAttestationTask(r, client, "review", claim.RoleReviewer, "", 0, pull)
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), contextReview.start.Run, []dispatch.WorkflowInput{{Attempt: receipt.Run}})
	if started := s.state(t).starts; !maps.Equal(started, map[claim.Role]int{claim.RoleImplementer: 2, claim.RoleReviewer: 1}) {
		t.Fatalf("after the report the daemon started %v, want the two implementations and the context reviewer alone", started)
	}
	var holderAttempt string
	var holderCurrent bool
	if err := s.database.QueryRow(t.Context(), `select coalesce(a.id::text, ''),
		(s.closed_at is null and not s.cancelled and a.id is not null and a.task->'revoked_by_fold' is distinct from 'true'::jsonb)
		from workflow_task_slots s left join workflow_task_attempts a on a.issue_key = s.issue_key and a.id = s.attempt
		where s.issue_key = $1 and s.task_key = '@plan'`, r.key).Scan(&holderAttempt, &holderCurrent); err != nil {
		t.Fatalf("read the plan holder's slot: %v", err)
	}
	t.Logf("after the report the plan holder's slot holds attempt %q, current %t", holderAttempt, holderCurrent)
	s.refuse(t, "dropping the last check of reported work", []refusalTask{work, needsOnly, extra, secondReview}, uncheckedCause("work"))
	t.Run("the reported work keeps its receipt and pull request", func(t *testing.T) {
		kept, err := client.RunReportReceipt(t.Context(), r.key, running.start.Run, receipt.ID)
		view := readTypedPlan(t, client, r.key)
		attempt := attestationAttempt(t, view, running.start.Run)
		if err != nil || !reflect.DeepEqual(kept, receipt) || attempt.Report == nil || attempt.Report.ID != receipt.ID ||
			!slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool { return p.Number == pull }) {
			t.Errorf("the refused versions changed the reported work: receipt %+v (%v), attempt %+v, want %+v on pull request #%d", kept, err, attempt, receipt, pull)
		}
	})
}

func uncheckedCause(task string) string {
	return fmt.Sprintf("no task checks %s. Add a task whose attests names %s.", task, task)
}

type refusalTask struct {
	id, role, agent, model string
	needs, attests         []string
	merges, workspace      string
}

func (task refusalTask) direct() map[string]any {
	out := map[string]any{"id": task.id, "role": task.role}
	for key, value := range map[string]string{"agent": task.agent, "model": task.model, "workspace": task.workspace} {
		if value != "" {
			out[key] = value
		}
	}
	if len(task.needs) != 0 {
		out["needs"] = task.needs
	}
	if len(task.attests) != 0 {
		out["attests"] = task.attests
	}
	if task.merges != "" {
		out["merges"] = task.merges == "true"
	}
	return out
}

func (task refusalTask) block(root string) string {
	var attributes strings.Builder
	fmt.Fprintf(&attributes, "#%s role=%q", task.id, task.role)
	for _, attribute := range []struct{ name, value string }{{"agent", task.agent}, {"model", task.model}} {
		if attribute.value != "" {
			fmt.Fprintf(&attributes, " %s=%q", attribute.name, attribute.value)
		}
	}
	for _, refs := range []struct {
		name string
		ids  []string
	}{{"needs", task.needs}, {"attests", task.attests}} {
		if len(refs.ids) == 0 {
			continue
		}
		named := make([]string, len(refs.ids))
		for i, id := range refs.ids {
			named[i] = root + id
		}
		fmt.Fprintf(&attributes, " %s=%q", refs.name, strings.Join(named, " "))
	}
	for _, attribute := range []struct{ name, value string }{{"merges", task.merges}, {"workspace", task.workspace}} {
		if attribute.value != "" {
			fmt.Fprintf(&attributes, " %s=%q", attribute.name, attribute.value)
		}
	}
	return fmt.Sprintf(":::plan_task{%s}\nCarry out task %s.\n:::\n", attributes.String(), task.id)
}

type planRefusals struct {
	r        *tasksRig
	client   *dispatch.HTTPClient
	reads    *atomic.Int32
	direct   func(string, string, any) (int, []byte)
	daemon   *http.Client
	database *pgx.Conn
	artifact string
	version  int
}

func newPlanRefusals(r *tasksRig, client *dispatch.HTTPClient, reads *atomic.Int32) *planRefusals {
	t := r.t
	t.Helper()
	database, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close(testwait.Context(t)) })
	return &planRefusals{r: r, client: client, reads: reads, direct: refusalPlanWriter(r),
		daemon: &http.Client{Transport: typedPlanDispatchTransport(t, r.cfg)}, database: database}
}

func (s *planRefusals) upload(note string, tasks ...refusalTask) int {
	t := s.r.t
	t.Helper()
	root := "dispatch://" + s.r.key + "/artifact/plan-md#b-"
	var text strings.Builder
	for i, task := range tasks {
		if i > 0 {
			text.WriteString("\n")
		}
		text.WriteString(task.block(root))
	}
	if note != "" {
		fmt.Fprintf(&text, "\n%s\n", note)
	}
	s.version++
	artifact := publishRefusalPlan(s.r, s.direct, s.artifact, s.version, text.String())
	if s.artifact != "" && artifact != s.artifact {
		t.Fatalf("plan version %d went to document %s, want %s", s.version, artifact, s.artifact)
	}
	s.artifact = artifact
	return s.version
}

func (s *planRefusals) planPath() string {
	return "/api/v2/issues/" + s.r.key + "/plans/" + workflow.PlanID(s.r.key, 1)
}

func (s *planRefusals) body(version int, tasks []refusalTask) map[string]any {
	written := make([]map[string]any, len(tasks))
	for i, task := range tasks {
		written[i] = task.direct()
	}
	return map[string]any{"source": "owner", "plan_group": "owner", "generation": 1,
		"artifact_id": s.artifact, "version": version, "tasks": written}
}

func (s *planRefusals) put(route string, version int, tasks []refusalTask) (int, string) {
	if route == "relay" {
		return s.r.registerPlan(s.artifact, version)
	}
	status, body := s.direct(http.MethodPut, s.planPath(), s.body(version, tasks))
	return status, string(body)
}

func (s *planRefusals) refuse(t *testing.T, name string, tasks []refusalTask, cause ...string) {
	t.Helper()
	versions := map[string]int{
		"direct": s.upload("Written for the direct route.", tasks...),
		"relay":  s.upload("Written for the relay route.", tasks...),
	}
	t.Run(name, func(t *testing.T) {
		given := map[string]string{}
		for _, route := range []string{"direct", "relay"} {
			t.Run(route, func(t *testing.T) {
				before := s.state(t)
				status, body := s.put(route, versions[route], tasks)
				given[route] = requirePlanRefusal(t, route, status, body, cause)
				s.requireKept(t, "the "+route+" route's refusal of version "+strconv.Itoa(versions[route]), before)
			})
		}
		if given["direct"] == "" || given["direct"] != given["relay"] {
			t.Errorf("the two routes gave different causes: direct %q, relay %q", given["direct"], given["relay"])
		}
	})
}

func requirePlanRefusal(t *testing.T, route string, status int, body string, cause []string) string {
	t.Helper()
	var refusal api.PlanRefusal
	_ = json.Unmarshal([]byte(body), &refusal)
	wantStatus, wantCode, given := http.StatusBadRequest, "PLAN_INPUT", refusal.Error
	if route == "relay" {
		wantStatus, wantCode, given = http.StatusConflict, "PLAN_REFUSED", ""
		if len(refusal.Reasons) == 1 {
			given = refusal.Reasons[0].Reason
		}
	}
	named := given != "" && strings.Contains(refusal.Error, given)
	for _, part := range cause {
		named = named && strings.Contains(given, part)
	}
	if status != wantStatus || refusal.Code != wantCode || !named {
		t.Errorf("the %s route answered HTTP %d with code %q, want %d %s naming %q; the answer: %s", route, status, refusal.Code, wantStatus, wantCode, cause, strings.TrimSpace(body))
		return ""
	}
	return given
}

type planRefusalState struct {
	view    dispatch.WorkflowSnapshot
	reads   int32
	starts  map[claim.Role]int
	records int
}

func (st planRefusalState) version() int {
	if st.view.Plan == nil || st.view.Plan.Version == nil {
		return 0
	}
	return *st.view.Plan.Version
}

func (st planRefusalState) work() []dispatch.WorkflowAttempt {
	return slices.DeleteFunc(slices.Clone(st.view.Attempts), func(attempt dispatch.WorkflowAttempt) bool {
		return attempt.TaskKey == "@plan" || st.view.PlanTask != nil && attempt.ID == st.view.PlanTask.Attempt
	})
}

func (st planRefusalState) slots() []string {
	slots := make([]string, len(st.view.Tasks))
	for i, slot := range st.view.Tasks {
		slots[i] = slot.ID + "=" + slot.Attempt
	}
	return slots
}

func (st planRefusalState) String() string {
	attempts := make([]string, 0, len(st.view.Attempts))
	for _, attempt := range st.work() {
		attempts = append(attempts, fmt.Sprintf("%s:%s current=%t report=%t launches=%d", attempt.TaskKey, attempt.ID, attempt.Current, attempt.Report != nil, len(attempt.Launches)))
	}
	pulls := make([]int, len(st.view.PullRequests))
	for i, pull := range st.view.PullRequests {
		pulls[i] = pull.Number
	}
	var tasks []string
	if st.view.Plan != nil {
		for _, task := range st.view.Plan.Tasks {
			tasks = append(tasks, fmt.Sprintf("%s(%s attests %v)", task.ID, task.Role, task.Attests))
		}
	}
	return fmt.Sprintf("version %d tasks %v slots %v attempts %v pulls %v role file reads %d starts %v plan records %d",
		st.version(), tasks, st.slots(), attempts, pulls, st.reads, st.starts, st.records)
}

func (s *planRefusals) state(t *testing.T) planRefusalState {
	t.Helper()
	starts := map[claim.Role]int{}
	for _, call := range s.r.rt.Calls() {
		if call.Spec.Issue == s.r.key && call.Spec.Role != claim.RoleArchitect && (call.Method == "Spawn" || call.Method == "Resume") {
			starts[call.Spec.Role]++
		}
	}
	return planRefusalState{view: readTypedPlan(t, s.client, s.r.key), reads: s.reads.Load(), starts: starts,
		records: s.count(t, `select count(*) from events where type = 'plan.recorded' and payload ->> 'issue' = $1`, s.r.key)}
}

func (s *planRefusals) requireKept(t *testing.T, what string, before planRefusalState) {
	t.Helper()
	after := s.state(t)
	var changed []string
	for _, part := range []struct {
		name string
		same bool
	}{
		{"selected plan", reflect.DeepEqual(before.view.Plan, after.view.Plan)},
		{"task slots", slices.Equal(before.slots(), after.slots())},
		{"attempts", reflect.DeepEqual(before.work(), after.work())},
		{"pull requests", reflect.DeepEqual(before.view.PullRequests, after.view.PullRequests)},
		{"role file reads", before.reads == after.reads},
		{"process starts", maps.Equal(before.starts, after.starts)},
		{"plan records", before.records == after.records},
	} {
		if !part.same {
			changed = append(changed, part.name)
		}
	}
	if len(changed) != 0 {
		t.Errorf("%s changed: %s\nbefore %s\nafter  %s", what, strings.Join(changed, ", "), before, after)
	}
}

func (s *planRefusals) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.database.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count in the scratch Dispatch database: %v", err)
	}
	return n
}

func (s *planRefusals) daemonCall(t *testing.T, method, path, key string, body any) (int, []byte) {
	t.Helper()
	return dispatchAnswerWithClient(t, s.daemon, s.r.dispatch.base, method, path, body, func(req *http.Request) {
		req.Header.Set(dispatch.IdempotencyKeyHeader, key)
		req.Header.Set(dispatch.DaemonContractHeader, strconv.Itoa(api.DaemonAPIVersion()))
		req.Header.Set("Accept", "application/json")
	})
}

func selectedTask(view dispatch.WorkflowSnapshot, id string) *dispatch.WorkflowTask {
	if view.Plan == nil {
		return nil
	}
	for i := range view.Plan.Tasks {
		if view.Plan.Tasks[i].ID == id {
			return &view.Plan.Tasks[i]
		}
	}
	return nil
}
