#!/usr/bin/env bash
# cache-superseded.sh <mode> [<family>]: deletes the Actions cache entries a newer save superseded,
# keeping the one it names: a fill of .github/workflows/ci-caches.yaml or ci-caches-changes.yaml,
# or codeql.yaml's save of the Go module cache. The fills' *-superseded jobs and codeql.yaml's
# gomod-superseded run it, each in a job of its own so the token that may delete caches is in no
# job that builds or analyses code (.github/ci-notes/ci-caches.md#the-refill-superseded-job).
#
#   commit <family>        refill-superseded and ci-caches-changes.yaml's superseded job: KEEP is
#                          the key a fill saved, the readers' key followed by `-$SHA`. Deletes
#                          every entry of REF created before KEEP's whose key is the readers' key
#                          or starts with it and a `-`. ci-caches.yaml's fills run one at a time,
#                          so there no entry is newer and every other one goes.
#                          ci-caches-changes.yaml's runs can overlap, and there the entry saved
#                          last stays, whichever commit it is: the one the readers' restore picks,
#                          as it takes the newest entry by prefix.
#   commit-batch <prefix>  bazel-superseded: reads one readers' key (`<base>`) per line on stdin
#                          (shared platform keys `bazel-repository-<os>-<arch>`, where the `-`
#                          after `<arch>` separates platforms, and per-job keys
#                          `bazel-disk-<os>-<arch>-[<job>]`, where brackets stop one job's key from
#                          starting another's), lists every entry of REF under `<prefix>` in one
#                          paginated call, and applies the commit-mode rule to each `<base>`
#                          (keeping `<base>-$SHA`).
#   hash <family>          envoy-infra-superseded and codeql.yaml's gomod-superseded: KEEP is a
#                          key holding a 64-hex hash of module files. Deletes every other entry of
#                          REF of the family whose key is KEEP but for that hash, whatever its age:
#                          the same runner and Go, other module files, the hashless key included.
#   build                  dispatch-builds-superseded: KEEP is a Dispatch build's key, the build,
#                          the runner's OS and architecture, the script's 64-hex hash and the
#                          40-hex commit it built. With main's head read as a commit, deletes
#                          entries of that build, OS and architecture on any other ref, whatever
#                          their age. Where that head is SHA, it also deletes REF's entries
#                          created before KEEP's whose build commit is KEEP's, an ancestor of
#                          KEEP's, or unreadable from the key, and keeps a later or diverged
#                          commit's and one whose order cannot be read, since two runs at one head
#                          can build two releases.
#   version <family>       bun-superseded: KEEP names the family, OS, architecture, optional
#                          variant and dotted version. Deletes only other dotted versions
#                          under the same prefix; a key of another shape is refused.
#
# KEEP is required except in commit-batch, which keeps <base>-$SHA for each input base.
# REF names the ref being filled; build mode also deletes other refs' old build entries.
# SHA names the fill's commit in commit, commit-batch and build modes; GH_TOKEN and GH_REPO are
# for gh. Each single-family mode reads one list and deletes three entries at most,
# through retry_fetch at 30 s an attempt and gh_wait_reset within the job and step limits.
# Build mode also reads main's head and compares different build commits from that list through
# the same ladders before selecting up to three safe deletions. A list holds at most 1000 entries,
# KEEP included, so at most 999 commits need a comparison; no key is split or printed raw, only
# a numeric id and a validated 40-hex build commit. An unreadable main head keeps every entry,
# and an unreadable comparison keeps that entry.
# commit-batch retains the Bazel fill's one paginated list and per-base supersession policy.
# None is deleted unless the kept key (KEEP, or <base>-$SHA in commit-batch) is among REF's entries.
set -euo pipefail
# shellcheck source=.github/scripts/ci-retry.sh
source "$(dirname "$0")/ci-retry.sh"
# shellcheck source=.github/scripts/gh-read.sh
source "$(dirname "$0")/gh-read.sh"

mode=${1:-}
family=${2:-}
case "$mode:$family" in
  commit:?* | commit-batch:?* | hash:?* | version:?* | build:) ;;
  *)
    echo "::error::usage: cache-superseded.sh commit|hash|version <family>, cache-superseded.sh commit-batch <prefix>, or cache-superseded.sh build" >&2
    exit 2
    ;;
esac
: "${REF:?REF must name the ref whose new entry is kept}"
if [ "$mode" != commit-batch ]; then
  : "${KEEP:?KEEP must name the key the fill saved}"
fi

# delete <label> <reason>: deletes each numeric id read from stdin through gh_wait_reset.
delete() {
  while read -r id; do
    if ! [[ $id =~ ^[0-9]+$ ]]; then
      echo "::error::the cache list gave an id that is not a number, so nothing more is deleted"
      exit 1
    fi
    echo "Deleting $1 entry $id, $2"
    gh_wait_reset gh cache delete "$id"
  done
}

