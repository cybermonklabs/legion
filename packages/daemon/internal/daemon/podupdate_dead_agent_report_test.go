package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

type podWithADisk struct {
	*fake.Runtime
	pods *sandbox.Runtime
	uid  string
}

func (p podWithADisk) UnsentReports(issue, _ string) runtime.UnsentReports {
	return p.pods.UnsentReports(issue, p.uid)
}

func TestAPodUpdateWaitsUntilTheReportOfADeadAgentReachedDispatch(t *testing.T) {
	t.Parallel()
	for name, reports := range map[string]int{"with a report on its disk": 1, "without a report": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := podlessBreakingRound(t)
			role := rig.tokens[claim.RoleImplementer]
			launched := store.SavedTaskLaunch{Claim: role, Session: "ses-1"}
			launched.Issue, launched.Task, launched.Attempt, launched.Launch = podUpdateIssue, "build", custodyTestAttempt, 1
			board := &reportingDispatch{away: true, counted: map[uint64]*report.Receipt{}, secondDeathDispatch: &secondDeathDispatch{}}
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), taskway.NewRegistry(), func(claim.Token, supervise.Event) bool { return true },
				&endRecorder{}, time.Now, quietLogger())
			runs.sends(savedReports{launches: recordedLaunches{launches: []store.SavedTaskLaunch{launched}}, dispatch: board, log: quietLogger(), now: time.Now,
				tellArchitect: func(context.Context, string, string, string) error { return nil }})

			states := t.TempDir()
			state := filepath.Join(states, string(claim.RoleImplementer), "agent")
			leaveAnAgentsFiles(t, state)
			if reports > 0 {
				file := savedReportFile(t, func(saved *launcherwire.SavedReport) { saved.Issue, saved.Launch = podUpdateIssue, 1 })
				if err := os.WriteFile(filepath.Join(state, "saved", savedReportKey+launcherwire.SavedRequestSuffix), file, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			pod := podOfRealLaunchers(t, rig, runs, states)
			rig.s.runtime = pod
			told := func() runtime.UnsentReports { return pod.UnsentReports(podUpdateIssue, podUpdatePod) }
			testwait.Eventually(t, "each launcher of the pod tells its reports", func() bool { return len(told().Unknown) == 0 })

			if reports == 0 {
				rig.sweepsSettled(1)
				if calls := rig.issueReplacements(); len(calls) != 1 {
					t.Fatalf("no report waits on the disk, and the pod was replaced %d times, want once", len(calls))
				}
				return
			}
			rig.clockAt(podUpdateBound.Add(time.Minute))
			rig.sweepsSettled(2)
			testwait.Eventually(t, "a try to send the report without an agent", func() bool { return board.tries() > 0 })
			rig.sweepsSettled(1)
			if calls := rig.issueReplacements(); len(calls) != 0 {
				t.Fatalf("the pod was replaced %d times past the bound, and Dispatch did not have the report on its disk", len(calls))
			}

			board.comesBack()
			testwait.Eventually(t, "the launcher tells that no report waits", func() bool { return told().Count == 0 })
			if got, want := board.seen(), []string{"report of launch 1: applied"}; !slices.Equal(got, want) {
				t.Errorf("Dispatch got %q, want %q", got, want)
			}
			rig.sweepsSettled(1)
			if calls := rig.issueReplacements(); len(calls) != 1 {
				t.Fatalf("Dispatch has the report, and the pod was replaced %d times, want once", len(calls))
			}
		})
	}
}

func leaveAnAgentsFiles(t *testing.T, state string) {
	t.Helper()
	for _, name := range []string{"journal", "saved"} {
		if err := os.MkdirAll(filepath.Join(state, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	kept, err := journal.Open(filepath.Join(state, "journal"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := kept.NewRun(shimwire.GenerationDir(1)); err != nil {
		t.Fatal(err)
	}
	if err := kept.SetConversation(journal.Conversation{ID: "ses-1", Directory: state}); err != nil {
		t.Fatal(err)
	}
	if err := kept.Close(); err != nil {
		t.Fatal(err)
	}
}

func podOfRealLaunchers(t *testing.T, rig *podUpdateRig, runs *taskwayRuns, states string) podWithADisk {
	t.Helper()
	cluster := newIssueSandboxAPI()
	opts := issueSandboxOptions(t, rig.st, quietLogger())
	opts.AgentRuns = runs
	pods, err := sandbox.New(t.Context(), sandboxRESTConfig(cluster.serve(t)), opts)
	if err != nil {
		t.Fatal(err)
	}
	type readyPod struct {
		name, uid string
		keys      map[string]string
	}
	ready := make(chan readyPod, 1)
	first, firstEnds := context.WithCancel(t.Context())
	defer firstEnds()
	cluster.onPodReady = func(pod, uid string, keys map[string]string) {
		if key := keys[string(claim.RoleImplementer)]; key != "" {
			ready <- readyPod{pod, uid, keys}
			go func() { _ = readImplementerOrder(first, pods, pod, uid, key, make(chan shimwire.LauncherStart, 1)) }()
		}
	}
	cluster.run(t)
	text := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(text, []byte("You implement."), 0o600); err != nil {
		t.Fatal(err)
	}
	token := rig.tokens[claim.RoleImplementer]
	if _, err := pods.Spawn(t.Context(), runtime.SpawnSpec{Claim: token, Project: podUpdateProject, Tree: podUpdateIssue, Issue: podUpdateIssue,
		Role: claim.RoleImplementer, Generation: 1, BootToken: "boot", Prompt: runtime.PromptParts{RolePromptPaths: []string{text}},
		Repository: ghrepo.MustParse(podUpdateRepo), DefaultBranch: "main", PhaseCommits: builtinCommits(claim.RoleImplementer)}); err != nil {
		t.Fatal(err)
	}
	firstEnds()
	pod := testwait.Receive(t, "the pod of the issue", ready)

	listener, err := stream.Listen(t.Context(), "tcp://127.0.0.1:0", func(string) (claim.Token, uint64, bool, bool, error) { return "", 0, false, false, nil },
		stream.Options{RPCTimeout: 10 * time.Second, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetLauncherResolver(pods.LauncherResolver())
	private := testtmp.Dir(t, filepath.Join("implementer-private", "launcher.sock"))
	logs := &syncBuffer{}
	ctx, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	for role, key := range pod.keys {
		cfg := launcher.Config{Connect: listener.Addr(), Token: key, Sandbox: pod.name, Role: role, PodUID: pod.uid, StateHome: states,
			PrivateDir: filepath.Join(private, role), GHDir: filepath.Join(private, role+"-gh"), Stdout: logs, Stderr: logs, StopGrace: time.Second}
		for _, dir := range []string{cfg.PrivateDir, cfg.GHDir} {
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		running.Go(func() {
			if err := launcher.Run(ctx, cfg); err != nil && ctx.Err() == nil {
				t.Errorf("the launcher of the %s: %v", role, err)
			}
		})
	}
	t.Cleanup(func() {
		stop()
		running.Wait()
		if t.Failed() {
			t.Logf("the launchers wrote:\n%s", logs.String())
		}
	})
	return podWithADisk{Runtime: rig.rt, pods: pods, uid: pod.uid}
}
