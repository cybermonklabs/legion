package daemon

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const planRolePrompt = "Check only the error messages."

// planRoleSpecs builds the starts of a deployment whose Claude Code roles are claude, and whose agents of
// the roles in byCommand get their tasks by command.
func planRoleSpecs(t *testing.T, project string, claude, byCommand []claim.Role) specs {
	t.Helper()
	today, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	command, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	return specs{stateDir: t.TempDir(), project: project, prompts: today, commandPrompts: command, appOwners: noAppOwners,
		agentRole: func(role claim.Role) bool { return slices.Contains(byCommand, role) },
		backendFor: func(role claim.Role) runtime.Backend {
			if slices.Contains(claude, role) {
				return runtime.BackendClaude
			}
			return runtime.BackendOmp
		},
		repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
			return []stepplan.PlanRole{{Name: "prober", Type: stepplan.TypeTesting, Prompt: planRolePrompt}}, nil
		},
		planRole: func(_ context.Context, _ string, role claim.Role) (record.PlanRole, bool, error) {
			return record.PlanRole{Role: string(role), Type: stepplan.TypeReview, Prompt: planRolePrompt}, role == "checker", nil
		}}
}

func ofPlan(role string, typ stepplan.Type) dispatch.WorkflowTask {
	return dispatch.WorkflowTask{ID: "check", BlockID: "check", Role: role, Type: string(typ), RolePrompt: new(planRolePrompt)}
}

func TestARoleOfAPlanTakesTheProgramOfTheRoleThatItServesAs(t *testing.T) {
	t.Parallel()
	retro := dispatch.WorkflowTask{ID: generatedRetroTask, BlockID: generatedRetroTask, Role: "retro"}
	all := claim.RolesByCommand
	for _, tc := range []struct {
		name              string
		task              dispatch.WorkflowTask
		claude, byCommand []claim.Role
		servesAs          claim.Role
		roleType          string
		own               string
		lease             string
	}{
		{name: "a planner of the plan", task: ofPlan("scout", stepplan.TypePlanning), claude: all, byCommand: all,
			servesAs: claim.RolePlanner, own: planRolePrompt, lease: "architect"},
		{name: "an implementer of the plan", task: ofPlan("porter", stepplan.TypeImplementation), claude: all, byCommand: all,
			servesAs: claim.RoleImplementer, own: planRolePrompt, lease: "implementer"},
		{name: "a reviewer of the plan", task: ofPlan("checker", stepplan.TypeReview), claude: all, byCommand: []claim.Role{claim.RoleReviewer},
			servesAs: claim.RoleReviewer, own: planRolePrompt, lease: "architect"},
		{name: "a tester of the repository", task: dispatch.WorkflowTask{ID: "probe", BlockID: "probe", Role: "prober"}, claude: all,
			byCommand: []claim.Role{claim.RoleTester}, servesAs: claim.RoleTester, roleType: "testing", own: planRolePrompt, lease: "architect"},
		{name: "a retro", task: retro, claude: all, byCommand: []claim.Role{claim.RoleImplementer},
			servesAs: claim.RoleImplementer, roleType: "review", own: "skill://legion-retro", lease: "architect"},
		{name: "today's way: a type of the deployment", task: ofPlan("curator", "curation"), claude: all, byCommand: all, own: planRolePrompt,
			lease: supervise.NoGitHubRoleStep},
		{name: "a designer of the plan", task: ofPlan("drafter", stepplan.TypeDesign), claude: all, byCommand: []claim.Role{claim.RoleArchitect},
			servesAs: claim.RoleArchitect, own: planRolePrompt, lease: "architect"},
		{name: "today's way: a designer where the architect is not set", task: ofPlan("drafter", stepplan.TypeDesign), claude: all,
			byCommand: []claim.Role{claim.RolePlanner}, own: planRolePrompt, lease: "architect"},
		{name: "today's way: a reviewer where only the tester is set", task: ofPlan("checker", stepplan.TypeReview), claude: all,
			byCommand: []claim.Role{claim.RoleTester}, own: planRolePrompt, lease: "architect"},
		{name: "today's way: a retro where only the reviewer is set", task: retro, claude: all, byCommand: []claim.Role{claim.RoleReviewer},
			roleType: "review", own: "skill://legion-retro", lease: "architect"},
		{name: "today's way: a reviewer where no role is set", task: ofPlan("checker", stepplan.TypeReview), claude: all, own: planRolePrompt, lease: "architect"},
		{name: "an implementer of the plan where implementers run on Oh My Pi", task: ofPlan("porter", stepplan.TypeImplementation),
			claude: []claim.Role{claim.RoleTester}, byCommand: []claim.Role{claim.RoleImplementer}, servesAs: claim.RoleImplementer, own: planRolePrompt, lease: "implementer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			role := claim.Role(tc.task.Role)
			launches := planRoleSpecs(t, "s1", tc.claude, tc.byCommand)
			worker := supervise.Claim{Token: mustClaimToken(t, "S1-2", role), Issue: "S1-2", Tree: "S1-1", Role: role}
			task := taskLaunchSpec{Definition: tc.task, Placement: report.Placement{Repository: "acme/widgets"}}
			resolved, _, err := resolvedTaskRole(t.Context(), launches, worker, role, task)
			if err != nil {
				t.Fatal(err)
			}
			way := nextAgentWay(agentPrograms(launches.agentRole, launches.backendFor), launches.runtime, worker.Token, resolved.typeServes)
			task.Way = &way
			spec, err := launches.SpawnSpec(withTaskLaunch(t.Context(), task), worker)
			if err != nil {
				t.Fatal(err)
			}
			program, backend := "", runtime.BackendOmp
			if tc.servesAs != "" {
				program, backend = shimwire.AgentProgramClaudeCode, runtime.BackendClaude
			}
			if tc.servesAs != "" && !slices.Contains(tc.claude, tc.servesAs) {
				program, backend = shimwire.AgentProgramOhMyPi, runtime.BackendOmp
			}
			if spec.ServesAs != tc.servesAs || spec.AgentProgram != program || runtime.Of(spec.Backend) != backend {
				t.Errorf("the start serves as %q with the agent program %q on %s, want %q, %q and %s",
					spec.ServesAs, spec.AgentProgram, runtime.Of(spec.Backend), tc.servesAs, program, backend)
			}
			if spec.RoleType != tc.roleType {
				t.Errorf("the start tells Dispatch the role type %q, want %q", spec.RoleType, tc.roleType)
			}
			// The start's own read of the role names the session's Cipher lease, so the supervisor reads it
			// no second time (supervise.SessionRun.GitHubLeaseRole).
			if spec.GitHubLeaseRole != tc.lease {
				t.Errorf("the start names the GitHub lease role %q, want %q", spec.GitHubLeaseRole, tc.lease)
			}
			text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: spec.Prompt.RolePromptPaths})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text, tc.own) {
				t.Errorf("the role's text lacks its own instructions %q", tc.own)
			}
			if told := strings.Contains(text, "run `dispatch task start` before you act"); told != (program != "") {
				t.Errorf("the role's text tells it to get its task by command: %t, want %t", told, program != "")
			}
			if program != "" && strings.Contains(text, "mcp__legion__legion") {
				t.Error("the role's text names the tool of a plugin that this agent does not have")
			}
		})
	}
}

