#!/usr/bin/env bash
# Print the commit of the newest published legion-envoy release that is at least a day older than <commit>.
#
# Production skips releases, so the newest one can be a build that it never runs.
#
# Usage: bash .github/actions/setup-bazel/day-old-release.sh <commit>, in the checkout that holds it
set -euo pipefail

repository=https://github.com/cybermonklabs/legion
before=$(($(git show -s --format=%ct "$1^{commit}") - 86400))
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
git init -q --bare "$scratch"
git ls-remote --tags --refs --sort=-version:refname "$repository.git" 'refs/tags/legion-envoy-v*' > "$scratch/tags"
sed -n '1,200s/^.*\t\(.*\)$/+\1:\1/p' "$scratch/tags" |
  git -C "$scratch" fetch -q --depth=1 --filter=tree:0 --no-tags --stdin "$repository.git"
git -C "$scratch" for-each-ref --format='%(committerdate:unix)%(*committerdate:unix) %(refname:strip=2)' refs/tags |
  sort -rn | awk -v before="$before" '$1 <= before { print $2 }' > "$scratch/day-old"
while read -r tag; do
  answer=$(curl -sSI -m 30 -o /dev/null -w '%{http_code}' "$repository/releases/download/$tag/SHA256SUMS")
  case $answer in
    302)
      git -C "$scratch" rev-parse --verify "refs/tags/$tag^{commit}"
      exit
      ;;
    404) ;;
    *)
      echo "day-old-release: cannot tell whether $tag is published: GitHub answers $answer for its SHA256SUMS" >&2
      exit 1
      ;;
  esac
done < "$scratch/day-old"
echo "day-old-release: none of the newest 200 tags is a published release a day older than $1" >&2
exit 1
