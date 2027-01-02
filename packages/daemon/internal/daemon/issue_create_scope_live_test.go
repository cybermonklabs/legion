//go:build e2e

package daemon

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	scopeOtherProject    = "ICOTHER"
	scopePodClient       = "/etc/legion-issue-create/scope.js"
	scopeFreshSessionAge = 5 * time.Minute
)

//nolint:paralleltest // each arm gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestIssueCreateScopeKind(t *testing.T) {
	in := readIssueCreateInputs(t)
	bundle := os.Getenv("LEGION_E2E_ISSUE_CREATE_SCOPE_BUNDLE")
	if bundle == "" {
		t.Fatal("the scope proof requires its in-pod client bundle")
	}
	clientCode, err := os.ReadFile(bundle)
	if err != nil {
		t.Fatal(err)
	}
	modelFiles := []kindPodModelFile{{name: "scope.js", mountPath: scopePodClient, contents: string(clientCode)}}
	for _, control := range []string{"plan-creates-child", "bind-needs-create"} {
		t.Run(control, func(t *testing.T) {
			binary := os.Getenv("LEGION_E2E_SCOPE_" + strings.ToUpper(strings.ReplaceAll(control, "-", "_")))
			if binary == "" {
				t.Fatalf("missing mutated Dispatch for %s", control)
			}
			runIssueCreate(t, in, issueCreateArm{name: control, dispatch: binary, namespace: in.controlNamespace, modelFiles: modelFiles}, func(f *issueCreateLive) {
				dispatchCall(t, f.r.scratch.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": scopeOtherProject, "name": "Second scope proof project"}, nil)
				f.scopeSelect(t, in, f.scopeCredential(t, f.architect, in.project, ""), control)
			})
		})
	}
	t.Run("setting-on", func(t *testing.T) {
		runIssueCreate(t, in, issueCreateArm{name: "scope-a", dispatch: in.candidateDispatch, namespace: "legion", modelFiles: modelFiles,
			controllerSessionMaxAge: scopeFreshSessionAge}, func(a *issueCreateLive) {
			base := a.r.scratch.base
			dispatchCall(t, base, http.MethodPost, "/api/v2/projects", map[string]string{"key": scopeOtherProject, "name": "Second scope proof project"}, nil)
			a.scopeProjects(t, in.project, scopeOtherProject)
			a.scopeAwaitIssuePod(t)
			architect := a.scopeCredential(t, a.architect, in.project, "")
			a.scopeCreates(t, "1", architect, in.project, scopeOtherProject, "", http.StatusForbidden)
			a.scopeCreates(t, "2", architect, in.project, scopeOtherProject, a.issue, http.StatusForbidden)
			implementer := a.scopeCredential(t, a.implementer, in.project, "")
			a.scopeCreates(t, "3", implementer, in.project, scopeOtherProject, "", http.StatusForbidden)
			controller := a.scopeCredential(t, a.controller, in.project, "issue-create")
			a.scopeCreates(t, "4", controller, in.project, scopeOtherProject, "", http.StatusCreated)
			a.scopeCreates(t, "5", controller, scopeOtherProject, in.project, "", http.StatusForbidden)
			issueCreatePods(t, a.r, a.client, "legion", in.controllerPod, architect, controller)
			if architect.Session == implementer.Session || architect.Locator.Sandbox.PodUID != implementer.Locator.Sandbox.PodUID {
				t.Fatal("the architect and implementer did not launch as distinct sessions in the same issue pod")
			}
			t.Run("project-b", func(t *testing.T) {
				other := in
				other.project = scopeOtherProject
				other.controllerPod = "legion-icother-controller"
				other.exchangeTokenFile = os.Getenv("LEGION_E2E_SCOPE_OTHER_DAEMON_TOKEN_FILE")
				if other.exchangeTokenFile == "" {
					t.Fatal("missing project B's daemon exchange identity")
				}
				runIssueCreate(t, other, issueCreateArm{name: "scope-b", namespace: "legion-other", modelFiles: modelFiles, board: a.r.scratch, front: a.front, controllerOnly: true}, func(b *issueCreateLive) {
					controller := b.scopeCredential(t, b.controller, scopeOtherProject, "issue-create")
					b.scopeCreates(t, "6", controller, scopeOtherProject, in.project, "", http.StatusCreated)
				})
			})
			before := firstMessagePodClaim(t, a.r, a.controller)
			a.scopeRelaunchController(t, before, false)
			resumed := a.scopeCredential(t, a.controller, in.project, "issue-create")
			a.scopeCreates(t, "9-resume", resumed, in.project, scopeOtherProject, "", http.StatusCreated)
			id, err := uuid.Parse(resumed.Session)
			if err != nil || id.Version() != 7 {
				t.Fatalf("cannot read the creation time of the resumed controller session %q", resumed.Session)
			}
			sec, nsec := id.Time().UnixTime()
			expires := time.Unix(sec, nsec).Add(scopeFreshSessionAge)
			testwait.WithinPolling(t, scopeFreshSessionAge+time.Minute, time.Second, "A's resumed session to age out", func() bool {
				return time.Now().After(expires)
			})
			a.scopeRelaunchController(t, resumed, true)
			replacement := a.scopeCredential(t, a.controller, in.project, "issue-create")
			a.scopeCreates(t, "9-fresh", replacement, in.project, scopeOtherProject, "", http.StatusCreated)
			t.Run("plan-selection", func(t *testing.T) {
				a.scopeSelect(t, in, architect, "")
			})
		})
	})
	t.Run("setting-off", func(t *testing.T) {
		runIssueCreate(t, in, issueCreateArm{name: "scope-off", setting: "off", dispatch: in.controlDispatch, namespace: "legion", modelFiles: modelFiles}, func(f *issueCreateLive) {
			dispatchCall(t, f.r.scratch.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": scopeOtherProject, "name": "Second scope proof project"}, nil)
			architect := f.scopeCredential(t, f.architect, in.project, "")
			f.scopeCreates(t, "off-1", architect, in.project, scopeOtherProject, "", http.StatusCreated)
		})
	})
}

func (f *issueCreateLive) scopeAwaitIssuePod(t *testing.T) {
	t.Helper()
	f.r.await("the architect, implementer and seeded planner to register in the same issue pod", 10*time.Minute, func() bool {
		claims, err := f.r.st.IssueClaims(t.Context(), f.r.project, f.issue)
		if err != nil {
			t.Fatalf("read claims of %s: %v", f.issue, err)
		}
		var architectPod, implementerPod, plannerPod string
		for _, c := range claims {
			if c.Session == "" || c.SessionFile == "" || c.Locator == nil || c.Locator.Sandbox == nil {
				continue
			}
			switch {
			case c.Token == f.architect:
				architectPod = c.Locator.Sandbox.PodUID
			case c.Token == f.implementer:
				implementerPod = c.Locator.Sandbox.PodUID
			case c.Role == claim.RolePlanner:
				plannerPod = c.Locator.Sandbox.PodUID
			}
		}
		return architectPod != "" && architectPod == implementerPod && architectPod == plannerPod
	})
}

func (f *issueCreateLive) scopeProjects(t *testing.T, projects ...string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), f.r.scratch.database)
	if err != nil {
		t.Fatal("read visibility from scratch Dispatch's database")
	}
	t.Cleanup(func() { _ = conn.Close(t.Context()) })
	for _, key := range projects {
		var visibility string
		if err := conn.QueryRow(t.Context(), `select visibility from projects where key=$1`, key).Scan(&visibility); err != nil || visibility != "public" {
			t.Fatalf("project %s visibility = %q; want public", key, visibility)
		}
	}
}

