package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph"
)

type ids []string

func (v *ids) String() string      { return strings.Join(*v, " ") }
func (v *ids) Set(id string) error { *v = append(*v, id); return nil }

func runPrint(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("print", flag.ContinueOnError)
	approvedFlag := flags.String("approved", "", "the approved spec, in the form of approved.json")
	var named ids
	flags.Var(&named, "id", "a node of the approved spec to print; give it once for each node")
	dirFlag := flags.String("dir", "", "the directory of spec files that print writes the nodes into")
	if code, ok := parse(flags, args, stderr, "approved", "id", "dir"); !ok {
		return code
	}
	path, a, ok := readApproved(stderr, *approvedFlag)
	if !ok {
		return 2
	}
	return printApproved(stdout, stderr, osFileSystem{}, path, a, named, *dirFlag, printBounds{limit: notes.MaxFileSize, wait: printLockWait})
}

const printLockWait = 10 * time.Second

type printBounds struct {
	limit int64
	wait  time.Duration
}

func printApproved(stdout, stderr io.Writer, fsys fileSystem, path string, a specgraph.Approved, named []string, dirArg string, b printBounds) int {
	refused := false
	for _, id := range named {
		switch n, held := a.Nodes[id]; {
		case !held:
			say(stderr, "%s: the approved spec holds no node %q", path, specgraph.Cut(id))
			refused = true
		case n.Removed:
			say(stderr, "%s: the approved spec removed node %q, so it has no current text", path, specgraph.Cut(id))
			refused = true
		}
	}
	if refused {
		return 2
	}
	dir, ok := absolute(stderr, dirArg)
	if !ok {
		return 2
	}
	lock, err := lockSpecDir(fsys, dir, b.wait)
	if err != nil {
		say(stderr, "%s: %s", dir, err)
		return 2
	}
	wrote := false
	defer func() { lock.release(wrote) }()
	held, err := filepath.EvalSymlinks(dir)
	if err != nil {
		say(stderr, "%s: %s", dir, err)
		return 2
	}
	leftovers, kept := cleanLeftovers(fsys, held, lock.ino)
	for _, line := range leftovers {
		say(stderr, "%s", line)
	}
	set, err := readSet(stderr, dir)
	if err != nil {
		return cannotJudge(stderr, dir, err)
	}
	after, lines, refusals := planPrint(dir, set, a, named, b.limit)
	if len(refusals) > 0 {
		for _, line := range refusals {
			say(stderr, "%s", line)
		}
		return 2
	}
	warnings, keptNow, err := writeDir(fsys, held, lock, set.Files, after)
	if err != nil {
		say(stderr, "%s: cannot be written: %s", dir, err)
		return 2
	}
	wrote = true
	for _, line := range warnings {
		say(stderr, "%s", line)
	}
	for _, line := range lines {
		say(stdout, "%s", line)
	}
	if kept || keptNow {
		return 1
	}
	return 0
}

