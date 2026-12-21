#!/usr/bin/env bash
# What the Dispatch browser suite's alone and layout stacks get from the PostgreSQL 18 tree their
# targets declare, read once per job before the suite starts, and what the provider that makes
# those stacks costs.
#
# The alone and layout jobs of .github/workflows/dispatch-browser.yaml run this before their
# browser steps, after the step that builds the leg's target.
# The browser group targets start their own databases.
#
#   .github/scripts/dispatch-browser-postgres.sh <stack count>
#
# <stack count> is how many data directories the provider copies for the run: one on an alone
# leg, which runs one worker, and four on the layout job, which runs four.
#
# What it prints, in order, and why each line is wanted:
#
#   id          The user the calling job's steps run as, uid, gid and groups. This script is a
#               child process of the step, so its id is the step's. `initdb` refuses to run as
#               root and refuses a uid with no passwd entry, so the stacks' clusters stand or
#               fall on this line, and it is the one reading that says the container's
#               `--user 1001` met a passwd entry in the image that was actually pulled. It was
#               printed by a step of its own until the image began asserting its own uid at
#               build time (.github/docker/browser.Dockerfile); the per-run reading stays here,
#               where the thing that needs it is.
#   version()   The stack server's own answer, from the same binaries the stacks start. It names
#               the PostgreSQL the rows ran against, which no other record of the run holds:
#               the run stops its stacks and loses their data directories when it ends
#               (packages/dispatch/e2e/global-teardown.ts, e2e/harness-pool.ts's clearRunDir),
#               so a stack's own cluster is gone by the time anyone reads the job.
#   vector <v>  The version of the `vector` extension that server loaded, for the same reason:
#               harness-postgres.ts's migration 0072 needs an extension built against the
#               server it runs, and a mismatch is legible here rather than in a migration
#               failure four minutes later.
#   the times   `initdb`, the template database with its extension, the stack copies and the sum
#               of the three. harness-postgres.ts runs `initdb` once per run and copies the data
#               directory per stack, so these are what the stacks pay before the first row runs,
#               and the figure the provider records for itself can be held against them.
#
# It runs the same sequence the stacks' provider runs (packages/dispatch/e2e/harness-postgres.ts),
# with the declared tree's PostgreSQL 18 on port 55432, which no stack uses: each stack's server
# listens on a unix socket of its own and on no TCP port. It calls `initdb`, `pg_ctl` and `psql` by
# name, from the bin/ of //bazel/postgres:postgres, which it puts first on PATH: the tree whose
# bin/ the targets' postgresql_server tool names in PGBIN (bazel/tools/defs.bzl), which the
# browser step's suite hands the harness as DISPATCH_E2E_PG_BIN. Bazel reads the tree's place.
#
# Everything it writes goes under a directory of its own in $RUNNER_TEMP and is removed again,
# so the checkout stays clean and nothing is left for the suite to find.
#
# Run from the repository root, where Bazel reads the tree's place; it writes only inside that
# directory. CI runs it in the alone and layout jobs of dispatch-browser.yaml.
set -euo pipefail
shopt -s inherit_errexit

usage() {
  echo "::error::dispatch-browser-postgres.sh takes one argument, the number of stacks the" \
    "calling job runs: .github/scripts/dispatch-browser-postgres.sh <stack count>." \
    "It was given: $*"
  exit 1
}

[ "$#" -eq 1 ] || usage "$@"
stacks=$1
case "$stacks" in '' | *[!0-9]* | 0) usage "$@" ;; esac

# The user every step of the calling job runs as, this script's own process included.
id

# The declared tree's bin/, first on PATH. The build is a no-op where the step before built the
# leg's target, which holds the tree.
bazel build --config=ci //bazel/postgres:bin_postgres
server=$(bazel cquery --config=ci --output=files //bazel/postgres:bin_postgres)
PATH="$(dirname "$(bazel info --config=ci execution_root)/$server"):$PATH"
export PATH

work="${RUNNER_TEMP:-${TMPDIR:-/tmp}}/pg-reading"
rm -rf "$work"
mkdir -p "$work/template"
start=$(date +%s.%N)
initdb -D "$work/template/pgdata" -U postgres --auth=trust --no-sync -E UTF8 > /dev/null
after_initdb=$(date +%s.%N)
pg_ctl -D "$work/template/pgdata" -l "$work/template/postgres.log" \
  -o "-p 55432 -h 127.0.0.1 -k $work/template -c pg_textsearch.compress_segments=off" -w start > /dev/null
url="postgres://postgres@127.0.0.1:55432/postgres?sslmode=disable"
psql "$url" -v ON_ERROR_STOP=1 -c 'create database dispatch_e2e' > /dev/null
database="postgres://postgres@127.0.0.1:55432/dispatch_e2e?sslmode=disable"
psql "$database" -v ON_ERROR_STOP=1 -c 'create extension vector' > /dev/null
psql "$database" -XAt -v ON_ERROR_STOP=1 -c 'select version()'
psql "$database" -XAt -v ON_ERROR_STOP=1 \
  -c "select 'vector ' || extversion from pg_extension where extname = 'vector'"
pg_ctl -D "$work/template/pgdata" -m fast -w stop > /dev/null
after_template=$(date +%s.%N)
# One copy per stack the caller named, as the provider makes one per Playwright worker.
stack_number=0
while [ "$stack_number" -lt "$stacks" ]; do
  mkdir -p "$work/stack-$stack_number"
  cp -a "$work/template/pgdata" "$work/stack-$stack_number/pgdata"
  stack_number=$((stack_number + 1))
done
done_at=$(date +%s.%N)
# The labels are padded to one width rather than written out per stack count, so the four lines
# line up whether the caller asked for one stack or four; the copy line carries the count it
# was asked for, so a reader never has to know which job printed it.
awk -v a="$start" -v b="$after_initdb" -v c="$after_template" -v d="$done_at" -v n="$stacks" 'BEGIN {
  printf "%-22s%.2f s\n", "initdb:", b - a
  printf "%-22s%.2f s\n", "template db + vector:", c - b
  printf "%-22s%.2f s\n", n " stack cop" (n == 1 ? "y:" : "ies:"), d - c
  printf "%-22s%.2f s\n", "the whole provider:", d - a
}'
rm -rf "$work"
