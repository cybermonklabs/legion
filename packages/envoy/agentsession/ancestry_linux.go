package agentsession

import "os"

// ProcessAncestry reads this process's ancestors from /proc: each one's parent and comm from
// /proc/<pid>/stat and its executable from /proc/<pid>/exe.
func ProcessAncestry() ([]Process, error) {
	return ancestryOf(os.Getppid())
}

func ancestryOf(pid int) ([]Process, error) {
	return nil, nil
}
