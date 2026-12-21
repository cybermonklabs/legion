package daemon

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// TestAPodWithNoRunnerOffersNoAnswerLoopAndSaysItNeedsTheRunner boots a daemon with a valid
// answer configuration. The runner is absent, and the Oh My Pi executable records every start.
func TestAPodWithNoRunnerOffersNoAnswerLoopAndSaysItNeedsTheRunner(t *testing.T) {
	t.Parallel()
	probe, probeCalls := fakeAnswerSystemdRun(t, "echo 2147483648; exit")
	cfg := workflowConfig(t, workflowNATS(t))
	kube := kubernetesConfig(t, "https://127.0.0.1:1")
	cfg.Runtime, cfg.AdvertiseHost, cfg.LeakCheck = kube.Runtime, kube.AdvertiseHost, leakCheckSetting
	cfg.Answers = answersConfig(filepath.Join(t.TempDir(), "key-command"), dsnFileOf(t, conversationsDSN))
	cfg.Answers.RoutesFile = answerRoutesFile(t)
	writes := registryListener(t, &cfg)
	marker := filepath.Join(t.TempDir(), "omp-started")
	// Fail the release check after recording it. The control isolates the forbidden process
	// start without also exercising the Kubernetes leak check's install.
	omp := writeAnswerExecutable(t, t.TempDir(), "omp", "echo started > "+shellprefix.Literal(marker)+"\nexit 23\n")
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.environ = append(answersEnvironment(t, cfg.StateDir), "PATH="+filepath.Dir(probe), "LEGION_OMP_PATH="+omp, kubernetesServiceHost+"=fixture", leakguard.TagVariable+"="+leakCheckTag)
	o.probe = func(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
		return bootprobe.ImageReport{OmpVersion: fixtureOMPVersion}, nil
	}
	var logs testlog.Buffer
	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))
	look := environLookup(o.environ)
	check := CheckAnswerStatus(t.Context(), cfg, look)
	for _, path := range []string{marker, probeCalls, filepath.Join(cfg.StateDir, "answers")} {
		if body, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("pod without a runner started Oh My Pi, its memory probe, or its engine: %v, %v", body, err)
		}
	}
	if bootHeartbeat(t, writes, cfg) {
		t.Fatal("pod without a runner says it offers the answer loop")
	}
	if err := lookupAnswerConsumer(t, cfg); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Fatalf("pod without a runner opened a hand-off consumer: %v", err)
	}
	line, ok := check.AnswersOMPLine()
	lines := loggedMessages(t, logs.String(), "answers: off")
	const why = "the daemon runs in a Kubernetes pod and needs the answer runner (set answers.runner_socket)"
	if !ok || line != "answers: off: "+why || len(lines) != 1 || lines[0]["msg"] != "answers: off" || lines[0]["why"] != why || lines[0]["line"] != line {
		t.Fatalf("boot answers: off = %v, config check = %q, %t; want the shared pod refusal", lines, line, ok)
	}
}

func TestStandaloneAnswerProbeDoesNotSpendTheBootRecordBudget(t *testing.T) {
	// This test changes the package's boot budget, so it must not run in parallel.
	previous := bootTimeout
	t.Cleanup(func() { bootTimeout = previous })
	bootTimeout = 8 * time.Second
	cfg := testConfig(t)
	cfg.Answers = answersConfig(filepath.Join(t.TempDir(), "key-command"), "")
	cfg.Answers.RoutesFile = answerRoutesFile(t)
	probe, _ := fakeAnswerSystemdRun(t, "echo max; exit")
	omp := writeAnswerExecutable(t, t.TempDir(), "omp", "/bin/sleep 9\nprintf '%s\\n' "+shellprefix.Literal(fixtureOMPVersion)+"\n")
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.environ = append(answersEnvironment(t, cfg.StateDir),
		launcherPath(t, cfg.StateDir, filepath.Dir(probe), os.Getenv("PATH")), "LEGION_OMP_PATH="+omp)

	var logs testlog.Buffer
	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))
	if !strings.Contains(logs.String(), "the daemon has no configured workflow for the answer loop") {
		t.Fatalf("standalone daemon did not report the answer loop unavailable: %s", logs.String())
	}
}

