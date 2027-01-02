package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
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

func runtimeOMP(defaults string) (*shimwire.HarnessIdentity, error) {
	if defaults == "" {
		defaults = harnessDefaults
	}
	if _, err := os.Stat(filepath.Join(defaults, "runtime")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return imageHarness(defaults, "omp")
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
	program          string
	file, id, claude string
}

func harnessResumeOf(command shimwire.LauncherStart) harnessResume {
	if agent := command.Agent; agent != nil {
		return harnessResume{program: agent.Program, id: agent.Conversation}
	}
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
	if active.resume.program != "" {
		adapter := init
		if m.namespaced {
			children := table.Children(init.PID)
			if len(children) != 1 {
				return nil
			}
			adapter = children[0]
		}
		for _, client := range table.Children(adapter.PID) {
			if active.harness != nil && active.harness.matches(proc, client.PID) ||
				active.harness == nil && active.agent != "" && client.Exe == active.agent {
				return client
			}
		}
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
		if waitReady && active.resume.program == "" {
			info, err := os.Lstat(filepath.Join(active.dir, shimwire.HarnessReadyDir))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			waitReady = err != nil || !info.IsDir()
		}
		if active.resume.program != "" {
			m.mu.Lock()
			live := active.agentRun
			ready := m.child == active && live != nil && live.Conversation != ""
			wrong := ready && active.resume.id != "" && live.Conversation != active.resume.id
			m.mu.Unlock()
			if wrong {
				return errors.New("the selected adapter opened a different conversation")
			}
			waitReady = !ready
		}
		if !waitReady && m.runningHarness(active) != nil {
			select {
			case <-active.done:
				return errors.New("the prepared client exited before readiness")
			case <-bounded.Done():
				return bounded.Err()
			case <-mark.stopped:
				return errors.New("the prepared client was stopped before readiness")
			default:
			}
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
	if resume.program != "" || active.resume.program != "" {
		m.mu.Lock()
		matches := resume.program == shimwire.AgentProgramClaudeCode && active.resume.program == resume.program &&
			active.agentRun != nil && active.agentRun.Conversation == resume.id && resume.id != ""
		m.mu.Unlock()
		if !matches {
			return nil
		}
		tool = "claude"
	} else if (tool == "claude") != (active.resume.claude != "") ||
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
	prepare := m.cfg.prepareClient
	if prepare == nil {
		prepare = m.prepareClient
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	file, info, err := prepare(bounded, command.Harness, mergeEnv(withoutHarnessSelection(os.Environ()), command.Env), m.stderr)
	if err != nil {
		return refuse(fmt.Errorf("prepare %s %s for generation %d: %w", command.Harness.Tool, command.Harness.Version, command.Generation, err))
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

func (p *preparedHarness) checkStart(command shimwire.LauncherStart, defaults string) error {
	if p == nil || command.PreparedHarness != p.request.ID || command.Generation != p.request.Generation {
		return errors.New("the launcher holds no matching harness preparation for this generation")
	}
	wantSession := p.resume
	if wantSession.id != "" {
		wantSession.file = ""
	}
	if wantSession != (harnessResume{}) && (wantSession != harnessResumeOf(command) || command.Replace != nil) {
		return errors.New("the recovery start does not name the prepared session")
	}
	tool := startHarnessTool(command.Env)
	if command.Agent != nil && command.Agent.Program == shimwire.AgentProgramClaudeCode {
		tool = "claude"
	}
	want, err := selectedHarness(tool, command.Env)
	if err != nil {
		return err
	}
	if want == (shimwire.HarnessIdentity{}) && tool == "omp" && shimwire.IsImageOMP(command.AgentExecutable) {
		defaultOMP, err := runtimeOMP(defaults)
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
