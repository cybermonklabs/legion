//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	scopeOtherProject    = "ICOTHER"
	scopePodClient       = "/etc/legion-issue-create/scope.js"
	scopeFreshSessionAge = time.Second
)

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
	control := os.Getenv("LEGION_E2E_ISSUE_CREATE_SCOPE_CONTROL")
	if control != "" {
		if !t.Run("apply-caller-create-scope", func(t *testing.T) {
			runIssueCreate(t, in, issueCreateArm{name: "scope-control", dispatch: control, namespace: in.controlNamespace, selectionOnly: true}, func(f *issueCreateLive) {
				f.scopeSelect(t, true)
			})
		}) {
			t.Fatal("control (f) did not fail the child-view assertion for its stated reason")
		}
	} else {
		fmt.Println("SCOPE CONTROL apply-caller-create-scope: not run (the sub-workflow binding change is absent)")
	}
	t.Run("setting-on", func(t *testing.T) {
		runIssueCreate(t, in, issueCreateArm{name: "scope-a", dispatch: in.candidateDispatch, namespace: "legion", modelFiles: modelFiles}, func(a *issueCreateLive) {
			base := a.r.scratch.base
			dispatchCall(t, base, http.MethodPost, "/api/v1/projects", map[string]string{"key": scopeOtherProject, "name": "Second scope proof project"}, nil)
			a.scopeProjects(t, in.project, scopeOtherProject)
			a.scopeCredential(t, a.architect, in.project, "")
			a.scopeCreates(t, "1", a.architect, in.project, scopeOtherProject, "", http.StatusForbidden)
			a.scopeCreates(t, "2", a.architect, in.project, scopeOtherProject, a.issue, http.StatusForbidden)
			a.scopeCredential(t, a.implementer, in.project, "")
			a.scopeCreates(t, "3", a.implementer, in.project, scopeOtherProject, "", http.StatusForbidden)
			a.scopeCredential(t, a.controller, in.project, "issue-create")
			a.scopeCreates(t, "4", a.controller, in.project, scopeOtherProject, "", http.StatusCreated)
			a.scopeCreates(t, "5", a.controller, scopeOtherProject, in.project, "", http.StatusForbidden)
			issueCreatePods(t, a.r, a.client, "legion", in.controllerPod, firstMessagePodClaim(t, a.r, a.architect), firstMessagePodClaim(t, a.r, a.controller))
			architect, implementer := firstMessagePodClaim(t, a.r, a.architect), firstMessagePodClaim(t, a.r, a.implementer)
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
				runIssueCreate(t, other, issueCreateArm{name: "scope-b", namespace: "legion-other", modelFiles: modelFiles, board: a.r.scratch, front: a.front, controllerOnly: true,
					controllerSessionMaxAge: scopeFreshSessionAge}, func(b *issueCreateLive) {
					b.scopeCredential(t, b.controller, scopeOtherProject, "issue-create")
					b.scopeCreates(t, "6", b.controller, scopeOtherProject, in.project, "", http.StatusCreated)
					b.scopeRelaunchController(t, firstMessagePodClaim(t, b.r, b.controller), true)
					b.scopeCredential(t, b.controller, scopeOtherProject, "issue-create")
					b.scopeCreates(t, "9-fresh", b.controller, scopeOtherProject, in.project, "", http.StatusCreated)
				})
			})
			before := firstMessagePodClaim(t, a.r, a.controller)
			a.scopeRelaunchController(t, before, false)
			a.scopeCreates(t, "9-resume", a.controller, in.project, scopeOtherProject, "", http.StatusCreated)
		})
	})
	if control != "" {
		t.Run("inline-view", func(t *testing.T) {
			runIssueCreate(t, in, issueCreateArm{name: "scope-inline", dispatch: in.candidateDispatch, namespace: "legion", selectionOnly: true}, func(f *issueCreateLive) {
				f.scopeSelect(t, false)
			})
		})
	}
	t.Run("setting-off", func(t *testing.T) {
		runIssueCreate(t, in, issueCreateArm{name: "scope-off", setting: "off", dispatch: in.candidateDispatch, namespace: "legion", modelFiles: modelFiles}, func(f *issueCreateLive) {
			dispatchCall(t, f.r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": scopeOtherProject, "name": "Second scope proof project"}, nil)
			f.scopeCredential(t, f.architect, in.project, "")
			f.scopeCreates(t, "off-1", f.architect, in.project, scopeOtherProject, "", http.StatusCreated)
		})
	})
	if control == "" {
		fmt.Println("SCOPE inline-view NOT RUN: this tree has no sub-workflow binding route, so neither the child-view assertion nor control (f) ran; no run of this tree records v-issue-create-scope")
	}
}

