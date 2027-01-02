package shim

import (
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func (s *shim) workspaceWork(request shimwire.WorkspaceWork) {
	result, refused := shimwire.AnswerWorkspaceWork(request, func() (string, bool, []string, error) {
		return s.readWorkspaceWork(request)
	})
	if refused != nil {
		s.log.Printf("[worker-shim] refusing a workspace-work frame: %v", refused)
		return
	}
	s.toDaemon(result)
}

func (s *shim) readWorkspaceWork(request shimwire.WorkspaceWork) (head string, changed bool, work []string, err error) {
	opened, done, err := s.openWorkspace(time.Duration(request.TimeoutMs) * time.Millisecond)
	if err != nil {
		return "", false, nil, err
	}
	defer done()
	if err := workspace.SnapshotTaskWorkingCopies(opened.runIn, opened.jj, opened.dir, request.Issue, nil); err != nil {
		return "", false, nil, err
	}
	run := func(args ...string) (string, error) { return opened.runIn(opened.dir, args...) }
	return workspace.ReadWork(run, opened.jj, opened.dir, "", request.MergedHeads)
}
