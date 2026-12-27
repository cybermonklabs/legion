package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	working, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-route-adopt:", err)
		return 1
	}
	repo, err := findRepo(working)
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-route-adopt:", err)
		return 1
	}
	if len(args) > 0 && args[0] == "split" {
		return runSplit(repo, args[1:], stdout, stderr)
	}
	into := ""
	for len(args) > 0 {
		switch {
		case args[0] == "-C" && len(args) > 1:
			repo, err = findRepo(args[1])
			if err != nil {
				fmt.Fprintln(stderr, "dispatch-route-adopt:", err)
				return 1
			}
			args = args[2:]
		case !strings.HasPrefix(args[0], "-"):
			into, args = args[0], args[1:]
		default:
			fmt.Fprintf(stderr, "dispatch-route-adopt: unknown argument %q: run it with none to merge origin's main branch, with `-C <worktree>` for another checkout, with one revision to merge that, or as `split -rev <commit> -out <dir>`\n", args[0])
			return 1
		}
	}
	if into == "" {
		into = repo.defaultRevision()
	}
	report, err := adopt(repo, into)
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-route-adopt:", err)
		return 1
	}
	report.print(stdout)
	if report.left() {
		return 2
	}
	return 0
}

func runSplit(repo gitRepo, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("split", flag.ContinueOnError)
	flags.SetOutput(stderr)
	rev := flags.String("rev", "", "the commit whose old layout to split")
	out := flags.String("out", "", "the directory to write the route files into")
	if err := flags.Parse(args); err != nil {
		return 1
	}
	if *rev == "" || *out == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "dispatch-route-adopt split: -rev and -out are both required, and nothing else")
		return 1
	}
	held, err := repo.holdsCommit(*rev)
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-route-adopt split:", err)
		return 1
	}
	if !held {
		fmt.Fprintf(stderr, "dispatch-route-adopt split: %s names no commit this checkout holds, so nothing is split and nothing is written\n", *rev)
		return 1
	}
	files, err := splitOldLayout(gitTree{repo: repo, rev: *rev})
	if err == nil {
		err = writeFiles(*out, files)
	}
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-route-adopt split:", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %d route files into %s\n", len(files), *out)
	return 0
}

func writeFiles(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var problems []error
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := os.WriteFile(filepath.Join(dir, name), files[name], 0o644); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}
