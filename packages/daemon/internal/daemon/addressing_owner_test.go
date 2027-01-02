package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const addressingRoot, addressingChild, addressingGrandchild = "LEGION-1", "LEGION-2", "LEGION-3"

type addressingRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	st      *store.Store
	records record.Store
	s       specs
}

func newAddressingRig(t *testing.T) *addressingRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	for _, member := range []struct{ key, parent string }{{addressingRoot, ""}, {addressingChild, addressingRoot}, {addressingGrandchild, addressingChild}} {
		issue := record.Issue{Key: member.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: addressingRoot,
			Title: member.key, Phase: phase.Planning, Generation: 1, Status: "in_progress"}
		if member.parent != "" {
			issue.Parent = new(member.parent)
		}
		putOutboxIssue(t, pool, records, issue)
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	answers := &workflowRuntime{pool: pool, records: records}
	return &addressingRig{t: t, ctx: ctx, pool: pool, st: st, records: records,
		s: specs{stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners, owner: answers.owningArchitect}}
}

func (r *addressingRig) architect(issue string, state supervise.ClaimState, session string) {
	r.t.Helper()
	c := supervise.Claim{Token: mustClaimToken(r.t, issue, claim.RoleArchitect), Project: "legion", Tree: addressingRoot, Issue: issue,
		Role: claim.RoleArchitect, Generation: 1, State: state, Session: session}
	if session != "" {
		c.SessionFile = "/sessions/" + session + ".jsonl"
	}
	if _, err := r.st.PutClaim(r.ctx, c); err != nil {
		r.t.Fatalf("record the architect claim of %s %s: %v", issue, state, err)
	}
}

func (r *addressingRig) addressing(issue string, role claim.Role) string {
	r.t.Helper()
	spec, err := r.s.SpawnSpec(r.ctx, supervise.Claim{Token: mustClaimToken(r.t, issue, role), Project: "legion", Tree: addressingRoot, Issue: issue, Role: role})
	if err != nil {
		r.t.Fatalf("SpawnSpec of %s's %s: %v", issue, role, err)
	}
	return spec.Prompt.Addressing
}

func roleAddressingTopics(text string) []string {
	var topics []string
	for i, part := range strings.Split(text, "`") {
		if i%2 == 1 && strings.HasPrefix(part, notify.RoleTopicPrefix) {
			topics = append(topics, part)
		}
	}
	return topics
}

func (r *addressingRig) told(issue string, role claim.Role, architect string) {
	r.t.Helper()
	want := []string{
		notify.RoleTopicPrefix + string(mustClaimToken(r.t, issue, role)),
		architectTopic(r.t, architect),
		notify.RoleTopicPrefix + string(claim.ControllerToken("legion")),
	}
	if got := roleAddressingTopics(r.addressing(issue, role)); !slices.Equal(got, want) {
		r.t.Errorf("%s's %s is given role topics %q, want %q", issue, role, got, want)
	}
}

func TestTheAddressingNamesTheIssuesOwnArchitect(t *testing.T) {
	t.Parallel()
	r := newAddressingRig(t)
	const root, child, grandchild = addressingRoot, addressingChild, addressingGrandchild
	r.architect(root, supervise.StateWorking, "")
	r.architect(child, supervise.StateWorking, "")
	r.architect(grandchild, supervise.StateWorking, "")
	r.told(child, claim.RolePlanner, child)
	r.told(child, claim.RoleImplementer, child)
	r.told(child, claim.RoleArchitect, root)
	r.told(grandchild, claim.RoleArchitect, child)
	r.told(root, claim.RolePlanner, root)
	r.told(root, claim.RoleArchitect, root)

	r.architect(grandchild, supervise.StateFailed, "")
	r.told(grandchild, claim.RoleTester, child)

	r.architect(child, supervise.StateFailed, "")
	r.told(child, claim.RolePlanner, root)
	r.told(grandchild, claim.RoleTester, root)
	r.told(child, claim.RoleArchitect, root)
}

