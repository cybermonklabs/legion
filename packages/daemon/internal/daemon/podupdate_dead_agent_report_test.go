package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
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
	pods      *sandbox.Runtime
	cluster   *issueSandboxAPI
	name, uid string
	evictions chan reportRoundEviction
}

type reportRoundEviction struct {
	metav1.ObjectMeta `json:"metadata"`
	DeleteOptions     *metav1.DeleteOptions `json:"deleteOptions"`
}

func (p podWithADisk) UnsentReports(issue, uid string) runtime.UnsentReports {
	if uid != podUpdatePod {
		return runtime.UnsentReports{Unknown: []string{"the update names another pod"}}
	}
	return p.pods.UnsentReports(issue, p.uid)
}

func (p podWithADisk) ReplacePod(ctx context.Context, known runtime.Known, due func(context.Context) error) error {
	if p.evictions == nil {
		return p.Runtime.ReplacePod(ctx, known, due)
	}
	if podOf(known.Locator) != podUpdatePod {
		return fmt.Errorf("the update names pod %q, want %s", podOf(known.Locator), podUpdatePod)
	}
	issue, _ := known.Claim.IssueKey()
	return p.Runtime.ReplacePod(ctx, known, func(ctx context.Context) error {
		return p.pods.ReplaceIssuePod(ctx, issue, p.uid, due)
	})
}

func holdDispatchReport(t *testing.T) (url string, received <-chan string, answer func()) {
	t.Helper()
	got, release := make(chan string, 10), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/legion/v1/claims/activity" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPut || r.URL.Path != podUpdateReportPath || r.Header.Get("Authorization") != "Bearer report-test" {
			t.Errorf("unexpected report request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		key := r.Header.Get("Idempotency-Key")
		select {
		case got <- key:
		case <-release:
		case <-r.Context().Done():
			return
		}
		select {
		case <-release:
			w.Header().Set("Idempotency-Key", key)
			_, _ = fmt.Fprint(w, `{"id":"receipt","status":"accepted"}`)
		case <-r.Context().Done():
		}
	}))
	answer = sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		answer()
		server.Close()
	})
	return server.URL, got, answer
}

const podUpdateReportPath = "/api/v2/issues/" + podUpdateIssue + "/runs/" + custodyTestAttempt + "/reports"
const reportStateBound = 20 * time.Second

func TestAPodUpdateWaitsUntilTheReportOfADeadAgentReachedDispatch(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"pending", "absent", "unreadable", "from an earlier run"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := podlessBreakingRound(t)
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), taskway.NewRegistry(), func(claim.Token, supervise.Event) bool { return true },
				&endRecorder{}, rig.clock.Now, quietLogger())

			states := t.TempDir()
			state := filepath.Join(states, string(claim.RoleImplementer), "agent")
			leaveAnAgentsFiles(t, state)
			request := filepath.Join(state, "saved", savedReportKey+launcherwire.SavedRequestSuffix)
			var url string
			var received <-chan string
			var answer func()
			switch name {
			case "pending":
				url, received, answer = holdDispatchReport(t)
				writeRoleFile(t, request, string(savedReportFile(t, 1, func(saved *launcherwire.SavedReport) {
					saved.Issue, saved.Path = podUpdateIssue, podUpdateReportPath
				})))
			case "unreadable":
				writeRoleFile(t, request, "{")
			case "from an earlier run":
				writeRoleFile(t, request, string(savedReportFile(t, 1, func(saved *launcherwire.SavedReport) {
					saved.Issue, saved.Path = podUpdateIssue, podUpdateReportPath
					saved.SavedAt = time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC)
				})))
			}
			pod := podOfRealLaunchers(t, rig, runs, states, url, nil)
			rig.s.runtime = pod
			told := func() runtime.UnsentReports { return pod.UnsentReports(podUpdateIssue, podUpdatePod) }
			testwait.WithinPolling(t, reportStateBound, testwait.Poll, "each launcher of the pod tells its reports", func() bool {
				return len(told().Unknown) == 0
			})

			if name != "pending" {
				rig.sweepsSettled(1)
				if calls := rig.issueReplacements(); len(calls) != 1 {
					t.Fatalf("no report waits on the disk, and the pod was replaced %d times, want once", len(calls))
				}
				return
			}
			if key := testwait.ReceiveWithin(t, reportStateBound, "the dead worker's report", "Dispatch has not received it", received); key != savedReportKey {
				t.Fatalf("Dispatch received report %q, want %s", key, savedReportKey)
			}
			rig.clockAt(podUpdateBound.Add(time.Minute))
			rig.sweepsSettled(2)
			if calls := rig.issueReplacements(); len(calls) != 0 {
				t.Fatalf("the pod was replaced %d times past the bound, and Dispatch did not have the report on its disk", len(calls))
			}

			answer()
			testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the launcher tells that no report waits", func() bool {
				return told().Count == 0
			})
			rig.sweepsSettled(1)
			if calls := rig.issueReplacements(); len(calls) != 1 {
				t.Fatalf("Dispatch has the report, and the pod was replaced %d times, want once", len(calls))
			}
		})
	}
}

