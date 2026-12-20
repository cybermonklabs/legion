package memoryguard

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strconv"
	"time"
)

// censusEvery is how long the census waits after one census before it takes the next (Census.Run):
// at the 3.6 new processes a second of INFRA-8499's fan-out (dispatch://INFRA-9324), a census in
// each 2 seconds sees each step of about 7 processes, and its stat-level listing costs a fraction
// of the guard's full pass, which also reads every process's smaps and descriptors.
const censusEvery = 2 * time.Second

// CensusConfig is what a census lists and whom it asks: the seams of Config that a census uses,
// so the guard's fakes drive it. It holds no Signaler and no Sink, since a census ends nothing and
// reports nothing.
type CensusConfig struct {
	// Proc is the root of the processes the census lists, "/proc" when empty.
	Proc string
	// Classify says whose each process is and which are protected, as it says for the guard; nil
	// protects nothing but the census's own process and gives every process no role.
	Classify Classifier
	// Clock is the time the census reads and waits on; nil is the wall clock.
	Clock Clock
	// Logf writes one line of the census's; nil discards them.
	Logf func(format string, args ...any)
}

// Census is the launcher's process census (dispatch://INFRA-9324): every censusEvery it lists the
// pod's processes with the guard's own Scan, stat-level reads alone (each process's stat, the first
// 4 KiB of its cmdline, its exe and ns/pid links), with no smaps and no descriptor read, and
// classifies them with the guard's classifier. For each role it counts the processes, protected
// ones among them, and finds its largest command tree (commandTrees). It writes a censusLine for a
// role at the role's first census of each UTC hour and at each census where the role's count or
// its largest tree's count passes the highest of the hour, and nothing where neither rose. It ends
// nothing: it holds no Signaler, and it changes nothing the guard reads or decides by. Its lines
// are what the per-role and per-tree ceilings of a later bound will be sized from, since no other
// line counts a command tree's processes, and the guard's processes lines count a role's only at
// memory highs.
//
// It runs on a goroutine of its own beside the guard's loop (Run), never on it, so a census that
// takes long delays no reading of the guard's.
type Census struct {
	proc     string
	classify Classifier
	clock    Clock
	logf     func(format string, args ...any)
	// self is the census's own process, the launcher, which it counts as protected whatever the
	// classifier says, as the guard spares its own.
	self int
	// window is the start of the UTC hour of the last census, and highs each role's highest count
	// and largest tree in that hour, by role ("" for no role).
	window time.Time
	highs  map[string]censusHigh
	// unlisted is whether the last census could not list the processes, so a listing that keeps
	// failing writes its censusUnreadLine once, until a listing reads again.
	unlisted bool
	// roles, names, seen, queue and trees are each census's own work, kept to be reused by the
	// next, so a census every 2 seconds over a pod of thousands of processes makes no new maps.
	roles map[string]roleCensus
	names []string
	seen  map[int]bool
	queue []*Process
	trees []commandTree
}

// censusHigh is one role's highs in the hour: its highest count and its largest tree's count.
type censusHigh struct{ count, tree int }

// roleCensus is one role at one census: how many processes of the role it listed, protected ones
// among them, and the role's largest command tree, of equal counts the one whose root has the
// lower pid; a role with no tree has a zero tree.
type roleCensus struct {
	count   int
	largest commandTree
}

// commandTree is one command tree of a census (commandTrees): its root, the root's role, and how
// many processes the tree holds, the root among them.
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

// Run takes a census at once and then one censusEvery after each, until ctx ends. A census that
// panics writes one censusOffLine and turns the census off for good (step): the launcher runs it
// on a goroutine of its own, and a panic that left it would end the launcher, PID 1 of the pod.
func (c *Census) Run(ctx context.Context) {
	for c.step() {
		select {
		case <-ctx.Done():
			return
		case <-c.clock.After(censusEvery):
		}
	}
	<-ctx.Done()
}

// step takes one census (take), and is false once a panic has turned the census off.
func (c *Census) step() (on bool) {
	defer func() {
		if p := recover(); p != nil {
			c.logf(censusOffLine, panicReason("panic", p))
			on = false
		}
	}()
	c.take()
	return true
}

// take lists the processes, classifies them, and writes a censusLine for each role whose count or
// largest tree passes the hour's high, or that this census is the role's first of the UTC hour in,
// in the order of the roles' names. A role this census lists no process of writes nothing and
// keeps its highs. A listing that fails writes its censusUnreadLine, once until one reads again,
// and changes no high.
func (c *Census) take() {
	at := c.clock.Now()
	t, err := Scan(c.proc)
	if err != nil {
		if !c.unlisted {
			c.unlisted = true
			c.logf(censusUnreadLine, err)
		}
		return
	}
	c.unlisted = false
	classes := c.classify.classes(t)
	c.countRoles(t, classes)
	if window := at.UTC().Truncate(time.Hour); !window.Equal(c.window) {
		c.window = window
		clear(c.highs)
	}
	c.names = c.names[:0]
	for role := range c.roles {
		c.names = append(c.names, role)
	}
	slices.Sort(c.names)
	for _, role := range c.names {
		rc := c.roles[role]
		high, seen := c.highs[role]
		if seen && rc.count <= high.count && rc.largest.size <= high.tree {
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
		c.logf(censusLine, stamp(c.window), stamp(at), roleName(role), rc.count, rc.largest.size, previousCount, previousTree, rootPID, rootName)
		c.highs[role] = censusHigh{count: max(high.count, rc.count), tree: max(high.tree, rc.largest.size)}
	}
}

// countRoles is each role's census of t (roleCensus) into c.roles: every process t lists counts in
// its class's role, protected ones among them, and each command tree (commandTrees) is its root's
// role's.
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

// commandTrees are the command trees of t, in no order: a tree's root is a process the census may
// count as a command, one that is not protected (protected), whose parent is protected or not in t,
// and the tree is the root and every process under it that is not protected. So a command an
// agent, an Oh My Pi helper, a shim or a role-init started roots a tree, gopls under Oh My Pi's
// LSP multiplexer among them, and so does an orphan role-init adopted, whose tree holds what it
// still runs rather than the tree of the command that left it; a protected process counts in its
// role's count and roots no tree, nor is in one. Each process is in one tree at most, taken once
// as the warm-up sets are marked (podClassifier.classify in the launcher): the scan reads one
// process at a time, so a pid reused between two reads can make the parent links a loop, and the
// processes of a loop with no root are in no tree.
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

// markTree marks root and every process under it that is not protected as seen, each pid once,
// and answers how many it marked.
func (c *Census) markTree(t *Table, classes map[int]Class, root *Process) int {
	size := 0
	c.queue = append(c.queue[:0], root)
	for next := 0; next < len(c.queue); next++ {
		p := c.queue[next]
		if c.seen[p.PID] || c.protected(p.PID, classes) {
			continue
		}
		c.seen[p.PID] = true
		size++
		c.queue = append(c.queue, t.Children(p.PID)...)
	}
	clear(c.queue)
	return size
}

// protected is whether the census counts pid as a protected process, which roots no command tree:
// the census's own process, or one the classifier protects.
func (c *Census) protected(pid int, classes map[int]Class) bool {
	return pid == c.self || classes[pid].Protected
}
