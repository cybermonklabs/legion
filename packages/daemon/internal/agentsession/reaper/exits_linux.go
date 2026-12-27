package reaper

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/google/uuid"
)

// Exits are kept beside the socket, one JSON line per attempt, appended and fsynced as each child
// is reaped. The reaper is the child's parent, so it is the only process that can wait for it;
// an executor that restarts reads the result from here rather than waiting on a process that is
// not its child.
const exitsName = "exits.jsonl"

// Exit is what became of one attempt's child, as its parent saw it.
type Exit struct {
	Code    int  `json:"code"`
	Signal  int  `json:"signal,omitempty"`
	Unknown bool `json:"unknown,omitempty"`
}

type exitLine struct {
	AttemptID uuid.UUID `json:"attempt_id"`
	Exit      Exit      `json:"exit"`
}

func exitsPath(socket string) string { return filepath.Join(filepath.Dir(socket), exitsName) }

// recordExit waits for the child and keeps what became of it, durably, before anything can ask.
// A child whose status the kernel cannot give is recorded as unknown rather than as a clean exit:
func (s *Supervisor) recordExit(id uuid.UUID, cmd *exec.Cmd) {
	pid := cmd.Process.Pid
	waitErr := cmd.Wait()
	// The tool was started in a process group of its own, so anything it left behind is in that
	// group. Ending it here is what stops a backgrounded child outliving the call that made it:
	// the reaper knows the group is finished with, and is never a member of it, so this can
	// never reach the reaper itself.
	if pid > 0 {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	exit := Exit{}
	switch state := cmd.ProcessState; {
	case state == nil:
		exit.Unknown = true
	default:
		exit.Code = state.ExitCode()
		if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			exit.Signal = int(status.Signal())
		}
		if exit.Code < 0 && exit.Signal == 0 {
			// A negative code with no signal is a status this process cannot read, which is not
			// the same as a clean exit and must not be recorded as one.
			exit.Unknown = true
		}
	}
	var status *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &status) && cmd.ProcessState == nil {
		exit.Unknown = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, held := s.exits[id]; held {
		return
	}
	if err := s.keepExit(id, exit); err != nil {
		// The result is still answered in this process even when it could not be written, so a
		// live executor is not left waiting; a restart is what loses it, and the log of the
		// failure says so.
		s.logf("reaper: keep the exit of %s: %v", id, err)
	}
	s.exits[id] = exit
}

// keepExit appends one attempt's result durably. The caller holds s.mu.
func (s *Supervisor) keepExit(id uuid.UUID, exit Exit) error {
	f, err := os.OpenFile(s.exitsPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("reaper: keep exit: %w", err)
	}
	line, err := json.Marshal(exitLine{AttemptID: id, Exit: exit})
	if err != nil {
		return errors.Join(fmt.Errorf("reaper: keep exit: %w", err), f.Close())
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		return errors.Join(fmt.Errorf("reaper: keep exit: %w", err), f.Close())
	}
	if err := f.Sync(); err != nil {
		return errors.Join(fmt.Errorf("reaper: keep exit: %w", err), f.Close())
	}
	return f.Close()
}

// readExits reads back what an earlier reaper on this socket recorded, so a restart answers for
// children it no longer has.
func readExits(path string) (map[uuid.UUID]Exit, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[uuid.UUID]Exit{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reaper: read exits: %w", err)
	}
	defer f.Close()
	kept := map[uuid.UUID]Exit{}
	lines := bufio.NewReader(f)
	for {
		line, err := lines.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return kept, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reaper: read exits: %w", err)
		}
		var entry exitLine
		if err := json.Unmarshal(line, &entry); err != nil {
			return nil, fmt.Errorf("reaper: read exits: %w", err)
		}
		if entry.AttemptID == uuid.Nil {
			return nil, errors.New("reaper: a kept exit names no attempt")
		}
		if _, repeated := kept[entry.AttemptID]; !repeated {
			kept[entry.AttemptID] = entry.Exit
		}
	}
}

// Exit answers what became of an attempt's child. found is false while the child is still
// running, or for an attempt this reaper never started.
func (s *Supervisor) Exit(id uuid.UUID) (Exit, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	exit, held := s.exits[id]
	return exit, held
}

// Exit asks the reaper what became of an attempt's child, which the reaper waited for because it
// is the parent. An executor never waits on a process that is not its child.
func (c *Client) Exit(id uuid.UUID) (Exit, bool, error) {
	res, err := c.ask(request{Op: "exit", Attempt: id})
	if err != nil {
		return Exit{}, false, err
	}
	if res.Exit == nil {
		return Exit{}, false, nil
	}
	return *res.Exit, true, nil
}