func TestAPodUpdateWaitsForBothThePluginWriterAndTheLaunchersReport(t *testing.T) {
	t.Parallel()
	const converted, plugin = claim.RoleImplementer, claim.RoleTester
	for _, first := range []string{"report", "writer"} {
		t.Run(first+" clears first", func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(converted), readyWorker(plugin))
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), taskway.NewRegistry(), rig.sup.post, rig.st, rig.clock.Now, quietLogger())
			rig.s.plan.agentRuns = runs
			states := t.TempDir()
			state := filepath.Join(states, string(converted), "agent")
			leaveAnAgentsFiles(t, state)
			saved := filepath.Join(state, "saved", savedReportKey)
			writeRoleFile(t, saved+launcherwire.SavedRequestSuffix, string(savedReportFile(t, 1, func(report *launcherwire.SavedReport) {
				report.Issue, report.Path = podUpdateIssue, podUpdateReportPath
			})))
			evictions := make(chan reportRoundEviction, 10)
			url, received, answer := holdDispatchReport(t)
			pod := podOfRealLaunchers(t, rig, runs, states, url, evictions)
			rig.s.runtime = pod
			reportCount := func(want int) {
				t.Helper()
				testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the launcher tells the report count", func() bool {
					got := pod.UnsentReports(podUpdateIssue, podUpdatePod)
					return got.Count == want && len(got.Unknown) == 0
				})
			}
			if key := testwait.ReceiveWithin(t, reportStateBound, "the converted worker's report", "Dispatch has not received it", received); key != savedReportKey {
				t.Fatalf("Dispatch received report %q, want %s", key, savedReportKey)
			}
			reportCount(1)
			rig.reportsBackgroundWork(plugin, "subagent")
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitRound(plugin, podUpdateRound)
			rig.clockAt(podUpdateStart.Add(72 * time.Hour))
			wantKept := func(when string) {
				t.Helper()
				rig.sweepsSettled(1)
				got, live := pod.cluster.controllerSandboxPodOf(pod.name)
				if !live || got.uid != pod.uid || len(evictions) != 0 {
					t.Fatalf("%s: pod UID %q, live %t, %d eviction requests, want the original %s and no eviction", when, got.uid, live, len(evictions), pod.uid)
				}
			}
			wantKept("both holds are open")
			release := map[string]func(){
				"report": func() {
					answer()
					reportCount(0)
				},
				"writer": func() { rig.reportsNothingRunning(plugin) },
			}
			release[first]()
			wantKept("only the " + first + " cleared")
			for hold, clear := range release {
				if hold != first {
					clear()
				}
			}
			rig.sweepsSettled(1)
			if pod.cluster.pod(pod.name) || len(evictions) != 1 {
				t.Fatalf("after both holds cleared: original pod live %t and %d eviction requests, want the pod gone and one eviction", pod.cluster.pod(pod.name), len(evictions))
			}
			eviction := <-evictions
			options := eviction.DeleteOptions
			if eviction.Name != pod.name || options == nil || options.Preconditions == nil ||
				options.Preconditions.UID == nil || string(*options.Preconditions.UID) != pod.uid {
				t.Fatalf("the eviction was %+v, want pod %s with UID precondition %s", eviction, pod.name, pod.uid)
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

func podOfRealLaunchers(t *testing.T, rig *podUpdateRig, runs *taskwayRuns, states, dispatchURL string, evictions chan reportRoundEviction) podWithADisk {
	t.Helper()
	cluster := newIssueSandboxAPI()
	opts := issueSandboxOptions(t, rig.st, quietLogger())
	opts.AgentRuns, opts.Now = runs, rig.clock.Now
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, eviction := kubeEviction(r.URL.Path); eviction && evictions != nil {
			body, err := io.ReadAll(r.Body)
			var request reportRoundEviction
			if err != nil || json.Unmarshal(body, &request) != nil {
				http.Error(w, "invalid eviction", http.StatusBadRequest)
				return
			}
			evictions <- request
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		cluster.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	cluster.url = server.URL
	pods, err := sandbox.New(t.Context(), sandboxRESTConfig(server.URL), opts)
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
	if dispatchURL != "" {
		cfg.PaneDispatch = func() (*dispatch.HTTPClient, error) {
			return dispatch.New(dispatchURL, cfg.DispatchContract, dispatch.BearerTransport("report-test", nil)), nil
		}
	}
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
			`{"dispatch_url":"http://127.0.0.1:1","agent_secrets_url":"http://127.0.0.1:1","made":"2026-01-01T00:00:00Z"}`)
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
	return podWithADisk{Runtime: rig.rt, pods: pods, cluster: cluster, name: pod.name, uid: pod.uid, evictions: evictions}
}

func writeRoleFile(t *testing.T, file, content string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(content), 0o600)); err != nil {
		t.Fatal(err)
	}
}
