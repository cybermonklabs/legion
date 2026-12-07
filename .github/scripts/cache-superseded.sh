#!/usr/bin/env bash
# cache-superseded.sh <mode> [<family>]: deletes the Actions cache entries a newer save superseded,
# keeping the one it names: a fill of .github/workflows/ci-caches.yaml or ci-caches-changes.yaml,
# or codeql.yaml's save of the Go module cache. The fills' *-superseded jobs and codeql.yaml's
# gomod-superseded run it, each in a job of its own so the token that may delete caches is in no
# job that builds or analyses code (.github/ci-notes/ci-caches.md#the-refill-superseded-job).
#
#   commit <family>  refill-superseded and ci-caches-changes.yaml's superseded job: KEEP is the key
#                    a fill saved, the readers' key followed by `-$SHA`. Deletes every entry of REF
#                    created before KEEP's whose key is the readers' key or starts with it and a
#                    `-`. ci-caches.yaml's fills run one at a time, so there no entry is newer and
#                    every other one goes. ci-caches-changes.yaml's runs can overlap, and there the
#                    entry saved last stays, whichever commit it is: the one the readers' restore
#                    picks, as it takes the newest entry by prefix.
#   hash <family>    envoy-infra-superseded and codeql.yaml's gomod-superseded: KEEP is a key
#                    holding a 64-hex hash of module files. Deletes every other entry of REF of the
#                    family whose key is KEEP but for that hash, whatever its age: the same runner
#                    and Go, other module files, the hashless key included.
#   version <family> bun-superseded: KEEP is the key a leg of the bun job saved or restored, the
#                    family, the runner's OS and architecture, a build variant where there is one
#                    and a dotted version: bun-Linux-X64-1.4.4, bun-Linux-X64-baseline-1.4.4.
#                    Deletes every other entry of REF whose key is KEEP's prefix up to the version
#                    followed by a dotted version, whatever its age: the same OS, architecture and
#                    variant under another version. Another variant's, another architecture's and
#                    any key of another shape stay. A KEEP of any other shape exits 1, deleting
#                    nothing.
#   build            dispatch-builds-superseded: KEEP is a Dispatch build's key, the build, the
#                    runner's OS and architecture, the script's 64-hex hash and the 40-hex commit.
#                    Deletes REF's entries of that build, OS and architecture created before
#                    KEEP's, and every one of any other ref, whatever its age.
#
# Its environment: KEEP; REF, the ref whose new entry is kept (github.ref), whose entries alone the
# commit, hash and version modes read, where build mode reads every ref's; SHA (commit mode,
# github.sha); and GH_TOKEN and GH_REPO for gh. None is deleted unless KEEP is among REF's entries,
# so a save that did not land leaves the old entries in place. A cache key is text any build that
# saves on a ref chose, so no key is split or printed raw: the list stays JSON, jq selects the
# numeric ids to delete, and each id is checked to be a number before `gh cache delete` gets it, so
# a key holding a newline cannot add a line of its own, such as `--all`, to that list. A mode it
# does not know, or one missing its family, exits 2 naming the usage. cache-superseded.test.sh tests
# the version mode, and through it the rules every mode shares; ci.yaml's test job runs it.
#
# Each gh call is a ladder of .github/scripts/ci-retry.sh at 30 s an attempt, the bound the Retries
# note of .github/ci-budgets.md gives a `gh` read of the API, run through gh-read.sh's
# gh_wait_reset, which waits out a spent API budget only when the wait and one more ladder fit
# within the job's limit (JOB_TIMEOUT_MINUTES) and the step's (STEP_TIMEOUT_MINUTES), and fails by
# name otherwise. Every mode makes one list and deletes three entries at most, in the order the list
# gives them, in a loop over three literal passes, which is a count
# .github/scripts/check-download-retry.sh reads; any more stay, a warning says how many, and the
# next run deletes them. So a run is 300 + 3 x 300 = 1200 s at most, which the limit of each step
# that runs this holds (.github/ci-notes/ci-caches.md#the-refill-superseded-job says why three).
set -euo pipefail
# shellcheck source=.github/scripts/ci-retry.sh
source "$(dirname "$0")/ci-retry.sh"
# shellcheck source=.github/scripts/gh-read.sh
source "$(dirname "$0")/gh-read.sh"

mode=${1:-}
family=${2:-}
case "$mode:$family" in
  commit:?* | hash:?* | version:?* | build:) ;;
  *)
    echo "::error::usage: cache-superseded.sh commit|hash|version <family>, or cache-superseded.sh build" >&2
    exit 2
    ;;
esac
: "${KEEP:?KEEP must name the key the fill saved}" "${REF:?REF must name the ref whose new entry is kept}"

# A jq program's head that yields each entry of a list GitHub sorted newest first, with $at its
# place in the list and $kept the place of KEEP's entry, so `$at > $kept` holds for the entries
# created before KEEP's.
INDEXED='(map(.key == $keep and .ref == $ref) | index(true)) as $kept | to_entries[] | .key as $at | .value'

# What each mode reads and deletes: `base`, the key text the list asks for; `list`, the list's
# other options; `name`, what the lines below call the entries; `select`, the jq program that picks
# the ids to delete out of the list, which reads $keep, $ref and $base; and `why` they go.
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
    select="$INDEXED"' | select(.ref == $ref and $at > $kept and (.key == $base or (.key | startswith($base + "-")))) | .id'
    why="which the new entry supersedes"
    ;;
  hash)
    base=$family-
    list=(--ref "$REF" --limit 100)
    name=$family
    select='def stripped: gsub("-[0-9a-f]{64}"; "");
      .[] | select(.ref == $ref and (.key | startswith($base)) and .key != $keep
                   and (.key | stripped) == ($keep | stripped)) | .id'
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
    why="which the kept version supersedes"
    ;;
  build)
    if ! [[ $KEEP =~ ^dispatch-(previous|first-rollout)-build-[A-Za-z0-9]+-[A-Za-z0-9]+-[0-9a-f]{64}-[0-9a-f]{40}$ ]]; then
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
    select="$INDEXED"' | select((.key | startswith($base)) and (.ref != $ref or $at > $kept)) | .id'
    why="which this repository keeps no more"
    ;;
esac

entries=$(gh_wait_reset retry_fetch "the $name entries" 30 -- \
  gh cache list --key "$base" "${list[@]}" --json id,key,ref)
if ! jq -e --arg keep "$KEEP" --arg ref "$REF" 'any(.[]; .key == $keep and .ref == $ref)' <<<"$entries" >/dev/null; then
  echo "::warning::the new $name entry is not among this ref's entries, so none is deleted" >&2
  exit 0
fi
found=$(jq -r --arg keep "$KEEP" --arg ref "$REF" --arg base "$base" "$select" <<<"$entries")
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
