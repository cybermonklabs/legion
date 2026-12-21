#!/usr/bin/env bash
# The visual leg of the Dispatch browser suite: the one stack its run needs, and
# packages/dispatch/e2e/visual-run.sh, which starts that stack on the host and runs Playwright
# against the baselines inside the pinned container.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-visual-suite.sh
#
# //packages/dispatch:e2e_visual runs it, in the target's copy of its declared files
# (bazel/bun/runner.sh, directory packages/dispatch), which is where e2e/visual-run.sh is run from
# below. What Bazel built for the target reaches it in the variables
# .github/scripts/dispatch-browser-built-inputs.sh exports, which the target's command runs first:
# the web dist, the stack's binaries and DISPATCH_E2E_PG_CONNECTIONS, the connections the stack's
# Postgres must allow. The stack's Postgres starts from the PostgreSQL 18 tree the target declares,
# with pgvector and pg_textsearch: its tool sets PGBIN (bazel/tools/defs.bzl, postgresql_server),
# which this script hands the harness as DISPATCH_E2E_PG_BIN (e2e/harness-postgres.ts's binaries
# provider). The stack's run directory is made under a short directory of its own under /tmp (the
# shard suite says why). Playwright writes under e2e/test-results/e2e_visual (--output, which
# e2e/visual-run.sh passes on), inside the copy the container mounts, and at the end this script
# copies that directory into $TEST_UNDECLARED_OUTPUTS_DIR/test-results, each baseline the run wrote
# (a route this layer gained, whose shot no tree holds yet) into
# $TEST_UNDECLARED_OUTPUTS_DIR/__screenshots__ at its path below e2e/__screenshots__, and the
# stack's logs into $TEST_UNDECLARED_OUTPUTS_DIR/logs, which Bazel keeps with the target's log.
set -euo pipefail

[ "$#" -eq 0 ] || {
  echo "::error::dispatch-browser-visual-suite.sh takes no argument. It was given: $*"
  exit 1
}
: "${DISPATCH_E2E_PG_CONNECTIONS:?run the target command, which starts with dispatch-browser-built-inputs.sh}"
: "${PGBIN:?dispatch-browser-visual-suite.sh starts the stack from the PostgreSQL tree PGBIN names, which the postgresql_server tool sets}"
export DISPATCH_E2E_PG_BIN=$PGBIN

# The run's directory holds everything the stack writes. A short directory of the target's own
# under /tmp, not $TEST_TMPDIR: each stack's Postgres serves on a unix socket in the run directory,
# whose path holds at most 107 bytes (e2e/harness-postgres.ts's socketPathLimit), and
# $TEST_TMPDIR's path alone can pass that, as in a test job's container (172 bytes for the
# template's socket at e9e95219). A directory, not a link, since the harness resolves its paths; it
# goes when this script exits, after the stack's logs below are kept.
work=$(mktemp -d /tmp/dispatch-e2e.XXXXXX)
export TMPDIR="$work"
trap 'rm -rf -- "$work"' EXIT
# One stack, which e2e/visual-run.sh starts on the host and stops however it ends: the
# Playwright run inside the container reads DISPATCH_E2E_REUSE_SERVERS=1 among that
# stack's variables and starts none of its own. Each project of the two runs one
# worker (e2e/playwright.config.ts), since two comparisons drawing at once on one
# machine is the contention that makes one read a half-drawn frame, so a second stack
# would stand idle.
results=e2e/test-results/e2e_visual
# Older than any baseline the run writes, and newer than the copy's own, which the runner made
# before this script started.
started="$work/started"
touch "$started"
status=0
e2e/visual-run.sh --output "$results" || status=$?
if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  if [ -d "$results" ]; then
    mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR/test-results"
    cp -R "$results/." "$TEST_UNDECLARED_OUTPUTS_DIR/test-results/" || true
  fi
  if [ -d e2e/__screenshots__ ]; then
    (cd e2e/__screenshots__ && find . -type f -newer "$started") | while IFS= read -r shot; do
      mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR/__screenshots__/$(dirname "$shot")"
      cp "e2e/__screenshots__/$shot" "$TEST_UNDECLARED_OUTPUTS_DIR/__screenshots__/$shot" || true
    done
  fi
  for log in "$work"/dispatch-e2e-run-*/worker-*/log/*.log; do
    [ -f "$log" ] || continue
    worker=$(basename "$(dirname "$(dirname "$log")")")
    mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR/logs/$worker"
    cp "$log" "$TEST_UNDECLARED_OUTPUTS_DIR/logs/$worker/" || true
  done
fi
exit "$status"
