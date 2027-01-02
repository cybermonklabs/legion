package leakguardtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

// Starts records what a Starter from RefusingStarts did.
type Starts struct {
	mu         sync.Mutex
	refused    map[string]int
	attempts   int
	started    []*exec.Cmd
	dones      map[*exec.Cmd]int
	beforeExit int
}

// RefusingStarts returns a procgroup.Starter that refuses the first refusals starts of each
// command, told apart by its arguments after the program, with errno, as exec.Cmd.Start reports
// gVisor's refusal of the child's process group: it starts a program that does not exist in the
// command's place, so the pipes that start made are closed and no child runs, and returns the
// error naming the command's own program. Each later start goes through start, and its done is
// counted.
func RefusingStarts(t testing.TB, start procgroup.Starter, refusals int, errno syscall.Errno) (procgroup.Starter, *Starts) {
	t.Helper()
	missing := filepath.Join(t.TempDir(), "missing")
	s := &Starts{refused: map[string]int{}, dones: map[*exec.Cmd]int{}}
	return func(cmd *exec.Cmd) (func(), error) {
		key := strings.Join(cmd.Args[1:], "\x00")
		s.mu.Lock()
		s.attempts++
		refuse := s.refused[key] < refusals
		if refuse {
			s.refused[key]++
		}
		s.mu.Unlock()
		if refuse {
			program := cmd.Path
			cmd.Path = missing
			if err := cmd.Start(); err == nil {
				t.Errorf("the start of the missing program %s succeeded, want it to fail and close the pipes it made", missing)
			}
			return nil, &os.PathError{Op: "fork/exec", Path: program, Err: errno}
		}
		done, err := start(cmd)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.started = append(s.started, cmd)
		s.dones[cmd] = 0
		s.mu.Unlock()
		return func() {
			s.mu.Lock()
			s.dones[cmd]++
			if cmd.ProcessState == nil {
				s.beforeExit++
			}
			s.mu.Unlock()
			done()
		}, nil
	}, s
}

// Attempts is how many starts the Starter was given, refused ones included.
func (s *Starts) Attempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts
}

// Dones lists, for each command the Starter started, in the order it started them, how many
// times its done ran, and counts the runs of a done before its command's exit was read.
func (s *Starts) Dones() (runs []int, beforeExit int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	runs = make([]int, 0, len(s.started))
	for _, cmd := range s.started {
		runs = append(runs, s.dones[cmd])
	}
	return runs, s.beforeExit
}
