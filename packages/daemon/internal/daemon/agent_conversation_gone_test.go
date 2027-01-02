package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// If this regresses, an implementer on Oh My Pi whose conversation the session database does not have goes on
// in a new, empty conversation that nobody asked for.
func TestOnlyAnOperatorReplacesAnOhMyPiConversationThatTheLauncherDoesNotFind(t *testing.T) {
	t.Parallel()
	const conversation, launches = "01a2c97f-6971-7421-a771-a933065b12fb", 4
	ctx := t.Context()
	composer, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	cluster := newIssueSandboxAPI()
	var pods *sandbox.Runtime
	rig := newQueuedSessionRig(t, nil, func(sup *supervisor, trees *store.Store, implementer *supervise.Claim) {
		onTheClaimsStore(sup, trees, true)
		runs := newTaskwayRuns()
		runs.serve(taskway.NewAgents(), taskway.NewRegistry(), func(claim.Token, supervise.Event) bool { return true },
			&endRecorder{}, time.Now, quietLogger())
		opts := issueSandboxOptions(t, trees, quietLogger())
		opts.AgentRuns = runs
		if pods, err = sandbox.New(ctx, sandboxRESTConfig(cluster.serve(t)), opts); err != nil {
			t.Fatal(err)
		}
		sup.deps.Runtime, sup.deps.Limits.LaunchFailures = pods, launches
		sup.deps.Specs = specs{stateDir: t.TempDir(), project: "legion", prompts: composer, commandPrompts: composer, appOwners: noAppOwners,
			agentRole:  func(role claim.Role) bool { return role == claim.RoleImplementer },
			backendFor: func(claim.Role) runtime.Backend { return runtime.BackendOmp },
			repository: func(context.Context, string) (launchRepository, error) {
				return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
			}}
		implementer.Session, implementer.SessionRun.Backend = conversation, runtime.BackendOmp
	})

	var mu sync.Mutex
	var orders []string
	ordered := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(orders)
	}
	cluster.onPodReady = func(pod, uid string, roles map[string]string) {
		key := roles[string(claim.RoleImplementer)]
		if key == "" {
			return
		}
		go func() {
			_ = serveImplementerLauncher(ctx, pods, pod, uid, key, func(start shimwire.LauncherStart, write *shimwire.Writer) error {
				wanted := "no order of an agent"
				if start.Agent != nil {
					wanted = start.Agent.Program + " " + start.Agent.Conversation
				}
				mu.Lock()
				orders = append(orders, wanted)
				mu.Unlock()
				frames := []shimwire.Frame{
					shimwire.LauncherStartResult{ID: start.ID, OK: true, RunningGeneration: start.Generation},
					shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: start.Generation, PID: 1}},
				}
				if strings.HasSuffix(wanted, conversation) {
					frames = append(frames, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{
						Generation: start.Generation, Code: shimwire.LauncherExitConversationUnknown, ScopeEnded: true}})
				}
				for _, frame := range frames {
					if err := write.WriteFrame(frame); err != nil {
						return err
					}
				}
				return nil
			})
		}()
	}
	cluster.run(t)
	observations, err := pods.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for seen := range observations {
			rig.sup.post(seen.Locator.Claim, supervise.RuntimeObservation{Observation: seen})
		}
	}()

	loaded, opened := shimwire.AgentProgramOhMyPi+" "+conversation, shimwire.AgentProgramOhMyPi+" "
	rig.must(supervise.RequestSpawn{Claim: rig.implementer})
	testwait.Eventually(t, "the launches of the implementer to run out, or a new conversation", func() bool {
		return supervise.IsGone(rig.machine.Claim().State) || slices.Contains(ordered(), opened)
	})
	if got := ordered(); !slices.Equal(got, []string{loaded}) {
		t.Fatalf("with no request of an operator, the launcher got the orders %q, want only %q: a conversation that it does not find gets no new one in its place", got, loaded)
	}
	got := rig.machine.Claim()
	if got.State != supervise.StateExhausted || got.Generation != launches || got.Session != conversation || got.Abandoned.Session != "" {
		t.Fatalf("the implementer is %s after launch %d, on the conversation %q with %q abandoned, want it exhausted after launch %d and still on %q",
			got.State, got.Generation, got.Session, got.Abandoned.Session, launches, conversation)
	}
	for _, want := range []string{conversation, "legion claims retry --claim " + string(rig.implementer) + " --fresh-session"} {
		if !strings.Contains(got.Failure, want) {
			t.Errorf("the claim failed with %q, which does not name %q", got.Failure, want)
		}
	}

	retry := "/legion/v1/operator/claims/" + string(rig.implementer) + "/retry"
	if answer := rig.operator(http.MethodPost, retry, api.RetryRequest{FreshSession: true}); answer.Code != http.StatusAccepted {
		t.Fatalf("retry --fresh-session of the implementer = %d, want 202; body %s", answer.Code, answer.Body)
	}
	for range 3 {
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run what the retry queued: %v", err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
	if got := ordered(); !slices.Equal(got, []string{loaded, opened}) {
		t.Fatalf("after retry --fresh-session the launcher got the orders %q, want %q and then a new conversation, %q", got, loaded, opened)
	}
	if got := rig.machine.Claim(); got.State != supervise.StateLaunching || got.Session != "" || got.Abandoned.Session != conversation {
		t.Fatalf("after retry --fresh-session the implementer is %s on the conversation %q with %q abandoned, want it launching on none with %q abandoned",
			got.State, got.Session, got.Abandoned.Session, conversation)
	}
}
