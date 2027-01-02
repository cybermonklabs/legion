package toolwrap

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const inheritedToolDirectory = "-inherited-dir"

var errActivationDeadline = errors.New("toolwrap: turn deadline passed before activation")

// RunHeld runs the held child's mode named by args (os.Args[1:]), using file for built-in tools.
// If no held mode matches, ok is false and the caller runs the supervisor.
func RunHeld(args []string, file func(name, receipt string, reply int64, state, stages *os.Root, stdin io.Reader, stdout io.Writer) int) (code int, ok bool) {
	if len(args) == 0 {
		return 0, false
	}
	mode, rest := args[0], args[1:]
	unprivileged := len(rest) > 0 && rest[0] == FlagUnprivileged
	if unprivileged {
		rest = rest[1:]
	}
	if mode != ModeExec && mode != ModeFile {
		return 0, false
	}
	if len(rest) < 2 || (mode == ModeFile && len(rest) != 4) {
		return 125, true
	}
	dir := rest[0]
	rest = rest[1:]
	if dir != inheritedToolDirectory || unprivileged {
		ready := os.NewFile(4, "directory-ready")
		if err := enterToolDirectory(dir); err != nil {
			fmt.Fprintf(ready, "%q: %v\n", dir, err)
			_ = ready.Close()
			return 125, true
		}
		_, err := ready.WriteString("\n")
		_ = ready.Close()
		if err != nil {
			return 125, true
		}
	}
	switch {
	case mode == ModeExec:
		return ExecHeld(unprivileged, rest), true
	case mode == ModeFile:
		if err := Gate(); err != nil {
			return 125, true
		}
		if unprivileged {
			if err := RequireNoCapabilities(); err != nil {
				fmt.Fprintln(os.Stderr, "toolwrap:", err)
				return 126, true
			}
		}
		reply, err := strconv.ParseInt(rest[2], 10, 64)
		if err != nil || reply <= 0 {
			fmt.Fprintln(os.Stderr, "toolwrap: invalid file tool reply sequence")
			return 125, true
		}
		stateFD := os.NewFile(5, "session-file-state")
		state, err := os.OpenRoot("/proc/self/fd/5")
		_ = stateFD.Close()
		if err != nil {
			fmt.Fprintf(os.Stderr, "toolwrap: open session file state: %v\n", err)
			return 125, true
		}
		defer state.Close()
		stageFD := os.NewFile(6, "executor-file-stages")
		stages, err := os.OpenRoot("/proc/self/fd/6")
		_ = stageFD.Close()
		if err != nil {
			fmt.Fprintf(os.Stderr, "toolwrap: open executor staging state: %v\n", err)
			return 125, true
		}
		defer stages.Close()
		return file(rest[0], rest[1], reply, state, stages, os.Stdin, os.Stdout), true
	}
	return 0, false
}

// Gate waits for the supervisor's line on fd 3 and closes it. If the supervisor ends
// before writing the line, the pipe reaches EOF and the tool must not run.
func Gate() error {
	gate := os.NewFile(3, "gate")
	defer gate.Close()
	line, err := bufio.NewReaderSize(gate, 40).ReadSlice('\n')
	if err != nil || len(line) == 1 {
		return err
	}
	deadline, err := time.Parse(time.RFC3339Nano, string(line[:len(line)-1]))
	if err != nil {
		return err
	}
	if !time.Now().Before(deadline) {
		return errActivationDeadline
	}
	return nil
}

// RequireNoCapabilities checks the child's effective and permitted capability sets.
func RequireNoCapabilities() error {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return fmt.Errorf("read CapEff and CapPrm: %w", err)
	}
	capSet := func(name []byte) []byte {
		_, rest, _ := bytes.Cut(status, name)
		line, _, _ := bytes.Cut(rest, []byte("\n"))
		return bytes.TrimSpace(line)
	}
	eff, prm := capSet([]byte("\nCapEff:")), capSet([]byte("\nCapPrm:"))
	for _, set := range [][]byte{eff, prm} {
		if n, err := strconv.ParseUint(string(set), 16, 64); err != nil || n != 0 {
			return fmt.Errorf("tool user must have no capabilities: CapEff=%q CapPrm=%q", eff, prm)
		}
	}
	return nil
}

// ExecHeld replaces the held child with the tool, keeping the pid, process group and start
// time in the record. It returns an exit status only if it cannot run the tool.
func ExecHeld(unprivileged bool, argv []string) int {
	if err := Gate(); err != nil {
		return 125
	}
	if unprivileged {
		if err := RequireNoCapabilities(); err != nil {
			fmt.Fprintln(os.Stderr, "toolwrap:", err)
			return 126
		}
	}
	if len(argv) == 0 {
		return 2
	}
	path, err := lookPath(argv[0])
	if err == nil {
		err = syscall.Exec(path, argv, os.Environ())
	}
	fmt.Fprintf(os.Stderr, "toolwrap: exec %s: %v\n", argv[0], err)
	return 127
}

func lookPath(name string) (string, error) {
	if _, set := os.LookupEnv("PATH"); !set && !strings.ContainsRune(name, '/') {
		for _, dir := range [...]string{"/usr/local/bin", "/usr/bin", "/bin"} {
			if path, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
				return path, nil
			}
		}
		return "", exec.ErrNotFound
	}
	path, err := exec.LookPath(name)
	if errors.Is(err, exec.ErrDot) {
		return path, nil
	}
	return path, err
}
