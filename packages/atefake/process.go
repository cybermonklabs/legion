package atefake

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const processDeadline = 3 * time.Second

type process struct {
	cmd   *exec.Cmd
	group cgroup
	done  chan struct{}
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

func startProcess(root, activation string, command []string, paths Paths) (*process, error) {
	cmd := exec.Command(command[0], command[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Dir = paths.Volume
	cmd.Env = append(os.Environ(), "ATEFAKE_SHARE="+paths.Share, "ATEFAKE_VOLUME="+paths.Volume, "ATEFAKE_METADATA="+paths.Metadata)
	log, err := os.OpenFile(filepath.Join(paths.Share, "pid1.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	cmd.Stdout, cmd.Stderr = log, log
	group, err := startInCgroup(cmd, root, activation)
	if err != nil {
		return nil, err
	}
	return &process{cmd: cmd, group: group, done: make(chan struct{})}, nil
}

func (p *process) freeze(ctx context.Context, stop bool) error {
	if p.group != "" {
		ctx, cancel := context.WithTimeout(ctx, processDeadline)
		defer cancel()
		return p.group.freeze(ctx, stop)
	}
	signal := syscall.SIGCONT
	if stop {
		signal = syscall.SIGSTOP
	}
	return syscall.Kill(-p.cmd.Process.Pid, signal)
}

func (p *process) signalLeader(sig syscall.Signal) error {
	err := p.cmd.Process.Signal(sig)
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

func (p *process) stop() error {
	if p.group != "" {
		ctx, cancel := context.WithTimeout(context.Background(), processDeadline)
		defer cancel()
		if err := p.group.kill(ctx); err != nil {
			return err
		}
	} else if err := syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	select {
	case <-p.done:
		return nil
	case <-time.After(processDeadline):
		return errors.New("actor process did not exit after SIGKILL")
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
	st := a.record.Status
	return a.proc != nil && (st.WorkerAssignment != nil || st.Crash != nil)
}

func (s *Server) orphanActor(a *localActor) {
	s.orphans[a.proc] = a
	a.proc = nil
}

func (s *Server) hasOrphans(a *localActor) bool {
	for _, owner := range s.orphans {
		if owner == a {
			return true
		}
	}
	return false
}

func (s *Server) forgetOrphan(p *process, a *localActor) error {
	delete(s.orphans, p)
	if s.actors[metaID(a.record.Metadata)] != a && !s.hasOrphans(a) {
		return os.RemoveAll(filepath.Dir(a.paths.Share))
	}
	return nil
}

func (s *Server) observeExit(a *localActor, p *process) {
	go func() {
		_ = p.cmd.Wait()
		close(p.done)
		s.mu.Lock()
		defer s.mu.Unlock()
		if a.proc == p {
			_ = a.crash("PID 1 exited")
		} else if orphan := s.orphans[p]; orphan != nil && p.stop() == nil {
			_ = s.forgetOrphan(p, orphan)
		}
	}()
}
