package agentsession

// Process is one ancestor of a process.
type Process struct {
	PID int
	// Comm is the kernel's name of the process: Linux's comm, darwin's p_comm.
	Comm string
	// Exe is the path of the process's executable, empty where it was not read.
	Exe string
}

// Ancestry reads the ancestors of a process, nearest first. With an error, the processes are
// those read before it.
type Ancestry func() ([]Process, error)

// MaxHops is the most ancestors an ancestry reader walks.
const MaxHops = 64

func walk(pid int, read func(pid int) (Process, int, error)) ([]Process, error) {
	return nil, nil
}
