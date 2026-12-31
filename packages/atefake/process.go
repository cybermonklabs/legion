package atefake

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ErrFreezeTimeout reports that an actor's process tree did not freeze or thaw
// within Config.ProcessTimeout. The actor keeps its interim state, so the same
// call can be retried.
var ErrFreezeTimeout = status.Error(codes.DeadlineExceeded, "actor process tree did not freeze or thaw within the fake's process timeout")

type process struct {
	cmd     *exec.Cmd
	log     *os.File
	group   cgroup
	done    chan struct{}
	frozen  bool
	timeout time.Duration

	signals sync.Mutex
	reaped  bool
}

var (
	killGroup  = func(pgid int, sig syscall.Signal) error { return syscall.Kill(-pgid, sig) }
	waitExited = waitForExit
)

func metadataDir(root, execution string) string {
	return filepath.Join(root, "run", "ate"+execution)
}

func (a *localActor) writeMetadata(activation string) error {
	meta := a.record.Metadata
	for name, value := range map[string]string{"actor-name": meta.Name, "atespace": meta.Atespace, "actor-uid": meta.Uid, "activation-uid": activation} {
		if err := os.WriteFile(filepath.Join(a.paths.Metadata, name), []byte(value), 0600); err != nil {
			return err
		}
	}
	return nil
}

func startProcess(root, activation string, command []string, paths Paths, timeout time.Duration) (*process, error) {
	cmd := exec.Command(command[0], command[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Dir = paths.Volume
	cmd.Env = append(os.Environ(), "ATEFAKE_SHARE="+paths.Share, "ATEFAKE_VOLUME="+paths.Volume, "ATEFAKE_METADATA="+paths.Metadata)
	log, err := os.OpenFile(filepath.Join(paths.Share, "pid1.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = log, log
	group, err := startInCgroup(cmd, root, activation)
	if err != nil {
		_ = log.Close()
		return nil, err
	}
	return &process{cmd: cmd, log: log, group: group, done: make(chan struct{}), timeout: timeout}, nil
}

func (p *process) freeze(ctx context.Context, stop bool) error {
	limited, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	var err error
	switch {
	case p.group != "":
		err = p.group.freeze(limited, stop)
	case stop:
		err = p.stopGroup(limited)
	default:
		err = p.signalGroup(syscall.SIGCONT)
	}
	switch {
	case err == nil:
		p.frozen = stop
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		return ErrFreezeTimeout
	}
	return err
}

type groupMember struct {
	pid, parent int
	stopped     bool
}

func stopProcessGroup(ctx context.Context, pgid int) error {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	var previous []groupMember
	for {
		members, err := processGroupMembers(ctx, pgid)
		if err != nil {
			return err
		}
		slices.SortFunc(members, func(a, b groupMember) int { return a.pid - b.pid })
		stopped := len(members) > 0
		for _, member := range members {
			if member.stopped {
				continue
			}
			stopped = false
			i, found := slices.BinarySearchFunc(members, member.parent, func(a groupMember, pid int) int { return a.pid - pid })
			if found && !members[i].stopped {
				continue
			}
			if !found && member.parent > 0 {
				if parentGroup, err := syscall.Getpgid(member.parent); err == nil && parentGroup == pgid {
					continue
				}
			}
			group, err := syscall.Getpgid(member.pid)
			if errors.Is(err, syscall.ESRCH) || err == nil && group != pgid {
				continue
			}
			if err != nil {
				return err
			}
			if err := syscall.Kill(member.pid, syscall.SIGSTOP); err != nil && !errors.Is(err, syscall.ESRCH) {
				return err
			}
		}
		if stopped && slices.Equal(previous, members) {
			return nil
		}
		if stopped {
			previous = members
		} else {
			previous = nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func stoppedTask(state byte) bool {
	return state == 'T' || state == 't' || state == 'Z' || state == 'X'
}

func (p *process) signalLeader(sig syscall.Signal) error {
	err := p.cmd.Process.Signal(sig)
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

func (p *process) signalGroup(sig syscall.Signal) error {
	p.signals.Lock()
	defer p.signals.Unlock()
	if p.reaped {
		return syscall.ESRCH
	}
	return killGroup(p.cmd.Process.Pid, sig)
}

func (p *process) stopGroup(ctx context.Context) error {
	p.signals.Lock()
	defer p.signals.Unlock()
	if p.reaped {
		return syscall.ESRCH
	}
	return stopProcessGroup(ctx, p.cmd.Process.Pid)
}

func (p *process) reap() {
	defer close(p.done)
	defer p.log.Close()
	if err := waitExited(p.cmd.Process.Pid); err != nil {
		rest := "the fake does not kill the rest of its process group"
		p.signals.Lock()
		if p.group != "" {
			rest = "the fake kills the rest of its cgroup when it stops the process"
		}
		p.signals.Unlock()
		_, _ = fmt.Fprintf(p.log, "atefake: wait for process %d to exit failed: %v; %s\n", p.cmd.Process.Pid, err, rest)
		_ = p.cmd.Wait()
		p.signals.Lock()
		p.reaped = true
		p.signals.Unlock()
		return
	}
	p.signals.Lock()
	defer p.signals.Unlock()
	if p.group == "" {
		_ = killGroup(p.cmd.Process.Pid, syscall.SIGKILL)
	}
	_ = p.cmd.Wait()
	p.reaped = true
}

func (p *process) stop() error {
	if p.group != "" {
		ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
		defer cancel()
		if err := p.group.kill(ctx); err != nil {
			return err
		}
	} else if err := p.signalGroup(syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	select {
	case <-p.done:
		return nil
	case <-time.After(p.timeout):
		return errors.New("actor process did not exit within the process timeout after SIGKILL")
	}
}

func (a *localActor) stop() error {
	if a.proc == nil {
		return nil
	}
	if err := a.proc.stop(); err != nil {
		return err
	}
	a.proc = nil
	return nil
}

func (a *localActor) hasLiveExecution() bool {
	return a.proc != nil && !a.proc.frozen
}

func (s *Server) orphanActor(a *localActor) {
	s.orphans[a.proc] = signaled{actor: a, activation: a.activation}
	a.proc = nil
}

func (s *Server) hasOrphans(a *localActor) bool {
	for _, owner := range s.orphans {
		if owner.actor == a {
			return true
		}
	}
	return false
}

func (s *Server) stopOrphan(p *process) error {
	if err := p.stop(); err != nil {
		return err
	}
	a := s.orphans[p].actor
	delete(s.orphans, p)
	if s.actors[metaID(a.record.Metadata)] != a && !s.hasOrphans(a) {
		return os.RemoveAll(filepath.Dir(a.paths.Share))
	}
	return nil
}

func (s *Server) observeExit(a *localActor, p *process) {
	go func() {
		p.reap()
		s.mu.Lock()
		defer s.mu.Unlock()
		if a.proc == p {
			_ = a.crash("PID 1 exited")
		} else if _, ok := s.orphans[p]; ok {
			_ = s.stopOrphan(p)
		}
	}()
}
