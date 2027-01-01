package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"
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
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), taskway.NewRegistry(), func(claim.Token, supervise.Event) bool { return true },
				&endRecorder{}, time.Now, quietLogger())

			states := t.TempDir()
			state := filepath.Join(states, string(claim.RoleImplementer), "agent")
			leaveAnAgentsFiles(t, state)
			if reports > 0 {
				file := savedReportFile(t, 1, func(saved *launcherwire.SavedReport) { saved.Issue = podUpdateIssue })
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
			if calls := rig.issueReplacements(); len(calls) != 0 {
				t.Fatalf("the pod was replaced %d times past the bound, and Dispatch did not have the report on its disk", len(calls))
			}

			answer, err := json.Marshal(launcherwire.SavedAnswer{Status: http.StatusOK, Body: "{}"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, "saved", savedReportKey+launcherwire.SavedAnswerSuffix), answer, 0o600); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the launcher tells that no report waits", func() bool { return told().Count == 0 })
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
	logs := &syncBuffer{}
	cfg := launcher.Config{Connect: listener.Addr(), Sandbox: pod.name, PodUID: pod.uid, StateHome: states, Stdout: logs, Stderr: logs,
		StopGrace: time.Second, RolesDir: testtmp.Dir(t, filepath.Join("implementer", "private", "launcher.sock")),
		Roles: slices.Sorted(maps.Keys(pod.keys))}
	login, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(login)
	if err != nil {
		t.Fatal(err)
	}
	for role, key := range pod.keys {
		writeRoleFile(t, filepath.Join(cfg.RolesDir, role, launcher.RoleLauncherDir, launcher.LauncherTokenFile), key)
		writeRoleFile(t, filepath.Join(cfg.RolesDir, launcher.RoleBrokerKeysDir, role, cipherclient.RoleKeyFile),
			string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
		writeRoleFile(t, filepath.Join(cfg.RolesDir, launcher.RoleBrokerKeysDir, role, "dispatch-login.json"),
			`{"dispatch_url": "http://127.0.0.1:1", "agent_secrets_url": "http://127.0.0.1:1", "made": "2026-01-01T00:00:00Z"}`)
	}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- launcher.Run(ctx, cfg) }()
	t.Cleanup(func() {
		stop()
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Errorf("the launcher of the pod: %v", err)
		}
		if t.Failed() {
			t.Logf("the launchers wrote:\n%s", logs.String())
		}
	})
	return podWithADisk{Runtime: rig.rt, pods: pods, uid: pod.uid}
}

func writeRoleFile(t *testing.T, file, content string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(content), 0o600)); err != nil {
		t.Fatal(err)
	}
}
