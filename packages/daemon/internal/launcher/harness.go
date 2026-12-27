package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const harnessDefaults = "/opt/legion/harness-defaults"
const harnessMemfdPrefix = "/memfd:legion-harness-"
const harnessMemfdSuffix = " (deleted)"

func processExecutable(proc string, pid int) string {
	return filepath.Join(proc, strconv.Itoa(pid), "exe")
}

const maxExecutableSize = 512 << 20

func runtimeOMP() (*shimwire.HarnessIdentity, error) {
	if _, err := os.Stat(filepath.Join(harnessDefaults, "runtime")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return imageHarness(harnessDefaults, "omp")
}

func imageHarness(dir, tool string) (*shimwire.HarnessIdentity, error) {
	data, err := os.ReadFile(filepath.Join(dir, tool))
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(string(data))
	if len(fields) != 2 {
		return nil, fmt.Errorf("worker image has no complete %s executable identity", tool)
	}
	h := &shimwire.HarnessIdentity{Tool: tool, Version: fields[0], SHA256: fields[1]}
	return h, h.Validate()
}

func selectedHarness(tool string, env []string) (shimwire.HarnessIdentity, error) {
	selected, err := shimwire.HarnessSelections(env)
	if err != nil {
		return shimwire.HarnessIdentity{}, err
	}
	for _, h := range selected {
		if h.Tool == tool {
			return h, nil
		}
	}
	return shimwire.HarnessIdentity{}, nil
}

func requireRoleOMP(defaultOMP *shimwire.HarnessIdentity, tool string, env []string) error {
	if defaultOMP == nil || tool != "omp" || os.Getenv("LEGION_HARNESS_REQUIRE_ROLE_OMP") != "1" {
		return nil
	}
	omp, err := selectedHarness("omp", env)
	if err != nil {
		return err
	}
	if omp.Tool == "" {
		return errors.New("this worker requires an explicit Oh My Pi version and executable SHA-256")
	}
	return nil
}

func startHarnessTool(env []string) string {
	if shimwire.EnvValue(env, claudelaunch.SessionVariable) != "" {
		return "claude"
	}
	return "omp"
}

type preparedHarness struct {
	request  shimwire.LauncherPrepareHarness
	file     *os.File
	info     os.FileInfo
	resume   harnessResume
	rejected *rejectedTranscript
}

type harnessResume struct {
	file, id, claude string
}

func harnessResumeOf(command shimwire.LauncherStart) harnessResume {
	return harnessResume{
		file: command.ResumeFile, id: command.ResumeSession,
		claude: shimwire.EnvValue(command.Env, claudelaunch.SessionVariable),
	}
}

func (m *manager) runningHarness(active *child) *memoryguard.Process {
	proc := peerProc
	table, err := memoryguard.Scan(proc)
	if err != nil {
		return nil
	}
	init, ok := table.Get(active.pid)
	if !ok {
		return nil
	}
	exe, err := m.cfg.ownExecutable()
	if err != nil {
		return nil
	}
	shim := init
	if !isShim(exe, init) {
		shim = roleShim(table, init, exe)
	}
	if shim == nil {
		return nil
	}
	if active.harness == nil {
		if active.resume.claude == "" {
			return roleAgent(table, shim, active.agent)
		}
		for _, bridge := range table.Children(shim.PID) {
			if bridge.Exe == exe && argument(bridge, 1) == "claude-bridge" {
				if children := table.Children(bridge.PID); len(children) == 1 {
					return children[0]
				}
			}
		}
		return nil
	}
	return preparedRoleAgent(table, shim, exe, proc, active.harness)
}

func (m *manager) awaitHarness(ctx context.Context, active *child, mark startMark, waitReady bool) error {
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if waitReady {
			info, err := os.Lstat(filepath.Join(active.dir, shimwire.HarnessReadyDir))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			waitReady = err != nil || !info.IsDir()
		}
		if !waitReady && m.runningHarness(active) != nil {
			if active.keeper != nil && active.keeper.confirming.Load() {
				return active.keeper.confirmResume(bounded)
			}
			return nil
		}
		select {
		case <-active.done:
			return errors.New("the role exited before the prepared executable was ready")
		case <-bounded.Done():
			return fmt.Errorf("waiting for the prepared executable to become ready: %w", bounded.Err())
		case <-mark.stopped:
			return errors.New("the prepared generation was stopped before its executable started")
		case <-tick.C:
		}
	}
}