func planPrint(dir string, set notes.Set, a specgraph.Approved, named []string, limit int64) (after map[string][]byte, wrote, refusals []string) {
	current, _ := a.Current()
	run := printRun(current, named)
	layout, _ := specgraph.ReadLayout(set.Files)
	for _, name := range slices.Sorted(maps.Keys(layout.Uncounted)) {
		refusals = append(refusals, fmt.Sprintf("print would write into %s, and the reader cannot say which documents %s holds: %s. Correct that file, then run print again",
			dir, filepath.Join(dir, name), layout.Uncounted[name]))
	}
	if len(refusals) > 0 {
		return nil, nil, refusals
	}
	before := heldNodes(layout)
	for _, node := range run {
		if _, err := layout.Place(node, limit); err != nil {
			return nil, nil, []string{placeRefusal(dir, err)}
		}
	}
	after = layout.Bytes()
	rejected := map[string]notes.Kind{}
	for _, entry := range set.Rejected {
		rejected[entry.Path] = entry.Kind
	}
	for _, name := range slices.Sorted(maps.Keys(after)) {
		path := filepath.Join(dir, name)
		switch kind, held := rejected[path]; {
		case !specgraph.IsFile(name, notes.KindFile):
			refusals = append(refusals, fmt.Sprintf("print would write %s, which is no spec file of %s: a spec file is a *.yaml file directly in the directory", path, dir))
		case held:
			refusals = append(refusals, fmt.Sprintf("print would write %s, where %s holds a %s, not a spec file: print replaces a spec file only", path, dir, kind))
		}
	}
	j := judgeFiles(dir, after, specgraph.Options{ModelCode: &modelCode{dir: dir}})
	for _, err := range j.oversize {
		refusals = append(refusals, "print would leave "+err.Error())
	}
	if len(j.oversize) == 0 {
		refusals = append(refusals, keepsEachNode(dir, before, run, j.tree)...)
	}
	for _, p := range j.problems {
		line := fmt.Sprintf("print would leave %s:%d: %s", filepath.Join(dir, p.Pos.File), p.Pos.Line, p.Text())
		if p.Rule == "not-printed" {
			line += wayOut(dir, p, run, j.tree)
		}
		refusals = append(refusals, line)
	}
	if len(refusals) > 0 {
		return after, nil, refusals
	}
	at := map[string]specgraph.Position{}
	for _, n := range specgraph.Nodes(j.tree) {
		at[n.NodeID()] = n.NodePos()
	}
	for _, node := range run {
		id := node.NodeID()
		wrote = append(wrote, fmt.Sprintf("wrote %s to %s:%d", specgraph.Cut(id), filepath.Join(dir, at[id].File), at[id].Line))
	}
	return after, wrote, nil
}

func wayOut(dir string, p specgraph.Problem, run []specgraph.Node, tree specgraph.Tree) string {
	if p.Node == "" || p.Node == "-" || slices.ContainsFunc(run, func(n specgraph.Node) bool { return n.NodeID() == p.Node }) {
		return ""
	}
	var held []specgraph.Node
	for _, n := range specgraph.Nodes(tree) {
		if n.NodePos().File == p.Pos.File {
			held = append(held, n)
		}
	}
	slices.SortFunc(held, func(a, b specgraph.Node) int { return cmp.Compare(a.NodePos().Line, b.NodePos().Line) })
	ids := make([]string, 0, len(held))
	for _, n := range held {
		ids = append(ids, "--id "+n.NodeID())
	}
	file := filepath.Join(dir, p.Pos.File)
	return fmt.Sprintf("; print changes only the nodes that the run names, and this run does not name %s, so to write %s in that form, name each node of it: %s",
		specgraph.Cut(p.Node), file, strings.Join(ids, " "))
}

func heldNodes(l specgraph.Layout) []specgraph.Node {
	var nodes []specgraph.Node
	for _, name := range slices.Sorted(maps.Keys(l.Files)) {
		for _, d := range l.Files[name] {
			if d.Node != nil {
				nodes = append(nodes, d.Node)
			}
		}
	}
	return nodes
}

func keepsEachNode(dir string, before, run []specgraph.Node, after specgraph.Tree) []string {
	want := map[string][]specgraph.Node{}
	for _, node := range before {
		want[node.NodeID()] = append(want[node.NodeID()], node)
	}
	written := map[string]bool{}
	for _, node := range run {
		want[node.NodeID()] = []specgraph.Node{node}
		written[node.NodeID()] = true
	}
	got := map[string][]specgraph.Node{}
	for _, node := range specgraph.Nodes(after) {
		got[node.NodeID()] = append(got[node.NodeID()], node)
	}
	ids := map[string]bool{}
	for id := range want {
		ids[id] = true
	}
	for id := range got {
		ids[id] = true
	}
	same := func(a, b specgraph.Node) bool {
		return reflect.DeepEqual(a.WithPos(specgraph.Position{}), b.WithPos(specgraph.Position{}))
	}
	var lines []string
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		if slices.EqualFunc(want[id], got[id], same) {
			continue
		}
		switch {
		case written[id]:
			lines = append(lines, fmt.Sprintf("print would not leave node %q as its approved document", specgraph.Cut(id)))
		case len(want[id]) > 0:
			pos := want[id][0].NodePos()
			lines = append(lines, fmt.Sprintf("print would lose or change node %q of %s:%d, which the run does not name", specgraph.Cut(id), filepath.Join(dir, pos.File), pos.Line))
		default:
			pos := got[id][0].NodePos()
			lines = append(lines, fmt.Sprintf("print would leave node %q at %s:%d, which neither the files nor the run held", specgraph.Cut(id), filepath.Join(dir, pos.File), pos.Line))
		}
	}
	return lines
}

