package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const commandTimeout = 30 * time.Second

// When the ldconfig cache misses, ctypes.util.find_library falls back to a
// compiler link with a temporary output file. The audit hook refuses every write
// and every subprocess except `/sbin/ldconfig -p` (whose stdin subprocess opens
// /dev/null read-write) and prints each refusal, so a miss is observed, not
// hidden. dlinfo and /proc/self/maps report the file the loader mapped, which a
// SONAME alone does not name.
const libpqScript = `import ctypes
import ctypes.util
import json
import os
import stat
import sys

refused = []

def read_only(event, args):
    if event == "open" and args[0] != os.devnull and args[2] & (os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_TRUNC | os.O_APPEND):
        refused.append([event, str(args[0])])
        raise PermissionError("read-only libpq probe refused a file write")
    if event == "subprocess.Popen" and (args[0] != "/sbin/ldconfig" or list(args[1]) != ["/sbin/ldconfig", "-p"]):
        refused.append([event, str(args[0])])
        raise PermissionError("read-only libpq probe refused a discovery subprocess")

sys.addaudithook(read_only)
try:
    name = ctypes.util.find_library("pq")
finally:
    print(json.dumps({"refused": refused}), flush=True)
print(json.dumps({"find_library": name}), flush=True)
if name is None:
    sys.exit("ctypes.util.find_library returned None for pq")
library = ctypes.CDLL(name)

class LinkMap(ctypes.Structure):
    _fields_ = [("l_addr", ctypes.c_void_p), ("l_name", ctypes.c_char_p)]

link = ctypes.POINTER(LinkMap)()
dlinfo = ctypes.CDLL(None).dlinfo
dlinfo.argtypes = [ctypes.c_void_p, ctypes.c_int, ctypes.c_void_p]
dlinfo.restype = ctypes.c_int
if dlinfo(library._handle, 2, ctypes.byref(link)) != 0 or not link:
    sys.exit("dlinfo RTLD_DI_LINKMAP failed for the loaded pq handle")
loaded = os.fsdecode(link.contents.l_name)
print(json.dumps({"loader_path": loaded}), flush=True)
real = os.path.realpath(loaded, strict=True)
print(json.dumps({"realpath": real, "regular_file": stat.S_ISREG(os.stat(real).st_mode)}), flush=True)
with open("/proc/self/maps") as maps:
    mapped = sorted({fields[5] for fields in (line.rstrip("\n").split(maxsplit=5) for line in maps) if len(fields) == 6 and "libpq" in os.path.basename(fields[5])})
print(json.dumps({"mapped_paths": mapped}), flush=True)
if not os.path.isabs(loaded) or real not in mapped:
    sys.exit("the loader path of pq is not absolute or its real file is not mapped")
`

type observation struct {
	label string
	args  []string
}

var observations = []observation{
	{"python-sysconfig", []string{"python3", "-B", "-c", `import json, sysconfig; print(json.dumps({key: sysconfig.get_path(key) for key in ("stdlib", "platstdlib")}, sort_keys=True))`}},
	{"perl-config", []string{"perl", "-MConfig", "-e", `print "$_\t$Config{$_}\n" for qw(privlibexp archlibexp);`}},
	// exec of a quoted literal keeps the fixture's command on its first line.
	{"libpq-loaded-file", []string{"python3", "-B", "-c", "exec(" + strconv.Quote(libpqScript) + ")"}},
	{"uname", []string{"uname", "-r", "-m"}},
	{"clock-ticks", []string{"getconf", "CLK_TCK"}},
	{"kernel-pid-max", []string{"cat", "/proc/sys/kernel/pid_max"}},
	{"kernel-yama-ptrace-scope", []string{"cat", "/proc/sys/kernel/yama/ptrace_scope"}},
	{"kernel-apparmor-restrict-unprivileged-userns", []string{"cat", "/proc/sys/kernel/apparmor_restrict_unprivileged_userns"}},
	{"sudo-n-true", []string{"sudo", "-n", "true"}},
}

func main() {
	os.Exit(execute())
}

