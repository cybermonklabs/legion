package memoryguard

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"time"
)

const censusEvery = 2 * time.Second

const censusQueue = 64

const censusWriterWait = time.Second

// CensusConfig is what a census lists and whom it asks: the seams of Config that a census uses,
// so the guard's fakes drive it. It holds no Signaler and no Sink, since a census ends nothing and
// reports nothing.
type CensusConfig struct {
	Proc     string
	Classify Classifier
	Clock    Clock
	Logf     func(format string, args ...any)
}

// Census is the launcher's process census (dispatch://INFRA-9324): it lists the pod's processes
// with the guard's own Scan, stat-level reads alone (each process's stat, the first 4 KiB of its
// cmdline, its exe and ns/pid links), with no smaps and no descriptor read, and classifies them
// with the guard's classifier, at once and then censusEvery after each census ends. For each role
// it counts the processes, protected ones among them, and finds its largest command tree
// (commandTrees). It writes a censusLine for a role at the role's first census of each UTC hour,
// at each census where the role's count or its largest tree's count passes the highest of the
// hour, and at a census that took longer than censusEvery, and nothing at any other census. It
// ends nothing: it holds no Signaler, and it changes nothing the guard reads or decides by. Its
// lines are what the per-role and per-tree ceilings of a later bound will be sized from, since no
// other line counts a command tree's processes, and the guard's processes lines count a role's
// only at memory highs.
//
// It runs on a goroutine of its own beside the guard's loop (Run), never on it, and it queues each
// line for a writer goroutine of its own (queueLine). A role's censusLine never waits for room in
// the queue: where the queue is full the census drops it and counts it. It tries its unread line
// again at the next failed listing, and waits up to censusWriterWait for room for its off line;
// both of those are best-effort, and lost where the writer stays held. At its end it waits up to
// censusWriterWait more for its writer (Run), which bounds its own join of the writer alone: the
// guard and the launcher's other goroutines can still wait on the launcher's log writer. Two
// things are still shared with the guard. The launcher gives both the same log writer, which holds
// its lock while it writes a line, so a census line being written can make a guard line wait for
// that one write, as a role's output already can. And the launcher's classifier takes, for each
// census as for each scan of the guard's, the locks that guard each role's running generation and
// the launcher's held processes, for as long as it takes to copy them.
type Census struct {
	proc     string
	classify Classifier
	clock    Clock
	logf     func(format string, args ...any)
	self     int
	lines    chan string
	dropped  int
	window   time.Time
	highs    map[string]censusHigh
	slowest  time.Duration
	unlisted bool
	roles    map[string]roleCensus
	names    []string
	seen     map[int]bool
	walk     []*Process
	trees    []commandTree
}

type censusHigh struct{ count, tree int }

type roleCensus struct {
	count   int
	largest commandTree
}

type commandTree struct {
	root *Process
	role string
	size int
}

// NewCensus is a census of cfg.
func NewCensus(cfg CensusConfig) *Census {
	c := &Census{
		proc:     cmp.Or(cfg.Proc, "/proc"),
		classify: cfg.Classify,
		clock:    cfg.Clock,
		logf:     cfg.Logf,
		self:     os.Getpid(),
		lines:    make(chan string, censusQueue),
		highs:    map[string]censusHigh{},
		roles:    map[string]roleCensus{},
		seen:     map[int]bool{},
	}
	if c.clock == nil {
		c.clock = &wallClock{}
	}
	if c.logf == nil {
		c.logf = func(string, ...any) {}
	}
	return c
}

// Run takes a census at once and then one censusEvery after each census ends, until ctx ends, and
// then returns once its writer has written every line it queued, or after censusWriterWait where
// the writer is still held in a write: such a writer is left to end with the process. It is called
// once. Its writer is a goroutine of its own that writes each queued line through the census's
// Logf, so a write that waits holds up no census. A census that panics queues one censusOffLine,
// at best (step), and turns the census off for good: the launcher runs it on a goroutine of its
// own, and a panic that left it would end the launcher, PID 1 of the pod. A panic in the writer
// ends the writer alone: the census's lines then wait in the queue until it is full, and each line
// after that is dropped.
func (c *Census) Run(ctx context.Context) {
	written := make(chan struct{})
	go func() {
		defer close(written)
		defer func() { _ = recover() }()
		for line := range c.lines {
			c.logf("%s", line)
		}
	}()
	defer func() {
		close(c.lines)
		wait := time.NewTimer(censusWriterWait)
		defer wait.Stop()
		select {
		case <-written:
		case <-wait.C:
		}
	}()
	for c.step() {
		select {
		case <-ctx.Done():
			return
		case <-c.clock.After(censusEvery):
		}
	}
	<-ctx.Done()
}

