package agentsession

import "os"

// ProcessAncestry reads this process's ancestors from /proc: each one's parent and comm from
// /proc/<pid>/stat and its executable from /proc/<pid>/exe. The walk starts at the parent that
// /proc/self/stat names, not at os.Getppid: a process in a PID namespace of its own under the /proc
// of an outer namespace, as in Codex's Linux sandbox, gets from os.Getppid its parent's id in its
// own namespace, which that /proc does not hold or holds for another process. Such a process gets
// the chain the walk read with ErrNestedPIDNamespace.
func ProcessAncestry() ([]Process, error) {
	return procAncestry(osProc{})
}

type osProc struct{}

func (osProc) ReadFile(name string) ([]byte, error) { return os.ReadFile(name) }

func (osProc) Readlink(name string) (string, error) { return os.Readlink(name) }
