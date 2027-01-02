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
func planRoleSpecs(t *testing.T, project string, claude []claim.Role) specs {
	t.Helper()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return specs{stateDir: t.TempDir(), project: project, prompts: composer, appOwners: noAppOwners,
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
	all := claim.LegionRoles
	for _, tc := range []struct {
		name              string
		task              dispatch.WorkflowTask
		claude, byCommand []claim.Role
		servesAs          claim.Role
		roleType          string
		own               string
	}{
		{name: "a planner of the plan", task: ofPlan("scout", stepplan.TypePlanning), claude: all, byCommand: all,
			servesAs: claim.RolePlanner, own: planRolePrompt},
		{name: "an implementer of the plan", task: ofPlan("porter", stepplan.TypeImplementation), claude: all, byCommand: all,
			servesAs: claim.RoleImplementer, own: planRolePrompt},
		{name: "a reviewer of the plan", task: ofPlan("checker", stepplan.TypeReview), claude: all, byCommand: []claim.Role{claim.RoleReviewer},
			servesAs: claim.RoleReviewer, own: planRolePrompt},
		{name: "a tester of the repository", task: dispatch.WorkflowTask{ID: "probe", BlockID: "probe", Role: "prober"}, claude: all,
			byCommand: []claim.Role{claim.RoleTester}, servesAs: claim.RoleTester, roleType: "testing", own: planRolePrompt},
		{name: "a retro", task: retro, claude: all, byCommand: []claim.Role{claim.RoleImplementer},
			servesAs: claim.RoleImplementer, roleType: "review", own: "skill://legion-retro"},
		{name: "today's way: a type of the deployment", task: ofPlan("curator", "curation"), claude: all, byCommand: all, own: planRolePrompt},
		{name: "a designer of the plan", task: ofPlan("drafter", stepplan.TypeDesign), claude: all, byCommand: []claim.Role{claim.RoleArchitect},
			servesAs: claim.RoleArchitect, own: planRolePrompt},
		{name: "today's way: a designer where the architect is not set", task: ofPlan("drafter", stepplan.TypeDesign), claude: all,
			byCommand: []claim.Role{claim.RolePlanner}, own: planRolePrompt},
		{name: "today's way: a reviewer where only the tester is set", task: ofPlan("checker", stepplan.TypeReview), claude: all,
			byCommand: []claim.Role{claim.RoleTester}, own: planRolePrompt},
		{name: "today's way: a retro where only the reviewer is set", task: retro, claude: all, byCommand: []claim.Role{claim.RoleReviewer},
			roleType: "review", own: "skill://legion-retro"},
		{name: "today's way: a reviewer where no role is set", task: ofPlan("checker", stepplan.TypeReview), claude: all, own: planRolePrompt},
		{name: "an implementer of the plan where implementers run on Oh My Pi", task: ofPlan("porter", stepplan.TypeImplementation),
			claude: []claim.Role{claim.RoleTester}, byCommand: []claim.Role{claim.RoleImplementer}, servesAs: claim.RoleImplementer, own: planRolePrompt},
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
		{name: "after a start by command", last: claim.RoleReviewer, byCommand: claim.LegionRoles, want: claim.RoleReviewer},
		{name: "after a start on Oh My Pi", byCommand: claim.LegionRoles},
		{name: "after the setting is taken back", last: claim.RoleReviewer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec, err := planRoleSpecs(t, "s1", claim.LegionRoles, tc.byCommand).SpawnSpec(t.Context(),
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
			_, err := planRoleSpecs(t, "s1", claim.LegionRoles, claim.LegionRoles).SpawnSpec(t.Context(),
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
			p.sup.deps.Specs = planRoleSpecs(t, p.project, claim.LegionRoles, byCommand)
			p.w.dispatch = board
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
	p.sup.deps.Specs = planRoleSpecs(t, p.project, claim.LegionRoles, []claim.Role{claim.RoleArchitect})
	p.w.dispatch = board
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