// A message can start an agent whose task is over. The daemon then reads the role from the repository or
// from a plan that it stored.
func TestAStartWithoutATaskKeepsTheProgramOfAPlansRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		last      claim.Role
		byCommand []claim.Role
		want      claim.Role
	}{
		{name: "after a start by command", last: claim.RoleReviewer, byCommand: claim.RolesByCommand, want: claim.RoleReviewer},
		{name: "after a start on Oh My Pi", byCommand: claim.RolesByCommand},
		{name: "after the setting is taken back", last: claim.RoleReviewer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec, err := planRoleSpecs(t, "s1", claim.RolesByCommand, tc.byCommand).SpawnSpec(t.Context(),
				supervise.Claim{Token: mustClaimToken(t, "S1-2", "checker"), Issue: "S1-2", Tree: "S1-1", Role: "checker",
					SessionRun: supervise.SessionRun{ServesAs: tc.last}})
			if err != nil {
				t.Fatal(err)
			}
			if spec.ServesAs != tc.want || (spec.AgentProgram != "") != (tc.want != "") {
				t.Errorf("the start serves as %q with the agent program %q, want %q", spec.ServesAs, spec.AgentProgram, tc.want)
			}
		})
	}
}

func TestAStartWithoutATaskIsRefusedForARoleThatOnlyItsTaskDefines(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{"scout", "retro"} {
		for _, last := range []claim.Role{"", claim.RoleImplementer} {
			_, err := planRoleSpecs(t, "s1", claim.RolesByCommand, claim.RolesByCommand).SpawnSpec(t.Context(),
				supervise.Claim{Token: mustClaimToken(t, "S1-2", role), Issue: "S1-2", Tree: "S1-1", Role: role,
					SessionRun: supervise.SessionRun{ServesAs: last}})
			if err == nil || !strings.Contains(err.Error(), "does not define the role "+string(role)) {
				t.Errorf("a start of %s without its task after a start as %q: %v, want the refusal that names the role", role, last, err)
			}
		}
	}
}

