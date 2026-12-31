package agentsession

import "fmt"

// Process is one ancestor of a process: its process id, the kernel's name of it (Linux's comm,
// darwin's p_comm) and the path of its executable, empty where it was not read.
type Process struct {
	PID  int
	Comm string
	Exe  string
}

// Ancestry reads the ancestors of a process, nearest first. With an error, the processes are
// those read before it.
type Ancestry func() ([]Process, error)

// MaxHops is the most ancestors an ancestry reader walks.
const MaxHops = 64

func walk(pid int, read func(pid int) (Process, int, error)) ([]Process, error) {
	var chain []Process
	for pid > 0 {
		if len(chain) == MaxHops {
			return chain, fmt.Errorf("the ancestry of this process runs past the %d processes the walk reads", MaxHops)
		}
		p, parent, err := read(pid)
		if err != nil {
			return chain, err
		}
		chain = append(chain, p)
		pid = parent
	}
	return chain, nil
}
