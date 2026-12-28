package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/runnerlog"
)

const usage = "usage: architecture-check [--allow-empty] <directory>"

const prefix = "architecture-check: "

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("architecture-check", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), usage)
		flags.PrintDefaults()
	}
	allowEmpty := flags.Bool("allow-empty", false, "read a directory that does not exist or holds no note as the empty set, which is valid")
	flags.SetOutput(io.Discard)
	err := flags.Parse(args)
	flags.SetOutput(stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		flags.Usage()
		return 0
	case err != nil:
		runnerlog.Say(stderr, prefix, "%s", err)
		flags.Usage()
		return 2
	}
	if flags.NArg() != 1 {
		runnerlog.Say(stderr, prefix, "want one directory argument, got %d", flags.NArg())
		flags.Usage()
		return 2
	}
	dir, err := filepath.Abs(flags.Arg(0))
	if err != nil {
		runnerlog.Say(stderr, prefix, "%s: cannot be read: %s", flags.Arg(0), err)
		return 2
	}

	set, err := notes.ReadSet(os.DirFS(dir), dir, notes.IsNote)
	for _, entry := range set.Rejected {
		runnerlog.Say(stderr, prefix, "warning: %s: not a note (%s); the importer passes over it", entry.Path, entry.Kind)
	}
	var refused *notes.SizeRefusal
	switch {
	case errors.As(err, &refused):
		return refuse(stdout, stderr, dir, refused.Held, refused.Problems)
	case errors.Is(err, notes.ErrNoDirectory) && *allowEmpty:
	case errors.Is(err, notes.ErrNoDirectory):
		runnerlog.Say(stderr, prefix, "%s: %s, and architecture-check reads it as the empty set only with --allow-empty", dir, err)
		return 2
	case err != nil:
		runnerlog.Say(stderr, prefix, "%s: %s", dir, err)
		return 2
	case len(set.Files) == 0 && !*allowEmpty:
		runnerlog.Say(stderr, prefix, "%s: holds no note, and architecture-check reads it as the empty set only with --allow-empty", dir)
		return 2
	}
	if _, err := notes.Parse(set.Files); err != nil {
		return refuse(stdout, stderr, dir, len(set.Files), problems(err))
	}
	runnerlog.Say(stdout, prefix, "%s: %s, the set is valid", dir, count(len(set.Files)))
	return 0
}

func problems(err error) []error {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return joined.Unwrap()
	}
	return []error{err}
}

func refuse(stdout, stderr io.Writer, dir string, held int, problems []error) int {
	for _, problem := range problems {
		runnerlog.Say(stderr, prefix, "%s: %s", dir, problem)
	}
	runnerlog.Say(stdout, prefix, "%s: %s, the set is refused", dir, count(held))
	return 1
}

func count(n int) string {
	if n == 1 {
		return "1 note"
	}
	return fmt.Sprintf("%d notes", n)
}