# kept <entries> <label> [<keep>]: succeeds when the kept entry is present, warns and returns 1
# when absent, and exits with jq's status when the list cannot be read. Defaults to KEEP.
kept() {
  local rc=0 keep=${3:-${KEEP:-}}
  jq -e --arg keep "$keep" --arg ref "$REF" 'any(.[]; .key == $keep and .ref == $ref)' <<<"$1" >/dev/null || rc=$?
  if [ "$rc" -eq 0 ]; then
    return 0
  elif [ "$rc" -gt 1 ]; then
    exit "$rc"
  fi
  echo "::warning::the new $2 entry is not among this ref's entries, so none is deleted"
  return 1
}

# A jq program's head that yields each entry of a list GitHub sorted newest first, with $at its
# place in the list and $kept the place of KEEP's entry, so `$at > $kept` holds for the entries
# created before KEEP's.
INDEXED='(map(.key == $keep and .ref == $ref) | index(true)) as $kept | to_entries[] | .key as $at | .value'
SUPERSEDED="$INDEXED"' | select(.ref == $ref and $at > $kept and (.key == $base or (.key | startswith($base + "-")))) | .id'

# supersede <entries> <label> <base> <keep>: warns and returns 0 when <keep> is not among REF's
# entries; otherwise deletes every entry of REF created before <keep> whose key is <base> or
# starts with <base>-. Uses a real pipe into delete so pipefail catches a jq failure.
supersede() {
  local entries=$1 label=$2 base=$3 keep=$4
  kept "$entries" "$label" "$keep" || return 0
  jq -r --arg keep "$keep" --arg base "$base" --arg ref "$REF" \
    "$SUPERSEDED" \
    <<<"$entries" | delete "$label" "which the new entry supersedes"
}

# The finders, of which the mode's arm below names one in finder: each sets found to the ids of
# the list in entries to delete, one per line in the list's order.
# find_selected: the ids the arm's jq program, select, picks.
find_selected() {
  found=$(jq -r --arg keep "$KEEP" --arg ref "$REF" --arg base "$base" "$select" <<<"$entries")
}

# find_builds: build mode's ids, the rule the header gives that mode.
find_builds() {
  local own=false head keep_commit
  # Stale fills can save after a newer release; only the current main identity may prune main.
  if ! head=$(gh_wait_reset retry_fetch "main's head" 30 -- \
    gh api "repos/$GH_REPO/git/ref/heads/main" --jq .object.sha); then
    echo "::warning::main's head could not be read, so no entry is deleted" >&2
    exit 0
  elif ! [[ $head =~ ^[0-9a-f]{40}$ ]]; then
    echo "::warning::main's head was read as no 40-hex commit, so no entry is deleted" >&2
    exit 0
  elif [ "$head" != "$SHA" ]; then
    echo "main's head is $head, not this run's commit $SHA, so no entry of $REF is deleted"
  else
    own=true
  fi
  keep_commit=${KEEP##*-}
  # jq's `$` also matches before a final newline, so a key of KEEP's shape ending in one would
  # split its record: the newline guard stands beside the anchored test for that reason.
  found=$(jq -r --arg keep "$KEEP" --arg ref "$REF" --arg base "$base" --arg shape "$shape" \
    --arg keep_commit "$keep_commit" --argjson own "$own" "$INDEXED"'
    | select((.key | startswith($base)) and (.ref != $ref or ($own and $at > $kept)))
    | (.id | if type == "number" then tostring else "invalid" end) as $id
    | if .ref == $ref and $id != "invalid" and (.key | (contains("\n") | not) and test($shape))
        and .key[-40:] != $keep_commit
      then "\($id) \(.key[-40:])" else "\($id) -" end' <<<"$entries" |
    while read -r id commit; do
      if [ "$commit" = - ]; then
        echo "$id"
        continue
      fi
      compare="repos/$GH_REPO/compare/$keep_commit...$commit?per_page=1"
      if ! status=$(gh_wait_reset retry_fetch "the build commit order of entry $id" 30 -- \
        gh api "$compare" --jq .status </dev/null); then
        echo "::warning::entry $id: the order of its build commit and this run's could not" \
          "be read, so it is kept" >&2
        continue
      fi
      case $status in
        behind) echo "$id" ;;
        ahead) echo "Entry $id built a later commit than this run's build, so it is kept" >&2 ;;
        diverged)
          echo "::warning::entry $id built a commit that diverged from this run's build," \
            "so it is kept" >&2
          ;;
        *)
          echo "::warning::entry $id: GitHub's compare of its build commit with this run's" \
            "answered none of ahead, behind or diverged, so it is kept" >&2
          ;;
      esac
    done)
}

