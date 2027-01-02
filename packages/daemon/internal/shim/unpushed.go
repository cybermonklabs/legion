package shim

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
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

type Unpushed struct {
	Commits            int
	WorkingCopyChanged bool
}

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
