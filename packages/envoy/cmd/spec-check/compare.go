package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph"
)

const ciVariable = "GITHUB_ACTIONS"

func runCompare(args []string, stdout, stderr io.Writer) int {
	if os.Getenv(ciVariable) == "true" {
		say(stderr, "compare does not run in a CI job (%s=true): R2 gives the comparison of the files with the approved spec at each push to Dispatch", ciVariable)
		return 2
	}
	flags := flag.NewFlagSet("compare", flag.ContinueOnError)
	dirFlag := flags.String("dir", "", "the directory of spec files")
	approvedFlag := flags.String("approved", "", "the approved spec, in the form of approved.json")
	allowEmpty := flags.Bool("allow-empty", false, "read a directory that does not exist or holds no spec file as the empty tree")
	if code, ok := parse(flags, args, stderr, "dir", "approved"); !ok {
		return code
	}
	dir, ok := absolute(stderr, *dirFlag)
	if !ok {
		return 2
	}
	_, a, ok := readApproved(stderr, *approvedFlag)
	if !ok {
		return 2
	}
	j, err := read(stderr, dir)
	what, empty := noSpecFile(j, err)
	lost := refusedProblems(j.problems)
	switch {
	case empty:
		if !*allowEmpty {
			say(stderr, "%s: %s, and compare reads it as the empty tree only with --allow-empty", dir, what)
			return 2
		}
		say(stderr, "%s: %s, so compare reads it as the empty tree", dir, what)
	case err != nil:
		return cannotJudge(stderr, dir, err)
	case len(lost) > 0:
		judged{dir: dir, problems: lost}.sayProblems(stderr)
		say(stderr, "%s: the files do not parse, or are not as print writes them, so no comparison was made", dir)
		return 2
	}

	c := specgraph.Compare(j.tree, a)
	if len(c.Problems) > 0 {
		judged{dir: dir, problems: c.Problems}.sayProblems(stderr)
		say(stdout, "%s: the comparison fails on %s", dir, count(len(c.Problems), "node"))
		return 1
	}
	current, _ := a.Current()
	others, held := notCurrentLines(current, c, a)
	all := len(current.Statements)
	noun, verb, pronoun := "statements", "are", "their"
	if held == 1 {
		verb, pronoun = "is", "its"
		if all == 1 {
			noun = "statement"
		}
	}
	say(stdout, "%s: the approved spec held every text that the files hold; %d of %d approved %s %s in the files at %s current text",
		dir, held, all, noun, verb, pronoun)
	for _, line := range others {
		say(stdout, "%s", line)
	}
	for _, line := range removedLines(j.tree, c.Removed) {
		say(stdout, "%s", line)
	}
	return 0
}

func refusedProblems(problems []specgraph.Problem) []specgraph.Problem {
	return slices.DeleteFunc(problems, func(p specgraph.Problem) bool { return p.Effect == specgraph.KeepsEachNode })
}

func notCurrentLines(current specgraph.Tree, c specgraph.Comparison, a specgraph.Approved) (lines []string, held int) {
	for _, n := range specgraph.Nodes(current) {
		id, kind := n.NodeID(), n.KindName()
		h := c.Holds[id]
		switch {
		case !h.Present:
			lines = append(lines, kind+" "+specgraph.Cut(id)+": not in the files")
		case !h.Current:
			versions := a.Nodes[id].Versions
			lines = append(lines, fmt.Sprintf("%s %s: the files hold approved version %d, and version %d is current", kind, specgraph.Cut(id), h.Version, versions[len(versions)-1].Version))
		case kind == "statement":
			held++
		}
	}
	return lines, held
}

func removedLines(tree specgraph.Tree, removed []string) []string {
	var lines []string
	named := map[string]bool{}
	for _, n := range specgraph.Nodes(tree) {
		if id := n.NodeID(); slices.Contains(removed, id) && !named[id] {
			named[id] = true
			lines = append(lines, n.KindName()+" "+specgraph.Cut(id)+": the files hold it, and the approved spec removed it")
		}
	}
	return lines
}

func readApproved(stderr io.Writer, path string) (string, specgraph.Approved, bool) {
	path, ok := absolute(stderr, path)
	if !ok {
		return path, specgraph.Approved{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		say(stderr, "%s: cannot be read: %s", path, err)
		return path, specgraph.Approved{}, false
	}
	defer f.Close()
	a, err := specgraph.ReadApproved(f)
	if err != nil {
		say(stderr, "%s: %s", path, err)
		return path, specgraph.Approved{}, false
	}
	return path, a, true
}