func execute() int {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: capture-runtime-inputs <empty output directory>")
		return 2
	}
	out, err := prepareOutput(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "capture output: %v\n", err)
		return 2
	}
	metadata, err := json.MarshalIndent(map[string]any{
		"architecture":            runtime.GOARCH,
		"operating_system":        runtime.GOOS,
		"original_argv":           os.Args,
		"command_timeout_seconds": int(commandTimeout / time.Second),
	}, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(out, "capture.json"), append(metadata, '\n'), 0o644)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "evidence storage: capture.json: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var storageErrors []error
	for _, o := range observations {
		if ctx.Err() != nil {
			break
		}
		if err := capture(ctx, out, o); err != nil {
			storageErrors = append(storageErrors, fmt.Errorf("%s: %w", o.label, err))
		}
	}
	// A command's failure is an observation; only lost evidence fails the capture.
	storageErr := errors.Join(storageErrors...)
	storageText := ""
	if storageErr != nil {
		storageText = storageErr.Error() + "\n"
		fmt.Fprintf(os.Stderr, "evidence storage: %v\n", storageErr)
	}
	if err := os.WriteFile(filepath.Join(out, "capture.storage-errors"), []byte(storageText), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "evidence storage: capture.storage-errors: %v\n", err)
		storageErr = errors.Join(storageErr, err)
	}
	if ctx.Err() != nil {
		fmt.Fprintf(os.Stderr, "capture interrupted: %v\n", ctx.Err())
	}
	status := 0
	if storageErr != nil || ctx.Err() != nil {
		status = 1
	}
	if err := os.WriteFile(filepath.Join(out, "capture.status"), []byte(strconv.Itoa(status)+"\n"), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "evidence storage: capture.status: %v\n", err)
		return 1
	}
	return status
}

func prepareOutput(path string) (string, error) {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return "", err
	}
	out, err := filepath.Abs(path)
	if err == nil {
		out, err = filepath.EvalSymlinks(out)
	}
	if err != nil {
		return "", err
	}
	dir, err := os.Open(out)
	if err != nil {
		return "", err
	}
	names, readErr := dir.Readdirnames(1)
	closeErr := dir.Close()
	if len(names) != 0 {
		return "", fmt.Errorf("output directory is not empty: %s", out)
	}
	if !errors.Is(readErr, io.EOF) {
		return "", errors.Join(readErr, closeErr)
	}
	return out, closeErr
}

func commandLine(args []string) string {
	var line strings.Builder
	line.WriteString("# command:")
	for _, arg := range args {
		line.WriteString(" '")
		line.WriteString(strings.ReplaceAll(arg, "'", "'\\''"))
		line.WriteByte('\'')
	}
	line.WriteByte('\n')
	return line.String()
}

func capture(ctx context.Context, out string, o observation) (storageErr error) {
	prefix := filepath.Join(out, o.label)
	line := commandLine(o.args)
	if err := os.WriteFile(prefix+".command", []byte(line), 0o644); err != nil {
		return err
	}
	stdout, err := os.OpenFile(prefix+".stdout", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer func() { storageErr = errors.Join(storageErr, stdout.Close()) }()
	stderr, err := os.OpenFile(prefix+".stderr", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer func() { storageErr = errors.Join(storageErr, stderr.Close()) }()

	// Files, not pipes: a descendant holding a pipe open cannot delay Wait. The
	// process group lets the deadline kill find_library's subprocesses too.
	commandCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	cmd := exec.CommandContext(commandCtx, o.args[0], o.args[1:]...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	runErr := cmd.Start()
	started := runErr == nil
	if started {
		runErr = cmd.Wait()
	}
	deadlineExceeded := errors.Is(commandCtx.Err(), context.DeadlineExceeded)
	cancel()

	status := 126
	var processExitCode *int
	if cmd.ProcessState != nil {
		exitCode := cmd.ProcessState.ExitCode()
		processExitCode = &exitCode
		status = exitCode
		if state, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && state.Signaled() {
			status = 128 + int(state.Signal())
		}
	} else if errors.Is(runErr, exec.ErrNotFound) || errors.Is(runErr, os.ErrNotExist) {
		status = 127
	}
	errorText := ""
	if runErr != nil {
		errorText = runErr.Error()
	}
	execution, err := json.MarshalIndent(map[string]any{
		"argv":                o.args,
		"resolved_executable": cmd.Path,
		"started":             started,
		"process_exit_code":   processExitCode,
		"shell_status":        status,
		"deadline_exceeded":   deadlineExceeded,
		"error":               errorText,
	}, "", "  ")
	if err != nil {
		return err
	}
	return errors.Join(
		os.WriteFile(prefix+".execution.json", append(execution, '\n'), 0o644),
		os.WriteFile(prefix+".status", []byte(strconv.Itoa(status)+"\n"), 0o644),
		writeFixture(prefix+".txt", line, stdout),
		writeFixture(prefix+".stderr.txt", line, stderr),
	)
}

func writeFixture(path, line string, stream *os.File) error {
	fixture, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, writeErr := io.WriteString(fixture, line)
	_, seekErr := stream.Seek(0, io.SeekStart)
	var copyErr error
	if writeErr == nil && seekErr == nil {
		_, copyErr = io.Copy(fixture, stream)
	}
	return errors.Join(writeErr, seekErr, copyErr, fixture.Close())
}