func (m *manager) holdServingHarness(active *child, candidate shimwire.LauncherStart, resume harnessResume) *preparedHarness {
	if resume.file == "" && resume.id == "" || candidate.Generation == ^uint64(0) {
		return nil
	}
	tool := startHarnessTool(candidate.Env)
	if (tool == "claude") != (active.resume.claude != "") ||
		active.resume.file != "" && active.resume.file != candidate.ResumeFile ||
		active.resume.claude != "" && active.resume.claude != resume.claude {
		return nil
	}
	agent := m.runningHarness(active)
	if agent == nil {
		return nil
	}
	file, err := os.Open(processExecutable(peerProc, agent.PID))
	if err != nil {
		return nil
	}
	var identity shimwire.HarnessIdentity
	var info os.FileInfo
	if active.harness != nil {
		identity = active.harness.request.Harness
		info, err = file.Stat()
		if identity.Tool != tool || err != nil || !os.SameFile(info, active.harness.info) {
			_ = file.Close()
			return nil
		}
	} else {
		defer file.Close()
		dir := m.cfg.harnessDefaults
		if dir == "" {
			dir = harnessDefaults
		}
		installed, err := imageHarness(dir, tool)
		if err != nil {
			return nil
		}
		identity = *installed
		file, info, err = sealHarnessFile(file, identity.SHA256)
		if err != nil {
			return nil
		}
	}
	return &preparedHarness{
		request: shimwire.LauncherPrepareHarness{
			ID: randomID(), Generation: candidate.Generation + 1, Harness: identity,
		},
		file: file, info: info, resume: resume,
	}
}

func (p *preparedHarness) close() {
	if p != nil {
		_ = p.file.Close()
	}
}

func (p *preparedHarness) matches(proc string, pid int) bool {
	info, err := os.Stat(processExecutable(proc, pid))
	return err == nil && os.SameFile(p.info, info)
}

func (m *manager) prepareHarness(ctx context.Context, command shimwire.LauncherPrepareHarness, defaultOMP *shimwire.HarnessIdentity) (*preparedHarness, shimwire.LauncherPrepareHarnessResult) {
	answer := shimwire.LauncherPrepareHarnessResult{ID: command.ID}
	refuse := func(err error) (*preparedHarness, shimwire.LauncherPrepareHarnessResult) {
		answer.Error = err.Error()
		return nil, answer
	}
	if err := command.Validate(); err != nil {
		return refuse(err)
	}
	if err := requireRoleOMP(defaultOMP, command.Harness.Tool, command.Env); err != nil {
		return refuse(err)
	}
	selected, _ := selectedHarness(command.Harness.Tool, command.Env)
	if selected.Tool == "" && (defaultOMP == nil || *defaultOMP != command.Harness) {
		return refuse(errors.New("the image does not declare this default Oh My Pi executable"))
	}
	m.mu.Lock()
	stale := command.Generation <= m.lastStop || m.lastExit != nil && command.Generation <= m.lastExit.Generation || m.child != nil && command.Generation <= m.child.generation
	m.mu.Unlock()
	if stale {
		return refuse(fmt.Errorf("cannot prepare generation %d after it started or ended", command.Generation))
	}
	path := m.cfg.harnessRuntime
	if path == "" {
		path = shimwire.HarnessRuntimeExecutable
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(bounded, path, command.Harness.Tool, "--prepare-path")
	cmd.Env = mergeEnv(withoutHarnessSelection(os.Environ()), command.Env)
	cmd.Stderr = m.stderr
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return refuse(fmt.Errorf("prepare %s %s in this pod: %w", command.Harness.Tool, command.Harness.Version, err))
	}
	artifact := strings.TrimSpace(string(out))
	if !filepath.IsAbs(artifact) || strings.ContainsAny(artifact, "\r\n") {
		return refuse(errors.New("harness runtime returned no absolute executable path"))
	}
	file, info, err := sealHarness(artifact, command.Harness.SHA256)
	if err != nil {
		return refuse(fmt.Errorf("seal %s %s for generation %d: %w", command.Harness.Tool, command.Harness.Version, command.Generation, err))
	}
	if err := bounded.Err(); err != nil {
		_ = file.Close()
		return refuse(err)
	}
	answer.OK, answer.Harness = true, command.Harness
	return &preparedHarness{request: command, file: file, info: info}, answer
}

func withoutHarnessSelection(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		return shimwire.HarnessSelectionVariable(name) || name == shimwire.PreparedHarnessFDVariable || name == shimwire.HarnessConfigFileVariable
	})
}

func (p *preparedHarness) checkStart(command shimwire.LauncherStart) error {
	if p == nil || command.PreparedHarness != p.request.ID || command.Generation != p.request.Generation {
		return errors.New("the launcher holds no matching harness preparation for this generation")
	}
	if p.resume != (harnessResume{}) && (p.resume != harnessResumeOf(command) || command.Replace != nil) {
		return errors.New("the recovery start does not name the prepared session")
	}
	tool := startHarnessTool(command.Env)
	want, err := selectedHarness(tool, command.Env)
	if err != nil {
		return err
	}
	if want == (shimwire.HarnessIdentity{}) && tool == "omp" && command.AgentExecutable == shimwire.DefaultOMPExecutable {
		defaultOMP, err := runtimeOMP()
		if err != nil {
			return err
		}
		if defaultOMP != nil {
			want = *defaultOMP
		}
	}
	if want != p.request.Harness {
		return errors.New("the start names a different harness from the prepared executable")
	}
	return nil
}
