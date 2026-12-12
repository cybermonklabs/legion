#!/usr/bin/env bash
# The src of a harness_test that runs in the checkout (bazel/sh/defs.bzl, checkout = True), and of
# a step_test: a harness or a step that reads what no runfiles tree holds (git's index and HEAD,
# the node_modules that bun install wrote, the tracked files of the whole tree, the binaries and
# the Docker daemon a job's earlier steps left on the runner) runs from the checkout, as the job
# runs it there. The checkout is where the .bazelrc runfile links to (//:bazel_pins), as in
# bazel/bun/runner.sh's --checkout. Such a target is tagged no-sandbox, and its data names every
# file it reads, which is what the tool hashes; no sandbox holds the run to that list.
#
# Usage (the target's args):
#   checkout.sh [--in <directory>] <script from the root> [--with-declared-tools] [<argument>...]
#   checkout.sh [--in <directory>] -- <command> [--with-declared-tools] [<argument>...]
# --in runs from that directory of the checkout (a step's working-directory), not its root; the
# script is still named from the root. The second form runs a command found on PATH (bun, bash,
# docker), as a step's run: line does.
# An argument @<path> stands for the words of the file at <path> from the root, as a step's
# $(<path>) does. Each ${NAME} in an argument stands for the value of the environment variable
# NAME, which the unit passes with --test_env (a job's output, such as the connection limit a leg
# reads, or the tag a build gives its image), and the run fails when it is unset; Bazel expands
# make variables in args, so a BUILD file writes it $${NAME}.
# Immediately after the script/command, --with-declared-tools activates the existing tool
# wrapper from declared runfiles. It is an argv opt-in, never an inherited environment hook.
set -euo pipefail

usage='usage: checkout.sh [--in <directory>] (<script from the root> | -- <command>) [--with-declared-tools] [<argument>...]'
directory=.
if [ "${1:-}" = --in ]; then
  directory=${2:?$usage}
  shift 2
fi
root=$(dirname "$(readlink -f "$TEST_SRCDIR/_main/.bazelrc")")
if [ "${1:-}" = -- ]; then
  shift
  program=${1:?$usage}
else
  program=$root/${1:?$usage}
fi
shift
with_tools=false
if [ "${1:-}" = --with-declared-tools ]; then
  with_tools=true
  shift
fi
cd "$root/$directory"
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
if [ "$with_tools" = true ]; then
  helper=$TEST_SRCDIR/_main/bazel/tools/with-tools.sh
  if [ ! -f "$helper" ]; then
    echo "checkout.sh: --with-declared-tools requires //bazel/tools:with-tools.sh in data" >&2
    exit 2
  fi
  exec bash "$helper" "$program" "${arguments[@]}"
fi
exec "$program" "${arguments[@]}"
