package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"golang.org/x/sys/unix"
)

const fileLimit = 4 << 20

var sessionSegment = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func validSession(id string) bool { return id != "." && id != ".." && sessionSegment.MatchString(id) }

func (h hook) home() string {
	if value := h.env("HOME"); value != "" {
		return value
	}
	home, _ := os.UserHomeDir()
	return home
}

func (h hook) stateDirectory(session string) (string, error) {
	if !validSession(session) {
		return "", fmt.Errorf("dispatch: the session id %q is not 1-128 letters, digits, \".\", \"_\" or \"-\"", session)
	}
	root := first(h.env("DISPATCH_STATE_DIR"), filepath.Join(first(h.env("XDG_STATE_HOME"), filepath.Join(h.home(), ".local", "state")), "dispatch"))
	return filepath.Join(root, "sessions", session), nil
}

func encodedSegment(value string) string {
	const hex = "0123456789ABCDEF"
	var result strings.Builder
	for i := range len(value) {
		b := value[i]
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.ContainsRune("-_.!~*'()", rune(b)) {
			result.WriteByte(b)
		} else {
			result.WriteByte('%')
			result.WriteByte(hex[b>>4])
			result.WriteByte(hex[b&15])
		}
	}
	if value == "." || value == ".." {
		return strings.Repeat("%2E", len(value))
	}
	return result.String()
}

func readLimited(path string) ([]byte, error) {
	file, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, fileLimit+1))
	if err == nil && len(data) > fileLimit {
		err = errors.New("file exceeds 4 MiB")
	}
	return data, err
}

func openRegular(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("expected a regular file")
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func readJSON(path string, target any) error {
	data, err := readLimited(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func writeState(path string, value any) error {
	data, err := jsonBytes(value)
	if err != nil {
		return err
	}
	return writeAtomic(path, data)
}

func removeFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func lockFile(ctx context.Context, path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() { _ = file.Close() }, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			break
		}
		if !pause(ctx, 5*time.Millisecond) {
			err = ctx.Err()
			break
		}
	}
	_ = file.Close()
	return nil, err
}

func pause(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func procFields(pid int) []string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil
	}
	_, after, ok := strings.Cut(string(data[strings.LastIndexByte(string(data), ')')+1:]), " ")
	if !ok {
		return nil
	}
	return strings.Fields(after)
}

func processStarted(ctx context.Context, pid int) string {
	if fields := procFields(pid); len(fields) > 19 {
		return fields[19]
	}
	out, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "lstart=").Output()
	if err != nil {
		return ""
	}
	if start := strings.TrimSpace(string(out)); start != "" {
		return "ps:" + start
	}
	return ""
}

func processExists(pid int) bool {
	return pid > 0 && !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func (h hook) harnessPID(ctx context.Context) int {
	for _, key := range []string{"CODEX_CLI_PID", "CODEX_PID"} {
		if h.host != agentsession.Codex {
			break
		}
		if pid, err := strconv.Atoi(h.env(key)); err == nil && pid > 0 {
			return pid
		}
	}
	detected := agentsession.Detect(func(key string) (string, bool) {
		if key == agentsession.SocketVar || key == agentsession.SocketKindVar {
			return "", false
		}
		value := h.env(key)
		return value, value != ""
	}, agentsession.ProcessAncestry)
	if detected.Harness == h.host && detected.HarnessPID > 0 {
		return detected.HarnessPID
	}
	return os.Getppid()
}