func (f *issueCreateLive) scopeTurn(t *testing.T, before supervise.Claim, step issueCreateStep) issueCreateStepResult {
	t.Helper()
	r, token := f.r, before.Token
	if before.Session == "" {
		t.Fatalf("%s has no registered session for %s", token, step.id)
	}
	key := step.id + "-" + randomSuffix(t)
	step.trigger = "Run the issue-create scope probe " + key + "."
	f.standin.script(token, string(token), "", []issueCreateStep{step})
	if err := notify.New(r.front.url, r.listenerToken).Send(t.Context(), notify.Message{
		Target: before.Session, SourceSession: rigLaunchSession, Text: step.trigger, IdempotencyKey: key,
	}); err != nil {
		t.Fatalf("request %s's %s turn in session %q: %v", token, step.id, before.Session, err)
	}
	testwait.WithinPolling(t, 5*time.Minute, 200*time.Millisecond, "session "+before.Session+" to finish "+step.id, func() bool {
		return f.standin.finished(token)
	})
	result := f.standin.results(token)[step.id]
	for _, call := range f.front.between(result.Sent, result.Answered) {
		if call.Status < http.StatusOK || call.Status >= http.StatusMultipleChoices {
			t.Logf("%s: %s %s returned HTTP %d %s, body=%q", step.id, call.Method, call.Path, call.Status, call.Code, call.Body)
		}
	}
	if result.Answered.IsZero() || result.IsError {
		t.Fatalf("%s did not complete %s: %+v", token, step.id, result)
	}
	after := firstMessagePodClaim(t, r, token)
	if after.Session != before.Session || after.Generation != before.Generation {
		t.Fatalf("%s changed launch or session while executing %s", token, step.id)
	}
	return result
}

