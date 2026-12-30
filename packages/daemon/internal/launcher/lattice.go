package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const latticeSaveInterval = 5 * time.Second
const latticeFetchInterval = time.Minute
const latticeCommandTimeout = time.Minute

func serveLattice(ctx context.Context, cfg Config, server string, run workspace.Runner, log func(string, ...any)) <-chan struct{} {
	done := make(chan struct{})
	if server == "" || !cfg.firstProcess() {
		close(done)
		return done
	}
	dir := cfg.Workspace
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			log("launcher: Lattice maintenance cannot read its workspace path: %v", err)
			close(done)
			return done
		}
	}
	ws, err := workspace.WorkspaceOf(dir)
	if err != nil || !ws.Lattice || ws.TaskCopy {
		log("launcher: Lattice maintenance needs the standalone issue workspace at %s: %v", dir, err)
		close(done)
		return done
	}
	var loops sync.WaitGroup
	loops.Add(2)
	go func() {
		defer loops.Done()
		latticeEvery(ctx, latticeSaveInterval, func() { saveLatticeCopies(ctx, run, ws, server, log) })
	}()
	go func() {
		defer loops.Done()
		latticeEvery(ctx, latticeFetchInterval, func() {
			argv := []string{"jj", "lattice", "fetch", "-R", ws.Dir}
			if _, err := workspace.RunChecked(ctx, run, argv, nil, ws.Dir); err != nil && ctx.Err() == nil {
				log("launcher: Lattice fetch of %s failed: %v", ws.Dir, err)
			}
		})
	}()
	go func() {
		loops.Wait()
		close(done)
	}()
	return done
}

func latticeEvery(ctx context.Context, interval time.Duration, pass func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pass()
		}
	}
}

func saveLatticeCopies(ctx context.Context, run workspace.Runner, ws workspace.Workspace, server string, log func(string, ...any)) {
	copies, err := workspace.TaskCopies(ws)
	if err != nil {
		log("launcher: Lattice save of %s could not list task working copies: %v", ws.Dir, err)
	}
	for _, copy := range append(copies, ws) {
		if ctx.Err() != nil {
			return
		}
		if copy.TaskCopy {
			if _, err := os.Lstat(filepath.Join(copy.Dir, ".jj")); os.IsNotExist(err) {
				continue
			}
		}
		result, err := run.Run(ctx, workspace.Command{Argv: workspace.LatticeSaveArgs(copy, server), Dir: copy.Dir, Timeout: run.Timeout()})
		var saved struct{ State string }
		if err == nil && !result.TimedOut && result.ExitCode == 0 && json.Unmarshal([]byte(result.Stdout), &saved) == nil && saved.State == "RECORDED" {
			continue
		}
		if ctx.Err() == nil {
			message := strings.TrimSpace(strings.Join([]string{result.Stdout, result.Stderr}, " "))
			if err != nil {
				message = fmt.Sprintf("%v %s", err, message)
			}
			log("launcher: Lattice save of %s failed (exit %d): %s", copy.Dir, result.ExitCode, message)
		}
	}
}

// LatticeMaintenanceSubcommand is the contained command used to run each save or fetch.
const LatticeMaintenanceSubcommand = "lattice-maintenance"

type latticeProcess struct {
	cfg   Config
	guard *pidGuard
}

func (l latticeProcess) Timeout() time.Duration { return latticeCommandTimeout }

type latticeAnswer struct {
	Result workspace.Result
	Error  string `json:",omitempty"`
}

func (l latticeProcess) Run(ctx context.Context, command workspace.Command) (workspace.Result, error) {
	self, err := os.Executable()
	if err != nil {
		return workspace.Result{}, err
	}
	verb := "fetch"
	if command.Argv[0] == workspace.LatticeVwsd {
		verb = "save"
	}
	argv := append([]string{self, "launcher", LatticeMaintenanceSubcommand}, l.cfg.cover().flags()...)
	argv = append(argv, "--workspace", command.Dir, "--operation", verb)
	if l.cfg.MicroVM {
		argv = append(argv, "--"+MicroVMFlag)
	}
	output, stderr, err := containedWorkspaceCommand(ctx, l.guard, l.cfg.MicroVM, "the Lattice "+verb, argv, nil, command.Timeout)
	if err != nil {
		return workspace.Result{}, err
	}
	var answer latticeAnswer
	if err := json.Unmarshal(output, &answer); err != nil {
		return workspace.Result{}, fmt.Errorf("read the Lattice %s result: %w: %s", verb, err, stderr)
	}
	if answer.Error != "" {
		return answer.Result, errors.New(answer.Error)
	}
	return answer.Result, nil
}

// LatticeMaintenance runs a Lattice command with the launcher's per-role covers in place.
func LatticeMaintenance(ctx context.Context, cover RoleCover, microVM bool, dir, operation string, out io.Writer) error {
	if err := cover.validate(LatticeMaintenanceSubcommand); err != nil {
		return err
	}
	if err := requireLaunched(LatticeMaintenanceSubcommand, microVM); err != nil {
		return err
	}
	server := os.Getenv(workspace.LatticeServerEnv)
	if server == "" {
		return errors.New("the launcher has no Lattice server")
	}
	ws, err := workspace.WorkspaceOf(dir)
	if err != nil {
		return err
	}
	var argv []string
	switch {
	case ws.Lattice && operation == "save":
		argv = workspace.LatticeSaveArgs(ws, server)
	case ws.Lattice && !ws.TaskCopy && operation == "fetch":
		argv = []string{"jj", "lattice", "fetch", "-R", dir}
	default:
		return fmt.Errorf("the Lattice workspace %q does not support %q", dir, operation)
	}
	home, release, err := containWorkspaceRead(cover, dir, microVM)
	if err != nil {
		return err
	}
	defer release()
	if err := workspace.GuardJJ(dir); err != nil {
		return err
	}
	jj, err := exec.LookPath("jj")
	if err != nil {
		return err
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(home, readUserConfig), nil, 0o600); err != nil {
		return err
	}
	temp := home
	if operation == "save" {
		reviews, err := workspace.ReviewRootOf(dir)
		if err != nil {
			return err
		}
		temp, err = os.MkdirTemp(filepath.Dir(reviews), ".lattice-save-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(temp)
	}
	env := append(launcherReadEnv(home), "TMPDIR="+temp, WatchmanSockVariable+"="+watchmanSocket(WatchmanDir))
	run := workspace.NewRunnerIn(nestedReadStarter, env, latticeCommandTimeout, map[string]string{
		"jj": jj, "git": git, workspace.LatticeVwsd: workspace.LatticeVwsd,
	})
	result, err := run.Run(ctx, workspace.Command{Argv: argv, Dir: dir, Timeout: run.Timeout()})
	result.Stdout = redact.Read(result.Stdout, true)
	result.Stderr = redact.Read(result.Stderr, true)
	answer := latticeAnswer{Result: result}
	if err != nil {
		answer.Error = redact.Read(err.Error(), true)
	}
	return json.NewEncoder(out).Encode(answer)
}
