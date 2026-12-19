#!/usr/bin/env bash
# The bun.lock agreement check "Check bun.lock agrees with the workspace manifests", as a script
# its Bazel target, //.github/scripts:check_bun_lock, runs in a test leg of ci.yaml.
#
# The frozen install does not refuse a workspace `version` the lockfile does not hold.
# `bun install --lockfile-only` writes the lockfile the manifests imply and installs nothing, so a
# difference from the committed bun.lock is what a reader's own `bun install` would write. A
# comparison by `git diff --exit-code bun.lock` needs a git repository; this script keeps the
# committed bun.lock aside first and compares with it, since its target runs in a copy of the
# install's inputs (//:bun_install_inputs), which is no git repository. The copy also keeps the
# rewrite out of the checkout, which the other checks of the tree read while this one runs.
#
# Its target reaches no network (block-network). A lockfile that holds every dependency the
# manifests name needs no registry. One that lacks a dependency, or a resolution of the range a
# manifest now asks for, sends bun to the registry for that package's manifest, and offline bun
# says so: `error: <name>@<range> failed to resolve` for a dependency, `error: <reason> downloading
# package manifest <name>` for a peer dependency, and only `warn: <reason> downloading package
# manifest <name>` for an optional one, after which it exits 0. Each such lockfile disagrees with
# the manifests as surely as one bun rewrites, so it is refused as one, naming each such
# dependency, whatever bun's status and whatever it wrote. So is any other line naming a failed DNS
# lookup (DNSResolveFailed): a reach for the registry that bun did not name a package for.
#
# Exits 1 when the two differ, printing the difference or the dependencies bun.lock does not
# resolve, and with bun's status when bun fails otherwise.
#
# Run from a copy of the repository's root (it rewrites bun.lock where it runs):
#   .github/scripts/check-bun-lock.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

committed=$(mktemp)
trap 'rm -f "$committed"' EXIT
cp bun.lock "$committed"

status=0
output=$(bun install --lockfile-only --ignore-scripts 2>&1) || status=$?
printf '%s\n' "$output"
unresolved=$(
  {
    sed -n 's/^error: \(.*\) failed to resolve$/\1/p' <<<"$output"
    sed -n 's/^\(warn\|error\): .* downloading package manifest \(.*\)$/\2/p' <<<"$output"
  } | awk '!seen[$0]++' | paste -sd ' ' -
)
lookups=$(sed -n '/DNSResolveFailed/{/ downloading package manifest /!p}' <<<"$output")
if [ -n "$unresolved" ]; then
  echo "::error file=bun.lock::bun.lock disagrees with the workspace manifests: it holds no resolution of $unresolved; run bun install and commit bun.lock, and after a forward merge of main take one side's bun.lock whole before installing"
  exit 1
fi
if [ -n "$lookups" ]; then
  echo "::error file=bun.lock::bun.lock disagrees with the workspace manifests: bun reached for the registry, which a lockfile that holds every resolution needs no reach for: $lookups; run bun install and commit bun.lock"
  exit 1
fi
[ "$status" = 0 ] || exit "$status"
if ! diff -u --label 'bun.lock (committed)' --label 'bun.lock (bun install --lockfile-only)' "$committed" bun.lock; then
  echo "::error file=bun.lock::bun.lock disagrees with the workspace manifests; run bun install and commit bun.lock, and after a forward merge of main take one side's bun.lock whole before installing"
  exit 1
fi
echo "bun.lock agrees with the workspace manifests"
