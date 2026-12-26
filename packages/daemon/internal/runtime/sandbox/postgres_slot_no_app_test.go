package sandbox

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func keyedReviewerAtADroppedStep(t *testing.T) rigOption {
	t.Helper()
	st := keptPodStore(t)
	ctx := t.Context()
	reviewer, err := claim.NewToken(testProject, testTree, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	_, next := keyRetainedPlan(t, st, record.PlanStep{Role: "reviewer", Type: "review"}, "check", "checker")
	if next[0].Agent != "reviewer" || next[1].Agent != "implementer-2" {
		t.Fatalf("retained/fresh names = %s/%s, want reviewer/implementer-2", next[0].Agent, next[1].Agent)
	}
	check := next[0]
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: reviewer, Project: testProject, Tree: testTree, Issue: testTree,
		Role: claim.Role(check.Role), Generation: 1, State: supervise.StateIdle, SessionAgent: check.PlanAgent().ID()}); err != nil {
		t.Fatalf("store the reviewer's claim at the checker's step: %v", err)
	}
	agents, err := st.PlanAgents(ctx, testProject, testTree)
	if want := map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}; err != nil || !maps.Equal(agents, want) {
		t.Fatalf("the stored plan's agents = %v (%v), want %v: no named slot for the reviewer's retained name", agents, err, want)
	}
	claims, err := st.IssuesClaims(ctx, testProject, []string{testTree})
	if err != nil || len(claims) != 1 || claims[0].Token != reviewer || claims[0].Role != "checker" {
		t.Fatalf("the stored claims of %s = %+v (%v), want the reviewer's alone, at the checker's step", testTree, claims, err)
	}
	return withOptions(func(o *Options) {
		o.Store = storedSlotHolders{&storedPlanSlots{Store: o.Store, plans: st}}
	})
}

type storedSlotHolders struct{ *storedPlanSlots }

func (s storedSlotHolders) IssuesClaims(ctx context.Context, project string, issues []string) ([]supervise.Claim, error) {
	return s.plans.IssuesClaims(ctx, project, issues)
}

func TestABuildWritesTheSlotOfAClaimWhoseRoleNamesNoAppAsOneNoClaimRunsIn(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	reviewer := claim.Token("legion-legion-legion-208-reviewer")
	first, second := "first", "second"
	tokens := generationTokens{refusingOwnerTokens: refusingOwnerTokens{refuse: new(atomic.Bool)}}
	tokens.lease.Store(&first)
	logs := &lockedLog{}
	g := newRig(t, nil,
		withOptions(func(o *Options) { o.Log = slog.New(slog.NewTextHandler(logs, nil)) }),
		withProjectTokens(&tokens))
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{Token: reviewer, Project: testProject, Issue: testTree, Role: checker, Generation: 1})
	g.store.mu.Unlock()
	name := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree)).Sandbox.Name
	const initialReview = "ghs_review_first_sjawhar"
	if got := slotHostsToken(t, g, name, claim.RoleReviewer); got != initialReview {
		t.Fatalf("the build wrote %q into the reviewer slot, want %q", got, initialReview)
	}

	tokens.lease.Store(&second)
	g.r.refreshGitHubCredentials(g.ctx)
	if failed := linesHolding(logs.String(), "github credential refresh failed"); len(failed) > 0 {
		t.Errorf("the tick logged %q, want no refusal for the dropped role", failed)
	}
	if got := slotHostsToken(t, g, name, claim.RoleReviewer); got != initialReview {
		t.Errorf("the tick left %q in the reviewer slot, want the build's %q", got, initialReview)
	}
	if got := slotHostsToken(t, g, name, claim.RoleImplementer); got != "ghs_implement_second_sjawhar" {
		t.Errorf("the tick left %q in the implementer slot, want the new implement lease", got)
	}

	t.Run("the reviewer's slot, whose keyed claim is stored at a step of the dropped checker", func(t *testing.T) {
		keyedTokens := generationTokens{refusingOwnerTokens: refusingOwnerTokens{refuse: new(atomic.Bool)}}
		keyedTokens.lease.Store(&first)
		keyedRig := newRig(t, nil, withProjectTokens(&keyedTokens), keyedReviewerAtADroppedStep(t))
		keyedName := keyedRig.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree)).Sandbox.Name
		if built, want := templateRoles(keyedRig.sandbox(keyedName)), append(slices.Clone(claim.Roles), "implementer-2"); !slices.Equal(built, want) {
			t.Errorf("the pod's template binds the slots %v, want %v: the reviewer's own slot, the plan's implementer-2 and no checker", built, want)
		}
		if got := slotHostsToken(t, keyedRig, keyedName, claim.RoleReviewer); got != initialReview {
			t.Errorf("the build wrote %q into the reviewer slot, want the review App's %q, as into a slot no claim runs in", got, initialReview)
		}
		if launched := keyedRig.secret(roleSecretName(keyedName, claim.RoleReviewer)).Annotations[launchedRoleAnnotation]; launched != "" {
			t.Errorf("the reviewer slot's Secret records the launch %q, want none", launched)
		}
		for _, slot := range []claim.Role{claim.RoleImplementer, "implementer-2"} {
			if got := slotHostsToken(t, keyedRig, keyedName, slot); got != "ghs_implement_first_sjawhar" {
				t.Errorf("the build wrote %q into the %s slot, want the implement App's lease", got, slot)
			}
		}
		if secret := keyedRig.secret(roleSecretName(keyedName, checker)); secret != nil {
			t.Errorf("the Sandbox owns the Secret %s, of a checker slot", secret.Name)
		}
	})
}

