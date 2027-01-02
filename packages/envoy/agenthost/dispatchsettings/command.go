package dispatchsettings

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	defaultCommandTimeoutMs = 10_000
	longestCommandTimeoutMs = 2_147_483_647
	failureKept             = 60 * time.Second
	watchScript             = `exec 3<&0; (while read -r line <&3; do :; done; kill -s KILL -- -$$) </dev/null >/dev/null 2>&1 & exec "$0" "$@" </dev/null 3<&-`
	temporaryLetters        = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

var commandTimeoutDigits = regexp.MustCompile(`^[1-9][0-9]*$`)

func commandTimeoutMs(env Env) int64 {
	text := env.get("ENVOY_COMMAND_TIMEOUT_MS")
	if !commandTimeoutDigits.MatchString(text) {
		return defaultCommandTimeoutMs
	}
	ms, err := strconv.ParseInt(text, 10, 64)
	if err != nil || ms > longestCommandTimeoutMs {
		return defaultCommandTimeoutMs
	}
	return ms
}

// CommandTimeout is commandTimeoutMs(env), the bound on one token command: ENVOY_COMMAND_TIMEOUT_MS
// when it is a whole number of milliseconds from 1 to 2147483647 written in digits, else 10 s.
func CommandTimeout(env Env) time.Duration {
	return time.Duration(commandTimeoutMs(env)) * time.Millisecond
}

type commandOutcome struct {
	value    string
	failure  string
	failed   bool
	timedOut bool
	at       time.Time
}

func (o commandOutcome) kept() bool {
	return !o.failed || o.timedOut || time.Since(o.at) < failureKept
}

type commandRunning struct {
	done    chan struct{}
	outcome commandOutcome
}

var commandState = struct {
	sync.Mutex
	outcomes map[string]commandOutcome
	runs     map[string]*commandRunning
}{outcomes: map[string]commandOutcome{}, runs: map[string]*commandRunning{}}

func fileValue(value, field, filePath string, env Env, commands func() CommandMode, kept bool) (string, error) {
	if !strings.HasPrefix(value, "!") {
		if !hookkit.Sendable(value) {
			return "", errors.New(filePath + ": " + field + " holds whitespace or a control character")
		}
		return value, nil
	}
	command := value[1:]
	cwd := filepath.Dir(resolvePath(filePath))
	key := hookkit.StringifyValue([]any{command, filePath, cwd})
	commandState.Lock()
	outcome, have := commandState.outcomes[key]
	commandState.Unlock()
	if !have || !outcome.kept() {
		var ran *commandOutcome
		if !kept {
			var err error
			if ran, err = commandRun(key, command, env, cwd, commands); err != nil {
				return "", err
			}
		}
		switch {
		case ran != nil:
			outcome = *ran
		case !have:
			return "", errors.New(filePath + ": " + field + "'s command has not run in this process yet, and this read does not run it")
		}
	}
	if outcome.failed {
		return "", errors.New(filePath + ": " + field + "'s command " + outcome.failure)
	}
	return outcome.value, nil
}

func awaitRun(running *commandRunning) *commandOutcome {
	<-running.done
	outcome := running.outcome
	return &outcome
}

func commandRun(key, command string, env Env, cwd string, commands func() CommandMode) (*commandOutcome, error) {
	commandState.Lock()
	running := commandState.runs[key]
	commandState.Unlock()
	if running != nil {
		return awaitRun(running), nil
	}
	file, err := unnamedFile(env)
	if err != nil {
		return nil, err
	}
	commandState.Lock()
	completed, have := commandState.outcomes[key]
	started := commandState.runs[key]
	commandState.Unlock()
	if have && completed.kept() {
		_ = file.Close()
		return &completed, nil
	}
	if started == nil && commands != nil && commands() == KeepCommands {
		_ = file.Close()
		if have {
			return &completed, nil
		}
		return nil, nil
	}
	commandState.Lock()
	if started = commandState.runs[key]; started != nil {
		commandState.Unlock()
		_ = file.Close()
		return awaitRun(started), nil
	}
	running = &commandRunning{done: make(chan struct{})}
	commandState.runs[key] = running
	commandState.Unlock()
	outcome := runCommand(command, env, cwd, file)
	outcome.at = time.Now()
	commandState.Lock()
	commandState.outcomes[key] = outcome
	delete(commandState.runs, key)
	commandState.Unlock()
	running.outcome = outcome
	close(running.done)
	return &outcome, nil
}