func TestIssueCreateScopeFirstContrast(t *testing.T) {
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
	runIssueCreate(t, in, issueCreateArm{name: "scope-a", setting: "on", dispatch: in.candidateDispatch, namespace: "legion", modelFiles: modelFiles}, func(a *issueCreateLive) {
		dispatchCall(t, a.r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": scopeOtherProject, "name": "Second scope proof project"}, nil)
		a.scopeProjects(t, in.project, scopeOtherProject)
		projects := [2]string{in.project, scopeOtherProject}
		a.scopeFollowOnCredential(t, a.architect, "a-architect", "", projects)
		a.scopeFollowOnCredential(t, a.implementer, "a-implementer", "", projects)
		a.scopeFollowOnCredential(t, a.controller, "a-controller", "issue-create", projects)
		issueCreatePods(t, a.r, a.client, "legion", in.controllerPod, firstMessagePodClaim(t, a.r, a.architect), firstMessagePodClaim(t, a.r, a.controller))
		if t.Failed() {
			t.Fatal("project A's caller pods did not match their launch records")
		}
		architect, implementer := firstMessagePodClaim(t, a.r, a.architect), firstMessagePodClaim(t, a.r, a.implementer)
		if architect.Session == implementer.Session || implementer.Locator == nil || implementer.Locator.Sandbox == nil ||
			architect.Locator.Sandbox.PodUID != implementer.Locator.Sandbox.PodUID {
			t.Fatal("the architect and implementer did not launch as distinct sessions in the same issue pod")
		}
		other := in
		other.project = scopeOtherProject
		other.controllerPod = "legion-icother-controller"
		other.exchangeTokenFile = os.Getenv("LEGION_E2E_SCOPE_OTHER_DAEMON_TOKEN_FILE")
		if other.exchangeTokenFile == "" {
			t.Fatal("missing project B's daemon exchange identity")
		}
		t.Run("first-contrast", func(t *testing.T) {
			runIssueCreate(t, other, issueCreateArm{name: "scope-b", namespace: "legion-other", modelFiles: modelFiles, board: a.r.scratch, front: a.front, controllerOnly: true}, func(b *issueCreateLive) {
				b.scopeFollowOnCredential(t, b.controller, "b-controller", "issue-create", projects)
				fmt.Println("SCOPE ready: both projects public and all launched caller credentials match their sessions and scopes")
				a.scopeCreates(t, "2", a.architect, in.project, scopeOtherProject, a.issue, http.StatusForbidden)
				a.scopeCreates(t, "3", a.implementer, in.project, scopeOtherProject, "", http.StatusForbidden)
				a.scopeCreates(t, "5", a.controller, scopeOtherProject, in.project, "", http.StatusForbidden)
			})
		})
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

func (f *issueCreateLive) scopeTurn(t *testing.T, token claim.Token, step issueCreateStep) (supervise.Claim, issueCreateStepResult) {
	t.Helper()
	r := f.r
	before := firstMessagePodClaim(t, r, token)
	f.standin.script(token, string(token), "", []issueCreateStep{step})
	if err := rigPublishKept(t.Context(), r.front.url, r.listenerToken, "notifications.role."+string(token),
		"Run the issue-create scope probe.", nil, step.id+"-"+randomSuffix(t), rigLaunchSession); err != nil {
		t.Fatalf("request %s's %s turn: %v", token, step.id, err)
	}
	testwait.WithinPolling(t, 5*time.Minute, 200*time.Millisecond, "the role to finish "+step.id, func() bool {
		return f.standin.finished(token)
	})
	result := f.standin.results(token)[step.id]
	if result.Answered.IsZero() || result.IsError {
		t.Fatalf("%s did not complete %s: %+v", token, step.id, result)
	}
	after := firstMessagePodClaim(t, r, token)
	if after.Session != before.Session || after.Generation != before.Generation || before.Session == "" {
		t.Fatalf("%s changed launch or session while executing %s", token, step.id)
	}
	return before, result
}

func (f *issueCreateLive) scopeCredential(t *testing.T, token claim.Token, project, scope string) supervise.Claim {
	t.Helper()
	launch, result := f.scopeTurn(t, token, issueCreateStep{id: "scope-whoami", command: "dispatch api --path /api/v1/whoami"})
	caller, err := issueCreateWhoami(result.Output, launch.Session)
	if err != nil || exitOf(result) != 0 || caller.Project != project || !slices.Equal(caller.Scopes, strings.Fields(scope)) {
		t.Fatalf("%s credential: session %q, project %q, scopes %v (%v); want session %q, project %q and scopes %q",
			token, caller.Session, caller.Project, caller.Scopes, err, launch.Session, project, scope)
	}
	return launch
}

func (f *issueCreateLive) scopeFollowOnCredential(t *testing.T, token claim.Token, role, scope string, projects [2]string) {
	t.Helper()
	beforeA, beforeB := f.scopeList(t, projects[0]), f.scopeList(t, projects[1])
	launch := f.scopeCredential(t, token, f.r.cfg.Project, scope)
	afterA, afterB := f.scopeList(t, projects[0]), f.scopeList(t, projects[1])
	fmt.Printf("SCOPE credential %s: session=%s project=%s scopes=%q, %s %d -> %d, %s %d -> %d\n",
		role, launch.Session, f.r.cfg.Project, strings.Fields(scope),
		projects[0], len(beforeA), len(afterA), projects[1], len(beforeB), len(afterB))
	if !slices.Equal(beforeA, afterA) || !slices.Equal(beforeB, afterB) {
		t.Fatalf("%s: an issue list changed during the credential read", role)
	}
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

func (f *issueCreateLive) scopeCreates(t *testing.T, number string, token claim.Token, project, other, parent string, want int) {
	t.Helper()
	for _, version := range []string{"v1", "v2"} {
		id := "scope-create-" + number + "-" + version
		path := "/api/" + version + "/issues"
		title := "Scope proof " + number + " " + version
		before, otherBefore := f.scopeList(t, project), f.scopeList(t, other)
		command := fmt.Sprintf("bun %s %s %s '%s' %s", scopePodClient, path, project, title, parent)
		claim, result := f.scopeTurn(t, token, issueCreateStep{id: id, command: command})
		after, otherAfter := f.scopeList(t, project), f.scopeList(t, other)
		var calls []issueCreateRequest
		for _, call := range f.front.between(result.Sent, result.Answered) {
			if call.Method == http.MethodPost && call.Path == path {
				calls = append(calls, call)
			}
		}
		if exitOf(result) != 0 || len(calls) != 1 {
			t.Fatalf("%s: call=%+v output=%q other project %s: %v -> %v", id, calls, result.Output, other, otherBefore, otherAfter)
		}
		wire := calls[0]
		var client struct {
			Session string
			Status  int
		}
		body, _, _ := strings.Cut(strings.TrimSpace(result.Output), "\nEXIT=")
		if err := json.Unmarshal([]byte(body), &client); err != nil || client.Session != claim.Session || client.Status != wire.Status {
			t.Fatalf("%s did not use the recorded session %q: %q (%v)", id, claim.Session, result.Output, err)
		}
		fmt.Printf("SCOPE %s: %s HTTP %d %s, %s %v -> %v, %s %v -> %v\n", id, claim.Session, wire.Status, wire.Code, project, before, after, other, otherBefore, otherAfter)
		fmt.Printf("SCOPE %s counts: %s %d -> %d, %s %d -> %d\n", id, project, len(before), len(after), other, len(otherBefore), len(otherAfter))
		fmt.Printf("SCOPE %s request: project=%s parent=%q\n", id, project, parent)
		f.scopeCreatedActors(t, id, claim.Session, before, after)
		f.scopeCreatedActors(t, id, claim.Session, otherBefore, otherAfter)
		if !slices.Equal(otherBefore, otherAfter) {
			t.Errorf("%s: other project %s changed: %v -> %v", id, other, otherBefore, otherAfter)
		}
		if wire.Status != want {
			t.Errorf("%s: HTTP %d %s, want %d", id, wire.Status, wire.Code, want)
			continue
		}
		if want == http.StatusForbidden {
			if wire.Code != "ISSUE_CREATE_SCOPE_REQUIRED" || !namesIssueCreateScope(wire.Challenge+wire.Body) || !slices.Equal(before, after) {
				t.Errorf("%s: scope refusal did not name the scope or left a write: %+v", id, wire)
			} else {
				fmt.Printf("SCOPE %s refusal: %s names issue-create\n", id, wire.Code)
			}
			continue
		}
		created := slices.IndexFunc(after, func(row scopeIssue) bool { return row.Title == title && row.Parent == parent })
		if created < 0 || len(after) != len(before)+1 || !slices.Equal(before, append(slices.Clone(after[:created]), after[created+1:]...)) {
			t.Errorf("%s: want exactly one issue titled %q in %s", id, title, project)
		}
	}
}

func (f *issueCreateLive) scopeCreatedActors(t *testing.T, id, session string, before, after []scopeIssue) {
	t.Helper()
	for _, issue := range after {
		key := issue.Key
		if slices.ContainsFunc(before, func(row scopeIssue) bool { return row.Key == key }) {
			continue
		}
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
		if at < 0 || events[at].Actor.Kind != "session" || events[at].Actor.ID != session || !events[at].Actor.Proven {
			t.Errorf("%s: %s's create event does not prove session %s: %+v", id, key, session, events)
		} else {
			fmt.Printf("SCOPE %s: %s issue.created actor %s (proven)\n", id, key, events[at].Actor.ID)
		}
	}
}

func (f *issueCreateLive) scopeSelect(t *testing.T, control bool) {
	t.Helper()
	f.scopeCredential(t, f.architect, f.r.cfg.Project, "")
	const task = "scope-inline"
	const title = "Measure the request duration."
	var made struct{ Artifact struct{ ID string } }
	base := f.r.scratch.base
	dispatchCall(t, base, http.MethodPost, "/api/v1/issues/"+f.issue+"/artifacts", map[string]string{
		"name": "plan.md", "content": ":::plan_task{#" + task + " owner=\"architect\"}\n" + title + "\n:::\n",
	}, &made)
	if made.Artifact.ID == "" {
		t.Fatal("Dispatch did not write the inline plan")
	}
	before := f.scopeList(t, f.r.cfg.Project)
	_, result := f.scopeTurn(t, f.architect, issueCreateStep{id: "scope-select-inline", legion: map[string]any{
		"op": "register_plan", "issue": f.issue, "artifactId": made.Artifact.ID, "version": 1,
	}})
	path := "/api/v2/issues/" + f.issue + "/sub-workflow-bindings"
	var binding issueCreateRequest
	testwait.WithinPolling(t, time.Minute, 200*time.Millisecond, "selection to call the child-view route", func() bool {
		for _, call := range f.front.between(result.Sent, time.Now()) {
			if call.Method == http.MethodPost && call.Path == path {
				binding = call
				return true
			}
		}
		return false
	})
	after := f.scopeList(t, f.r.cfg.Project)
	if control {
		if binding.Status != http.StatusForbidden || binding.Code != "ISSUE_CREATE_SCOPE_REQUIRED" ||
			!namesIssueCreateScope(binding.Body+binding.Challenge) || !slices.Equal(before, after) {
			t.Fatalf("control (f) did not refuse the view create without a write: %+v, %v -> %v", binding, before, after)
		}
		fmt.Printf("SCOPE inline-view-created FAIL: HTTP %d %s; no view written\n", binding.Status, binding.Code)
		return
	}
	i := slices.IndexFunc(after, func(row scopeIssue) bool { return row.Title == title && row.Parent == f.issue })
	if binding.Status != http.StatusOK || i < 0 || len(after) != len(before)+1 || !slices.Equal(before, append(slices.Clone(after[:i]), after[i+1:]...)) {
		t.Fatalf("SCOPE inline-view-created FAIL: HTTP %d %s, %v -> %v", binding.Status, binding.Code, before, after)
	}
	child := after[i].Key
	var spec json.RawMessage
	dispatchCall(t, base, http.MethodGet, "/api/v1/issues/"+child+"/artifacts/spec/versions/1", nil, &spec)
	ref := "dispatch://" + f.issue + "/artifact/plan-md#b-" + task + "@v1"
	if !strings.Contains(string(spec), ref) {
		t.Fatalf("%s's spec does not point to the declaring task %s: %s", child, ref, spec)
	}
	ctx := testwait.Context(t)
	testwait.WithinPolling(t, time.Minute, 200*time.Millisecond, "the daemon to publish its execution-owner binding", func() bool {
		var count int
		if err := f.r.st.Pool().QueryRow(ctx, `select count(*) from sub_workflows s join plan_tasks p
			on p.issue=s.issue and p.generation=s.generation and p.task=s.task
			join issue_plans v on v.issue=p.issue and v.generation=p.generation and v.version=p.plan_version
			where s.issue=$1 and s.child=$2 and s.view and s.task=$3 and s.revision>0
			and s.owner='architect' and p.owner=s.owner and p.block_id<>''
			and v.version=1 and v.artifact_id=$4 and v.given_by=$5`, f.issue, child, task, made.Artifact.ID, f.architect).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count == 1
	})
	var independent, runs int
	if err := f.r.st.Pool().QueryRow(ctx, `select (select count(*) from issues where key=$1),
		(select count(*) from step_starts where issue=$1)`, child).Scan(&independent, &runs); err != nil {
		t.Fatal(err)
	}
	if independent != 0 || runs != 0 {
		t.Fatalf("view %s admitted or started independent work: admissions=%d runs=%d", child, independent, runs)
	}
	fmt.Printf("SCOPE inline-view-created PASS: %s %s under %s, owner=architect, independent admissions=%d runs=%d\n", child, ref, f.issue, independent, runs)
}