func TestATaskOfAPlansRoleByCommandSavesItsTextAndTypesNothing(t *testing.T) {
	t.Parallel()
	retro := dispatch.WorkflowTask{ID: generatedRetroTask, BlockID: generatedRetroTask, Role: "retro", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	checker := ofPlan("checker", stepplan.TypeReview)
	checker.Repository, checker.PullRequest = pacedLaunchRepo, pacedLaunchPull
	prober := dispatch.WorkflowTask{ID: "check", BlockID: "check", Role: "prober", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	builder := ofPlan("checker", stepplan.TypeImplementation)
	builder.Repository, builder.PullRequest, builder.Attests = pacedLaunchRepo, pacedLaunchPull, []string{"build"}
	for _, tc := range []struct {
		name     string
		task     dispatch.WorkflowTask
		servesAs claim.Role
		asks     []string
		never    string
	}{
		{name: "a reviewer of the plan", task: checker, servesAs: claim.RoleReviewer, asks: []string{`"verdict"`, `"commit": "` + pacedLaunchHead + `"`}, never: `"body"`},
		{name: "a tester of the repository, whose task has no type", task: prober, servesAs: claim.RoleTester, asks: []string{`"verdict"`, `"commit": "` + pacedLaunchHead + `"`}, never: `"body"`},
		{name: "an implementer of the plan that checks another task", task: builder, servesAs: claim.RoleImplementer,
			asks: []string{`"verdict"`, `"commit": "` + pacedLaunchHead + `"`}, never: `"body"`},
		{name: "a retro", task: retro, servesAs: claim.RoleImplementer, asks: []string{`"rating": 4`, `"rating_reason"`}, never: `"verdict"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newPacedLaunchRig(t, tc.task, func(s *dispatch.WorkflowSnapshot) {
				s.PullRequests = openPullAt(pacedLaunchHead)
				grantOwnTeamPlan(s)
			})
			board := &textSavingDispatch{pacedLaunchDispatch: p.dispatch}
			byCommand := []claim.Role{tc.servesAs}
			p.sup.deps.Specs = planRoleSpecs(t, p.project, claim.RolesByCommand, byCommand)
			p.w.dispatch, p.w.agentProgramOf = board, agentPrograms(func(role claim.Role) bool { return role == tc.servesAs }, onClaudeCode)
			p.deliverSettled()
			p.started(pacedLaunchHead)
			if spec := p.rt.CallsOf("Spawn")[0].Spec; spec.ServesAs != tc.servesAs || spec.AgentProgram != shimwire.AgentProgramClaudeCode {
				t.Fatalf("the task started a process that serves as %q with the agent program %q, want %q by command", spec.ServesAs, spec.AgentProgram, tc.servesAs)
			}
			texts := board.texts()
			if len(texts) != 1 {
				t.Fatalf("the start saved %d texts of its task, want one", len(texts))
			}
			_, section, found := strings.Cut(texts[0], "### Report your result")
			if !found {
				t.Fatalf("the saved text does not say how to report:\n%s", texts[0])
			}
			for _, want := range tc.asks {
				if !strings.Contains(section, want) {
					t.Errorf("the report lacks %s:\n%s", want, section)
				}
			}
			if strings.Contains(section, tc.never) {
				t.Errorf("the report asks for %s, which Dispatch refuses from this role:\n%s", tc.never, section)
			}
			c, found, err := p.st.ReadClaim(t.Context(), p.launch().Claim)
			if err != nil || !found || c.Pending != nil {
				t.Fatalf("the started claim = %+v, found %t, %v, want it without a typed delivery", c, found, err)
			}
			if c.ServedRole() != tc.servesAs {
				t.Errorf("the saved claim serves as %q after the start, want %q for the daemon that reads it after a restart", c.ServedRole(), tc.servesAs)
			}
		})
	}
}

// TestAnAgentOfAPlansRoleGetsItsNextTaskOfABuiltInRoleByCommand gives a planner's task to a worker whose last task ran in a
// role of the plan. The text of a task is for the role that the task starts in.
func TestAnAgentOfAPlansRoleGetsItsNextTaskOfABuiltInRoleByCommand(t *testing.T) {
	t.Parallel()
	const agent = "same-worker"
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "build", BlockID: "build", Role: string(claim.RolePlanner), Agent: agent,
		Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}, func(s *dispatch.WorkflowSnapshot) {
		s.PullRequests = openPullAt(pacedLaunchHead)
		grantOwnTeamPlan(s)
	})
	board := &textSavingDispatch{pacedLaunchDispatch: p.dispatch}
	p.sup.deps.Specs = planRoleSpecs(t, p.project, claim.RolesByCommand, []claim.Role{claim.RolePlanner})
	p.w.dispatch, p.w.agentProgramOf = board, agentPrograms(func(role claim.Role) bool { return role == claim.RolePlanner }, onClaudeCode)
	stored := supervise.Claim{Token: mustClaimToken(t, custodyTestIssue, claim.Role(agent)), Project: p.project, Tree: custodyTestIssue,
		Issue: custodyTestIssue, Role: "prober", State: supervise.StateQueued, Generation: 1}
	if _, err := p.st.PutClaim(p.ctx, stored); err != nil {
		t.Fatal(err)
	}
	if _, err := p.sup.restore(p.ctx, []supervise.Claim{stored}); err != nil {
		t.Fatal(err)
	}
	if err := p.deliver(); err != nil {
		t.Fatalf("start a planner's task on a worker whose last task ran as %s: %v", stored.Role, err)
	}
	spawns := p.rt.CallsOf("Spawn")
	if len(spawns) != 1 || spawns[0].Spec.Role != claim.RolePlanner || spawns[0].Spec.AgentProgram != shimwire.AgentProgramClaudeCode {
		t.Fatalf("the task started %+v, want one planner by command\n%s", spawns, p.logs.String())
	}
	if texts := board.texts(); len(texts) != 1 {
		t.Fatalf("the start saved %d texts of its task, want one", len(texts))
	}
}

func TestAnAcceptanceByAnArchitectByCommandSavesItsText(t *testing.T) {
	t.Parallel()
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "acceptance", BlockID: "acceptance", Role: "acceptance", Agent: "owner",
		Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}, func(s *dispatch.WorkflowSnapshot) {
		s.PullRequests = openPullAt(pacedLaunchHead)
		grantOwnTeamPlan(s)
	})
	board := &textSavingDispatch{pacedLaunchDispatch: p.dispatch}
	p.sup.deps.Specs = planRoleSpecs(t, p.project, claim.RolesByCommand, []claim.Role{claim.RoleArchitect})
	p.w.dispatch, p.w.agentProgramOf = board, agentPrograms(func(role claim.Role) bool { return role == claim.RoleArchitect }, onClaudeCode)
	p.deliverSettled()
	calls := p.rt.CallsOf("Spawn")
	if len(calls) != 1 || calls[0].Spec.Role != claim.RoleArchitect || calls[0].Spec.AgentProgram != shimwire.AgentProgramClaudeCode {
		t.Fatalf("the acceptance started %+v, want one architect by command\n%s", calls, p.logs.String())
	}
	texts := board.texts()
	if len(texts) != 1 || !strings.Contains(texts[0], "### Report your result") || !strings.Contains(texts[0], `"verdict"`) {
		t.Fatalf("the start saved the texts %q, want one that asks for a verdict\n%s", texts, p.logs.String())
	}
}

func TestATaskOfAPlansRoleFollowsWhatTheLauncherOfItsPodCanRun(t *testing.T) {
	t.Parallel()
	task := ofPlan("checker", stepplan.TypeReview)
	task.Repository, task.PullRequest = pacedLaunchRepo, pacedLaunchPull
	for _, tc := range []struct {
		name   string
		living bool
		pod    []string
		starts []string
	}{
		{name: "a launcher that runs the program", pod: []string{newWay}, starts: []string{newWay}},
		{name: "a launcher that is too old", starts: []string{oldWay}},
		{name: "a pod that is new by now, where an agent of the old way lives", living: true, pod: []string{newWay}, starts: []string{oldWay, newWay}},
		{name: "a pod that is still old, where an agent of the old way lives", living: true, starts: []string{oldWay, oldWay}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) {
				s.PullRequests = openPullAt(pacedLaunchHead)
				grantOwnTeamPlan(s)
			})
			board := &textSavingDispatch{pacedLaunchDispatch: p.dispatch}
			reviewers := func(role claim.Role) bool { return role == claim.RoleReviewer }
			runs, pods := newTaskwayRuns(), &launcherPods{Runtime: p.rt, registry: taskway.NewRegistry()}
			runs.serve(taskway.NewAgents(), pods.registry, p.sup.post, p.st, time.Now, quietLogger())
			launches := planRoleSpecs(t, p.project, claim.RolesByCommand, []claim.Role{claim.RoleReviewer})
			launches.runtime, launches.oldPods, launches.agentRun, launches.log = pods, &sync.Map{}, runs.ordered, quietLogger()
			p.sup.deps.Runtime, p.sup.deps.Specs = pods, launches
			p.sup.deps.AgentRun, p.sup.deps.TaskByCommand = runs.ordered, taskByCommand(agentPrograms(reviewers, onClaudeCode), pods, runs)
			p.w.dispatch, p.w.agentRuns, p.w.agentProgramOf = board, runs, agentPrograms(reviewers, onClaudeCode)

			pods.replacePod("pod-old")
			worker, err := claim.AgentToken(p.project, custodyTestIssue, claim.Agent(taskAgentKey(*p.dispatch.snapshot, p.dispatch.snapshot.Attempts[0])))
			if err != nil {
				t.Fatal(err)
			}
			if tc.living {
				if _, err := p.st.OpenTreeLifecycle(t.Context(), p.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
					t.Fatal(err)
				}
				m, _, err := createPinnedForTest(t, p.sup, t.Context(), supervise.Claim{Token: worker, Project: p.project, Issue: custodyTestIssue,
					Tree: custodyTestIssue, Role: "checker", State: supervise.StateQueued})
				if err != nil {
					t.Fatal(err)
				}
				if err := m.StartTaskProcess(t.Context(), "", false, supervise.EndsWithIssue, nil); err != nil {
					t.Fatal(err)
				}
				p.sayReady(worker, m)
			}
			pods.replacePod("pod-now", tc.pod...)
			p.deliverSettled()

			var programs []string
			var last runtime.SpawnSpec
			for _, call := range p.rt.Calls() {
				if call.Method == "Spawn" || call.Method == "Resume" {
					programs, last = append(programs, call.Spec.AgentProgram), call.Spec
				}
			}
			if !slices.Equal(programs, tc.starts) {
				t.Fatalf("the agents of the role started with the programs %q, want %q\n%s", programs, tc.starts, p.logs.String())
			}
			backend, servesAs, texts := runtime.BackendOmp, claim.Role(""), 0
			if last.AgentProgram == newWay {
				backend, servesAs, texts = runtime.BackendClaude, claim.RoleReviewer, 1
			}
			if runtime.Of(last.Backend) != backend || last.ServesAs != servesAs || last.ResumeSessionID != "" && tc.living && texts == 1 {
				t.Errorf("the task's agent runs on %s as %q and resumes %q, want %s, %q and no conversation of another program",
					runtime.Of(last.Backend), last.ServesAs, last.ResumeSessionID, backend, servesAs)
			}
			if got := board.texts(); len(got) != texts {
				t.Errorf("the start saved %d texts of its task, want %d", len(got), texts)
			}
			c, found, err := p.st.ReadClaim(t.Context(), worker)
			if err != nil || !found || texts == 1 && c.Pending != nil || c.ServedRole() != servesAs {
				t.Errorf("the started claim = %+v, found %t, %v, want it to serve as %q, with no typed delivery for an agent by command", c, found, err, servesAs)
			}
		})
	}
}

func TestTheSettingOfAClaimIsTheOneOfTheRoleThatItServesAs(t *testing.T) {
	t.Parallel()
	reviewersByCommand := func(role claim.Role) bool { return role == claim.RoleReviewer }
	for _, tc := range []struct {
		name        string
		programRole func(claim.Role) bool
		role, as    claim.Role
		want        bool
	}{
		{"a role of a plan that serves as the reviewer", reviewersByCommand, "checker", claim.RoleReviewer, true},
		{"a role of a plan that serves as the tester", reviewersByCommand, "checker", claim.RoleTester, false},
		{"a role of a plan on Oh My Pi", reviewersByCommand, "checker", "", false},
		{"the reviewer", reviewersByCommand, claim.RoleReviewer, "", true},
		{"no role by command", nil, "checker", claim.RoleReviewer, false},
	} {
		c := supervise.Claim{Role: tc.role, SessionRun: supervise.SessionRun{ServesAs: tc.as}}
		if got := configuredByCommand(agentPrograms(tc.programRole, onClaudeCode), c); got != tc.want {
			t.Errorf("%s: by command is %t, want %t", tc.name, got, tc.want)
		}
	}
}