func TestNativeTaskBriefsAddressTheRightArchitect(t *testing.T) {
	t.Parallel()
	r := newAddressingRig(t)
	r.architect(addressingRoot, supervise.StateWorking, "")
	r.architect(addressingChild, supervise.StateWorking, "")
	commandComposer, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, commands := range []bool{false, true} {
		s := r.s
		s.backendFor = func(claim.Role) runtime.Backend { return runtime.BackendClaude }
		s.commandPrompts = commandComposer
		if commands {
			s.agentRole = claim.ByCommand
		}
		for _, tc := range []struct {
			role      claim.Role
			task      string
			architect string
		}{
			{role: claim.RoleRetro, task: "generated/retro/1/b-change", architect: addressingRoot},
			{role: claim.RoleMerger, task: "generated/merger/1/b-change", architect: addressingChild},
			{role: claim.RoleTester, task: "check", architect: addressingChild},
			{role: claim.RoleReviewer, task: "review", architect: addressingChild},
		} {
			worker := supervise.Claim{Token: mustClaimToken(t, addressingChild, tc.role),
				Project: "legion", Tree: addressingRoot, Issue: addressingChild, Role: tc.role}
			wantProgram := ""
			if commands {
				wantProgram = shimwire.AgentProgramClaudeCode
			}
			ctx := withTaskLaunch(r.ctx, taskLaunchSpec{
				Definition: dispatch.WorkflowTask{ID: tc.task, BlockID: tc.task, Role: string(tc.role)},
				Way:        &agentWay{program: wantProgram},
			})
			spec, err := s.SpawnSpec(ctx, worker)
			if err != nil {
				t.Fatalf("%s with task commands enabled=%t: %v", tc.role, commands, err)
			}
			if spec.AgentProgram != wantProgram {
				t.Errorf("%s with task commands enabled=%t uses program %q, want %q", tc.role, commands, spec.AgentProgram, wantProgram)
			}
			brief, err := runtime.ComposePrompt(spec.Prompt)
			if err != nil {
				t.Fatalf("compose the %s brief: %v", tc.role, err)
			}
			want := []string{notify.RoleTopicPrefix + string(worker.Token),
				architectTopic(t, tc.architect), notify.RoleTopicPrefix + string(claim.ControllerToken("legion"))}
			_, addressing, _ := strings.Cut(brief, "Legion addressing:")
			if got := roleAddressingTopics(addressing); !slices.Equal(got, want) {
				t.Errorf("%s with task commands enabled=%t was given topics %q, want %q", tc.role, commands, got, want)
			}
			if tc.role == claim.RoleRetro &&
				(!strings.Contains(brief, "skill://legion-retro") || !strings.Contains(brief, "the root architect of your tree is")) {
				t.Errorf("retro with task commands enabled=%t was given the wrong role or recipient description: %q", commands, spec.Prompt.Addressing)
			}
		}
	}
}

func TestTheAddressingPassesOverAChildArchitectWhoseSessionEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		session     string
		startQueued bool
		owner       string
	}{
		{name: "its session ended and no start of it is queued", session: "ses-child", owner: addressingRoot},
		{name: "its session ended and a start of it is queued", session: "ses-child", startQueued: true, owner: addressingChild},
		{name: "it never launched", owner: addressingChild},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newAddressingRig(t)
			r.architect(addressingRoot, supervise.StateReady, "ses-root")
			r.architect(addressingChild, supervise.StateQueued, tc.session)
			if tc.startQueued {
				issue := readIssue(t, r.pool, addressingChild)
				enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
					Generation: issue.GenerationOf("start", claim.RoleArchitect), Task: "plan the child"}, time.Now().Add(time.Hour)))
			}
			r.told(addressingChild, claim.RolePlanner, tc.owner)
			r.told(addressingGrandchild, claim.RoleTester, tc.owner)
			r.told(addressingChild, claim.RoleArchitect, addressingRoot)
		})
	}
}
