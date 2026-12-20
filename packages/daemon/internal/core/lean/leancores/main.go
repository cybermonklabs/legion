// Command leancores writes and checks the Bazel description of the daemon cores' Lake project
// (internal/core/lean), and reads the runs of its entries' tests (entry-test.sh):
//
//	leancores generate [-check] [<project dir> <modules.bzl>]
//	    writes modules.bzl from each Lean file's imports and the entry files (cores.bzl reads it);
//	    -check writes nothing and fails when the file is not what it would write. The defaults are
//	    internal/core/lean and internal/core/lean/modules.bzl, from packages/daemon.
//	leancores info <step entry>
//	    prints the entry's limit in seconds, its fuzz package and its fuzz target, once its shape
//	    holds.
//	leancores verdict <entry> <events.jsonl> <package>...
//	    holds a run's go test -json events to the entry (verdict).
//	leancores output <events.jsonl>
//	    prints the output the events carry, as go test -v prints it.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// errFailed is a check that failed and has already said why.
var errFailed = errors.New("failed")

func main() {
	err := run(os.Stdout, os.Args[1:])
	if err == nil {
		return
	}
	if !errors.Is(err, errFailed) {
		fmt.Fprintln(os.Stderr, "leancores:", err)
	}
	os.Exit(1)
}

func run(w io.Writer, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: leancores (generate [-check] [<project dir> <modules.bzl>] | info <step entry> | verdict <entry> <events.jsonl> <package>... | output <events.jsonl>)")
	}
	switch args[0] {
	case "generate":
		return runGenerate(w, args[1:])
	case "info":
		return runInfo(w, args[1:])
	case "verdict":
		return runVerdict(w, args[1:])
	case "output":
		return runOutput(w, args[1:])
	}
	return fmt.Errorf("no command %q", args[0])
}

func runGenerate(w io.Writer, args []string) error {
	check := len(args) > 0 && args[0] == "-check"
	if check {
		args = args[1:]
	}
	dir, out := filepath.Join("internal", "core", "lean"), filepath.Join("internal", "core", "lean", "modules.bzl")
	switch len(args) {
	case 0:
	case 2:
		dir, out = args[0], args[1]
	default:
		return fmt.Errorf("usage: leancores generate [-check] [<project dir> <modules.bzl>]")
	}
	p, err := readProject(dir)
	if err != nil {
		return err
	}
	text := p.render()
	if !check {
		return os.WriteFile(out, []byte(text), 0o644)
	}
	current, err := os.ReadFile(out)
	if err != nil {
		return err
	}
	if string(current) != text {
		fmt.Fprintf(w, "%s is not what leancores writes from the Lean files and the entries: run `go run ./internal/core/lean/leancores generate` in packages/daemon and commit what it changes\n", out)
		return errFailed
	}
	return nil
}