func (f *issueCreateLive) scopeCredential(t *testing.T, token claim.Token, project, scope string) supervise.Claim {
	t.Helper()
	launch := firstMessagePodClaim(t, f.r, token)
	result := f.scopeTurn(t, launch, issueCreateStep{id: "scope-whoami-" + randomSuffix(t), command: "dispatch api --path /api/v1/whoami"})
	caller, err := issueCreateWhoami(result.Output, launch.Session)
	if err != nil || exitOf(result) != 0 || caller.Project != project || !slices.Equal(caller.Scopes, strings.Fields(scope)) {
		t.Fatalf("%s credential: session %q, project %q, scopes %v (%v); want session %q, project %q and scopes %q",
			token, caller.Session, caller.Project, caller.Scopes, err, launch.Session, project, scope)
	}
	t.Logf("%s credential: session=%q generation=%d project=%q scopes=%v", token, caller.Session, launch.Generation, caller.Project, caller.Scopes)
	return launch
}

func (f *issueCreateLive) scopeRelaunchController(t *testing.T, original supervise.Claim, fresh bool) {
	t.Helper()
	if status, body := f.r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(f.controller)+"/stop", nil, true); status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("controller stop: HTTP %d %s", status, body)
	}
	testwait.WithinPolling(t, 10*time.Minute, 200*time.Millisecond, "the controller keeper's new launch of the stopped controller to register", func() bool {
		got, ok := firstMessageRecordedClaim(t, f.r, f.controller)
		if !ok || got.Generation <= original.Generation || got.Session == "" || got.SessionFile == "" || got.Locator == nil || got.Locator.Sandbox == nil {
			return false
		}
		if (got.Session != original.Session) != fresh {
			t.Fatalf("controller relaunch: session %q after %q with fresh=%v", got.Session, original.Session, fresh)
		}
		fmt.Printf("SCOPE controller relaunch fresh=%t: %s generation %d (was %s generation %d)\n", fresh, got.Session, got.Generation, original.Session, original.Generation)
		return true
	})
}

type scopeIssue struct {
	Key, Title, Parent string
}

func (f *issueCreateLive) scopeList(t *testing.T, project string) []scopeIssue {
	t.Helper()
	var list struct {
		Issues []scopeIssue
		Total  *int
	}
	dispatchCall(t, f.r.scratch.base, http.MethodGet, "/api/v1/issues?project="+project+"&limit=200", nil, &list)
	if list.Total == nil || len(list.Issues) != *list.Total {
		t.Fatalf("%s: incomplete issue list: %+v", project, list)
	}
	slices.SortFunc(list.Issues, func(a, b scopeIssue) int { return strings.Compare(a.Key, b.Key) })
	return list.Issues
}

func (f *issueCreateLive) scopeRequest(t *testing.T, expected supervise.Claim, step issueCreateStep, method, path string) issueCreateRequest {
	t.Helper()
	launch := firstMessagePodClaim(t, f.r, expected.Token)
	if launch.Session != expected.Session {
		t.Fatalf("%s: %s holds session %q, want the authenticated session %q", step.id, expected.Token, launch.Session, expected.Session)
	}
	result := f.scopeTurn(t, launch, step)
	var calls []issueCreateRequest
	for _, call := range f.front.between(result.Sent, result.Answered) {
		if call.Method == method && call.Path == path {
			calls = append(calls, call)
		}
	}
	if exitOf(result) != 0 || len(calls) != 1 {
		t.Fatalf("%s: expected one %s %s, got %+v with output %q", step.id, method, path, calls, result.Output)
	}
	wire := calls[0]
	var client struct {
		Session string
		Status  int
		Body    string
	}
	body, _, _ := strings.Cut(strings.TrimSpace(result.Output), "\nEXIT=")
	if err := json.Unmarshal([]byte(body), &client); err != nil || client.Session != launch.Session || client.Status != wire.Status {
		t.Fatalf("%s did not use the authenticated session %q: %q (%v)", step.id, expected.Session, result.Output, err)
	}
	if wire.Status >= http.StatusMultipleChoices && wire.Status < http.StatusBadRequest {
		t.Logf("%s: session %q HTTP %d, body=%q", step.id, launch.Session, wire.Status, client.Body)
	}
	return wire
}

