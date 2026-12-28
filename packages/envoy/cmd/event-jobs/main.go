package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

const usage = `usage: event-jobs code-survival|git-facts
       event-jobs audit-lean-packages <checkout>

audit-lean-packages prints what leanpackages.txt holds under its header, for the Lake packages under a checkout.

Each job reads its settings from the environment:
  EVENT_JOBS_CLICKHOUSE_URL       the store's HTTP or HTTPS endpoint
  EVENT_JOBS_CLICKHOUSE_USER      the job's ClickHouse login
  EVENT_JOBS_CLICKHOUSE_PASSWORD  that login's password
  GITHUB_TOKEN_FILE               a file holding the GitHub token, read again before each
                                  git fetch and at each GitHub request: the minter's
                                  JSON object with a "token", or the token alone
  GITHUB_TOKEN                    the GitHub token for the whole run, where GITHUB_TOKEN_FILE
                                  is unset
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
	if len(args) == 2 && args[0] == "audit-lean-packages" {
		if err := auditLeanPackages(os.Stdout, args[1]); err != nil {
			slog.Error("audit failed", "error", err)
			os.Exit(1)
		}
		return
	}
	if len(args) != 1 {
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
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		slog.Error("event job failed", "job", args[0], "error", err)
		os.Exit(1)
	}
}
