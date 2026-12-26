package answerrunner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ExitWait is the maximum time a canceled answer waits for the runner's child-exit frame.
const ExitWait = 30 * time.Second

const exitPipeEnv = "LEGION_ANSWER_RELAY_EXIT"

// Exit is evidence that the runner reaped this invocation's child, not the daemon's relay.
// StartTicks is field 22 of the child's Linux proc stat. Status uses shell exit-code conventions.
type Exit struct {
	Invocation string
	PID         int
	StartTicks  uint64
	Status      int
}

// ExitWatch reads the relay's private evidence pipe. It is independent of both RPC streams,
// whose bytes belong to the child. Only the relay inherits the file descriptor.
type ExitWatch struct {
	pipe *os.File
	id   invocationID
}

// WatchExit attaches the pipe before starting the relay. Close the returned writer in the parent
// immediately after the start attempt and read the watch after the relay has been reaped.
func WatchExit(cmd *exec.Cmd) (*ExitWatch, *os.File, error) {
	read, write, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	var id invocationID
	rand.Read(id[:])
	fd := 3 + len(cmd.ExtraFiles)
	cmd.ExtraFiles = append(cmd.ExtraFiles, write)
	cmd.Env = append(cmd.Environ(), fmt.Sprintf("%s=%d:%x", exitPipeEnv, fd, id))
	return &ExitWatch{pipe: read, id: id}, write, nil
}

func (w *ExitWatch) Close() error { return w.pipe.Close() }

func (w *ExitWatch) Read(ctx context.Context) (Exit, error) {
	if deadline, ok := ctx.Deadline(); ok {
		if err := w.pipe.SetReadDeadline(deadline); err != nil {
			return Exit{}, err
		}
	}
	var payload [childIdentitySize + 1]byte
	if _, err := io.ReadFull(w.pipe, payload[:]); err != nil {
		return Exit{}, err
	}
	child, status, ok := decodeExit(payload[:])
	if !ok || child.ID != w.id {
		return Exit{}, fmt.Errorf("runner exit evidence does not identify this invocation")
	}
	return Exit{Invocation: hex.EncodeToString(w.id[:]), PID: int(child.PID), StartTicks: child.StartTicks, Status: status}, nil
}

func relayEvidence(env []string) (invocationID, *os.File, []string, error) {
	var id invocationID
	for i, entry := range env {
		value, found := strings.CutPrefix(entry, exitPipeEnv+"=")
		if !found {
			continue
		}
		fdText, idText, _ := strings.Cut(value, ":")
		if len(idText) != hex.EncodedLen(len(id)) {
			return id, nil, nil, fmt.Errorf("invalid private runner exit invocation")
		}
		fd, err := strconv.Atoi(fdText)
		decoded, idErr := hex.Decode(id[:], []byte(idText))
		if err != nil || fd < 3 || idErr != nil || decoded != len(id) || id == (invocationID{}) {
			return id, nil, nil, fmt.Errorf("invalid private runner exit descriptor")
		}
		file := os.NewFile(uintptr(fd), "answer runner exit evidence")
		syscall.CloseOnExec(fd)
		return id, file, append(env[:i], env[i+1:]...), nil
	}
	rand.Read(id[:])
	return id, nil, env, nil
}

func processStartTicks(pid int) (uint64, error) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, err
	}
	stat := string(raw)
	end := strings.LastIndexByte(stat, ')') // comm can contain parentheses or spaces.
	if end < 0 {
		return 0, fmt.Errorf("invalid proc stat for child %d", pid)
	}
	fields := strings.Fields(stat[end+1:])
	const startTicks = 22 - 3
	if len(fields) <= startTicks {
		return 0, fmt.Errorf("missing proc stat start ticks for child %d", pid)
	}
	ticks, err := strconv.ParseUint(fields[startTicks], 10, 64)
	if err != nil || ticks == 0 {
		return 0, fmt.Errorf("invalid proc stat start ticks for child %d", pid)
	}
	return ticks, nil
}
