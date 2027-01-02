#!/usr/bin/env bash
# Print the commit of the newest published legion-envoy release that is at least a day older than <commit>,
# or of the release that <commit> pins as the previous one, where that is newer.
#
# Production skips releases, so the newest one can be a build that it never runs.
# A change that can only stand beside a newer release pins that release, and merges once the pull request that moves
# production to it has merged, because the rollback floor keeps production from skipping it.
#
# Usage: bash .github/actions/setup-bazel/day-old-release.sh <commit>, in the checkout that holds it
set -euo pipefail

repository=https://github.com/cybermonklabs/legion
before=$(($(git show -s --format=%ct "$1^{commit}") - 86400))
pins=packages/envoy/scripts/dispatch-build-pins.txt
pinned=$(git show "$1:$pins" | sed -n 's/^PREVIOUS_RELEASE_COMMIT=//p')
if [[ -z $pinned ]]; then
  echo "day-old-release: $pins gives no PREVIOUS_RELEASE_COMMIT at $1" >&2
  exit 1
fi
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
git init -q --bare "$scratch"
git ls-remote --tags --refs --sort=-version:refname "$repository.git" 'refs/tags/legion-envoy-v*' > "$scratch/tags"
sed -n '1,200s/^.*\t\(.*\)$/+\1:\1/p' "$scratch/tags" |
  git -C "$scratch" fetch -q --depth=1 --filter=tree:0 --no-tags --stdin "$repository.git"
git -C "$scratch" for-each-ref \
  --format='%(committerdate:unix)%(*committerdate:unix) %(refname:strip=2) %(objectname) %(*objectname)' refs/tags |
  sort -rn | awk -v before="$before" -v pinned="$pinned" \
  '$1 <= before || $3 == pinned || $4 == pinned { print $2 }' > "$scratch/candidates"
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
done < "$scratch/candidates"
echo "day-old-release: none of the newest 200 tags is a published release a day older than $1, or the one that it pins" >&2
exit 1
