package hook

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func (p *Process) statFields(root string, pid int) ([]string, bool) {
	raw, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
	if err != nil {
		return nil, false
	}
	text := string(raw)
	close := strings.LastIndexByte(text, ')')
	if close < 0 || close+2 > len(text) {
		return nil, false
	}
	return strings.Split(text[close+2:], " "), true
}

// CodexProcessID is the Codex process that started this hook: the first of up to 16 ancestors whose
// /proc comm is "codex", else the parent. It reads the literal /proc, as the plugins' walk does.
func (p *Process) CodexProcessID() int {
	pid := p.Getppid()
	for step := 0; pid > 1 && step < 16; step++ {
		if comm, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "comm")); err == nil && hookkit.TrimJS(string(comm)) == "codex" {
			return pid
		}
		fields, ok := p.statFields("/proc", pid)
		if !ok || len(fields) < 2 {
			break
		}
		next, err := strconv.Atoi(fields[1])
		if err != nil {
			break
		}
		pid = next
	}
	return p.Getppid()
}

// HasProc is whether the process table can be read at ProcRoot.
func (p *Process) HasProc() bool {
	_, err := os.Stat(filepath.Join(p.ProcRoot, "self", "stat"))
	return err == nil
}

// ProcStarted is field 22 of <ProcRoot>/<pid>/stat, the process's start in clock ticks after boot,
// or false when it cannot be read.
func (p *Process) ProcStarted(pid int) (string, bool) {
	fields, ok := p.statFields(p.ProcRoot, pid)
	if !ok || len(fields) < 20 || fields[19] == "" {
		return "", false
	}
	return fields[19], true
}

// ProcState is field 3 of <ProcRoot>/<pid>/stat, the process's state letter.
func (p *Process) ProcState(pid int) (string, bool) {
	fields, ok := p.statFields(p.ProcRoot, pid)
	if !ok || len(fields) < 1 {
		return "", false
	}
	return fields[0], true
}

// PsNow runs `ps -o <field>= -p <pid> -ww` when the host has no /proc, as the plugins' psNow does:
// the trimmed output, or the reason there is none.
func (p *Process) PsNow(ctx context.Context, field string, pid int, timeout time.Duration) (string, string) {
	if p.HasProc() {
		return "", "process " + strconv.Itoa(pid) + " has no " + p.ProcRoot + " entry"
	}
	if timeout <= 0 {
		return "", "no time was left to run ps"
	}
	path, ok := p.Lookup("PATH")
	if !ok {
		path = "/usr/bin:/bin"
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ps, err := lookPathIn("ps", path)
	if err != nil {
		return "", "ps could not run: " + err.Error()
	}
	cmd := exec.CommandContext(ctx, ps, "-o", field+"=", "-p", strconv.Itoa(pid), "-ww")
	cmd.Env = []string{"LC_ALL=C", "PATH=" + path, "TZ=UTC"}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = time.Millisecond
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err = cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return "", "ps did not answer within " + strconv.FormatInt(timeout.Milliseconds(), 10) + " ms"
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return "", "ps could not run: " + err.Error()
	}
	out := strings.TrimSpace(stdout.String())
	if err != nil || out == "" {
		return "", "ps found no such process"
	}
	return out, ""
}

func lookPathIn(name, path string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", &os.PathError{Op: "spawn", Path: name, Err: syscall.ENOENT}
}

// ProcessStarted is the process's start identity: its /proc start ticks, else "ps:<lstart>"; or the
// reason it could not be read.
func (p *Process) ProcessStarted(ctx context.Context, pid int, psTimeout time.Duration) (string, string) {
	if started, ok := p.ProcStarted(pid); ok {
		return started, ""
	}
	out, failure := p.PsNow(ctx, "lstart", pid, psTimeout)
	if failure != "" {
		return "", failure
	}
	return "ps:" + out, ""
}

// ProcessExists is whether kill(pid, 0) finds the process, counting EPERM as found. A pid outside
// 0..2^31-1 does not exist.
func ProcessExists(pid int) bool {
	if pid < 0 || pid > math.MaxInt32 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
