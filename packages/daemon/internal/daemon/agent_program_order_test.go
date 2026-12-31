package daemon

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTheDaemonsBuiltinImplementerSpecMakesAValidAgentOrder(t *testing.T) {
	t.Parallel()
	_, _, start, _ := startBuiltinImplementerOrder(t, 0, nil)
	if err := start.frame.Validate(); err != nil {
		t.Fatalf("the generated spec's order was refused: %v", err)
	}
	if start.frame.Agent == nil || start.frame.Agent.RoleType != "implementer" {
		t.Fatalf("the generated spec's agent order = %+v, want implementer", start.frame.Agent)
	}
}

func TestOnlyNewCurrentLauncherReceiptsReportProviderCapacity(t *testing.T) {
	t.Parallel()
	type refusal struct {
		claim    string
		status   int
		at       time.Time
		received time.Time
	}
	refusals := make(chan refusal, 8)
	st, token, start, answers := startBuiltinImplementerOrder(t, 7, func(claim string, status int, at, received time.Time) {
		refusals <- refusal{claim, status, at, received}
	})
	generation := start.frame.Generation
	if generation < 2 {
		t.Fatalf("the rig ordered generation %d, want at least 2 to send a valid older generation", generation)
	}
	const session = "current-conversation"
	if err := start.write.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{
		Generation: generation, PID: 42, Agent: &shimwire.LauncherAgent{Session: session, Conversation: session},
	}}); err != nil {
		t.Fatal(err)
	}
	endedAt := time.Unix(1700000000, 0).UTC()
	for _, tc := range []struct {
		id         string
		generation uint64
		session    string
		turn       string
		number     uint64
		code       string
		provider   bool
		want       int
		kept       string
	}{
		{"terminal-429", generation, session, "turn-1", 1, "429", true, 429, "429"},
		{"replay-with-another-id", generation, session, "turn-1", 1, "529", true, 0, "429"},
		{"terminal-529", generation, session, "turn-2", 2, "529", true, 529, "529"},
		{"old-generation", generation - 1, session, "turn-3", 3, "429", true, 0, "429"},
		{"old-conversation", generation, "earlier-conversation", "turn-4", 1, "529", true, 0, "529"},
		{"legacy-unqualified-code", generation, session, "turn-5", 5, "429", false, 0, "429"},
		{"capacity-label", generation, session, "turn-6", 6, "rate_limit", false, 0, "rate_limit"},
		{"other-http-status", generation, session, "turn-7", 7, "503", true, 0, "503"},
		{"noncanonical-provider-code", generation, session, "turn-8", 8, "0429", true, 0, "0429"},
	} {
		marker := ""
		if tc.provider {
			marker = `,"providerCode":true`
		}
		turnError := fmt.Sprintf(`{"code":%q,"message":"provider fixture"%s}`, tc.code, marker)
		switch tc.id {
		case "legacy-unqualified-code":
			if captured := os.Getenv("LEGION_TEST_LEGACY_TURN_ERROR"); captured != "" {
				turnError = captured
			}
		case "terminal-429":
			if captured := os.Getenv("LEGION_TEST_TERMINAL_TURN_ERROR"); captured != "" {
				turnError = captured
			}
		}
		line := fmt.Sprintf(`{"type":"launcher_turn_ended","id":%q,"generation":%d,"session":%q,"end":{"turn":%q,"number":%d,"reason":"failed","at":%q,"error":%s}}`,
			tc.id, tc.generation, tc.session, tc.turn, tc.number, endedAt.Format(time.RFC3339), turnError)
		if err := start.write.WriteLine([]byte(line)); err != nil {
			t.Fatalf("write %s: %v", tc.id, err)
		}
		answer := testwait.Receive(t, "the launcher's turn-end receipt", answers)
		if answer.ID != tc.id || answer.Error != "" {
			t.Fatalf("%s answered %+v, want an acknowledgement for %q", tc.id, answer, tc.id)
		}
		select {
		case got := <-refusals:
			if tc.want == 0 || got.claim != string(token) || got.status != tc.want || !got.at.Equal(endedAt) || got.received.IsZero() {
				t.Errorf("%s reported %+v, want status %d for %s at %s (zero means no report)", tc.id, got, tc.want, token, endedAt)
			}
		default:
			if tc.want != 0 {
				t.Errorf("%s reported nothing, want HTTP %d", tc.id, tc.want)
			}
		}
		var rows int
		var code string
		var provider bool
		if err := st.Pool().QueryRow(t.Context(), `select count(*), coalesce(max(record->'error'->>'code'), ''),
				coalesce(bool_or(record->'error'->>'providerCode' = 'true'), false)
			from taskway_turn_ends where session = $1 and turn = $2 and claim_token = $3`, tc.session, tc.turn, token).
			Scan(&rows, &code, &provider); err != nil || rows != 1 || code != tc.kept || provider != tc.provider {
			t.Errorf("%s stored %d rows with code %q, provider code %t, error %v; want one row with code %q and provider code %t",
				tc.id, rows, code, provider, err, tc.kept, tc.provider)
		}
	}
}

