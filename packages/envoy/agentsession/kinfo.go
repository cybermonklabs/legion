package agentsession

import (
	"bytes"
	"fmt"
)

type kinfo struct {
	PID    int
	Comm   []byte
	Parent int
	Zombie bool
}

func kinfoAncestry(parent int, read func(pid int) (kinfo, error)) ([]Process, error) {
	return walk(parent, func(pid int) (Process, int, error) {
		info, err := read(pid)
		if err != nil {
			return Process{}, 0, fmt.Errorf("sysctl kern.proc.pid.%d: %w", pid, err)
		}
		if info.PID != pid {
			return Process{}, 0, fmt.Errorf("sysctl kern.proc.pid.%d: no such process", pid)
		}
		if info.Zombie {
			return Process{}, 0, fmt.Errorf("sysctl kern.proc.pid.%d: the process is a zombie, so it is not live", pid)
		}
		comm, _, _ := bytes.Cut(info.Comm, []byte{0})
		return Process{PID: pid, Comm: string(comm)}, info.Parent, nil
	})
}
