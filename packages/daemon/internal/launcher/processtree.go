package launcher

import "github.com/sjawhar/legion/daemon/internal/agentrun/journal"

func (p *agentProcess) Tree() (journal.ProcessTree, error) {
	return processTree("/proc", p.active.pid)
}

func processTree(string, int) (journal.ProcessTree, error) { return journal.ProcessTree{}, nil }