func (c *Census) step() (on bool) {
	defer func() {
		if p := recover(); p != nil {
			if line := fmt.Sprintf(censusOffLine, panicReason("panic", p)); !c.queueLine(line) {
				wait := time.NewTimer(censusWriterWait)
				defer wait.Stop()
				select {
				case c.lines <- line:
				case <-wait.C:
				}
			}
			on = false
		}
	}()
	c.take()
	return true
}

func (c *Census) queueLine(line string) bool {
	select {
	case c.lines <- line:
		return true
	default:
		return false
	}
}

func (c *Census) take() {
	at := c.clock.Now()
	t, err := Scan(c.proc)
	if err != nil {
		if !c.unlisted && c.queueLine(fmt.Sprintf(censusUnreadLine, err)) {
			c.unlisted = true
		}
		return
	}
	c.unlisted = false
	classes := c.classify.classes(t)
	c.countRoles(t, classes)
	elapsed := c.clock.Now().Sub(at)
	if window := at.UTC().Truncate(time.Hour); !window.Equal(c.window) {
		c.window = window
		clear(c.highs)
		c.slowest = 0
	}
	c.slowest = max(c.slowest, elapsed)
	overran := elapsed > censusEvery
	c.names = c.names[:0]
	for role := range c.roles {
		c.names = append(c.names, role)
	}
	slices.Sort(c.names)
	for _, role := range c.names {
		rc := c.roles[role]
		high, seen := c.highs[role]
		c.highs[role] = censusHigh{count: max(high.count, rc.count), tree: max(high.tree, rc.largest.size)}
		if !overran && seen && rc.count <= high.count && rc.largest.size <= high.tree {
			continue
		}
		previousCount, previousTree := "-", "-"
		if seen {
			previousCount, previousTree = strconv.Itoa(high.count), strconv.Itoa(high.tree)
		}
		rootPID, rootName := 0, ""
		if root := rc.largest.root; root != nil {
			rootPID, rootName = root.PID, processName(root)
		}
		name, noRole := role, "no"
		if role == "" {
			name, noRole = "-", "yes"
		}
		line := fmt.Sprintf(censusLine, stamp(c.window), stamp(at), name, noRole, rc.count, rc.largest.size, previousCount, previousTree,
			elapsed.Round(time.Millisecond), c.slowest.Round(time.Millisecond), c.dropped, rootPID, rootName)
		if c.queueLine(line) {
			c.dropped = 0
		} else {
			c.dropped++
		}
	}
}

func (c *Census) countRoles(t *Table, classes map[int]Class) {
	clear(c.roles)
	for pid := range t.byPID {
		role := classes[pid].Role
		rc := c.roles[role]
		rc.count++
		c.roles[role] = rc
	}
	for _, tree := range c.commandTrees(t, classes) {
		rc := c.roles[tree.role]
		if largest := rc.largest; tree.size > largest.size || tree.size == largest.size && tree.root.PID < largest.root.PID {
			rc.largest = tree
			c.roles[tree.role] = rc
		}
	}
}

func (c *Census) commandTrees(t *Table, classes map[int]Class) []commandTree {
	clear(c.seen)
	c.trees = c.trees[:0]
	for _, p := range t.byPID {
		if c.protected(p.PID, classes) {
			continue
		}
		if _, listed := t.byPID[p.PPID]; listed && !c.protected(p.PPID, classes) {
			continue
		}
		if size := c.markTree(t, classes, p); size > 0 {
			c.trees = append(c.trees, commandTree{root: p, role: classes[p.PID].Role, size: size})
		}
	}
	return c.trees
}

func (c *Census) markTree(t *Table, classes map[int]Class, root *Process) int {
	size := 0
	c.walk = append(c.walk[:0], root)
	for next := 0; next < len(c.walk); next++ {
		p := c.walk[next]
		if c.seen[p.PID] || c.protected(p.PID, classes) {
			continue
		}
		c.seen[p.PID] = true
		size++
		c.walk = append(c.walk, t.Children(p.PID)...)
	}
	clear(c.walk)
	return size
}

func (c *Census) protected(pid int, classes map[int]Class) bool {
	return pid == c.self || classes[pid].Protected
}
