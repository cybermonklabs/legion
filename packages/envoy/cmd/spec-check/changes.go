package main

import (
	"errors"
	"flag"
	"io"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph"
)

func runChanges(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("changes", flag.ContinueOnError)
	baseFlag := flags.String("base", "", "the directory of spec files of the earlier version")
	dirFlag := flags.String("dir", "", "the directory of spec files of the later version")
	if code, ok := parse(flags, args, stderr, "base", "dir"); !ok {
		return code
	}
	var trees [2]specgraph.Tree
	refused := false
	for i, path := range []string{*baseFlag, *dirFlag} {
		dir, ok := absolute(stderr, path)
		if !ok {
			return 2
		}
		j, err := judgeOrEmpty(stderr, dir)
		if err != nil {
			return cannotJudge(stderr, dir, err)
		}
		j.sayProblems(stderr)
		refused = refused || len(j.problems) > 0
		trees[i] = j.tree
	}
	if refused {
		return 2
	}
	changes := specgraph.Changes(trees[0], trees[1])
	if len(changes) == 0 {
		say(stdout, "no statement changed")
	}
	for _, c := range changes {
		say(stdout, "%s: %s", specgraph.Cut(c.ID), strings.Join(c.What, ", "))
	}
	return 0
}

func judgeOrEmpty(stderr io.Writer, dir string) (judged, error) {
	j, err := judge(stderr, dir, specgraph.Options{})
	if errors.Is(err, notes.ErrNoDirectory) {
		say(stderr, "%s: does not exist, so it is read as the empty tree", dir)
		return j, nil
	}
	return j, err
}