case "$mode" in
  commit)
    # The readers' key: the saved one without the commit the fill put at its end.
    base=${KEEP%"-${SHA:?SHA must name the commit the fill saved under}"}
    if [ "$base-$SHA" != "$KEEP" ]; then
      echo "::error::the $family key this leg saved does not end in this run's commit, so nothing is deleted" >&2
      exit 1
    fi
    # Newest first, by GitHub's own creation order, so the new entry is among the entries read
    # however many older ones a failed run left behind.
    list=(--ref "$REF" --sort created_at --order desc --limit 100)
    name=$family
    select=$SUPERSEDED
    finder=find_selected
    why="which the new entry supersedes"
    ;;
  commit-batch)
    : "${SHA:?SHA must name the commit the fill saved under}"
    mapfile -t bases
    [ "${#bases[@]}" -gt 0 ] || exit 0
    entries=$(gh_wait_reset gh cache list --ref "$REF" --key "$family" --sort created_at --order desc --limit 1000 --json id,key,ref)
    for base in "${bases[@]}"; do
      [ -n "$base" ] || continue
      supersede "$entries" "$base" "$base" "$base-$SHA"
    done
    exit 0
    ;;
  hash)
    base=$family-
    list=(--ref "$REF" --limit 100)
    name=$family
    select='def stripped: gsub("-[0-9a-f]{64}"; "");
      .[] | select(.ref == $ref and (.key | startswith($base)) and .key != $keep
                   and (.key | stripped) == ($keep | stripped)) | .id'
    finder=find_selected
    why="which the new entry supersedes"
    ;;
  version)
    # The family, the OS, the architecture, the variant where there is one and the version, as
    # .github/actions/setup-bun's bun-cache step writes them.
    if ! [[ $KEEP == "$family"-* && ${KEEP#"$family"-} =~ ^[A-Za-z]+-[A-Za-z0-9]+(-[a-z]+)?-[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
      echo "::error::the kept key does not have the shape <family>-<OS>-<architecture>[-<variant>]-<version>, so nothing is deleted" >&2
      exit 1
    fi
    # The family, OS, architecture and variant: the key without its version.
    base=${KEEP%-*}-
    list=(--ref "$REF" --limit 100)
    name=$family
    select='.[] | select(.ref == $ref and .key != $keep and (.key | startswith($base))
                         and (.key | ltrimstr($base) | test("^[0-9]+\\.[0-9]+\\.[0-9]+$"))) | .id'
    finder=find_selected
    why="which the kept version supersedes"
    ;;
  build)
    : "${SHA:?"SHA must name this run's commit (github.sha)"}"
    # KEEP's shape, which an entry's key needs for its last 40 hex to be the commit it built.
    shape='^dispatch-(previous|first-rollout|base)-build-[A-Za-z0-9]+-[A-Za-z0-9]+-'
    shape+='[0-9a-f]{64}-[0-9a-f]{40}$'
    if ! [[ $KEEP =~ $shape ]]; then
      echo "::error::the kept key does not have the shape dispatch-builds gives it, so nothing is deleted" >&2
      exit 1
    fi
    # The build, OS and architecture: the key without its script hash and commit.
    base=${KEEP%-*}
    base=${base%-*}-
    # Every ref's entries, newest first by GitHub's creation order; gh pages past 100 up to the
    # limit, far above what one build holds.
    list=(--sort created_at --order desc --limit 1000)
    name=$base
    finder=find_builds
    why="which this repository keeps no more"
    ;;
esac

entries=$(gh_wait_reset retry_fetch "the $name entries" 30 -- \
  gh cache list --key "$base" "${list[@]}" --json id,key,ref)
kept "$entries" "$name" >&2 || exit 0
"$finder"
ids=()
[ -z "$found" ] || mapfile -t ids <<<"$found"
# Three at most, in the list's order: the header says why three.
for slot in 1 2 3; do
  [ "$slot" -le "${#ids[@]}" ] || break
  id=${ids[$((slot - 1))]}
  if ! [[ $id =~ ^[0-9]+$ ]]; then
    echo "::error::the cache list gave an id that is not a number, so nothing more is deleted" >&2
    exit 1
  fi
  echo "Deleting $name entry $id, $why"
  gh_wait_reset retry_fetch "the deletion of $name entry $id" 30 -- gh cache delete "$id"
done
if [ "${#ids[@]}" -gt 3 ]; then
  echo "::warning::$((${#ids[@]} - 3)) more $name entries, $why, stay for the next run to delete: a run deletes three at most" >&2
fi
