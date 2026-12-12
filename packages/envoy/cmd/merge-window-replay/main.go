// Command merge-window-replay replays recorded merge-window conflict questions
// against local conflict workers.
//
// Subcommands:
//
//	sample  Compare the changed and unchanged conflict workers on a seeded sample
//	        of questions from the last base in a question set.
//	bound   Measure warm and cold wall-clock throughput for a given per-worker
//	        CPU and replica count over a question set, fetching from a local
//	        clone (--git) or a real origin (--origin), with one maintenance pass
//	        of each worker placed inside the warm target base (--maintain-at).
//	commits Write the sorted, unique commit SHAs named by a question set, one per line.
//	answer  Answer every question of a questions file with the canonical local executor
//	        over a full clone, and write the answers file legion-sim run --answers reads.
//
// A questions file holds two families of conflict questions: the entry-base questions
// (Bases) and the merge lister's (Listing). commits names the commits of both and answer
// answers both, each taking a file that holds only Listing; sample and bound keep their
// meaning for the entry-base family, read Bases alone, ignore Listing and refuse a file
// that holds no Bases.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/internal/logging"
)

type subcommand struct {
	name string
	run  func(ctx context.Context, args []string, log *slog.Logger, stdout io.Writer) error
}

var subcommands = []subcommand{
	{name: "sample", run: runSample},
	{name: "bound", run: runBound},
	{name: "commits", run: runCommits},
	{name: "answer", run: runAnswer},
}

func main() {
	// Discard package-level slog output from conflicts.NewHandler, whose per-question
	// error warnings and maintenance warnings include commit SHAs and worker paths.
	slog.SetDefault(slog.New(slog.DiscardHandler))
	log := slog.New(logging.NewCloudHandler(os.Stderr))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], log, os.Stdout); err != nil {
		log.Error("merge-window-replay failed", "error", err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, log *slog.Logger, stdout io.Writer) error {
	if log == nil {
		log = slog.New(logging.NewCloudHandler(io.Discard))
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if len(args) == 0 {
		return fmt.Errorf("missing subcommand (expected one of: %s)", subcommandNames())
	}
	name := args[0]
	for _, sc := range subcommands {
		if sc.name == name {
			return sc.run(ctx, args[1:], log, stdout)
		}
	}
	if name == "-h" || name == "--help" || name == "help" {
		return errors.New("usage: merge-window-replay <" + strings.Join(subcommandList(), "|") + "> [flags]")
	}
	return fmt.Errorf("unknown subcommand %q (expected one of: %s)", name, subcommandNames())
}

func subcommandList() []string {
	names := make([]string, len(subcommands))
	for i, sc := range subcommands {
		names[i] = sc.name
	}
	return names
}

func subcommandNames() string {
	return strings.Join(subcommandList(), ", ")
}