func (f *issueCreateLive) scopeCreates(t *testing.T, number string, actor supervise.Claim, project, other, parent string, want int) {
	t.Helper()
	for _, version := range []string{"v1", "v2"} {
		id := "scope-create-" + number + "-" + version
		path := "/api/" + version + "/issues"
		title := "Scope proof " + number + " " + version
		before, otherBefore := f.scopeList(t, project), f.scopeList(t, other)
		command := fmt.Sprintf("bun %s %s %s '%s' %s", scopePodClient, path, project, title, parent)
		wire := f.scopeRequest(t, actor, issueCreateStep{id: id, command: command}, http.MethodPost, path)
		after, otherAfter := f.scopeList(t, project), f.scopeList(t, other)
		if !slices.Equal(otherBefore, otherAfter) {
			t.Fatalf("%s: other project %s: %v -> %v", id, other, otherBefore, otherAfter)
		}
		fmt.Printf("SCOPE %s: %s HTTP %d %s, %s %v -> %v, %s %v -> %v\n", id, actor.Session, wire.Status, wire.Code, project, before, after, other, otherBefore, otherAfter)
		if wire.Status != want {
			t.Errorf("%s: HTTP %d %s, want %d", id, wire.Status, wire.Code, want)
			continue
		}
		if want == http.StatusForbidden {
			if wire.Code != "ISSUE_CREATE_SCOPE_REQUIRED" || !namesIssueCreateScope(wire.Challenge+wire.Body) || !slices.Equal(before, after) {
				t.Errorf("%s: scope refusal did not name the scope or left a write: %+v", id, wire)
			}
			continue
		}
		created := slices.IndexFunc(after, func(row scopeIssue) bool { return row.Title == title && row.Parent == parent })
		if created < 0 || len(after) != len(before)+1 || !slices.Equal(before, append(slices.Clone(after[:created]), after[created+1:]...)) {
			t.Errorf("%s: want exactly one issue titled %q in %s", id, title, project)
			continue
		}
		key := after[created].Key
		type issueEvent struct {
			Type  string
			Actor struct {
				Kind, ID string
				Proven   bool
			}
		}
		var events []issueEvent
		dispatchCall(t, f.r.scratch.base, http.MethodGet, "/api/v1/issues/"+key+"/events?limit=50", nil, &events)
		at := slices.IndexFunc(events, func(row issueEvent) bool { return row.Type == "issue.created" })
		if at < 0 || events[at].Actor.Kind != "session" || events[at].Actor.ID != actor.Session || !events[at].Actor.Proven {
			t.Errorf("%s: %s's create event does not prove session %s: %+v", id, key, actor.Session, events)
		} else {
			fmt.Printf("SCOPE %s: issue.created actor %s (proven)\n", id, actor.Session)
		}
	}
}