func commandTemporaryDirectory(env Env) string {
	directory := "/tmp"
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		if value, ok := env.nonEmpty(name); ok {
			directory = value
			break
		}
	}
	if len(directory) > 1 && strings.HasSuffix(directory, "/") {
		directory = directory[:len(directory)-1]
	}
	return directory
}

func makeTemporaryDirectory(prefix string) (string, error) {
	for {
		var random [6]byte
		_, _ = rand.Read(random[:])
		suffix := make([]byte, len(random))
		for i, b := range random {
			suffix[i] = temporaryLetters[int(b)%len(temporaryLetters)]
		}
		directory := prefix + string(suffix)
		err := syscall.Mkdir(directory, 0o700)
		if err == nil {
			return directory, nil
		}
		if !errors.Is(err, syscall.EEXIST) {
			return "", hookkit.NodeError(err, "mkdtemp", directory, "")
		}
	}
}

func unnamedFile(env Env) (*os.File, error) {
	directory, err := makeTemporaryDirectory(filepath.Join(commandTemporaryDirectory(env), "envoy-command-"))
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(directory)
	if err := os.Chmod(directory, 0o700); err != nil {
		return nil, hookkit.NodeError(err, "chmod", directory, "")
	}
	path := filepath.Join(directory, "stdout")
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, hookkit.NodeError(err, "open", path, "")
	}
	return file, nil
}

func spawnMessage(err error) string {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return hookkit.MessageFor(hookkit.NodeError(err, "posix_spawn", "/bin/sh", ""))
}

func failed(failure string) commandOutcome {
	return commandOutcome{failure: failure, failed: true}
}

func runCommand(command string, env Env, cwd string, file *os.File) commandOutcome {
	defer file.Close()
	timeoutMs := commandTimeoutMs(env)
	reader, writer, err := os.Pipe()
	if err != nil {
		return failed("could not start: " + spawnMessage(err))
	}
	child := exec.Command("/bin/sh", "-c", watchScript, "/bin/sh", "-c", command)
	child.Dir = hookkit.WellFormed(cwd)
	child.Env = env.environ()
	child.Stdin = reader
	child.Stdout = file
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return failed("could not start: " + spawnMessage(err))
	}
	_ = reader.Close()
	pid := child.Process.Pid
	var closing sync.Once
	endGroup := func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		closing.Do(func() { _ = writer.Close() })
	}
	var timedOut atomic.Bool
	timer := time.AfterFunc(time.Duration(timeoutMs)*time.Millisecond, func() {
		timedOut.Store(true)
		endGroup()
	})
	_ = child.Wait()
	timer.Stop()
	endGroup()
	if timedOut.Load() {
		outcome := failed("did not finish within " + hookkit.FormatJSNumber(float64(timeoutMs)/1000) + " s, and does not run again in this process")
		outcome.timedOut = true
		return outcome
	}
	if status, ok := child.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return failed("exited with " + unix.SignalName(status.Signal()))
	}
	if code := child.ProcessState.ExitCode(); code != 0 {
		return failed("exited with status " + strconv.Itoa(code))
	}
	info, err := file.Stat()
	if err != nil {
		return failed("printed nothing")
	}
	output := make([]byte, info.Size())
	read := 0
	for read < len(output) {
		n, err := file.ReadAt(output[read:], int64(read))
		read += n
		if n == 0 || err != nil {
			break
		}
	}
	value := hookkit.TrimJS(decodeUTF8(output[:read]))
	if value == "" {
		return failed("printed nothing")
	}
	if !hookkit.Sendable(value) {
		return failed("printed more than one line, or whitespace inside its value")
	}
	return commandOutcome{value: value}
}
