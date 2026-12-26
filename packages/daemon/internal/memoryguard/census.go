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

type CensusConfig struct {
	Proc     string
	Classify Classifier
	Clock    Clock
	Logf     func(format string, args ...any)
	// Self is the PID of the census's own process, which it counts as protected; zero is os.Getpid().
	// A test sets a PID no kernel assigns, so the processes of its fake /proc can carry any PID.
	Self int
}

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

func NewCensus(cfg CensusConfig) *Census {
	c := &Census{
		proc:     cmp.Or(cfg.Proc, "/proc"),
		classify: cfg.Classify,
		clock:    cfg.Clock,
		logf:     cfg.Logf,
		self:     cmp.Or(cfg.Self, os.Getpid()),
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
