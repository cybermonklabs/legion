package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	shutdownChildMarker = "LEGION_TEST_NOTICE_SHUTDOWN_CHILD"
	shutdownFactSource  = "notice-shutdown-test"
	shutdownServing     = "notice shutdown child is serving"
	shutdownServingEnd  = "notice shutdown child's serving context ended"
	// shutdownHeld is the child's line for a notice its hold keeps from its first attempt, which
	// the proof reads to know the notice committed and was never tried, wherever the daemon keeps it.
	shutdownHeld = "notice shutdown child holds a committed notice before its first attempt"
	// The daemon's stop contract (daemon.go) is inside the deployment's 30 s pod grace.
	shutdownPodGrace = 30 * time.Second
)

type shutdownChildConfig struct {
	Daemon     config.Config
	GitHub     string
	Broker     []string
	BeforeSend []string
	// ReleaseDir, where set, lets the hold of an issue's notices go once a file named for the
	// issue stands in it (releaseShutdownHold); with none, the hold lasts the child's life.
	ReleaseDir string
}

// Only the subprocess runs this named test. It mirrors the CLI's signal-to-context bridge,
// then calls the daemon's run, not startDaemonLoggingFor with its independent context.
func TestNoticeShutdownDaemonProcess(t *testing.T) {
	// Not parallel: only the notice shutdown proof's child process runs it, and the daemon it runs takes the whole process's signals.
	if os.Getenv(shutdownChildMarker) != "1" {
		t.Skip("started only by the notice shutdown proof")
	}
	decoder := json.NewDecoder(os.Stdin)
	var in shutdownChildConfig
	if err := decoder.Decode(&in); err != nil {
		t.Fatal(err)
	}
	apiSocket := os.NewFile(3, "held daemon API")
	defer apiSocket.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.clock = supervise.RealClock{}
	o.listen = heldSocketListen(apiSocket, in.Daemon.Port)
	o.githubAPI = in.GitHub
	o.environ = tmuxBootEnviron(in.Daemon.StateDir, in.Broker...)
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerFirstWake = time.Hour
	o.outboxSweep = 100 * time.Millisecond
	o.owedRest = testOwedPassRest
	o.holdOutbox = func(row record.OutboxRow) bool {
		held := row.Kind == record.OutboxKindNotice && slices.Contains(in.BeforeSend, row.Issue) && !shutdownHoldReleased(in.ReleaseDir, row.Issue)
		if held {
			log.Info(shutdownHeld, "issue", row.Issue, "row", row.ID, "attempts", row.Attempts)
		}
		return held
	}
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	o.supervising = func(_ *supervisor, fn func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		apply = fn
	}
	o.beforeServingLatched = func(serving context.Context) {
		if apply == nil {
			t.Error("the daemon exposed no fact intake")
			return
		}
		log.Info(shutdownServing)
		context.AfterFunc(serving, func() { log.Info(shutdownServingEnd) })
		// The launcher report is a one-shot fact, not a Dispatch event that could have been
		// replayed from its own input stream on restart. The daemon runs the real handlers.
		go func() {
			for {
				var fact intake.VolumeNearFull
				if err := decoder.Decode(&fact); err != nil {
					if !errors.Is(err, io.EOF) {
						log.Error("read notice shutdown fact", "error", err)
					}
					return
				}
				result, err := apply(serving, shutdownFactSource, fact.Issue, fact)
				if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
					log.Error("apply notice shutdown fact", "issue", fact.Issue, "result", result, "error", err)
				}
			}
		}()
	}
	if err := run(ctx, in.Daemon, log, o); err != nil {
		t.Fatal(err)
	}
}

type shutdownProcess struct {
	cmd    *exec.Cmd
	input  *json.Encoder
	done   chan struct{}
	log    *syncBuffer
	ended  time.Time
	result error
}

func bootShutdownProcess(t *testing.T, cfg config.Config, socket *os.File, github string, beforeSend ...string) *shutdownProcess {
	t.Helper()
	return bootShutdownChild(t, socket, shutdownChildConfig{Daemon: cfg, GitHub: github, BeforeSend: beforeSend})
}

// bootShutdownChild starts the child daemon on in, with the scratch broker's daemon identity, and
// waits until it serves.
func bootShutdownChild(t *testing.T, socket *os.File, in shutdownChildConfig) *shutdownProcess {
	t.Helper()
	if os.Getenv(shutdownChildMarker) != "" {
		t.Fatal("a notice shutdown child must not start another child")
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-test.run=^TestNoticeShutdownDaemonProcess$", "-test.v")
	cmd.Dir = in.Daemon.StateDir
	cmd.Env = append(os.Environ(), shutdownChildMarker+"=1", "LEGION_ALERT_TOPIC=")
	cmd.ExtraFiles = []*os.File{socket}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	p := &shutdownProcess{cmd: cmd, input: json.NewEncoder(stdin), done: make(chan struct{}), log: &syncBuffer{}}
	cmd.Stdout, cmd.Stderr = p.log, p.log
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		t.Fatal(err)
	}
	go func() {
		p.result = cmd.Wait()
		p.ended = time.Now()
		close(p.done)
	}()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Errorf("kill notice daemon pid %d: %v", cmd.Process.Pid, err)
			}
			testwait.Until(t, fmt.Sprintf("notice daemon pid %d to be reaped", cmd.Process.Pid), func() (string, bool) {
				select {
				case <-p.done:
					return "reaped", true
				default:
					return idleRigProcessState(cmd.Process.Pid), false
				}
			})
		}
		if t.Failed() {
			t.Logf("notice daemon pid %d:\n%s", cmd.Process.Pid, p.log.String())
		}
	})
	in.Broker = sharedScratchBroker().withDaemonIdentity(nil)
	if err := p.input.Encode(in); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the notice daemon to serve", func() bool {
		select {
		case <-p.done:
			t.Fatalf("notice daemon pid %d exited before serving: %v", cmd.Process.Pid, p.result)
		default:
		}
		return logLine(p.log.String(), shutdownServing) != ""
	})
	return p
}

// shutdownHoldReleased is whether the hold of issue's notices was let go (releaseShutdownHold):
// never where the child was given no release directory.
func shutdownHoldReleased(dir, issue string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, issue))
	return err == nil
}

// releaseShutdownHold lets the hold of issue's notices go: the child's hold reads it at the
// notice's next listing.
func releaseShutdownHold(t *testing.T, dir, issue string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, issue), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (p *shutdownProcess) signal(t *testing.T, sig syscall.Signal) time.Time {
	t.Helper()
	began := time.Now()
	if err := p.cmd.Process.Signal(sig); err != nil {
		t.Fatalf("send %s to daemon pid %d: %v", sig, p.cmd.Process.Pid, err)
	}
	return began
}

func (p *shutdownProcess) awaitExit(t *testing.T, sent time.Time) {
	t.Helper()
	testwait.ReceiveWithin(t, time.Until(sent.Add(shutdownPodGrace)), "notice daemon to exit", "process still running at pod grace", p.done)
	if elapsed := p.ended.Sub(sent); elapsed > shutdownPodGrace {
		t.Fatalf("notice daemon exited after %s, outside pod grace %s", elapsed, shutdownPodGrace)
	}
}

func (p *shutdownProcess) kill(t *testing.T) {
	t.Helper()
	sent := p.signal(t, syscall.SIGKILL)
	p.awaitExit(t, sent)
	var status *exec.ExitError
	if !errors.As(p.result, &status) || status.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("first daemon wait status = %v, want SIGKILL", p.result)
	}
}
