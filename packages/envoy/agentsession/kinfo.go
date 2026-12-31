package agentsession

import (
	"bytes"
	"fmt"
)

// kinfo is darwin's sysctl kern.proc.pid answer for one process id: the id of the process it
// describes (zero when no process has the id asked for), its p_comm and its parent.
type kinfo struct {
	PID    int
	Comm   []byte
	Parent int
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
		comm, _, _ := bytes.Cut(info.Comm, []byte{0})
		return Process{PID: pid, Comm: string(comm)}, info.Parent, nil
	})
}
