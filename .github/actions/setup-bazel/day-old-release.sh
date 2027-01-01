#!/usr/bin/env bash
# Print the commit of the newest legion-envoy release that is at least a day older than <commit>.
#
# Production skips releases, so the newest one can be a build that it never runs.
#
# Usage: bash .github/actions/setup-bazel/day-old-release.sh <commit>, in the checkout that holds it
set -euo pipefail

remote=https://github.com/cybermonklabs/legion.git
before=$(($(git show -s --format=%ct "$1^{commit}") - 86400))
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
git init -q --bare "$scratch"
git ls-remote --tags --refs --sort=-version:refname "$remote" 'refs/tags/legion-envoy-v*' > "$scratch/tags"
sed -n '1,200s/^.*\t\(.*\)$/+\1:\1/p' "$scratch/tags" |
  git -C "$scratch" fetch -q --depth=1 --filter=tree:0 --no-tags --stdin "$remote"
git -C "$scratch" for-each-ref --sort=-committerdate --format='%(committerdate:unix) %(objectname)' refs/tags > "$scratch/releases"
if ! awk -v before="$before" '$1 <= before { print $2; found = 1; exit } END { exit !found }' "$scratch/releases"; then
  echo "day-old-release: none of the newest 200 releases is a day older than $1" >&2
  exit 1
fi