func (f *issueCreateLive) scopeSelect(t *testing.T, in issueCreateInputs, architect supervise.Claim, control string) {
	t.Helper()
	project, base := f.r.cfg.Project, f.r.scratch.base
	f.scopeProjects(t, project, scopeOtherProject)
	env := map[string]string{
		cipherclient.BrokerURLVar:        in.broker.URL,
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: in.exchangeTokenFile,
	}
	broker, _, err := daemonBrokerClient(f.r.cfg, "scope proof's plan setup", func(name string) string {
		if value, found := env[name]; found {
			return value
		}
		return os.Getenv(name)
	}, quietLogger())
	if err != nil {
		t.Fatalf("set up the plan through the real daemon credential: %v", err)
	}
	daemon := daemonDispatchClient(f.r.cfg, cipherclient.NewTokenTransport(broker, http.DefaultTransport), "")
	ctx := testwait.Context(t)
	read := func(issue string) dispatch.WorkflowSnapshot {
		t.Helper()
		var got dispatch.WorkflowSnapshot
		dispatchCall(t, base, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, &got)
		if got.Issue != issue {
			t.Fatalf("workflow returned %s for %s", got.Issue, issue)
		}
		return got
	}
	noMerge := false
	work := dispatch.WorkflowTask{ID: "scope-work", Role: "implementer", Merges: &noMerge}
	plan := dispatch.TaskPlanWrite{Generation: 1, Source: "default", Tasks: []dispatch.WorkflowTask{work}}
	if err := daemon.PutRoleHolders(ctx, f.issue, []dispatch.RoleHolder{{Role: "architect", Session: architect.Session}}); err != nil {
		t.Fatalf("publish the live architect's role holder: %v", err)
	}
	var parent dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "the daemon to select the parent plan", func() bool {
		parent = read(f.issue)
		return parent.Plan != nil && parent.Plan.ID != "" && parent.PlanTask != nil
	})
	if parent.PlanTask.Attempt == "" {
		team, err := f.r.st.EnsureAdmittedTaskTeamRun(ctx, project, f.issue)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := daemon.TakeTask(ctx, f.issue, parent.PlanTask.Key, dispatch.TaskTake{
			TeamRun: team, RequestID: uuid.NewString(), ReadinessRevision: parent.PlanTask.ReadinessRevision,
		}); err != nil {
			t.Fatalf("take the parent's plan with its daemon: %v", err)
		}
	}
	var child struct{ Key string }
	dispatchCall(t, base, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": project, "parent": f.issue, "title": "Existing authorized child for the scope proof", "force": true,
	}, &child)
	if child.Key == "" {
		t.Fatal("authorized person did not file the child")
	}
	childPlan, err := daemon.PutTaskPlan(ctx, child.Key, uuid.NewString(), plan)
	if err != nil {
		t.Fatalf("record the existing child's original work: %v", err)
	}
	childBefore := read(child.Key)
	if len(childBefore.Tasks) != 1 || childBefore.Tasks[0].ID != work.ID || childBefore.Tasks[0].Key == "" {
		t.Fatalf("existing child %s has no original work reference: %+v", child.Key, childBefore.Tasks)
	}
	parentBefore := read(f.issue)
	if parentBefore.Plan == nil || parentBefore.Plan.ID == "" || parentBefore.PlanTask == nil || parentBefore.PlanTask.Attempt == "" {
		t.Fatalf("the parent needs a selected plan and active custody: %+v", parentBefore)
	}
	beforeA, beforeB := f.scopeList(t, project), f.scopeList(t, scopeOtherProject)
	selectChild := func(id, key, group string) issueCreateRequest {
		t.Helper()
		path := "/api/v2/issues/" + f.issue + "/plans/" + uuid.NewString()
		body, err := json.Marshal(dispatch.TaskPlanWrite{
			Generation: uint64(parentBefore.Plan.Generation + 1), Source: "default", Group: group,
			Tasks: []dispatch.WorkflowTask{{ID: "delegated", Role: "implementer", ChildIssue: key, Merges: &noMerge}},
		})
		if err != nil {
			t.Fatal(err)
		}
		command := fmt.Sprintf("bun %s %s %s", scopePodClient, path, base64.RawURLEncoding.EncodeToString(body))
		return f.scopeRequest(t, architect, issueCreateStep{id: id, command: command}, http.MethodPut, path)
	}
	unfiled := project + "-9999"
	group := parentBefore.Plan.Group
	t.Logf("parent plan %s recorded plan_group %q", parentBefore.Plan.ID, group)
	refusal := selectChild("plan-refuses-new-child", unfiled, group)
	afterA, afterB := f.scopeList(t, project), f.scopeList(t, scopeOtherProject)
	kept := read(f.issue)
	sameLists := slices.Equal(beforeA, afterA) && slices.Equal(beforeB, afterB)
	fmt.Printf("SCOPE plan-refuses-new-child: HTTP %d %s, %s %v -> %v, %s %v -> %v\n", refusal.Status, refusal.Code, project, beforeA, afterA, scopeOtherProject, beforeB, afterB)
	if control == "plan-creates-child" {
		if !slices.ContainsFunc(afterA, func(row scopeIssue) bool { return row.Key == unfiled && row.Parent == f.issue }) {
			t.Fatal("plan-creates-child control did not file the missing child")
		}
		fmt.Println("SCOPE plan-refuses-new-child FAIL: selecting the plan filed the missing child")
		return
	}
	if refusal.Status != http.StatusBadRequest || refusal.Code != "PLAN_INPUT" || !strings.Contains(refusal.Body, unfiled) ||
		!sameLists || !reflect.DeepEqual(kept.Plan, parentBefore.Plan) {
		t.Fatalf("SCOPE plan-refuses-new-child FAIL: HTTP %d %s, body=%q, same lists=%t, selected plan=%+v", refusal.Status, refusal.Code, refusal.Body, sameLists, kept.Plan)
	}
	fmt.Printf("SCOPE plan-refuses-new-child PASS: selected plan %s unchanged\n", kept.Plan.ID)
	if control == "" && group != "" {
		omitted := selectChild("diagnose-omitted-plan-group", child.Key, "")
		t.Logf("omitting the recorded plan_group %q for the existing child returned HTTP %d %s, body=%q", group, omitted.Status, omitted.Code, omitted.Body)
		if omitted.Status >= http.StatusOK && omitted.Status < http.StatusMultipleChoices {
			t.Fatal("the omitted plan_group diagnostic unexpectedly selected a plan")
		}
	}
	binding := selectChild("plan-binds-existing-child", child.Key, group)
	bound, childAfter := read(f.issue), read(child.Key)
	afterA, afterB = f.scopeList(t, project), f.scopeList(t, scopeOtherProject)
	sameLists = slices.Equal(beforeA, afterA) && slices.Equal(beforeB, afterB)
	if control == "bind-needs-create" {
		if binding.Status != http.StatusForbidden || binding.Code != "ISSUE_CREATE_SCOPE_REQUIRED" || !sameLists ||
			!reflect.DeepEqual(bound.Plan, parentBefore.Plan) {
			t.Fatalf("bind-needs-create control did not refuse the unchanged binding for the intended reason: %+v, same lists=%t", binding, sameLists)
		}
		fmt.Printf("SCOPE plan-binds-existing-child FAIL: HTTP %d %s\n", binding.Status, binding.Code)
		return
	}
	fmt.Printf("SCOPE plan-binds-existing-child: HTTP %d %s, %s %v -> %v, %s %v -> %v\n", binding.Status, binding.Code, project, beforeA, afterA, scopeOtherProject, beforeB, afterB)
	active := slices.DeleteFunc(slices.Clone(bound.Tasks), func(task dispatch.WorkflowTaskSlot) bool { return task.Cancelled })
	sameAttempts := slices.EqualFunc(parentBefore.Attempts, bound.Attempts, func(before, after dispatch.WorkflowAttempt) bool {
		return before.ID == after.ID && slices.EqualFunc(before.Launches, after.Launches, func(a, b dispatch.WorkflowLaunch) bool {
			return a.Number == b.Number
		})
	})
	if binding.Status != http.StatusOK || !sameLists || bound.Plan == nil || len(bound.Plan.Tasks) != 1 ||
		bound.Plan.Tasks[0].ChildIssue != child.Key || len(active) != 1 || active[0].ID != "delegated" ||
		active[0].Child == nil || active[0].Child.Issue != child.Key || active[0].Attempt != "" || !sameAttempts ||
		childAfter.Plan == nil || childAfter.Plan.ID != childPlan.ID ||
		len(childAfter.Tasks) != 1 || childAfter.Tasks[0].Key != childBefore.Tasks[0].Key ||
		!reflect.DeepEqual(childAfter.Attempts, childBefore.Attempts) {
		t.Fatalf("SCOPE plan-binds-existing-child FAIL: HTTP %d %s, body=%q, same lists=%t, parent tasks=%+v, child tasks=%+v",
			binding.Status, binding.Code, binding.Body, sameLists, bound.Tasks, childAfter.Tasks)
	}
	fmt.Printf("SCOPE plan-binds-existing-child PASS: %s kept plan %s work %s, with %d child attempts and no delegate attempt\n",
		child.Key, childPlan.ID, childAfter.Tasks[0].Key, len(childAfter.Attempts))
}
