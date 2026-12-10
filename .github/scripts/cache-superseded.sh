#!/usr/bin/env bash
# cache-superseded.sh <mode> [<family>]: deletes the Actions cache entries a newer save superseded,
# keeping the one it names: a fill of .github/workflows/ci-caches.yaml or ci-caches-changes.yaml,
# or codeql.yaml's save of the Go module cache. The fills' *-superseded jobs and codeql.yaml's
# gomod-superseded run it, each in a job of its own so the token that may delete caches is in no
# job that builds or analyses code
# (.github/ci-notes/ci-caches.md#what-the-refill-superseded-job-deletes-and-why-it-is-a-job-of-its-own).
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
#                          every entry of that build, OS and architecture on any other ref,
#                          whatever its age. Where that head is SHA, it also deletes REF's entries
#                          created before KEEP's whose build commit is KEEP's, an ancestor of
#                          KEEP's, or unreadable from the key, and keeps a later or diverged
#                          commit's and one whose order cannot be read, since two runs at one head
#                          can build two releases.
#
# Its environment: KEEP (commit, hash, build); REF, the ref whose new entry is kept (github.ref),
# whose entries alone the commit, commit-batch and hash modes read, where build mode reads every
# ref's; SHA (commit, commit-batch and build modes, github.sha); and GH_TOKEN and GH_REPO for gh.
# None is deleted unless the kept key (KEEP, or `<base>-$SHA` for each base in commit-batch mode)
# is among REF's entries, so a save that did not land leaves the old entries in place. A cache key
# is text any build that saves on a ref chose, so no key is split or printed
# raw: the list stays JSON, jq selects the numeric ids to delete, and each id is checked to be a
# number before `gh cache delete` gets it, so a key holding a newline cannot add a line of its own,
# such as `--all`, to that list. Each gh call waits out a
# spent API budget within the job's limit (JOB_TIMEOUT_MINUTES) and fails by name past it
# (gh-read.sh). A mode it does not know, or one missing its family, exits 2 naming the usage.
set -euo pipefail
# shellcheck source=.github/scripts/gh-read.sh
source "$(dirname "$0")/gh-read.sh"

mode=${1:-}
family=${2:-}
case "$mode:$family" in
  commit:?* | commit-batch:?* | hash:?* | build:) ;;
  *)
    echo "::error::usage: cache-superseded.sh commit|hash <family>, cache-superseded.sh commit-batch <prefix>, or cache-superseded.sh build" >&2
    exit 2
    ;;
esac
: "${REF:?REF must name the ref whose new entry is kept}"
if [ "$mode" != commit-batch ]; then
  : "${KEEP:?KEEP must name the key the fill saved}"
fi

# delete <what> <why>: deletes each id read on stdin, refusing one that is not a number.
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

