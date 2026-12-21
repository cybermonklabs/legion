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

// unpushedRevset adds issue-attributed commits that the ordinary workspace read may not count.
// Once the issue's pull request merges, a trailer is no longer evidence of unpublished work.
// Local tags, clone-made side heads and their ancestors still count through workspace.ReadReleaseWork.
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

// trailerRevset is the commits whose description has the line `<key>: <value>`. The value is
// matched as written, each regular-expression metacharacter of it quoted, so the `.` a session id
// can hold matches a `.` alone; the pattern then goes into a jj string literal, where each `\` of
// it is written `\\`. Measured with jj 0.45.1, `description(regex:"(?m)^Omp-Session: ab\\.c-1$")`
// matches a commit whose description has the line `Omp-Session: ab.c-1` and not one with
// `Omp-Session: abXc-1`, and `(?m)` lets `^` and `$` match at each line of the description, its
// first included.
func trailerRevset(key, value string) string {
	return `description(regex:` + jjStringLiteral(`(?m)^`+key+`: `+regexp.QuoteMeta(value)+`$`) + `)`
}

// jjStringEscapes escapes the two characters a double-quoted jj string literal cannot hold as
// they are. A name and an issue key the frame lets through hold neither
// (shimwire.ReadUnpushed.Validate), but the quoted `.` of a session id is a `\`.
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

// readUnpushedWith is ReadUnpushed with the budget set by clock (openWorkspaceAt): the shim's
// own clock for the shim's read, so a test's fake clock moves its deadline as it moves every
// other request's.
func readUnpushedWith(ctx context.Context, clock Clock, start procgroup.Starter, dir string, env []string, request shimwire.ReadUnpushed) (Unpushed, error) {
	if err := request.Validate(); err != nil {
		return Unpushed{}, err
	}
	opened, done, err := openWorkspaceAt(ctx, clock, start, dir, "read", env, time.Duration(request.TimeoutMs)*time.Millisecond)
	if err != nil {
		return Unpushed{}, err
	}
	defer done()
	jj := opened.jj
	runIn := func(at string, args ...string) (string, error) { return opened.runIn(at, nil, args...) }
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

// readUnpushed answers `read-unpushed` on the workspace the shim's environment names in
// LEGION_WORKSPACE, which the runtime sets on every role. A request the shim cannot act on is
// answered with the reason when it names an id to answer, and a shim with no workspace refuses by
// name rather than answering that nothing is unpushed. The budget bounds the shim's command
// context (s.commands), set by the shim's clock (s.clock), so the shim's own end ends the read's jj at once. The answer goes out as
// one line, so a refusal carries at most shimwire.MaxAnswerErrorBytes of its reason
// (shimwire.CutAnswerError): jj's standard error has no bound of its own.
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