func placeRefusal(dir string, err error) string {
	var refused *specgraph.PlaceError
	if !errors.As(err, &refused) {
		return "print would write a node that no document holds: " + err.Error()
	}
	switch refused.Err {
	case specgraph.ErrNoStatement:
		return fmt.Sprintf("print would write check %q, whose statement %q %s does not hold: check-serves: a check serves exactly one statement of the files", specgraph.Cut(refused.Node), specgraph.Cut(refused.Needs), dir)
	case specgraph.ErrNoParent:
		return fmt.Sprintf("print would write statement %q, whose parent %q %s does not hold: no-parent: the files hold no statement %q", specgraph.Cut(refused.Node), specgraph.Cut(refused.Needs), dir, specgraph.Cut(refused.Needs))
	case specgraph.ErrHeldTwice:
		return fmt.Sprintf("print would write node %q, which %s and %s both hold", specgraph.Cut(refused.Node), filepath.Join(dir, refused.Places[0]), filepath.Join(dir, refused.Places[1]))
	default:
		return fmt.Sprintf("print would write %s %q, whose block is %d bytes, more than one file holds (limit %d)", refused.Kind, specgraph.Cut(refused.Node), refused.Size, refused.Limit)
	}
}

func printRun(current specgraph.Tree, named []string) []specgraph.Node {
	type entry struct {
		group, depth int
		key, sub     string
		node         specgraph.Node
	}
	depth := func(id string, parent func(string) (string, bool)) int {
		n := 0
		seen := map[string]bool{}
		for next, ok := parent(id); ok && next != "" && !seen[next]; next, ok = parent(next) {
			seen[next] = true
			n++
		}
		return n
	}
	statementParent := func(id string) (string, bool) {
		s, ok := current.StatementByID(id)
		return s.Parent, ok
	}
	componentParent := func(id string) (string, bool) {
		c, ok := current.ComponentByID(id)
		return c.Parent, ok
	}
	var run []entry
	added := map[string]bool{}
	add := func(id string) {
		if added[id] {
			return
		}
		added[id] = true
		if s, ok := current.StatementByID(id); ok {
			run = append(run, entry{2, depth(id, statementParent), id, "", s})
		} else if c, ok := current.CheckByID(id); ok {
			run = append(run, entry{2, depth(c.Serves, statementParent), c.Serves, id, c})
		} else if c, ok := current.ComponentByID(id); ok {
			run = append(run, entry{0, depth(id, componentParent), id, "", c})
		} else if i := slices.IndexFunc(current.Terms, func(t specgraph.Term) bool { return t.ID == id }); i >= 0 {
			run = append(run, entry{1, 0, id, "", current.Terms[i]})
		}
	}
	for _, id := range named {
		add(id)
		if _, statement := current.StatementByID(id); statement {
			for _, c := range current.ChecksOf(id) {
				add(c.ID)
			}
		}
	}
	slices.SortFunc(run, func(a, b entry) int {
		return cmp.Or(cmp.Compare(a.group, b.group), cmp.Compare(a.depth, b.depth), cmp.Compare(a.key, b.key), cmp.Compare(a.sub, b.sub))
	})
	nodes := make([]specgraph.Node, len(run))
	for i, e := range run {
		nodes[i] = e.node
	}
	return nodes
}
