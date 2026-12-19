#!/usr/bin/env bash
# The src of a harness_test that runs in the checkout (bazel/sh/defs.bzl, checkout = True), and of
# a step_test: a harness or a step that reads what no runfiles tree holds (git's index and HEAD,
# the node_modules that bun install wrote, the tracked files of the whole tree, the binaries and
# the Docker daemon a job's earlier steps left on the runner) runs from the checkout, as the job
# runs it there. The checkout is where the .bazelversion runfile links to (//:bazel_pins), as in
# bazel/bun/runner.sh's --checkout, or, for a target that names the source_tree tool
# (bazel/tools/defs.bzl), the tree of its declared files that with-tools.sh made
# (LEGION_TEST_CHECKOUT). Such a target is tagged no-sandbox, and its data names every file it
# reads, which is what the tool hashes; no sandbox holds the run to that list.
#
# Usage (the target's args):
#   checkout.sh [--in <directory>] <script from the root> [<argument>...]
#   checkout.sh [--in <directory>] -- <command> [<argument>...]
# --in runs from that directory of the checkout (a step's working-directory), not its root; the
# script is still named from the root. The second form runs a command found on PATH (bun, bash,
# docker), as a step's run: line does.
# An argument @<path> stands for the words of the file at <path> from the root, as a step's
# $(<path>) does. Each ${NAME} in an argument stands for the value of the environment variable
# NAME, which the unit passes with --test_env (a job's output, such as the connection limit a leg
# reads, or the tag a build gives its image), and the run fails when it is unset; Bazel expands
# make variables in args, so a BUILD file writes it $${NAME}.
# The change range of a CI leg, the change base and the tested commit, changes on every run, so it
# reaches the test as a file that .github/scripts/ci-leg.sh writes and LEGION_CHANGE_RANGE_FILE
# names (a path that is the same in every run), read here when the test runs: a value in the test's
# environment is in its action key, and a file no target declares is not. Each LEGION_BASE_SHA,
# REGISTRY_BASE_SHA and REGISTRY_HEAD_SHA line of it sets that variable. A run names its range by
# the file or by its environment, never both: with the file, a value of one of those variables in
# the environment fails the run, so a --test_env=LEGION_BASE_SHA=<commit>, which a local run
# without the file may pass, cannot reach CI, whose every leg passes the file. bazel/sh/defs.bzl's
# macros refuse to load a test that names one of them in its environment, or that inherits the
# file and is not external; .github/scripts/run_values.py, which graph-checks.sh runs, holds every
# test rule of the graph to the same two rules, a test of an upstream rule too.
# The limit that keeps the file's readers external: the file is no declared input, so neither the
# base nor the tested commit is in a reader's action key. A reader stays external until it declares
# as data the base's bytes it compares (a change_base repository, bazel/change_base.bzl) and, where
# it judges a merged range commit by commit (the registry check, the server README guard), that
# range's history.
set -euo pipefail

usage='usage: checkout.sh [--in <directory>] (<script from the root> | -- <command>) [<argument>...]'
directory=.
if [ "${1:-}" = --in ]; then
  directory=${2:?$usage}
  shift 2
fi
# A target that names the source_tree tool (bazel/tools/defs.bzl) runs from its declared files,
# which with-tools.sh copied into LEGION_TEST_CHECKOUT, not from the live checkout.
if [ -n "${LEGION_TEST_CHECKOUT:-}" ]; then
  root=$LEGION_TEST_CHECKOUT
else
  # readlink -e fails on a missing runfile, where -f would answer the runfiles tree itself.
  pins=$(readlink -e "$TEST_SRCDIR/_main/.bazelversion") || { echo "checkout.sh: no .bazelversion runfile; the target holds //:bazel_pins" >&2; exit 2; }
  root=$(dirname "$pins")
fi
if [ "${1:-}" = -- ]; then
  shift
  program=${1:?$usage}
else
  program=$root/${1:?$usage}
fi
shift
cd "$root/$directory"
if [ -n "${LEGION_CHANGE_RANGE_FILE:-}" ]; then
  [ -f "$LEGION_CHANGE_RANGE_FILE" ] || { echo "checkout.sh: LEGION_CHANGE_RANGE_FILE names $LEGION_CHANGE_RANGE_FILE, which is no file" >&2; exit 2; }
  for name in LEGION_BASE_SHA REGISTRY_BASE_SHA REGISTRY_HEAD_SHA; do
    [ -z "${!name+set}" ] || { echo "checkout.sh: the environment holds $name beside the change-range file $LEGION_CHANGE_RANGE_FILE: a run names its range by the file or by its environment, never both, and CI names it by the file" >&2; exit 2; }
  done
  while IFS='=' read -r name value || [ -n "$name" ]; do
    case $name in
      LEGION_BASE_SHA | REGISTRY_BASE_SHA | REGISTRY_HEAD_SHA) export "$name=$value" ;;
      *) echo "checkout.sh: $LEGION_CHANGE_RANGE_FILE holds the line \"$name=$value\", and a change range names only LEGION_BASE_SHA, REGISTRY_BASE_SHA and REGISTRY_HEAD_SHA" >&2; exit 2 ;;
    esac
  done < "$LEGION_CHANGE_RANGE_FILE"
fi
# Playwright keeps its transform cache at /tmp/playwright-transform-cache-<uid> on Linux, and the
# steps Bazel runs at once from the checkout would share it (bazel/bun/runner.sh says why that
# fails), so each run keeps its own.
export PWTEST_CACHE_DIR="$TEST_TMPDIR/playwright-transform-cache"

arguments=()
for argument in "$@"; do
  if [[ $argument == @* ]]; then
    read -r -d '' -a words < "$root/${argument#@}" || true
    arguments+=("${words[@]}")
    continue
  fi
  expanded=
  while [[ $argument =~ ^(([^$]|\$[^{])*)\$\{([A-Za-z_][A-Za-z0-9_]*)\}(.*)$ ]]; do
    name=${BASH_REMATCH[3]}
    [ -n "${!name+set}" ] || { echo "checkout.sh: $name is not set; the unit passes it with --test_env=$name" >&2; exit 2; }
    expanded+=${BASH_REMATCH[1]}${!name}
    argument=${BASH_REMATCH[4]}
  done
  arguments+=("$expanded$argument")
done
exec "$program" "${arguments[@]}"