func TestALaunchOfAClaimWhoseRoleNamesNoAppIsRefusedNamingTheRole(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	for _, keyed := range []bool{false, true} {
		name := "the claim alone"
		if keyed {
			name = "the claim stored as a key's at the checker's step, under its plan"
		}
		t.Run(name, func(t *testing.T) {
			reviewer, err := claim.NewToken(testProject, testTree, claim.RoleReviewer)
			if err != nil {
				t.Fatal(err)
			}
			var options []rigOption
			if keyed {
				options = append(options, keyedReviewerAtADroppedStep(t))
			}
			g := droppedCheckerRig(t, options...)
			g.launcher(reviewer)
			_, err = g.r.Spawn(g.ctx, testSpec(t, reviewer, checker, testTree))
			if want := "write the github credential for reviewer: the role checker is none of Legion's"; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Spawn of %s as the checker = %v, want it refused at the reviewer's own slot, naming the role checker: %q", reviewer, err, want)
			}
			if secret := g.secret(roleSecretName(SandboxName(reviewer), claim.RoleReviewer)); secret != nil {
				owner := string(secret.Data[GitHubDefaultKey])
				t.Errorf("the refused launch wrote the Secret %s, its %s hosts.yml holding %q", secret.Name, owner, hostsTokens(t, secret, owner)[owner])
			}
			if got := commandsOf(g.sent(reviewer)); got != "" {
				t.Errorf("the refused launch sent the reviewer's launcher %q, want nothing", got)
			}
		})
	}
}

