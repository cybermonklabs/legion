#!/usr/bin/env bash
# The src of a harness_test that runs in the checkout (bazel/sh/defs.bzl, checkout = True): a
# harness or a step that reads what no runfiles tree holds (git's index and HEAD, the node_modules
# that bun install wrote, the tracked files of the whole tree) runs from the checkout's root, as
# the job runs it there. The checkout is where the .bazelrc runfile links to (//:bazel_pins), as in
# bazel/bun/runner.sh's --checkout. Such a target is tagged no-sandbox, and its data names every
# file it reads, which is what the tool hashes; no sandbox holds the run to that list.
#
# Usage (the target's args): checkout.sh <script from the root> [<argument>...]
# An argument @<path> stands for the words of the file at <path> from the root, as a step's
# $(<path>) does.
set -euo pipefail

script=${1:?usage: checkout.sh <script from the root> [<argument>...]}
shift
cd "$(dirname "$(readlink -f "$TEST_SRCDIR/_main/.bazelrc")")"

arguments=()
for argument in "$@"; do
  if [[ $argument == @* ]]; then
    read -r -d '' -a words < "${argument#@}" || true
    arguments+=("${words[@]}")
  else
    arguments+=("$argument")
  fi
done
exec "./$script" "${arguments[@]}"
