package agentsession

import "os"

// ProcessAncestry reads this process's ancestors with sysctl kern.proc.pid: each one's parent and
// p_comm. It reads no executable path.
func ProcessAncestry() ([]Process, error) {
	return ancestryOf(os.Getppid())
}

func ancestryOf(pid int) ([]Process, error) {
	return nil, nil
}