// TestTheBootLogsEveryAnswerLineConfigCheckPrints compares boot's structured records with each
// line config check prints. The cases keep worker runtime independent of the daemon's location.
func TestTheBootLogsEveryAnswerLineConfigCheckPrints(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, runtime, probe                                    string
		pod, runner, listening, missing, mismatch, unconfigured bool
		tokenCommand                                            bool
	}{
		{name: "host_scope_on", runtime: "kubernetes", probe: "echo 2147483648; exit"},
		{name: "host_scope_off", runtime: "tmux", probe: "echo max; exit"},
		{name: "review_app_token_command", runtime: "tmux", probe: "echo max; exit", tokenCommand: true},
		{name: "host_release_unread", runtime: "tmux", probe: "echo max; exit", missing: true},
		{name: "host_release_mismatch", runtime: "kubernetes", probe: "echo max; exit", mismatch: true},
		{name: "pod_with_runner", runtime: "kubernetes", pod: true, runner: true, listening: true},
		{name: "pod_without_runner", runtime: "tmux", pod: true},
		{name: "runner_does_not_answer", runtime: "kubernetes", pod: true, runner: true},
		{name: "unconfigured", runtime: "tmux", unconfigured: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state := t.TempDir()
			cfg := config.Config{StateDir: state, Runtime: config.Runtime{Name: row.runtime}, Answers: answersConfig("unused", "")}
			cfg.GitHubApps.Implement.PrivateKeyCommand = "key-source"
			if row.tokenCommand {
				cfg.GitHubApps.Review.TokenCommand = "installation-token-source"
			} else {
				cfg.GitHubApps.Review.PrivateKeyCommand = "key-source"
			}
			cfg.Answers.RoutesFile = answerRoutesFile(t)
			options := answerLaunchOptions{}
			if row.runner {
				cfg.Answers.RunnerSocket = testtmp.Socket(t, "runner.sock")
				if row.listening {
					runnerFixture(t, cfg.Answers.RunnerSocket)
					options.legion = relayExecutable(t)
				} else {
					options.runnerWait = 25 * time.Millisecond
				}
			}
			if row.unconfigured {
				cfg.Answers = nil
			}
			omp := filepath.Join(state, "missing-omp")
			if !row.missing {
				omp = answerOMPFixture(t)
			}
			env := []string{"LEGION_OMP_PATH=" + omp}
			if row.probe != "" {
				probe, _ := fakeAnswerSystemdRun(t, row.probe)
				env = append(env, "PATH="+filepath.Dir(probe))
			}
			if row.pod {
				env = append(env, kubernetesServiceHost+"=fixture")
			}
			lookup := environLookup(env)
			getenv := func(name string) string { value, _ := lookup(name); return value }
			agents := fixtureOMPVersion
			if row.mismatch {
				agents = "99.7.1-other-release"
			}
			report := bootprobe.ImageReport{OmpVersion: agents}
			var logs testlog.Buffer
			w := workflowRuntime{log: slog.New(slog.NewJSONHandler(&logs, nil)), dispatch: dispatch.New("https://dispatch.example", dispatch.BearerTransport("test", nil))}
			dispatch := answersDispatch(lookup, cfg.StateDir, cfg.DispatchURL, cfg.DispatchTokenFile, dispatchInstall, cfg.DispatchTokenBroker)
			w.checkAnswersHost(t.Context(), cfg, getenv, lookup, report, options)
			stop, err := w.attachAnswers(t.Context(), cfg, plan{answers: answersReads{dispatch: dispatch}}, &supervision{answerGate: &answerGate{}, imageReport: report}, nil, env)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			wantLoop := !row.unconfigured && !row.missing && !row.mismatch && (!row.pod || row.listening)
			if got := w.answers != nil && w.answers.loop != nil; got != wantLoop {
				t.Fatalf("attached answer loop = %t, want %t; log: %s", got, wantLoop, logs.String())
			}
			check := CheckAnswerStatus(t.Context(), cfg, lookup)
			const refusedWrites = "gh writes are refused for roles using github_apps.review.token_command because it cannot attest a repository-scoped token"
			line, _ := check.AnswersToolsLine()
			if strings.Contains(line, refusedWrites) != row.tokenCommand {
				t.Errorf("config-check tools line %q: want token-command warning = %t", line, row.tokenCommand)
			}
			if strings.Contains(logs.String(), refusedWrites) != row.tokenCommand {
				t.Errorf("boot log: want token-command warning = %t: %s", row.tokenCommand, logs.String())
			}
			var wantCount int
			got := make(map[string]int)
			for _, record := range loggedLines(t, logs.String(), "answers:") {
				if line, ok := record["line"].(string); ok {
					got[line]++
				} else if message, _ := record["msg"].(string); strings.HasPrefix(message, "answers: each answer's Oh My Pi") {
					got[message]++
				}
			}
			for _, line := range []func() (string, bool){check.AnswersOMPLine, check.AnswersMemoryLine, check.AnswersToolsLine} {
				if text, ok := line(); ok {
					wantCount++
					if got[text] != 1 {
						t.Errorf("boot has %d copies of config-check line %q; want 1", got[text], text)
					}
				}
			}
			if len(got) != wantCount {
				t.Errorf("boot records = %v; want %d config-check lines", got, wantCount)
			}
		})
	}
}
