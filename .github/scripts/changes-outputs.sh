#!/usr/bin/env bash
# Writes the outputs of `.github/workflows/ci.yaml#changes` job as one JSON object, the file
# changes-outputs.json that the action .github/actions/changes-outputs uploads as the artifact
# `changes-outputs`. A verdict that dispatches a replacement run of a merge group's work reads it
# into the record of that group (.github/scripts/ci-ok-replace.sh), and a replacement run's own
# copy is what the verdict judges a replaced `changes` by
# (.github/ci-notes/ci-job-changes.md#the-changes-jobs-step-that-uses-githubactionschanges-outputs).
#
# What it reads. The names: each key of the `outputs:` map of the changes job of ci.yaml, read
# from the checkout's file. The values: the environment, one variable of the same name for each.
# The last step of the changes job hands the action that map itself as its `env:` (a YAML alias of
# the map), so GitHub evaluates there the same expressions it evaluates for the job's outputs,
# over the same steps, and no copy of an expression is kept here.
#
# What it writes. `{"<output>": "<value>", ...}`, every output of the map, in its order, each value
# a string as GitHub hands an output on, an empty one included. A name the environment does not
# hold fails the script and writes no file: an output that is not set is no proof that nothing was
# selected, so no partial record is written for a reader to take as one. The file is written whole
# or not at all (a scratch file beside it, then moved into place).
#
# Inputs:
#   $1                 the file to write, changes-outputs.json in a directory of its own
#   CI_OK_WORKFLOW     optional: the router's file, .github/workflows/ci.yaml beside this script
#   <each output name> the output's value, which the step's `env:` sets
#
# Exits 0 when it wrote the file; 1, writing none, when the workflow holds no outputs map for the
# changes job or the environment lacks one of its names; 2 on a usage error.
#
# Run from anywhere: .github/scripts/changes-outputs.sh <file>
# The changes job runs it through its last step; ci-ok-replace-work.test.sh holds what it writes.
set -euo pipefail
shopt -s inherit_errexit

if [ $# -ne 1 ] || [ -z "$1" ]; then
  echo "changes-outputs.sh: usage: changes-outputs.sh <file>" >&2
  exit 2
fi
out=$1
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
workflow=${CI_OK_WORKFLOW:-$script_dir/../workflows/ci.yaml}

if ! reading=$(python3 "$script_dir/workflow_paths.py" "$workflow") ||
  ! names=$(jq -c '.outputs | keys_unsorted' <<<"$reading") || ! count=$(jq 'length' <<<"$names") || [ "$count" = 0 ]; then
  echo "changes-outputs.sh: $workflow holds no outputs map for the changes job" >&2
  exit 1
fi
missing=$(jq -r '[.[] | select(env[.] == null)] | join(" ")' <<<"$names")
if [ -n "$missing" ]; then
  echo "changes-outputs.sh: the environment holds no value for the changes job's output(s) $missing of $workflow," \
    "so no record of the outputs is written" >&2
  exit 1
fi

mkdir -p "$(dirname "$out")"
jq -n --argjson names "$names" '[$names[] | {key: ., value: env[.]}] | from_entries' > "$out.partial"
mv "$out.partial" "$out"
echo "changes-outputs.sh: wrote the changes job's $count outputs to $out"