type implementerLauncherStart struct {
	frame shimwire.LauncherStart
	write *shimwire.Writer
}

func startBuiltinImplementerOrder(t *testing.T, generation uint64, capacity func(string, int, time.Time, time.Time)) (*store.Store, claim.Token, implementerLauncherStart, <-chan shimwire.LauncherTurnEndedAnswer) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	composer, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	rig.sup.store, rig.sup.deps.Store = st, st
	rig.sup.deps.Specs = specs{stateDir: t.TempDir(), project: rig.project, prompts: composer, commandPrompts: composer,
		appOwners: noAppOwners, agentRole: func(role claim.Role) bool { return role == claim.RoleImplementer },
		backendFor: func(claim.Role) runtime.Backend { return runtime.BackendClaude },
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		}}
	token := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	life, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	startCtx := withTaskLaunch(ctx, taskLaunchSpec{Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"},
		Placement: report.Placement{Repository: "acme/widgets"}})
	machine, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: token, Project: rig.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: life.Epoch, Role: claim.RoleImplementer, Generation: generation, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(startCtx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	calls := rig.rt.CallsOf("Spawn")
	if len(calls) != 1 {
		t.Fatalf("the daemon made %d spawn calls, want one", len(calls))
	}
	spec := calls[0].Spec
	if spec.AgentProgram != shimwire.AgentProgramClaudeCode || spec.RoleType != "" {
		t.Fatalf("the built-in implementer's actual spec = %+v, want the agent program and the unfilled Dispatch role type", spec)
	}
	cluster := newIssueSandboxAPI()
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), taskway.NewRegistry(), func(claim.Token, supervise.Event) bool { return true },
		st, time.Now, quietLogger())
	if capacity != nil {
		runs.reportCapacityRefusals(capacity)
	}
	opts := issueSandboxOptions(t, st, quietLogger())
	opts.AgentRuns = runs
	pods, err := sandbox.New(ctx, sandboxRESTConfig(cluster.serve(t)), opts)
	if err != nil {
		t.Fatal(err)
	}
	starts := make(chan implementerLauncherStart, 1)
	answers := make(chan shimwire.LauncherTurnEndedAnswer, 1)
	peerErrors := make(chan error, 1)
	cluster.onPodReady = func(pod, uid string, roles map[string]string) {
		if key := roles[string(claim.RoleImplementer)]; key != "" {
			go func() { peerErrors <- readImplementerOrder(ctx, pods, pod, uid, key, starts, answers) }()
		}
	}
	cluster.run(t)
	if _, err := pods.Spawn(startCtx, spec); err != nil {
		select {
		case peerErr := <-peerErrors:
			t.Fatalf("the generated spec's sandbox launch: %v; launcher: %v", err, peerErr)
		default:
			t.Fatal(err)
		}
	}
	start := testwait.Receive(t, "the daemon's built-in implementer order", starts)
	cluster.requireServed(t)
	return st, token, start, answers
}

func readImplementerOrder(ctx context.Context, pods *sandbox.Runtime, pod, uid, key string, starts chan<- implementerLauncherStart, answers chan<- shimwire.LauncherTurnEndedAnswer) error {
	hello := shimwire.LauncherHello{Sandbox: pod, PodUID: uid, Role: "implementer", Token: key, LauncherID: "spec-order-test",
		AgentPrograms: []string{shimwire.AgentProgramClaudeCode}}
	var handler interface {
		ServeLauncher(net.Conn, *bufio.Reader, *shimwire.Writer)
	}
	var reason string
	for handler == nil {
		handler, _, reason = pods.LauncherResolver()(hello)
		if handler != nil {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("launcher hello refused: %s: %w", reason, ctx.Err())
		case <-time.After(testwait.Poll):
		}
	}
	server, peer := net.Pipe()
	defer server.Close()
	defer peer.Close()
	stop := context.AfterFunc(ctx, func() { _ = peer.Close() })
	defer stop()
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	write := shimwire.NewWriter(peer)
	if err := write.WriteFrame(shimwire.LauncherState{}); err != nil {
		return err
	}
	read := shimwire.NewReader(peer)
	for {
		line, err := read.ReadLine()
		if err != nil {
			return err
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return err
		}
		switch command := frame.(type) {
		case shimwire.LauncherStart:
			if err := command.Validate(); err != nil {
				return err
			}
			if err := write.WriteFrame(shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: command.Generation}); err != nil {
				return err
			}
			starts <- implementerLauncherStart{frame: command, write: write}
		case shimwire.LauncherTurnEndedAnswer:
			answers <- command
		case shimwire.LauncherRefreshGitHub:
			if err := write.WriteFrame(shimwire.LauncherRefreshGitHubResult{ID: command.ID, OK: true}); err != nil {
				return err
			}
		case shimwire.LauncherLeakCheck:
			if err := write.WriteFrame(shimwire.LauncherLeakCheckResult{ID: command.ID, Index: command.Index, OK: true, Installed: true}); err != nil {
				return err
			}
		case shimwire.LauncherStop:
			if err := write.WriteFrame(shimwire.LauncherStopResult{ID: command.ID, OK: true}); err != nil {
				return err
			}
		}
	}
}