# kept <entries> <what> [<keep>]: whether <keep> (default: $KEEP) is among REF's entries,
# warning when it is not. Exits on a jq error rather than treating bad JSON as a missing entry.
kept() {
  local rc=0 keep=${3:-$KEEP}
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

# supersede <entries> <label> <base> <keep>: warns and returns 0 when <keep> is not among REF's
# entries; otherwise deletes every entry of REF created before <keep> whose key is <base> or
# starts with <base>-. Uses a real pipe into delete so pipefail catches a jq failure.
supersede() {
  local entries=$1 label=$2 base=$3 keep=$4
  kept "$entries" "$label" "$keep" || return 0
  jq -r --arg keep "$keep" --arg base "$base" --arg ref "$REF" \
    "$INDEXED"' | select(.ref == $ref and $at > $kept and (.key == $base or (.key | startswith($base + "-")))) | .id' \
    <<<"$entries" | delete "$label" "which the new entry supersedes"
}

case "$mode" in
  commit)
    # The readers' key: the saved one without the commit the fill put at its end.
    base=${KEEP%"-${SHA:?SHA must name the commit the fill saved under}"}
    if [ "$base-$SHA" != "$KEEP" ]; then
      echo "::error::the $family key this leg saved does not end in this run's commit, so nothing is deleted"
      exit 1
    fi
    # Newest first, by GitHub's own creation order, so the new entry is among the entries read
    # however many older ones a failed run left behind.
    entries=$(gh_wait_reset gh cache list --ref "$REF" --key "$base" --sort created_at --order desc --limit 100 --json id,key,ref)
    supersede "$entries" "$family" "$base" "$KEEP"
    ;;
  commit-batch)
    : "${SHA:?SHA must name the commit the fill saved under}"
    mapfile -t bases
    [ "${#bases[@]}" -gt 0 ] || exit 0
    # One paginated list for every entry under the prefix, newest first by GitHub's creation
    # order, rather than one gh cache list per pair.
    entries=$(gh_wait_reset gh cache list --ref "$REF" --key "$family" --sort created_at --order desc --limit 1000 --json id,key,ref)
    for base in "${bases[@]}"; do
      [ -n "$base" ] || continue
      supersede "$entries" "$base" "$base" "$base-$SHA"
    done
    ;;
  hash)
    entries=$(gh_wait_reset gh cache list --ref "$REF" --key "$family-" --limit 100 --json id,key,ref)
    kept "$entries" "$family" || exit 0
    jq -r --arg keep "$KEEP" --arg ref "$REF" --arg family "$family-" \
      'def base: gsub("-[0-9a-f]{64}"; "");
       .[] | select(.ref == $ref and (.key | startswith($family)) and .key != $keep
                    and (.key | base) == ($keep | base)) | .id' <<<"$entries" |
      delete "$family" "which the new entry supersedes"
    ;;
  build)
    : "${SHA:?"SHA must name this run's commit (github.sha)"}"
    # KEEP's shape, which an entry's key needs for its last 40 hex to be the commit it built.
    shape='^dispatch-(previous|first-rollout)-build-[A-Za-z0-9]+-[A-Za-z0-9]+-'
    shape+='[0-9a-f]{64}-[0-9a-f]{40}$'
    if ! [[ $KEEP =~ $shape ]]; then
      echo "::error::the kept key does not have the shape dispatch-builds gives it, so nothing is deleted"
      exit 1
    fi
    # The build, OS and architecture: the key without its script hash and commit.
    prefix=${KEEP%-*}
    prefix=${prefix%-*}-
    # Every ref's entries, newest first by GitHub's creation order; gh pages past 100 up to the
    # limit, far above what one build holds.
    entries=$(gh_wait_reset gh cache list --key "$prefix" --sort created_at --order desc --limit 1000 --json id,key,ref)
    kept "$entries" "$prefix" || exit 0
    # Stale fills can save after a newer release; only the current main identity may prune main.
    own=false
    if ! head=$(gh_wait_reset gh api "repos/$GH_REPO/git/ref/heads/main" --jq .object.sha); then
      echo "::warning::main's head could not be read, so no entry is deleted"
      exit 0
    elif ! [[ $head =~ ^[0-9a-f]{40}$ ]]; then
      echo "::warning::main's head was read as no 40-hex commit, so no entry is deleted"
      exit 0
    elif [ "$head" != "$SHA" ]; then
      echo "main's head is $head, not this run's commit $SHA, so no entry of $REF is deleted"
    else
      own=true
    fi
    # Creation order still guards REF's entries: one created after KEEP's stays. Among those
    # created before it, the commit each built decides, since two runs at one head can build
    # two releases.
    keep_commit=${KEEP##*-}
    jq -r --arg keep "$KEEP" --arg ref "$REF" --arg prefix "$prefix" --arg shape "$shape" \
      --argjson own "$own" "$INDEXED"' | select((.key | startswith($prefix))
        and (.ref != $ref or ($own and .key != $keep)))
      | [(.id | if type == "number" then tostring else "invalid" end),
         (if .ref == $ref then "own" else "other" end),
         (if $at > $kept then "before" else "after" end),
         (.key | if (contains("\n") | not) and test($shape) then .[-40:] else "none" end)]
      | join(" ")' <<<"$entries" |
      while read -r id side order commit; do
        if ! [[ $id =~ ^[0-9]+$ ]]; then
          echo "::error::the cache list gave an id that is not a number," \
            "so nothing more is deleted" >&2
          exit 1
        fi
        if [ "$side" = other ]; then
          echo "$id"
          continue
        fi
        if [ "$order" = after ]; then
          continue
        fi
        if [ "$commit" = none ] || [ "$commit" = "$keep_commit" ]; then
          echo "$id"
          continue
        fi
        compare="repos/$GH_REPO/compare/$keep_commit...$commit?per_page=1"
        if ! status=$(gh_wait_reset gh api "$compare" --jq .status </dev/null); then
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
      done | delete "$prefix" "which this repository keeps no more"
    ;;
esac