func TestALaunchOfAClaimWhoseRoleNamesNoAppIntoAKeptPodIsRefusedBeforeAnyStart(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	keyedPlan := keyedReviewerAtADroppedStep(t)
	for _, keyed := range []bool{false, true} {
		name := "a pod built while no plan defined the checker lacks the role"
		if keyed {
			name += " of the reviewer's claim, stored as a key's at the checker's step under its plan"
		}
		t.Run(name, func(t *testing.T) {
			reviewer, err := claim.NewToken(testProject, testTree, claim.RoleReviewer)
			if err != nil {
				t.Fatal(err)
			}
			var options []rigOption
			if keyed {
				options = append(options, keyedPlan)
			}
			g := droppedCheckerRig(t, options...)
			kept := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
			g.launcher(reviewer)
			_, err = g.r.Spawn(g.ctx, testSpec(t, reviewer, checker, testTree))
			if err == nil || !strings.Contains(err.Error(), "was built without checker, the role of its step") {
				t.Fatalf("Spawn of %s as the checker into the kept pod = %v, want it refused because the pod lacks the checker", reviewer, err)
			}
			if got := commandsOf(g.sent(reviewer)); got != "" {
				t.Fatalf("the refused launch sent the reviewer's launcher %q, want nothing", got)
			}
			loc, err := g.r.Spawn(g.ctx, testSpec(t, reviewer, claim.RoleReviewer, testTree))
			if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != kept.Sandbox.PodUID {
				t.Fatalf("the control, Spawn of %s as the reviewer = %+v, %v, want it started in the kept pod %s", reviewer, loc.Sandbox, err, kept.Sandbox.PodUID)
			}
			if got := commandsOf(g.sent(reviewer)); got != "start 1" {
				t.Errorf("the control sent the reviewer's launcher %q, want start 1", got)
			}
		})
	}
	const noAppRefusal = "write its slot's github credential: the role checker is none of Legion's"
	for _, keyed := range []bool{false, true} {
		for _, tc := range []struct {
			name    string
			defines bool
			waits   bool
			refusal string
		}{
			{name: "the launcher waiting for no credential, the checker dropped", refusal: noAppRefusal},
			{name: "its control, the checker still defined, the launcher waiting for no credential", defines: true},
			{name: "the launcher waiting for its credential, the checker dropped", waits: true, refusal: noAppRefusal},
			{name: "its control, the checker still defined, the launcher waiting for its credential", defines: true, waits: true},
		} {
			name := tc.name
			if keyed {
				name += ", for the reviewer's claim stored as a key's at the checker's step under its plan"
			}
			t.Run(name, func(t *testing.T) {
				p := &switchedPlan{}
				p.defines.Store(true)
				agent := checker
				options := []rigOption{withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, p.planned)}
				if keyed {
					agent = claim.RoleReviewer
					options = append(options, keyedPlan)
				} else {
					options = append(options, withPlanAgents(map[claim.Agent]claim.Role{"checker": checker}))
				}
				token, err := claim.NewToken(testProject, testTree, agent)
				if err != nil {
					t.Fatal(err)
				}
				g := newRig(t, nil, options...)
				loc := g.spawn(checkerSpec(t, token))
				p.defines.Store(tc.defines)
				restarted := secondRuntime(t, g, func(o *Options) {
					*o = g.opts
					withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, p.planned)(g, o)
				})()
				launcher := redialWaiting(t, g, token, 0, false, tc.waits)
				again, err := restarted.Spawn(g.ctx, nextGeneration(checkerSpec(t, token), 2))
				if tc.refusal == "" {
					if err != nil || again.Sandbox == nil || again.Sandbox.PodUID != loc.Sandbox.PodUID {
						t.Fatalf("Spawn of generation 2 as the checker = %+v, %v, want it started in the kept pod %s", again.Sandbox, err, loc.Sandbox.PodUID)
					}
					if got := launcher.commands(); got != "start 2" {
						t.Errorf("the launcher of %s received %q, want start 2", token, got)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("Spawn of generation 2 as the checker = %v, want it refused with %q", err, tc.refusal)
				}
				if got := launcher.commands(); got != "" {
					t.Errorf("the refused launch sent the launcher of %s %q, want nothing", token, got)
				}
			})
		}
	}
}

func keyRetainedPlan(t *testing.T, st *store.Store, first record.PlanStep, laterTask, laterRole string) (record.PlanVersion, []record.PlanStep) {
	t.Helper()
	records := record.NewStore()
	ctx := t.Context()
	architect, err := claim.NewToken(testProject, testTree, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	version := record.PlanVersion{Issue: testTree, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
		Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: rigNow}
	var next []record.PlanStep
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		original := record.PlanTask{Issue: testTree, Generation: 1, Task: "original", PlanVersion: 1,
			BlockText: "Original work.", State: record.TaskWaiting}
		earlier := record.NameAgents(nil, nil, nil, []record.PlanStep{
			{Issue: testTree, Generation: 1, Task: original.Task, Position: 1, Role: first.Role, Type: first.Type, AgentKey: "k"},
			{Issue: testTree, Generation: 1, Task: original.Task, Position: 2, Role: "implementer", Type: "implementation", AgentKey: "retired"},
		})
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{original}, earlier); err != nil {
			return err
		}
		held, err := records.KeyNames(ctx, tx, testTree)
		if err != nil {
			return err
		}
		if err := records.DeleteTasks(ctx, tx, testTree, 1, []string{original.Task}); err != nil {
			return err
		}
		next = record.NameAgents(nil, held, nil, []record.PlanStep{
			{Issue: testTree, Generation: 1, Task: laterTask, Position: 1, Role: laterRole, Type: "testing", AgentKey: "k"},
			{Issue: testTree, Generation: 1, Task: "work", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "work"},
		})
		version.Version = 2
		return records.PutPlan(ctx, tx, version, []record.PlanTask{
			{Issue: testTree, Generation: 1, Task: laterTask, PlanVersion: 2, BlockText: "Take k's later step.", State: record.TaskWaiting},
			{Issue: testTree, Generation: 1, Task: "work", PlanVersion: 2, BlockText: "Implement it.", State: record.TaskWaiting},
		}, next)
	}); err != nil {
		t.Fatalf("store the keyed plan: %v", err)
	}
	return version, next
}

type storedPlanSlots struct {
	Store
	plans *store.Store
}

func (s *storedPlanSlots) PlanAgents(ctx context.Context, project, issue string) (map[claim.Agent]claim.Role, error) {
	return s.plans.PlanAgents(ctx, project, issue)
}
