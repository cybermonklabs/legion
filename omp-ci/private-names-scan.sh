#!/usr/bin/env bash
# Runs cybermonklabs/legion's private-names check over the text this branch, the Bun member and the releases make
# public. It runs by hand, outside Actions, because no job of the run holds the deployment's term list or any other
# secret, and neither branch has a pull request whose checks would read it. A run's logs and artifacts are archives,
# which check-output-names.py opens and checks.
#
#   private-names-scan.sh pre-push <repository>             every commit of <repository>'s HEAD: its files, message,
#                                                           author and committer; and the branch's name
#   private-names-scan.sh bun-member <repository> <range>   each commit of <range> (<base>..<head>, such as
#                                                           bun-v1.4.5..<member head>): the files it adds or changes,
#                                                           as it leaves them, and its message, author and committer
#   private-names-scan.sh release <release json>            a release's name, tag, body, and each asset's name and
#                                                           label, as the REST API or publish.sh's preview gives them
#
# OMP_PRIVATE_NAMES_CHECK names legion main's .github/scripts/check-private-names.sh, whose SHA-256 is pinned here; it
# runs unchanged, in C.UTF-8 as on GitHub's Ubuntu runners. Under `agent-secrets PRIVATE_NAME_TERMS -- …` it also reads
# the deployment's terms; without them it runs the rules it spells and says so. It prints each hit as a file and line,
# masked, never the text, and exits 1 on a hit; this script exits with its status, or 2 when it cannot scan.
#
# release mode also refuses a scan that read no term, and on a pass writes <release json>.names-scan: the JSON's
# SHA-256, the check's SHA-256 and the check's output. `publish.sh release` refuses a preview without that receipt.
set -euo pipefail

die() {
  echo "private-names-scan.sh: $*" >&2
  exit 2
}

readonly check_sha256=2f144700f317b3349c48f2f0d2ad2b8e61a1d8cd7d9913edab8fae761bc5c755
usage="usage: private-names-scan.sh pre-push <repository> | bun-member <repository> <base>..<head> | release <json>"
check=${OMP_PRIVATE_NAMES_CHECK:-}
[ -f "$check" ] || die "OMP_PRIVATE_NAMES_CHECK names no copy of check-private-names.sh"
[ "$(sha256sum "$check" | cut -d' ' -f1)" = "$check_sha256" ] || die "$check is not legion main's copy of the check"
check=$(cd "$(dirname "$check")" && pwd)/$(basename "$check")
[ $# -ge 2 ] || die "$usage"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
status=0

# Runs the check over path $2, relative to root $1, keeping its output in $scratch/output.txt and its exit in status.
scan() {
  (cd "$1" && LC_ALL=C.UTF-8 PRIVATE_NAME_SCAN_ROOT=$1 bash "$check" "$2") >"$scratch/output.txt" 2>&1 || status=$?
  cat "$scratch/output.txt"
}

# Writes commit $2 of repository $1's message, author and committer to $3.
message() {
  git -C "$1" log -1 --format='author %an <%ae>%ncommitter %cn <%ce>%n%n%B' "$2" >"$3"
}

case $1 in
  pre-push)
    [ $# -eq 2 ] || die "$usage"
    repo=$2
    git -C "$repo" rev-parse --verify --quiet HEAD >/dev/null || die "$repo has no commit"
    for sha in $(git -C "$repo" rev-list HEAD); do
      mkdir -p "$scratch/commits/$sha/tree"
      git -C "$repo" archive "$sha" | tar -x -C "$scratch/commits/$sha/tree"
      message "$repo" "$sha" "$scratch/commits/$sha/message.txt"
    done
    git -C "$repo" symbolic-ref --short HEAD >"$scratch/commits/branch.txt" || die "$repo's HEAD is on no branch"
    scan "$scratch" commits
    ;;
  bun-member)
    [ $# -eq 3 ] || die "$usage"
    repo=$2
    range=$3
    [[ $range == ?*..?* ]] || die "the range is <base>..<head>, not $range"
    shas=$(git -C "$repo" rev-list "$range") || die "$repo has no range $range"
    [ -n "$shas" ] || die "$range holds no commit"
    for sha in $shas; do
      mkdir -p "$scratch/commits/$sha/tree"
      while IFS= read -r -d '' path; do
        mkdir -p "$scratch/commits/$sha/tree/$(dirname "$path")"
        git -C "$repo" cat-file blob "$sha:$path" >"$scratch/commits/$sha/tree/$path" || die "cannot read $path at $sha"
      done < <(git -C "$repo" diff-tree -r -z --no-commit-id --name-only --diff-filter=d --root "$sha")
      message "$repo" "$sha" "$scratch/commits/$sha/message.txt"
    done
    scan "$scratch" commits
    ;;
  release)
    [ $# -eq 2 ] || die "$usage"
    json=$2
    [ -f "$json" ] || die "no release JSON at $json"
    mkdir -p "$scratch/release"
    jq -er '.tag_name | strings' "$json" >"$scratch/release/tag.txt" || die "$json is no release: it has no tag_name"
    jq -r '.name // ""' "$json" >"$scratch/release/name.txt"
    jq -r '.body // ""' "$json" >"$scratch/release/body.md"
    jq -r '.assets[] | .name, (.label // empty)' "$json" >"$scratch/release/assets.txt"
    scan "$scratch" release
    [ "$status" -eq 0 ] || exit "$status"
    grep -qE '^check-private-names: PRIVATE_NAME_TERMS: [1-9][0-9]* terms? read$' "$scratch/output.txt" ||
      die "the scan read no term of the deployment's list: run it inside agent-secrets PRIVATE_NAME_TERMS"
    {
      echo "sha256=$(sha256sum "$json" | cut -d' ' -f1)"
      echo "check_sha256=$check_sha256"
      cat "$scratch/output.txt"
    } >"$json.names-scan"
    ;;
  *) die "$usage" ;;
esac
exit "$status"
