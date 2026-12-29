package run

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Work is what the trace names a tool's command by, which each call of the command helper gives:
// Step, a fixed label of the adapter's step, and the TypeScript program (its tsconfig's repository
// path) or the Go module (its directory's repository path) the step reads, where it reads one.
type Work struct {
	Step    string
	Program string
	Module  string
}

type stageKey struct{}

var commandOps atomic.Uint64

type stageTrace struct {
	tool, stage string
	roots       []treeRoot
	report, own context.Context
	start       time.Time

	mu      sync.Mutex
	running map[uint64]*CommandTrace
}

type treeRoot struct{ side, dir string }

func newStageTrace(tool, stage string, env Env, sideRoot string) *stageTrace {
	base := env.BaseRoot
	if stage == "base" {
		base = sideRoot
	}
	given := []treeRoot{{"base", base}, {"head", env.HeadRoot}}
	s := &stageTrace{tool: tool, stage: stage, roots: given, running: map[uint64]*CommandTrace{}}
	for _, r := range given {
		if r.dir == "" {
			continue
		}
		if real, err := filepath.EvalSymlinks(r.dir); err == nil && real != r.dir {
			s.roots = append(s.roots, treeRoot{r.side, real})
		}
	}
	return s
}

func (s *stageTrace) begin(report, own context.Context, deadline time.Duration) {
	s.report, s.own, s.start = report, own, time.Now()
	left := ""
	if d, ok := report.Deadline(); ok {
		left = fmt.Sprintf(" report_left_ms=%d", max(time.Until(d), 0).Milliseconds())
	}
	log.Printf("quality: trace stage-start tool=%s stage=%s deadline_ms=%d%s", s.tool, s.stage, deadline.Milliseconds(), left)
}

func (s *stageTrace) end(failed, abandoned bool) {
	log.Printf("quality: trace stage-end tool=%s stage=%s elapsed_ms=%d failed=%t abandoned=%t ctx_stage=%s ctx_report=%s",
		s.tool, s.stage, time.Since(s.start).Milliseconds(), failed, abandoned, ctxState(s.own.Err()), ctxState(s.report.Err()))
	s.mu.Lock()
	running := slices.SortedFunc(maps.Values(s.running), func(a, b *CommandTrace) int { return cmp.Compare(a.op, b.op) })
	s.mu.Unlock()
	for _, c := range running {
		log.Printf("quality: trace command-unfinished %s running_ms=%d", c.fields, time.Since(c.start).Milliseconds())
	}
}

func (s *stageTrace) tree(dir string) string {
	for _, r := range s.roots {
		if r.dir == "" {
			continue
		}
		if rel, err := filepath.Rel(r.dir, dir); err == nil && filepath.IsLocal(rel) {
			return r.side
		}
	}
	return "other"
}

func ctxState(err error) string {
	switch {
	case err == nil:
		return "open"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	default:
		return "canceled"
	}
}

// CommandTrace is the trace of one command a tool started in a stage of Execute.
type CommandTrace struct {
	op     uint64
	stage  *stageTrace
	fields string
	start  time.Time
}

// CommandEnd is how a traced command ended, as the command helper read it once its child had
// ended.
type CommandEnd struct {
	Started    bool
	Exit       int
	Signal     int
	ContextErr error
}

// TraceCommand writes command-start for a command about to start in dir under ctx, and returns
// its trace, whose End writes command-end. The records name the command by its tool and stage, by
// work and by the side whose tree holds dir, never by dir. A command started outside a stage of
// Execute, as the replay's ShellCheck is, is no part of the report: it has no trace, and
// TraceCommand returns nil, whose End writes nothing.
func TraceCommand(ctx context.Context, work Work, dir string) *CommandTrace {
	stage, _ := ctx.Value(stageKey{}).(*stageTrace)
	if stage == nil {
		return nil
	}
	op := commandOps.Add(1)
	fields := fmt.Sprintf("op=%d tool=%s stage=%s step=%s tree=%s", op, stage.tool, stage.stage, work.Step, stage.tree(dir))
	if work.Program != "" {
		fields += " program=" + strconv.Quote(work.Program)
	}
	if work.Module != "" {
		fields += " module=" + strconv.Quote(work.Module)
	}
	c := &CommandTrace{op: op, stage: stage, fields: fields, start: time.Now()}
	stage.mu.Lock()
	stage.running[op] = c
	stage.mu.Unlock()
	log.Printf("quality: trace command-start %s", fields)
	return c
}

// End writes command-end: how long the command ran, how its child ended, whether it finished (its
// child exited with a status of its own while its context was open: a command whose context had
// ended is unfinished, whatever its child did), and how each context stood: the command's as end
// gives it, the stage's and the report's as they stand now.
func (c *CommandTrace) End(end CommandEnd) {
	if c == nil {
		return
	}
	c.stage.mu.Lock()
	delete(c.stage.running, c.op)
	c.stage.mu.Unlock()
	log.Printf("quality: trace command-end %s elapsed_ms=%d started=%t exit=%d signal=%d finished=%t ctx_command=%s ctx_stage=%s ctx_report=%s",
		c.fields, time.Since(c.start).Milliseconds(), end.Started, end.Exit, end.Signal, end.Exit >= 0 && end.ContextErr == nil,
		ctxState(end.ContextErr), ctxState(c.stage.own.Err()), ctxState(c.stage.report.Err()))
}
