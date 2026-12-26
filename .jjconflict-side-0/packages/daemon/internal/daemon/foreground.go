package daemon

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

type terminalJob struct {
	fd, owner int
	echo      io.Writer
	ignored   bool
}

func foregroundOf(stdin io.Reader, echo io.Writer) *terminalJob {
	file, ok := stdin.(*os.File)
	if !ok {
		return nil
	}
	fd := int(file.Fd())
	if !term.IsTerminal(fd) {
		return nil
	}
	owner, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
	if err != nil || owner != syscall.Getpgrp() {
		return nil
	}
	return &terminalJob{fd: fd, owner: owner, echo: echo}
}

func (j *terminalJob) script(script string) string {
	if j == nil {
		return script
	}
	return "trap '' TSTP; trap 'interrupted=1' INT; (\n" + script + "\n); status=$?; [ -z \"${interrupted:-}\" ] || exit 130; exit $status"
}

func (j *terminalJob) attach(cmd *exec.Cmd) {
	if j == nil {
		return
	}
	cmd.SysProcAttr.Foreground, cmd.SysProcAttr.Ctty = true, j.fd
	if j.echo != nil {
		cmd.Stderr = io.MultiWriter(cmd.Stderr, &markerFilter{w: j.echo})
	}
	j.ignored = signal.Ignored(syscall.SIGTTOU)
	if !j.ignored {
		signal.Ignore(syscall.SIGTTOU)
	}
}

func (j *terminalJob) release() {
	if j == nil {
		return
	}
	_ = unix.IoctlSetPointerInt(j.fd, unix.TIOCSPGRP, j.owner)
	if !j.ignored {
		handled := make(chan os.Signal, 1)
		signal.Notify(handled, syscall.SIGTTOU)
		signal.Stop(handled)
	}
}

func (j *terminalJob) interrupted(state *os.ProcessState) bool {
	if j == nil || state == nil {
		return false
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	return ok && (status.Signaled() && status.Signal() == syscall.SIGINT ||
		status.Exited() && status.ExitStatus() == 128+int(syscall.SIGINT))
}

var marker = []byte("LEGION_PLUGIN_LOADED")

type markerFilter struct {
	w        io.Writer
	held     []byte
	dropping bool
}

func (f *markerFilter) Write(p []byte) (int, error) {
	var out []byte
	for _, b := range p {
		if f.dropping {
			f.dropping = b != '\n'
			continue
		}
		f.held = append(f.held, b)
		settled := 0
		for !bytes.HasPrefix(marker, f.held[settled:]) {
			settled++
		}
		out = append(out, f.held[:settled]...)
		f.held = f.held[settled:]
		if len(f.held) == len(marker) {
			f.held, f.dropping = nil, true
		}
	}
	if len(out) > 0 {
		_, _ = f.w.Write(out)
	}
	return len(p), nil
}
