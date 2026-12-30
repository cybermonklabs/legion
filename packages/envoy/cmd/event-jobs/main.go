package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

const usage = `usage: event-jobs code-survival|git-facts|merge-proofs-job
       event-jobs merge-proofs <git dir>
       event-jobs merge-proofs-source-check

merge-proofs-job writes proof rows for the registered repositories.
  EVENT_JOBS_MERGE_PROOFS_SOURCES       path to the source bindings
  EVENT_JOBS_MERGE_PROOFS_SOURCE_TOKEN  staged or bound
  EVENT_JOBS_MERGE_PROOFS_QUORUM         positive ClickHouse insert quorum

merge-proofs-source-check reads the authorized Git ref using a bound token and a read-only store login.

merge-proofs reads "<first parent> <commit>" pairs from standard input and prints one JSON row per pair.
  EVENT_JOBS_LEAN_WORK            directory for Lean work trees and private reader diagnostics
  EVENT_JOBS_LEAN_READERS         concurrent Lean reads (default 1)
  EVENT_JOBS_LEAN_TREES           incremental trees per repository (default 1)
  EVENT_JOBS_LEAN_ENVIRONMENTS    path to the pinned Lake environment registry

Each job reads its settings from the environment:
  EVENT_JOBS_CLICKHOUSE_URL       the store's HTTP or HTTPS endpoint
  EVENT_JOBS_CLICKHOUSE_USER      the job's ClickHouse login
  EVENT_JOBS_CLICKHOUSE_PASSWORD  that login's password
  GITHUB_TOKEN_FILE               token file read before every authenticated Git request
                                  and fetch. Bound mode requires the scoped minter envelope
                                  and checks the current source binding before each use.
  GITHUB_TOKEN                    token for jobs using the staged credential when no token
                                  file is set
  EVENT_JOBS_WORK_DIR             a writable directory for the clones
  EVENT_JOBS_GITHUB_RESERVE       optional: the calls of the token's hourly GitHub rate limit
                                  left to its other users; under it, each GitHub read waits for
                                  the limit's reset, at most an hour (default 5000, 0 for none)

git-facts also reads:
  EVENT_JOBS_GIT_BACKFILL_PRS     more pull requests for a repository's first run, as
                                  owner/name#number entries separated by commas or blanks
  EVENT_JOBS_COVERAGE_REPOSITORIES
                                  the repositories whose merge coverage it publishes, as
                                  owner/name entries separated by commas or blanks (default none)`

func main() {
	args := os.Args[1:]
	if len(args) == 2 && args[0] == "merge-proofs-job" && args[1] == "--help" {
		fmt.Fprintln(os.Stdout, usage)
		return
	}
	if len(args) != 1 && !(len(args) == 2 && args[0] == "merge-proofs") {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch args[0] {
	case "code-survival":
		err = runCodeSurvival(ctx)
	case "git-facts":
		err = runGitFacts(ctx)
	case "merge-proofs-job":
		err = runMergeProofsJob(ctx)
	case "merge-proofs-source-check":
		err = runMergeProofsSourceCheck(ctx)
	case "merge-proofs":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		err = runMergeProofs(ctx, args[1], os.Stdin, os.Stdout)
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		slog.Error("event job failed", "job", args[0], "error", err)
		var usageErr interface{ ExitCode() int }
		if errors.As(err, &usageErr) {
			os.Exit(usageErr.ExitCode())
		}
		os.Exit(1)
	}
}
