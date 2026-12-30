package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/answerrunner"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/clikit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

const (
	// answerRunnerWait gives the native sidecar up to a minute to answer before boot turns off answers.
	answerRunnerWait = 60 * time.Second
	// runnerProbeInterval bounds both one readiness attempt and the pause before the next.
	runnerProbeInterval = 250 * time.Millisecond
	// memoryProbeTimeout bounds a user manager that does not answer the memory probe.
	memoryProbeTimeout = 5 * time.Second
	// answerMemoryGiB is the configured systemd limit in GiB.
	answerMemoryGiB = "2"
	// answerMemoryMaxBytes is the same limit as reported by memory.max.
	answerMemoryMaxBytes = "2147483648"
	// answerMemoryShared is the warning at boot and in config check when the probe fails.
	answerMemoryShared = "answers: each answer's Oh My Pi shares the daemon's memory"
	// answerMemoryScoped is the line for a host whose probe proved the scope works.
	answerMemoryScoped = "answers: each answer's Oh My Pi runs in a " + answerMemoryGiB + " GiB systemd user scope"
	// kubernetesServiceHost is set by the kubelet in the daemon's container, independently of
	// the runtime the daemon uses to start its agents.
	kubernetesServiceHost = "KUBERNETES_SERVICE_HOST"
)

// answerLaunchOptions lets tests shorten the runner wait and provide an executable relay. Zero
// values use the full boot wait and the installed legion executable.
type answerLaunchOptions struct {
	// runnerWait bounds waitForAnswerRunner. It is answerRunnerWait in production.
	runnerWait time.Duration
	// legion is the executable that implements answer-relay, installed beside legiond.
	legion string
}

// starter chooses the sole starter used for the release check and all answers. A configured
// runner must answer before it is used. Without one, a failed probe returns the plain starter
// and the reason memory is shared.
func (o answerLaunchOptions) starter(ctx context.Context, cfg config.Answers, lookup func(string) (string, bool)) (start procgroup.Starter, why string, err error) {
	if cfg.RunnerSocket == "" {
		if err := answerPodRefusal(cfg, lookup); err != nil {
			return nil, "", err
		}
		start, why = probeAnswerMemory(ctx, lookup)
		return start, why, nil
	}
	legion := o.legion
	if legion == "" {
		legion, err = clikit.Sibling("legion")
		if err != nil {
			return nil, "", fmt.Errorf("resolve the executable for answer-relay: %w", err)
		}
	}
	wait := o.runnerWait
	if wait == 0 {
		wait = answerRunnerWait
	}
	if err := waitForAnswerRunner(ctx, cfg.RunnerSocket, wait); err != nil {
		return nil, "", err
	}
	return answerrunner.Starter(legion, cfg.RunnerSocket), "", nil
}

// answerPodRefusal is the reason a configured loop cannot run in a Kubernetes pod without a
// runner. In a pod, an unscoped Oh My Pi would share the daemon container's memory limit.
func answerPodRefusal(cfg config.Answers, lookup func(string) (string, bool)) error {
	if _, inPod := lookup(kubernetesServiceHost); inPod && cfg.RunnerSocket == "" {
		return fmt.Errorf("the daemon runs in a Kubernetes pod and needs the answer runner (set answers.runner_socket)")
	}
	return nil
}

// waitForAnswerRunner keeps trying until the socket answers a readiness request or the boot
// budget ends. Each attempt has its own bound so a listener that never replies cannot use it all.
func waitForAnswerRunner(ctx context.Context, socket string, budget time.Duration) error {
	waiting, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	for waiting.Err() == nil {
		attempt, cancelAttempt := context.WithTimeout(waiting, runnerProbeInterval)
		err := answerrunner.Probe(attempt, socket)
		cancelAttempt()
		if err == nil {
			return nil
		}
		_ = backoff.Sleep(waiting, runnerProbeInterval)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("waiting for the answer runner at %s: %w", socket, ctx.Err())
	}
	return fmt.Errorf("the answer runner did not answer at %s within %g s", socket, budget.Seconds())
}

// answerEngineDir keeps the engine's files on the shared socket volume when the runner is used.
// Without a runner, it keeps them under the daemon's state directory.
func answerEngineDir(cfg config.Config) (string, error) {
	if cfg.Answers.RunnerSocket != "" {
		return filepath.Join(filepath.Dir(cfg.Answers.RunnerSocket), "engine"), nil
	}
	return filepath.Abs(filepath.Join(cfg.StateDir, "answers"))
}

// memoryScope runs cmd under systemd-run --scope, which execs the original program after moving
// itself into the user scope. It preserves cmd's pipes and process group. A command with its own
// environment gets only the two user-bus routing variables systemd-run needs to reach the manager.
func memoryScope(systemdRun string) procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		if cmd.Err != nil {
			return nil, cmd.Err
		}
		cmd.Args = append([]string{systemdRun, "--user", "--scope", "--quiet", "--collect",
			"-p", "MemoryMax=" + answerMemoryGiB + "G", "-p", "MemorySwapMax=0", "--", cmd.Path}, cmd.Args[1:]...)
		cmd.Path = systemdRun
		if cmd.Env != nil {
			for _, name := range []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
				if value, ok := os.LookupEnv(name); ok {
					cmd.Env = append(cmd.Env, name+"="+value)
				}
			}
		}
		return procgroup.NoReaper(cmd)
	}
}

// readOwnMemoryMax reads the unified cgroup of the shell inside the probe scope. Shell builtins
// read both files so /proc/self refers to that shell and not to the daemon that started it.
const readOwnMemoryMax = `while IFS=: read -r id controllers group; do
    if [ "$id" = 0 ] && [ -z "$controllers" ]; then
        IFS= read -r limit < "/sys/fs/cgroup${group%/}/memory.max" || exit 1
        printf '%s\n' "$limit"
        exit
    fi
done < /proc/self/cgroup
printf '%s\n' 'no unified cgroup in /proc/self/cgroup' >&2
exit 1`

// probeAnswerMemory uses memoryScope for the probe itself, so the starter is enabled only if the
// same properties used for an answer actually set memory.max to 2 GiB. It finds systemd-run on the
// PATH that lookup gives (lookpath.On, which skips a relative entry as exec.LookPath refuses one);
// both callers pass the daemon's own environment, so boot and config check probe the same binary.
func probeAnswerMemory(ctx context.Context, lookup func(string) (string, bool)) (procgroup.Starter, string) {
	path, _ := lookup("PATH")
	systemdRun, ok := lookpath.On(path, "systemd-run")
	if !ok {
		return procgroup.NoReaper, (&exec.Error{Name: "systemd-run", Err: exec.ErrNotFound}).Error()
	}
	start := memoryScope(systemdRun)
	ctx, cancel := context.WithTimeout(ctx, memoryProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", readOwnMemoryMax)
	procgroup.Configure(cmd)
	// Keep systemd's diagnostics separate from the value read from memory.max.
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := procgroup.Run(cmd, start); err != nil {
		return procgroup.NoReaper, fmt.Sprintf("systemd-run probe failed: %v (stdout %q, stderr %q)", err, strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()))
	}
	if value := strings.TrimSuffix(stdout.String(), "\n"); value != answerMemoryMaxBytes {
		return procgroup.NoReaper, fmt.Sprintf("memory.max is %q, want %s", value, answerMemoryMaxBytes)
	}
	return start, ""
}
