package shim

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func unpushedRevset(read shimwire.ReadUnpushed) string {
	if read.Merged {
		return ""
	}
	issueWork := make([]string, 0, len(read.Sessions)+1)
	for _, session := range read.Sessions {
		issueWork = append(issueWork, trailerRevset("Omp-Session", session))
	}
	issueWork = append(issueWork, trailerRevset("Dispatch", read.Issue))
	return strings.Join(issueWork, " | ")
}

func trailerRevset(key, value string) string {
	return `description(regex:` + jjStringLiteral(`(?m)^`+key+`: `+regexp.QuoteMeta(value)+`$`) + `)`
}

var jjStringEscapes = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func jjStringLiteral(s string) string {
	return `"` + jjStringEscapes.Replace(s) + `"`
}

// Unpushed gives a count of local work and whether this working copy changed, without returning
// any commit IDs or contents.
type Unpushed struct {
	Commits            int
	WorkingCopyChanged bool
}

// ReadUnpushed reads the issue's unpushed work in the jj workspace at dir, as request asks for it
// (unpushedRevset), with the jj of PATH, the one the pane's or pod's own shell runs, under env and
// within the request's budget, which bounds ctx on the wall clock (openWorkspaceAt). A request the frame's rules
// refuse is refused here too (shimwire.ReadUnpushed.Validate), since its issue and its session
// names go into the revset. It first records the working copy of each task of the issue beside
// dir (workspace.SnapshotTaskWorkingCopies), each command run in the working copy it names, as the
// workspace read does (readWorkspaceWork): the count reads the working copy of every workspace of
// the clone (working_copies()), and jj holds a task's working copy only as its last snapshot left
// it, so a change a task's agent left there that jj has not recorded is unpushed work too. Its
// read snapshots the issue's working copy once, then classifies clone-made side heads and
// issue attribution in the same jj read without running Git. Each command is started by start:
// the shim's guard (s.children.Starter) for the shim's own read, so the shim's
// reaper leaves their exits to them. It is exported for a test's stand-in agent, which answers the
// daemon's read-unpushed on a workspace of its own as this shim does, outside any shim, with
// procgroup.NoReaper; the shim's own read is readUnpushedWith, on the shim's clock.
func ReadUnpushed(ctx context.Context, start procgroup.Starter, dir string, env []string, request shimwire.ReadUnpushed) (Unpushed, error) {
	return readUnpushedWith(ctx, realClock{}, start, dir, env, request)
}

func readUnpushedWith(ctx context.Context, clock Clock, start procgroup.Starter, dir string, env []string, request shimwire.ReadUnpushed) (Unpushed, error) {
	if err := request.Validate(); err != nil {
		return Unpushed{}, err
	}
	opened, done, err := openWorkspaceAt(ctx, clock, start, dir, env, time.Duration(request.TimeoutMs)*time.Millisecond)
	if err != nil {
		return Unpushed{}, err
	}
	defer done()
	jj := opened.jj
	runIn := opened.runIn
	if err := workspace.SnapshotTaskWorkingCopies(runIn, jj, dir, request.Issue, nil); err != nil {
		return Unpushed{}, err
	}
	run := func(args ...string) (string, error) { return runIn(dir, args...) }
	changed, count, err := workspace.ReadReleaseWork(run, jj, dir, unpushedRevset(request), request.MergedHeads)
	if err != nil {
		return Unpushed{}, err
	}
	return Unpushed{Commits: count, WorkingCopyChanged: changed}, nil
}

func (s *shim) readUnpushed(request shimwire.ReadUnpushed) {
	result := shimwire.ReadUnpushedResult{ID: request.ID, OK: true}
	if err := request.Validate(); err != nil {
		if request.ID == "" {
			s.log.Printf("[worker-shim] refusing a read-unpushed frame: %v", err)
			return
		}
		result.OK, result.Error = false, shimwire.CutAnswerError(err.Error())
	} else if dir := shimwire.EnvValue(s.cfg.Env, "LEGION_WORKSPACE"); dir == "" {
		result.OK, result.Error = false, "worker-shim: LEGION_WORKSPACE is not set; no workspace to read for unpushed work"
	} else if read, err := readUnpushedWith(s.commands, s.clock, s.children.Starter(), dir, s.cfg.Env, request); err != nil {
		result.OK, result.Error = false, shimwire.CutAnswerError(err.Error())
	} else {
		result.Commits, result.WorkingCopyChanged = read.Commits, read.WorkingCopyChanged
	}
	s.toDaemon(result)
}
